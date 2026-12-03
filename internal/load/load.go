package load

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"runtime"
	"sync/atomic"
	"time"

	"zen-blackhole/internal/config"
	"zen-blackhole/internal/resource"
)

type counters struct {
	held    atomic.Int64
	written atomic.Int64
	read    atomic.Int64
}

func wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func prepareMemory(ctx context.Context, size int64) ([]byte, error) {
	if size == 0 {
		return nil, nil
	}
	memory := make([]byte, int(size))
	for offset := 0; offset < len(memory); offset += os.Getpagesize() {
		memory[offset] = 1
		if offset%(1<<20) == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return memory, nil
}

func runMemory(ctx context.Context, memory []byte, interval time.Duration) error {
	// Touch one byte per page, spread over the sweep interval. This holds dirty
	// pages without turning the task into a memory bandwidth benchmark.
	pages := (len(memory) + os.Getpagesize() - 1) / os.Getpagesize()
	batches := min(pages, 64)
	pause := max(time.Microsecond, interval/time.Duration(batches))
	for {
		for batch := range batches {
			for page := batch * pages / batches; page < (batch+1)*pages/batches; page++ {
				memory[page*os.Getpagesize()]++
			}
			if !wait(ctx, pause) {
				runtime.KeepAlive(memory)
				return nil
			}
		}
	}
}

func prepareDisk(ctx context.Context, c config.Config, buffer []byte) (*os.File, error) {
	available, err := resource.DiskAvailable(c.DiskDir)
	if err != nil {
		return nil, fmt.Errorf("check disk directory: %w", err)
	}
	if uint64(c.DiskSize) > available {
		return nil, fmt.Errorf("insufficient disk space: need %d, available %d bytes", c.DiskSize, available)
	}
	f, err := os.CreateTemp(c.DiskDir, ".zen-blackhole-*")
	if err != nil {
		return nil, fmt.Errorf("create working file: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	// Materialize the bounded file rather than create a large sparse hole.
	for offset := int64(0); offset < c.DiskSize; {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		length := min(int64(len(buffer)), c.DiskSize-offset)
		n, err := f.WriteAt(buffer[:length], offset)
		if err != nil {
			return nil, fmt.Errorf("initialize working file: %w", err)
		}
		offset += int64(n)
	}
	ok = true
	return f, nil
}

func runDisk(ctx context.Context, c config.Config, f *os.File, buffer []byte, stats *counters) error {
	var offset int64
	for {
		if ctx.Err() != nil {
			return nil
		}
		length := min(c.DiskBlock, c.DiskSize-offset)
		n, err := f.WriteAt(buffer[:length], offset)
		stats.written.Add(int64(n))
		if err != nil {
			return fmt.Errorf("write working file: %w", err)
		}
		n, err = f.ReadAt(buffer[:length], offset)
		stats.read.Add(int64(n))
		if err != nil {
			return fmt.Errorf("read working file: %w", err)
		}
		offset = (offset + length) % c.DiskSize
		if !wait(ctx, c.DiskInterval) {
			return nil
		}
	}
}

// coordinate cancels and joins every task on the first failure. No task may
// outlive its working buffers or files, including a failing CPU sampler.
func coordinate(ctx context.Context, tasks ...func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, len(tasks))
	for _, task := range tasks {
		go func() { results <- task(ctx) }()
	}
	var first error
	for range tasks {
		if err := <-results; err != nil && first == nil {
			first = err
			cancel()
		}
	}
	return first
}

func Run(ctx context.Context, c config.Config, l resource.Limits, logger *slog.Logger) (err error) {
	runtime.GOMAXPROCS(max(1, int(math.Ceil(l.CPUs))))
	var buffers int64
	if c.DiskSize > 0 {
		buffers = c.DiskBlock
	}
	reserve, err := l.CheckMemory(c.Memory, buffers, c.MemoryReserve)
	if err != nil {
		return err
	}
	logger.Info("starting", "config", c, "limits", l, "memory_reserve_bytes", reserve)
	var buffer []byte
	var file *os.File
	if c.DiskSize > 0 {
		buffer = make([]byte, int(c.DiskBlock))
		for i := range buffer {
			buffer[i] = byte(i*31 + 17)
		}
		file, err = prepareDisk(ctx, c, buffer)
		if err != nil {
			if err == context.Canceled {
				return nil
			}
			return err
		}
		logger.Info("working_file_created", "path", file.Name(), "size_bytes", c.DiskSize)
		defer func() {
			cleanupErr := errors.Join(file.Close(), os.Remove(file.Name()))
			err = errors.Join(err, cleanupErr)
			if cleanupErr != nil {
				logger.Error("working_file_cleanup_failed", "path", file.Name(), "error", cleanupErr)
			} else {
				logger.Info("working_file_removed", "path", file.Name())
			}
		}()
	}
	memory, err := prepareMemory(ctx, c.Memory)
	if err != nil {
		if err == context.Canceled {
			return nil
		}
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	stats := &counters{}
	stats.held.Store(c.Memory)
	start := time.Now()
	if c.Duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Duration)
		defer cancel()
	}
	logger.Info("ready", "effective_cpus", l.CPUs, "memory_held_bytes", c.Memory)
	tasks := []func(context.Context) error{
		func(ctx context.Context) error { return report(ctx, c, l, start, stats, logger) },
	}
	if c.CPUEnabled() {
		tasks = append(tasks, func(ctx context.Context) error { return runCPU(ctx, c, l.CPUs, start) })
	}
	if c.Memory > 0 {
		tasks = append(tasks, func(ctx context.Context) error { return runMemory(ctx, memory, c.MemoryInterval) })
	}
	if file != nil {
		tasks = append(tasks, func(ctx context.Context) error { return runDisk(ctx, c, file, buffer, stats) })
	}
	return coordinate(ctx, tasks...)
}

func report(ctx context.Context, c config.Config, l resource.Limits, start time.Time, stats *counters, logger *slog.Logger) error {
	ticker := time.NewTicker(c.LogInterval)
	defer ticker.Stop()
	previous := start
	previousCPU, err := resource.CPUTime()
	if err != nil {
		return err
	}
	var previousWritten, previousRead int64
	for {
		final := false
		select {
		case <-ctx.Done():
			final = true
		case <-ticker.C:
		}
		now := time.Now()
		cpu, err := resource.CPUTime()
		if err != nil {
			return err
		}
		rss, err := resource.RSS()
		if err != nil {
			return err
		}
		seconds := now.Sub(previous).Seconds()
		written, read := stats.written.Load(), stats.read.Load()
		logger.Info("status", "elapsed_seconds", now.Sub(start).Seconds(), "sample_seconds", seconds,
			"cpu_target_percent", Target(c, now.Sub(start)),
			"cpu_target_average_percent", (TargetIntegral(c, now.Sub(start))-TargetIntegral(c, previous.Sub(start)))/seconds,
			"cpu_actual_percent", (cpu-previousCPU).Seconds()/seconds/l.CPUs*100, "effective_cpus", l.CPUs,
			"memory_held_bytes", stats.held.Load(), "rss_bytes", rss,
			"disk_written_bytes", written, "disk_read_bytes", read,
			"disk_write_bytes_per_second", float64(written-previousWritten)/seconds,
			"disk_read_bytes_per_second", float64(read-previousRead)/seconds, "final", final)
		previous, previousCPU, previousWritten, previousRead = now, cpu, written, read
		if final {
			return nil
		}
	}
}
