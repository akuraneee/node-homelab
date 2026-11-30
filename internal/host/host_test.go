package host

import (
	"testing"
)

func TestStatistics(t *testing.T) {
	old := cpuCounters("cpu 10 0 3 80 7 0 0 0 9 0\ncpu0 10 0 3 80 7 0 0 0\nctxt 123")
	next := cpuCounters("cpu 15 0 8 90 7 0 0 0 14 0")
	if usage := cpuPercent(next["cpu"], old["cpu"]); usage == nil || *usage != 50 {
		t.Fatalf("CPU utilization: %v", usage)
	}
	if cpuPercent(old["cpu"], next["cpu"]) != nil {
		t.Fatal("counter reset should be unavailable")
	}
	var s Snapshot
	memory("MemTotal: 2048 kB\nMemAvailable: 1024 kB\nSwapTotal: 512 kB\nSwapFree: 384 kB", &s)
	if *s.RAMUsed != 1048576 || *s.SwapUsed != 131072 {
		t.Fatalf("incorrect memory counts: %+v", s)
	}
	network := networkCounters("lo: 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\neth0: 10 0 0 0 0 0 0 0 25 0 0 0 0 0 0 0", nil)
	in, out := throughput(network, map[string]pair{"eth0": {2, 5}}, 2)
	if len(network) != 1 || *in != 4 || *out != 10 {
		t.Fatalf("incorrect network counts: %v", network)
	}
}

func TestMountInventory(t *testing.T) {
	raw := `12 3 8:1 / / rw - ext4 /dev/sda1 rw
13 3 8:2 / /srv/my\040data rw - xfs /dev/sdb1 rw
14 3 0:1 / /proc rw - proc proc rw`
	items := filesystemEntries(raw, nil)
	if len(items) != 2 || items[1].Path != "/srv/my data" || items[1].Type != "xfs" {
		t.Fatalf("unexpected inventory: %#v", items)
	}
	if only := filesystemEntries(raw, []string{"/proc"}); len(only) != 1 || only[0].Type != "proc" {
		t.Fatalf("explicit mount not honored: %#v", only)
	}
}
