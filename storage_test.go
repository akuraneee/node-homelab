package main

import (
	"strings"
	"testing"
	"time"
)

func TestParseStorage(t *testing.T) {
	raw := strings.Join([]string{
		"block",
		"disk\tsda\t4096\t Example HDD ",
		"raid\tmd0\traid1\tactive\t2\t1\trecover\t128 / 512",
		"member\tmd0\tsda1\tin_sync",
		"member\tmd0\tsdb1\tfaulty,blocked",
		"raid\tmd1\traid5\tclean\t3\t0\tidle\tnone",
		"member\tmd1\tsdc1\tin_sync",
		"filesystem\t/dev/md0\t/srv/my\\040data\\134old\text4\t4096 100 25 20",
		"filesystem\t/dev/root\t/\text4\t1024 500 100 90",
		"filesystem\t/dev/sdd1\t/srv/private\txfs\t",
		"mounts",
	}, "\n")
	now := time.Now()
	item, err := parseStorage([]byte(raw), now)
	if err != nil {
		t.Fatal(err)
	}
	if !item.At.Equal(now) || len(item.Filesystems) != 3 || len(item.Disks) != 1 || len(item.RAID) != 2 {
		t.Fatalf("unexpected storage sample %+v", item)
	}
	root, data, private := item.Filesystems[0], item.Filesystems[1], item.Filesystems[2]
	wantUsage := filesystemUsage{Total: 409600, Used: 307200, Available: 81920}
	if root.Mount != "/" || data.Mount != "/srv/my data\\old" || data.Source != "/dev/md0" ||
		data.Usage == nil || *data.Usage != wantUsage || private.Usage != nil {
		t.Fatalf("unexpected filesystems %+v", item.Filesystems)
	}
	disk := item.Disks[0]
	if disk.Name != "sda" || disk.Size == nil || *disk.Size != 2<<20 || disk.Model != "Example HDD" {
		t.Fatalf("unexpected disk %+v", disk)
	}
	rebuilding, healthy := item.RAID[0], item.RAID[1]
	if rebuilding.Health != "degraded" || rebuilding.SyncAction != "recover" ||
		rebuilding.Devices == nil || *rebuilding.Devices != 2 || rebuilding.Degraded == nil || *rebuilding.Degraded != 1 ||
		rebuilding.Progress == nil || *rebuilding.Progress != 0.25 || len(rebuilding.Members) != 2 ||
		rebuilding.Members[1] != (raidMember{Name: "sdb1", State: "faulty,blocked"}) ||
		healthy.Health != "healthy" || healthy.Progress != nil || len(healthy.Members) != 1 {
		t.Fatalf("unexpected arrays %+v", item.RAID)
	}
}

func TestParseStorageEmptyAndUnavailable(t *testing.T) {
	item, err := parseStorage([]byte("block\n"), time.Now())
	if err != nil || item.Filesystems != nil || item.Disks == nil || len(item.Disks) != 0 || item.RAID == nil || len(item.RAID) != 0 {
		t.Fatalf("expected empty disk and RAID lists and unavailable mounts, got %+v, %v", item, err)
	}
	if _, err := parseStorage(nil, time.Now()); err == nil {
		t.Fatal("expected an error for a missing storage response")
	}
}

func TestRAIDHealth(t *testing.T) {
	for _, test := range []struct {
		level, state, degraded, want string
	}{
		{"raid1", "active", "", "unknown"},
		{"raid0", "clean", "", "healthy"},
		{"raid5", "broken", "2", "failed"},
		{"raid1", "inactive", "", "inactive"},
		{"raid1", "readonly", "0", "read-only"},
		{"raid1", "write-pending", "0", "write-blocked"},
	} {
		array := raidArray{Level: test.level, ArrayState: test.state, Degraded: parseStorageCount(test.degraded)}
		if got := raidHealth(array); got != test.want {
			t.Errorf("%s %s with %q missing: got %s, want %s", test.level, test.state, test.degraded, got, test.want)
		}
	}
}
