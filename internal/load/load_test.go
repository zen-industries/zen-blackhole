package load

import (
	"context"
	"errors"
	"math"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"zen-blackhole/internal/config"
)

func TestCurveAndWindowAverage(t *testing.T) {
	c := config.Config{CPUMode: "curve", CPUMin: 10, CPUMax: 70, CPUPeriod: time.Minute}
	for elapsed, want := range map[time.Duration]float64{0: 10, 15 * time.Second: 40, 30 * time.Second: 70, time.Minute: 10} {
		if got := Target(c, elapsed); math.Abs(got-want) > 1e-9 {
			t.Fatalf("at %v: got %v, want %v", elapsed, got, want)
		}
	}
	average := (TargetIntegral(c, 2*time.Minute) - TargetIntegral(c, time.Minute)) / 60
	if math.Abs(average-40) > 1e-9 {
		t.Fatalf("full-period average: %v", average)
	}
}

func TestTaskFailureCancelsAndJoinsOthers(t *testing.T) {
	want := errors.New("disk failed")
	var joined atomic.Bool
	err := coordinate(context.Background(),
		func(ctx context.Context) error { <-ctx.Done(); joined.Store(true); return nil },
		func(context.Context) error { return want },
	)
	if !errors.Is(err, want) || !joined.Load() {
		t.Fatalf("failure must join remaining tasks: %v, joined=%v", err, joined.Load())
	}
}

func TestDiskRemainsBoundedAndReportsFailure(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "work")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(100); err != nil {
		t.Fatal(err)
	}
	c := config.Config{DiskSize: 100, DiskBlock: 64, DiskInterval: time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	stats := &counters{}
	if err := runDisk(ctx, c, f, make([]byte, 64), stats); err != nil {
		t.Fatal(err)
	}
	info, _ := f.Stat()
	if info.Size() != 100 || stats.written.Load() < 100 || stats.read.Load() != stats.written.Load() {
		t.Fatalf("size=%d, read=%d, written=%d", info.Size(), stats.read.Load(), stats.written.Load())
	}
	ro, err := os.Open(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err := runDisk(context.Background(), c, ro, make([]byte, 64), stats); err == nil {
		t.Fatal("write failure must be reported")
	}
}

func TestMemoryTouchesEveryPageAndCancels(t *testing.T) {
	memory, err := prepareMemory(context.Background(), 8<<10)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(memory); i += os.Getpagesize() {
		if memory[i] != 1 {
			t.Fatal("page was not materialized")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runMemory(ctx, memory, time.Second); err != nil {
		t.Fatal(err)
	}
}
