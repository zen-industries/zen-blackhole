package load

import (
	"context"
	"math"
	"runtime"
	"sync"
	"time"

	"zen-blackhole/internal/config"
	"zen-blackhole/internal/resource"
)

func Target(c config.Config, elapsed time.Duration) float64 {
	if c.CPUMode != "curve" {
		return c.CPU
	}
	phase := float64(elapsed%c.CPUPeriod) / float64(c.CPUPeriod)
	return c.CPUMin + (c.CPUMax-c.CPUMin)*(1-math.Cos(2*math.Pi*phase))/2
}

// TargetIntegral is percent-seconds since the load began. This lets reporting
// compare a varying target with CPU time measured over exactly the same window.
func TargetIntegral(c config.Config, elapsed time.Duration) float64 {
	t := elapsed.Seconds()
	if c.CPUMode != "curve" {
		return c.CPU * t
	}
	period := c.CPUPeriod.Seconds()
	return (c.CPUMin+c.CPUMax)/2*t - (c.CPUMax-c.CPUMin)/2*period/(2*math.Pi)*math.Sin(2*math.Pi*math.Mod(t, period)/period)
}

func runCPU(ctx context.Context, c config.Config, capacity float64, start time.Time) error {
	ctx, cancel := context.WithCancel(ctx)
	peak := c.CPU
	if c.CPUMode == "curve" {
		peak = c.CPUMax
	}
	workers := max(1, int(math.Ceil(capacity*peak/100)))
	jobs := make([]chan time.Duration, workers)
	var wg sync.WaitGroup
	for i := range jobs {
		jobs[i] = make(chan time.Duration, 1)
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case budget := <-jobs[i]:
					deadline := time.Now().Add(budget)
					var value uint64 = 1
					for time.Now().Before(deadline) {
						for range 1024 {
							value = value*2862933555777941757 + 3037000493
						}
						if ctx.Err() != nil {
							return
						}
					}
					runtime.KeepAlive(value)
				}
			}
		})
	}
	defer func() { cancel(); wg.Wait() }()
	baseCPU, err := resource.CPUTime()
	if err != nil {
		return err
	}
	const interval = 100 * time.Millisecond
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	previous, previousCPU := start, baseCPU
	debt := 0.0
	for {
		now := time.Now()
		cpu, err := resource.CPUTime()
		if err != nil {
			return err
		}
		desired := capacity / 100 * (TargetIntegral(c, now.Sub(start)) - TargetIntegral(c, previous.Sub(start)))
		debt += desired - (cpu - previousCPU).Seconds()
		debt = math.Max(-capacity*.2, math.Min(capacity*.2, debt))
		duty := (capacity*Target(c, now.Sub(start))/100 + .5*debt/interval.Seconds()) / float64(workers)
		duty = math.Max(0, math.Min(1, duty))
		for _, job := range jobs {
			select {
			case job <- time.Duration(float64(interval) * duty):
			default: // never accumulate stale work if the host is overloaded
			}
		}
		previous, previousCPU = now, cpu
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
