package resource

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Limits struct {
	CPUs            float64 `json:"effective_cpus"`
	AffinityCPUs    int     `json:"affinity_cpus"`
	MemoryLimit     int64   `json:"memory_limit_bytes"`
	MemoryAvailable int64   `json:"memory_available_bytes"`
	Cgroup          string  `json:"cgroup"`
}

func (l Limits) CheckMemory(holding, buffers, reserve int64) (int64, error) {
	if reserve < 0 {
		reserve = max(32<<20, l.MemoryLimit/10)
	}
	// Subtract in stages to avoid overflow when rejecting large sizes.
	if holding > l.MemoryAvailable || buffers > l.MemoryAvailable-holding || reserve > l.MemoryAvailable-holding-buffers {
		return reserve, fmt.Errorf("insufficient memory: available=%d holding=%d buffers=%d reserve=%d bytes", l.MemoryAvailable, holding, buffers, reserve)
	}
	return reserve, nil
}

type membership struct {
	controllers string
	path        string
}

type mount struct {
	root, path, kind, controllers string
}

func parseMembership(text string) ([]membership, error) {
	var result []membership
	for line := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 || !strings.HasPrefix(parts[2], "/") {
			return nil, fmt.Errorf("malformed /proc/self/cgroup line %q", line)
		}
		result = append(result, membership{parts[1], parts[2]})
	}
	return result, nil
}

func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

func parseMounts(text string) ([]mount, error) {
	var result []mount
	for line := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
		parts := strings.SplitN(line, " - ", 2)
		if len(parts) != 2 {
			return nil, errors.New("malformed /proc/self/mountinfo")
		}
		left, right := strings.Fields(parts[0]), strings.Fields(parts[1])
		if len(left) < 6 || len(right) < 3 {
			return nil, errors.New("incomplete /proc/self/mountinfo")
		}
		if right[0] == "cgroup" || right[0] == "cgroup2" {
			result = append(result, mount{unescapeMount(left[3]), unescapeMount(left[4]), right[0], right[2]})
		}
	}
	return result, nil
}

func contains(list, value string) bool {
	for item := range strings.SplitSeq(list, ",") {
		if item == value {
			return true
		}
	}
	return false
}

// cgroupPaths returns the leaf followed by every visible ancestor. Mount roots
// may be a subtree (host namespace) or '/' (private cgroup namespace).
func cgroupPaths(m mount, group string) ([]string, error) {
	root, group := filepath.Clean(m.root), filepath.Clean(group)
	var relative string
	switch {
	case root == "/":
		relative = strings.TrimPrefix(group, "/")
	case group == root:
		relative = ""
	case strings.HasPrefix(group, root+"/"):
		relative = strings.TrimPrefix(group, root+"/")
	case group == "/":
		relative = "" // namespaced membership at a subtree mount root
	default:
		return nil, fmt.Errorf("cgroup %q is outside mount root %q", group, root)
	}
	base := filepath.Clean(m.path)
	leaf := filepath.Join(base, relative)
	var paths []string
	for p := leaf; ; p = filepath.Dir(p) {
		paths = append(paths, p)
		if p == base {
			return paths, nil
		}
		if filepath.Dir(p) == p {
			return nil, errors.New("cgroup ancestor traversal escaped mount")
		}
	}
}

func readOptional(read func(string) ([]byte, error), path string) (string, bool, error) {
	b, err := read(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read %s: %w", path, err)
	}
	return strings.TrimSpace(string(b)), true, nil
}

func positiveInt(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("expected positive integer, got %q", s)
	}
	return n, nil
}

