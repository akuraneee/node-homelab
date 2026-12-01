package main

import (
	"testing"
	"time"
)

func TestMetricDeltas(t *testing.T) {
	now := time.Now()
	first, previous, err := parseMetrics([]byte("cpu 40 0 10 50 0 0 0 0\nram 1024 384\ndisk 2048 1024\nuptime 20.25\nnet eth0 1000 2000\n"), now, counters{})
	if err != nil || first.RAMUsed != 640*1024 || first.DiskUsed != 1024*1024 || first.CPU != nil || first.RX != nil {
		t.Fatalf("unexpected first sample %+v, %v", first, err)
	}
	second, _, err := parseMetrics([]byte("cpu 50 0 10 60 0 0 0 0\nram 1024 384\ndisk 2048 1024\nuptime 25.25\nnet eth0 1100 2200\n"), now.Add(5*time.Second), previous)
	if err != nil || second.CPU == nil || *second.CPU != 50 || second.Interface != "eth0" ||
		second.RX == nil || *second.RX != 20 || second.TX == nil || *second.TX != 40 {
		t.Fatalf("unexpected second sample %+v, %v", second, err)
	}
}
