package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

const sampleInterval = 5 * time.Second

const metricsCommand = `export LC_ALL=C
awk '/^cpu / {print "cpu", $2, $3, $4, $5, $6, $7, $8, $9; exit}' /proc/stat
awk '/^MemTotal:/ {total=$2} /^MemAvailable:/ {available=$2} END {if (total>0) print "ram", total, available}' /proc/meminfo
df -Pk / | awk 'END {if (NF>=6) print "disk", $2, $3}'
awk '{print "uptime", $1}' /proc/uptime
iface=IFACE
if [ -z "$iface" ]; then
  iface=$(awk '$2=="00000000" && $8=="00000000" && $4 ~ /[13579bdfBDF]$/ {if (!found || $7<metric) {nic=$1; metric=$7; found=1}} END {print nic}' /proc/net/route)
fi
if [ -z "$iface" ] && [ -r /proc/net/ipv6_route ]; then
  iface=$(awk '$1 ~ /^0+$/ && $2=="00" && $10!="lo" {print $10; exit}' /proc/net/ipv6_route)
fi
if [ -n "$iface" ]; then
  awk -v nic="$iface" '{gsub(":", " "); if ($1==nic) print "net", $1, $2, $10}' /proc/net/dev
fi`

type counters struct {
	total, idle, rx, tx uint64
	iface               string
	at                  time.Time
}

type sample struct {
	At        time.Time `json:"at"`
	CPU       *float64  `json:"cpu"`
	RAMUsed   uint64    `json:"ramUsed"`
	RAMTotal  uint64    `json:"ramTotal"`
	DiskUsed  uint64    `json:"diskUsed"`
	DiskTotal uint64    `json:"diskTotal"`
	RX        *float64  `json:"rx"`
	TX        *float64  `json:"tx"`
	Interface string    `json:"interface"`
	Uptime    float64   `json:"uptime"`
}

type metricsView struct {
	State   string   `json:"state"`
	Latest  *sample  `json:"latest"`
	History []sample `json:"history"`
}

type metrics struct {
	mu      sync.Mutex
	history []sample
	latest  *sample
	misses  int
	refresh chan struct{}
}

func (m *metrics) view() metricsView {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := "online"
	switch {
	case m.latest == nil && m.misses == 0:
		state = "initial"
	case m.latest == nil:
		state = "unavailable"
	case m.misses >= 3 || time.Since(m.latest.At) >= 3*sampleInterval:
		state = "stale"
	}
	cutoff := time.Now().Add(-15 * time.Minute)
	history := make([]sample, 0, len(m.history))
	for _, item := range m.history {
		if item.At.After(cutoff) {
			history = append(history, item)
		}
	}
	return metricsView{State: state, Latest: m.latest, History: history}
}

func (m *metrics) poll(ctx context.Context, host *sshHost, nic string) {
	ticker := time.NewTicker(sampleInterval)
	defer ticker.Stop()
	var previous counters
	var lastError string
	for {
		if ctx.Err() != nil {
			return
		}
		window, cancel := context.WithTimeout(ctx, 4*time.Second)
		item, current, err := collect(window, host, nic, previous)
		cancel()
		m.mu.Lock()
		if err != nil {
			m.misses++
		} else {
			m.misses = 0
			m.latest = &item
			m.history = append(m.history, item)
			cutoff := item.At.Add(-15 * time.Minute)
			for len(m.history) > 0 && !m.history[0].At.After(cutoff) {
				m.history = m.history[1:]
			}
			previous = current
		}
		m.mu.Unlock()
		if err == nil {
			lastError = ""
		} else if err.Error() != lastError && ctx.Err() == nil {
			lastError = err.Error()
			logHostError("metrics", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-m.refresh:
		}
	}
}

func collect(ctx context.Context, host *sshHost, nic string, previous counters) (sample, counters, error) {
	client, closeClient, err := host.connect(ctx)
	if err != nil {
		return sample{}, counters{}, err
	}
	defer closeClient()
	session, err := client.NewSession()
	if err != nil {
		return sample{}, counters{}, err
	}
	defer session.Close()
	stdout, err := session.StdoutPipe()
	if err != nil {
		return sample{}, counters{}, err
	}
	if err := session.Start(strings.Replace(metricsCommand, "IFACE", quoteShell(nic), 1)); err != nil {
		return sample{}, counters{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(stdout, 16<<10))
	if err != nil {
		return sample{}, counters{}, err
	}
	if len(raw) >= 16<<10 {
		return sample{}, counters{}, errors.New("metrics response exceeded its limit")
	}
	if err := session.Wait(); err != nil {
		return sample{}, counters{}, err
	}
	return parseMetrics(raw, time.Now().UTC(), previous)
}

func parseMetrics(raw []byte, now time.Time, previous counters) (sample, counters, error) {
	item := sample{At: now}
	current := counters{at: now}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	validUptime := false
	for scanner.Scan() {
		line := strings.Fields(scanner.Text())
		if len(line) < 2 {
			continue
		}
		fields := line[1:]
		number := func(index int) uint64 {
			if index >= len(fields) {
				return 0
			}
			value, _ := strconv.ParseUint(fields[index], 10, 64)
			return value
		}
		switch line[0] {
		case "cpu":
			for i := range fields {
				current.total += number(i)
			}
			current.idle = number(3) + number(4)
		case "ram":
			total, available := number(0), number(1)
			if available <= total {
				item.RAMTotal, item.RAMUsed = total*1024, (total-available)*1024
			}
		case "disk":
			item.DiskTotal, item.DiskUsed = number(0)*1024, number(1)*1024
		case "uptime":
			value, err := strconv.ParseFloat(fields[0], 64)
			validUptime = err == nil && value >= 0
			item.Uptime = value
		case "net":
			if len(fields) == 3 {
				current.iface, current.rx, current.tx = fields[0], number(1), number(2)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return item, current, err
	}
	if current.total == 0 || item.RAMTotal == 0 || item.DiskTotal == 0 || !validUptime {
		return item, current, fmt.Errorf("host did not return valid CPU, memory, disk, and uptime metrics")
	}
	elapsed := current.at.Sub(previous.at).Seconds()
	if !previous.at.IsZero() && elapsed > 0 {
		if current.total > previous.total && current.idle >= previous.idle {
			total := current.total - previous.total
			idle := current.idle - previous.idle
			if idle <= total {
				cpu := 100 * float64(total-idle) / float64(total)
				item.CPU = &cpu
			}
		}
		if current.iface != "" && previous.iface == current.iface &&
			current.rx >= previous.rx && current.tx >= previous.tx {
			rx, tx := float64(current.rx-previous.rx)/elapsed, float64(current.tx-previous.tx)/elapsed
			item.RX, item.TX = &rx, &tx
		}
	}
	item.Interface = current.iface
	return item, current, nil
}
