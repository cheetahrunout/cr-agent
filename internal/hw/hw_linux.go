//go:build linux

package hw

// The Linux scan, for the agent in its container (ruling B86): CPU and RAM from /proc, which inside Docker Desktop's VM or on
// a Linux host is the machine the engine really has; the model volume's space from statfs (which overstates free space on
// Docker Desktop, where the volume lives in a virtual disk: docs/container-findings.md, section 6); the GPUs from the one
// nvidia-smi query, run in the engine container by its runner (GPUQuery) because only that container has the GPU.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// nvidiaSMIPath is used only when no GPUQuery is set (an agent outside the container): fixed places, never $PATH.
func nvidiaSMIPath() (string, error) {
	for _, p := range []string{"/usr/bin/nvidia-smi", "/usr/lib/wsl/lib/nvidia-smi"} {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return p, nil
		}
	}
	return "", errors.New("nvidia-smi not found")
}

func hideWindow(*exec.Cmd) {}

func querySystem(diskPath string) (System, error) {
	var s System
	var errs []error
	if f, err := os.Open("/proc/meminfo"); err != nil {
		errs = append(errs, err)
	} else {
		s.RAMTotalMB, s.RAMFreeMB = parseMeminfo(bufio.NewScanner(f))
		f.Close()
		if s.RAMTotalMB == 0 {
			errs = append(errs, errors.New("/proc/meminfo has no MemTotal"))
		}
	}
	if b, err := os.ReadFile("/proc/cpuinfo"); err != nil {
		errs = append(errs, err)
	} else {
		s.CPUName, s.Physical = parseCPUInfo(string(b))
	}
	s.Logical = runtime.NumCPU()
	if s.Physical <= 0 || s.Physical > s.Logical {
		s.Physical = s.Logical
	}
	if diskPath == "" {
		diskPath = "."
	}
	if free, total, err := DiskSpace(diskPath); err != nil {
		errs = append(errs, err)
	} else {
		s.DiskFreeMB, s.DiskTotalMB = int64(free>>20), int64(total>>20)
	}
	s.OS = osName()
	return s, errors.Join(errs...)
}

// parseMeminfo reads MemTotal and MemAvailable, in kB, as MiB.
func parseMeminfo(sc *bufio.Scanner) (total, avail int64) {
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		n, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil || n < 0 {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = n >> 10
		case "MemAvailable:":
			avail = n >> 10
		}
	}
	return total, avail
}

// parseCPUInfo reads the first model name and counts physical cores as distinct (physical id, core id) pairs.
func parseCPUInfo(text string) (name string, physical int) {
	cores := map[string]bool{}
	phys, core := "", ""
	flush := func() {
		if core != "" {
			cores[phys+"/"+core] = true
		}
		phys, core = "", ""
	}
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			if strings.TrimSpace(line) == "" {
				flush()
			}
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "model name":
			if name == "" {
				name = v
			}
		case "physical id":
			phys = v
		case "core id":
			core = v
		}
	}
	flush()
	return name, len(cores)
}

func osName() string {
	rel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	r := strings.TrimSpace(string(rel))
	if len(r) > 64 {
		r = r[:64]
	}
	if r == "" {
		return "Linux"
	}
	return "Linux " + r
}

// DiskSpace is the free space for an unprivileged user and the size of the file system holding path (statfs).
func DiskSpace(path string) (free, total uint64, err error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return 0, 0, err
	}
	var st unix.Statfs_t
	if err := unix.Statfs(abs, &st); err != nil {
		return 0, 0, fmt.Errorf("statfs: %w", err)
	}
	return st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), nil
}

// GPUFree is the free VRAM in bytes of one GPU, or of all of them together for index -1, from the nvidia-smi query. In a
// container the used figure is the whole card's, with what the host's own programs hold: the truth for a free-memory check.
func GPUFree(ctx context.Context, index int) (int64, error) {
	gpus, err := QueryGPUs(ctx)
	if err != nil {
		return 0, err
	}
	var free int64
	found := false
	for i, g := range gpus {
		if index >= 0 && i != index {
			continue
		}
		found = true
		free += max(g.TotalMB-g.UsedMB, 0) << 20
	}
	if !found {
		return 0, fmt.Errorf("no GPU %d", index)
	}
	return free, nil
}
