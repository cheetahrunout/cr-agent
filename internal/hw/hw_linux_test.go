//go:build linux

package hw

import (
	"bufio"
	"context"
	"strings"
	"testing"
)

func TestParseProc(t *testing.T) {
	total, avail := parseMeminfo(bufio.NewScanner(strings.NewReader("MemTotal:       31608436 kB\nMemFree:        1 kB\nMemAvailable:   29000000 kB\n")))
	if total != 30867 || avail != 28320 {
		t.Fatalf("meminfo: %d %d", total, avail)
	}
	cpu := "processor\t: 0\nmodel name\t: AMD Ryzen 7 9800X3D 8-Core Processor\nphysical id\t: 0\ncore id\t\t: 0\n\n" +
		"processor\t: 1\nmodel name\t: AMD Ryzen 7 9800X3D 8-Core Processor\nphysical id\t: 0\ncore id\t\t: 0\n\n" +
		"processor\t: 2\nmodel name\t: AMD Ryzen 7 9800X3D 8-Core Processor\nphysical id\t: 0\ncore id\t\t: 1\n\n"
	name, phys := parseCPUInfo(cpu)
	if name != "AMD Ryzen 7 9800X3D 8-Core Processor" || phys != 2 {
		t.Fatalf("cpuinfo: %q %d", name, phys)
	}
}

func TestQuerySystemLinux(t *testing.T) {
	s, err := QuerySystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if s.RAMTotalMB <= 0 || s.Logical <= 0 || s.Physical <= 0 || s.DiskTotalMB <= 0 || !strings.HasPrefix(s.OS, "Linux") {
		t.Fatalf("incomplete: %+v", s)
	}
}

// In the container the GPU list comes from the engine service's runner, and is read with the parser's bounds.
func TestGPUQueryHook(t *testing.T) {
	old := GPUQuery
	defer func() { GPUQuery = old }()
	GPUQuery = func(context.Context) ([]byte, error) {
		return []byte("NVIDIA GeForce RTX 5090, 32607, 19658, 621.14\n"), nil
	}
	h, _ := Report(context.Background(), t.TempDir())
	if len(h.Pools) < 2 || h.Pools[0].Name != "NVIDIA GeForce RTX 5090" || h.Pools[0].FreeMB != 32607-19658 || h.Driver != "621.14" {
		t.Fatalf("report: %+v", h)
	}
	free, err := GPUFree(context.Background(), 0)
	if err != nil || free != int64(32607-19658)<<20 {
		t.Fatalf("free: %d %v", free, err)
	}
	if _, err := ComputePIDs(context.Background()); err == nil {
		t.Fatal("the per-process query must not be offered in a container")
	}
}
