package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	CPUMode        string        `json:"cpu_mode"`
	CPU            float64       `json:"cpu_percent"`
	CPUMin         float64       `json:"cpu_min_percent"`
	CPUMax         float64       `json:"cpu_max_percent"`
	CPUPeriod      time.Duration `json:"cpu_period"`
	Memory         int64         `json:"memory_bytes"`
	MemoryInterval time.Duration `json:"memory_interval"`
	MemoryReserve  int64         `json:"memory_reserve_bytes"` // -1 selects the automatic reserve.
	DiskDir        string        `json:"disk_dir"`
	DiskSize       int64         `json:"disk_size_bytes"`
	DiskBlock      int64         `json:"disk_block_bytes"`
	DiskInterval   time.Duration `json:"disk_interval"`
	Duration       time.Duration `json:"duration"`
	LogInterval    time.Duration `json:"log_interval"`
	LogFormat      string        `json:"log_format"`
	Version        bool          `json:"-"`
}

func (c Config) CPUEnabled() bool {
	return c.CPU > 0 || c.CPUMode == "curve" && c.CPUMax > 0
}

func Parse(args []string, getenv func(string) string, output io.Writer) (Config, error) {
	c := Config{MemoryReserve: -1}
	f := flag.NewFlagSet("zen-blackhole", flag.ContinueOnError)
	f.SetOutput(output)
	f.Usage = func() {
		fmt.Fprintln(output, "Usage: zen-blackhole [flags]\nAt least one nonzero load is required. Flags override ZEN_* environment variables.")
		f.PrintDefaults()
	}
	values := map[string]*string{}
	add := func(name, def, help string) {
		env := "ZEN_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
		if value := getenv(env); value != "" {
			def = value
		}
		values[name] = f.String(name, def, help+" ("+env+")")
	}
	add("cpu", "", "CPU percent of effective capacity, 0..100; fixed mode")
	add("cpu-mode", "fixed", "CPU mode: fixed or curve")
	add("cpu-min", "", "Minimum CPU percent; required in curve mode")
	add("cpu-max", "", "Maximum CPU percent; required in curve mode")
	add("cpu-period", "", "Curve period, e.g. 1m; starts at minimum")
	add("memory", "0", "Memory holding size, e.g. 256MiB")
	add("memory-interval", "1s", "Time for one sweep over held memory pages")
	add("memory-reserve", "auto", "Additional memory reserve: auto or explicit size")
	add("disk-dir", "", "Existing writable directory for a new private working file")
	add("disk-size", "0", "Bounded working file size, e.g. 128MiB")
	add("disk-block-size", "64KiB", "Bytes written and read per disk operation")
	add("disk-interval", "100ms", "Pause after each write/read pair")
	add("duration", "0s", "Run duration; 0 means until interrupted")
	add("log-interval", "10s", "Status log interval")
	add("log-format", "text", "Log format: text or json")
	f.BoolVar(&c.Version, "version", false, "Print version and exit")
	if err := f.Parse(args); err != nil {
		return c, err
	}
	if f.NArg() != 0 {
		return c, fmt.Errorf("unexpected positional arguments: %v", f.Args())
	}
	if c.Version {
		return c, nil
	}
	get := func(name string) string { return *values[name] }
	c.CPUMode, c.DiskDir, c.LogFormat = get("cpu-mode"), get("disk-dir"), get("log-format")
	percent := func(name string) (float64, error) {
		n, err := strconv.ParseFloat(get(name), 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 100 {
			return 0, fmt.Errorf("--%s must be a number between 0 and 100", name)
		}
		return n, nil
	}
	var err error
	switch c.CPUMode {
	case "fixed":
		if get("cpu-min") != "" || get("cpu-max") != "" || get("cpu-period") != "" {
			return c, errors.New("curve parameters require --cpu-mode=curve")
		}
		if get("cpu") != "" {
			c.CPU, err = percent("cpu")
		}
	case "curve":
		if get("cpu") != "" {
			return c, errors.New("--cpu cannot be combined with curve mode")
		}
		if c.CPUMin, err = percent("cpu-min"); err == nil {
			c.CPUMax, err = percent("cpu-max")
		}
		if err == nil {
			c.CPUPeriod, err = time.ParseDuration(get("cpu-period"))
		}
		if err == nil && (c.CPUMin > c.CPUMax || c.CPUMax == 0 || c.CPUPeriod <= 0) {
			err = errors.New("curve requires 0 <= min <= max <= 100, max > 0 and a positive period")
		}
	default:
		err = errors.New("--cpu-mode must be fixed or curve")
	}
	if err != nil {
		return c, err
	}
	for _, item := range []struct {
		name string
		dst  *int64
	}{{"memory", &c.Memory}, {"disk-size", &c.DiskSize}, {"disk-block-size", &c.DiskBlock}} {
		*item.dst, err = ParseSize(get(item.name))
		if err != nil {
			return c, fmt.Errorf("--%s: %w", item.name, err)
		}
	}
	if get("memory-reserve") != "auto" {
		if c.MemoryReserve, err = ParseSize(get("memory-reserve")); err != nil {
			return c, fmt.Errorf("--memory-reserve: %w", err)
		}
	}
	for _, item := range []struct {
		name string
		dst  *time.Duration
	}{{"memory-interval", &c.MemoryInterval}, {"disk-interval", &c.DiskInterval}, {"duration", &c.Duration}, {"log-interval", &c.LogInterval}} {
		*item.dst, err = time.ParseDuration(get(item.name))
		if err != nil || *item.dst < 0 || item.name != "duration" && *item.dst == 0 {
			return c, fmt.Errorf("--%s: expected positive duration (only --duration permits zero)", item.name)
		}
	}
	if c.DiskBlock == 0 || c.DiskSize > 0 && c.DiskBlock > c.DiskSize {
		return c, errors.New("disk block size must be positive and no larger than the working file")
	}
	if c.DiskSize > 0 && c.DiskDir == "" || c.DiskSize == 0 && c.DiskDir != "" {
		return c, errors.New("--disk-dir and a positive --disk-size must be specified together")
	}
	if c.LogFormat != "text" && c.LogFormat != "json" {
		return c, errors.New("--log-format must be text or json")
	}
	if !c.CPUEnabled() && c.Memory == 0 && c.DiskSize == 0 {
		f.Usage()
		return c, errors.New("specify at least one nonzero CPU, memory or disk load")
	}
	return c, nil
}

// ParseSize accepts integer byte counts or explicit binary units. Decimal units
// such as MB are deliberately rejected rather than interpreted ambiguously.
func ParseSize(s string) (int64, error) {
	factor := int64(1)
	for _, unit := range []struct {
		suffix string
		factor int64
	}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(s, unit.suffix) {
			s, factor = strings.TrimSuffix(s, unit.suffix), unit.factor
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || n > math.MaxInt64/factor {
		return 0, errors.New("expected nonnegative integer bytes or B/KiB/MiB/GiB/TiB size")
	}
	return n * factor, nil
}