func (l *Limits) applyHierarchy(paths []string, v2 bool, controller string, read func(string) ([]byte, error)) error {
	for _, path := range paths {
		if controller == "cpu" {
			var quota, period string
			name := filepath.Join(path, "cpu.max")
			if v2 {
				s, found, err := readOptional(read, name)
				if err != nil {
					return err
				}
				if !found { // v2 root or a controller not enabled in this subtree
					continue
				}
				parts := strings.Fields(s)
				if len(parts) != 2 {
					return fmt.Errorf("invalid %s: %q", name, s)
				}
				quota, period = parts[0], parts[1]
			} else {
				q, err := read(filepath.Join(path, "cpu.cfs_quota_us"))
				if err != nil {
					return err
				}
				p, err := read(filepath.Join(path, "cpu.cfs_period_us"))
				if err != nil {
					return err
				}
				quota, period = strings.TrimSpace(string(q)), strings.TrimSpace(string(p))
			}
			p, err := positiveInt(period)
			if err != nil {
				return err
			}
			if v2 && quota == "max" || !v2 && quota == "-1" {
				continue
			}
			q, err := positiveInt(quota)
			if err != nil {
				return err
			}
			l.CPUs = math.Min(l.CPUs, float64(q)/float64(p))
		} else {
			limitName, usageName := "memory.max", "memory.current"
			if !v2 {
				limitName, usageName = "memory.limit_in_bytes", "memory.usage_in_bytes"
			}
			s, found, err := readOptional(read, filepath.Join(path, limitName))
			if err != nil {
				return err
			}
			if !found && v2 {
				continue
			}
			if !found {
				return fmt.Errorf("missing %s in %s", limitName, path)
			}
			if v2 && s == "max" {
				continue
			}
			limit, err := positiveInt(s)
			if err != nil {
				return err
			}
			if limit >= 1<<60 { // v1 unlimited sentinel
				continue
			}
			usage, err := read(filepath.Join(path, usageName))
			if err != nil {
				return err
			}
			u, err := strconv.ParseInt(strings.TrimSpace(string(usage)), 10, 64)
			if err != nil || u < 0 {
				return fmt.Errorf("invalid memory usage in %s", path)
			}
			l.MemoryLimit = min(l.MemoryLimit, limit)
			l.MemoryAvailable = min(l.MemoryAvailable, max(0, limit-u))
		}
	}
	return nil
}

func detect(read func(string) ([]byte, error), affinity int) (Limits, error) {
	l := Limits{CPUs: float64(affinity), AffinityCPUs: affinity, Cgroup: "none"}
	mem, err := read("/proc/meminfo")
	if err != nil {
		return l, err
	}
	for line := range strings.SplitSeq(string(mem), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "MemTotal:" && fields[0] != "MemAvailable:" {
			continue
		}
		n, err := positiveInt(fields[1])
		if err != nil || n > math.MaxInt64/1024 || fields[2] != "kB" {
			return l, errors.New("invalid /proc/meminfo")
		}
		if fields[0] == "MemTotal:" {
			l.MemoryLimit = n * 1024
		} else {
			l.MemoryAvailable = n * 1024
		}
	}
	if l.CPUs <= 0 || l.MemoryLimit <= 0 || l.MemoryAvailable <= 0 {
		return l, errors.New("cannot determine CPU capacity or available memory")
	}
	cg, err := read("/proc/self/cgroup")
	if err != nil {
		return l, err
	}
	groups, err := parseMembership(string(cg))
	if err != nil {
		return l, err
	}
	mi, err := read("/proc/self/mountinfo")
	if err != nil {
		return l, err
	}
	mounts, err := parseMounts(string(mi))
	if err != nil {
		return l, err
	}
	for _, group := range groups {
		for _, controller := range []string{"cpu", "memory"} {
			v2 := group.controllers == ""
			if !v2 && !contains(group.controllers, controller) {
				continue
			}
			found := false
			for _, m := range mounts {
				if v2 && m.kind != "cgroup2" || !v2 && (m.kind != "cgroup" || !contains(m.controllers, controller)) {
					continue
				}
				paths, pathErr := cgroupPaths(m, group.path)
				if pathErr != nil {
					continue // another mount may expose this membership
				}
				if err := l.applyHierarchy(paths, v2, controller, read); err != nil {
					return l, fmt.Errorf("detect %s limits: %w", controller, err)
				}
				found = true
				if v2 {
					l.Cgroup = "v2"
				} else {
					l.Cgroup = "v1"
				}
				break
			}
			if !found {
				return l, fmt.Errorf("cannot locate readable %s cgroup mount", controller)
			}
		}
	}
	return l, nil
}
