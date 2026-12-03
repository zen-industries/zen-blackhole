package config

import (
	"io"
	"testing"
)

func TestEnvironmentPrecedence(t *testing.T) {
	env := map[string]string{"ZEN_CPU": "bad", "ZEN_MEMORY": "4MiB", "ZEN_LOG_FORMAT": "json"}
	c, err := Parse([]string{"--cpu=25"}, func(k string) string { return env[k] }, io.Discard)
	if err != nil || c.CPU != 25 || c.Memory != 4<<20 || c.LogFormat != "json" {
		t.Fatalf("flags must override even an invalid environment value: %+v, %v", c, err)
	}
}

func TestInvalidConfigurations(t *testing.T) {
	for _, args := range [][]string{
		{}, {"--cpu=0"}, {"--cpu=NaN"}, {"--cpu=Inf"}, {"--cpu=101"},
		{"--cpu-mode=curve", "--cpu-min=10", "--cpu-max=50"},
		{"--cpu-mode=curve", "--cpu-min=80", "--cpu-max=50", "--cpu-period=1m"},
		{"--cpu=20", "--cpu-period=1m"}, {"--memory=1MB"},
		{"--disk-size=1MiB"}, {"--disk-dir=/work"},
		{"--disk-dir=/work", "--disk-size=1KiB"},
		{"--memory=1MiB", "--memory-interval=0s"},
		{"--cpu=20", "--log-format=yaml"}, {"--cpu=20", "extra"},
	} {
		t.Run(joinArgs(args), func(t *testing.T) {
			if _, err := Parse(args, func(string) string { return "" }, io.Discard); err == nil {
				t.Fatal("expected validation failure")
			}
		})
	}
}

func joinArgs(args []string) string {
	var s string
	for _, arg := range args {
		s += arg + " "
	}
	return s
}

func TestValidConfigurations(t *testing.T) {
	for _, args := range [][]string{
		{"--cpu=20"}, {"--memory=16MiB"},
		{"--cpu-mode=curve", "--cpu-min=0", "--cpu-max=50", "--cpu-period=1m"},
		{"--disk-dir=/work", "--disk-size=1MiB"},
	} {
		if _, err := Parse(args, func(string) string { return "" }, io.Discard); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestSizes(t *testing.T) {
	for text, want := range map[string]int64{"0": 0, "23B": 23, "4KiB": 4096, "2GiB": 2 << 30} {
		got, err := ParseSize(text)
		if err != nil || got != want {
			t.Fatalf("%s: got %d, %v", text, got, err)
		}
	}
	for _, text := range []string{"-1", "2MB", "1.5GiB", "9223372036854775807TiB", ""} {
		if _, err := ParseSize(text); err == nil {
			t.Fatalf("accepted invalid size %s", text)
		}
	}
}
