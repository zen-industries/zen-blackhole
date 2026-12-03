package resource

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func fixture(files map[string]string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		if s, ok := files[path]; ok {
			return []byte(s), nil
		}
		return nil, &os.PathError{Op: "read", Path: path, Err: os.ErrNotExist}
	}
}

func baseFiles() map[string]string {
	return map[string]string{"/proc/meminfo": "MemTotal: 1048576 kB\nMemAvailable: 800000 kB\n"}
}

func TestV2AncestorAndFractionalQuota(t *testing.T) {
	f := baseFiles()
	f["/proc/self/cgroup"] = "0::/parent/child\n"
	f["/proc/self/mountinfo"] = "1 0 0:1 / /sys/fs/cgroup rw - cgroup2 cgroup rw\n"
	f["/sys/fs/cgroup/parent/child/cpu.max"] = "max 100000"
	f["/sys/fs/cgroup/parent/cpu.max"] = "50000 100000"
	f["/sys/fs/cgroup/parent/child/memory.max"] = "max"
	f["/sys/fs/cgroup/parent/memory.max"] = "268435456"
	f["/sys/fs/cgroup/parent/memory.current"] = "67108864"
	l, err := detect(fixture(f), 4)
	if err != nil || l.CPUs != .5 || l.MemoryLimit != 256<<20 || l.MemoryAvailable != 192<<20 || l.Cgroup != "v2" {
		t.Fatalf("got %+v, %v", l, err)
	}
}

func TestV1SubtreeMountsAndAffinity(t *testing.T) {
	f := baseFiles()
	f["/proc/self/cgroup"] = "2:cpu,cpuacct:/docker/abc\n3:memory:/docker/abc\n"
	f["/proc/self/mountinfo"] = "1 0 0:1 /docker/abc /cg/cpu rw - cgroup cgroup rw,cpu,cpuacct\n2 0 0:2 /docker/abc /cg/mem rw - cgroup cgroup rw,memory\n"
	f["/cg/cpu/cpu.cfs_quota_us"] = "400000"
	f["/cg/cpu/cpu.cfs_period_us"] = "100000"
	f["/cg/mem/memory.limit_in_bytes"] = "134217728"
	f["/cg/mem/memory.usage_in_bytes"] = "33554432"
	l, err := detect(fixture(f), 2)
	if err != nil || l.CPUs != 2 || l.MemoryAvailable != 96<<20 || l.Cgroup != "v1" {
		t.Fatalf("got %+v, %v", l, err)
	}
	f["/cg/cpu/cpu.cfs_quota_us"] = "-1"
	f["/cg/mem/memory.limit_in_bytes"] = "9223372036854771712"
	l, err = detect(fixture(f), 2)
	if err != nil || l.CPUs != 2 || l.MemoryLimit != 1<<30 {
		t.Fatalf("unlimited v1: %+v, %v", l, err)
	}
}

func TestUnreadableAndMalformedLimitsFail(t *testing.T) {
	f := baseFiles()
	f["/proc/self/cgroup"] = "0::/\n"
	f["/proc/self/mountinfo"] = "1 0 0:1 / /cg rw - cgroup2 cgroup rw\n"
	f["/cg/cpu.max"] = "nonsense"
	if _, err := detect(fixture(f), 4); err == nil {
		t.Fatal("malformed quota must fail")
	}
	read := fixture(f)
	_, err := detect(func(path string) ([]byte, error) {
		if strings.HasSuffix(path, "cpu.max") {
			return nil, os.ErrPermission
		}
		return read(path)
	}, 4)
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("permission error must not become unlimited capacity: %v", err)
	}
	f["/proc/self/mountinfo"] = "1 0 0:1 / /other rw - ext4 dev rw\n"
	if _, err := detect(fixture(f), 4); err == nil {
		t.Fatal("unlocatable existing cgroup must fail")
	}
}

func TestMemoryReserveAndOverflow(t *testing.T) {
	l := Limits{MemoryLimit: 256 << 20, MemoryAvailable: 100 << 20}
	if reserve, err := l.CheckMemory(64<<20, 64<<10, -1); err != nil || reserve != 32<<20 {
		t.Fatalf("reserve=%d, err=%v", reserve, err)
	}
	if _, err := l.CheckMemory(80<<20, 0, -1); err == nil {
		t.Fatal("must not silently shrink a request")
	}
	if _, err := l.CheckMemory(1<<63-1, 1<<63-1, 1<<63-1); err == nil {
		t.Fatal("overflowing request must fail")
	}
}

func TestMountNamespacePaths(t *testing.T) {
	for _, group := range []string{"/docker/abc", "/"} {
		paths, err := cgroupPaths(mount{root: "/docker/abc", path: "/cg"}, group)
		if err != nil || len(paths) != 1 || paths[0] != "/cg" {
			t.Fatalf("%s: %v, %v", group, paths, err)
		}
	}
	if _, err := cgroupPaths(mount{root: "/docker/abc", path: "/cg"}, "/other"); err == nil {
		t.Fatal("must reject unmatched subtree")
	}
}
