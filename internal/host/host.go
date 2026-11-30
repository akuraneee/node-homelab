package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"node.local/node/internal/config"
	"node.local/node/internal/ipc"
	"node.local/node/internal/store"
)

type Core struct {
	Name  string   `json:"name"`
	Usage *float64 `json:"usage"`
}
type Mount struct {
	Path      string  `json:"path"`
	Device    string  `json:"device"`
	Type      string  `json:"type"`
	Total     *uint64 `json:"total"`
	Used      *uint64 `json:"used"`
	Available *uint64 `json:"available"`
}
type Disk struct {
	Name        string   `json:"name"`
	Model       string   `json:"model"`
	Size        uint64   `json:"size"`
	Temperature *float64 `json:"temperature"`
	Smart       string   `json:"smart"`
}
type Member struct {
	Name  string `json:"name"`
	State string `json:"state"`
}
type Array struct {
	Name     string   `json:"name"`
	Level    string   `json:"level"`
	State    string   `json:"state"`
	Degraded *uint64  `json:"degraded"`
	Progress *float64 `json:"progress"`
	Sync     string   `json:"sync"`
	Members  []Member `json:"members"`
}
type Snapshot struct {
	Time          int64     `json:"time"`
	Hostname      string    `json:"hostname"`
	OS            string    `json:"os"`
	Kernel        string    `json:"kernel"`
	Uptime        *float64  `json:"uptime"`
	CPU           *float64  `json:"cpu"`
	Temperature   *float64  `json:"temperature"`
	Cores         []Core    `json:"cores"`
	Load          []float64 `json:"load"`
	RAMTotal      *uint64   `json:"ramTotal"`
	RAMUsed       *uint64   `json:"ramUsed"`
	SwapTotal     *uint64   `json:"swapTotal"`
	SwapUsed      *uint64   `json:"swapUsed"`
	Read          *float64  `json:"read"`
	Write         *float64  `json:"write"`
	RX            *float64  `json:"rx"`
	TX            *float64  `json:"tx"`
	Mounts        []Mount   `json:"mounts"`
	Disks         []Disk    `json:"disks"`
	Arrays        []Array   `json:"arrays"`
	RAIDAvailable bool      `json:"raidAvailable"`
}

type pair struct{ a, b uint64 }
type counters struct {
	at             time.Time
	cpu, net, disk map[string]pair
}
type Collector struct {
	config   config.Config
	mu       sync.Mutex
	previous counters
	snapshot Snapshot
}

func NewCollector(c config.Config) *Collector { return &Collector{config: c} }
func value[T any](n T) *T                     { return &n }
func read(path string) string                 { b, _ := os.ReadFile(path); return strings.TrimSpace(string(b)) }
func number(s string) uint64                  { n, _ := strconv.ParseUint(s, 10, 64); return n }
func readNumber(path string) *uint64 {
	n, err := strconv.ParseUint(read(path), 10, 64)
	if err != nil {
		return nil
	}
	return &n
}

func cpuCounters(contents string) map[string]pair {
	result := map[string]pair{}
	for _, line := range strings.Split(contents, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}
		if fields[0] != "cpu" {
			if _, err := strconv.Atoi(strings.TrimPrefix(fields[0], "cpu")); err != nil {
				continue
			}
		}
		var total, idle uint64
		for i, v := range fields[1:min(len(fields), 9)] {
			count := number(v)
			total += count
			if i == 3 || i == 4 {
				idle += count
			}
		}
		result[fields[0]] = pair{total, idle}
	}
	return result
}
func cpuPercent(now, old pair) *float64 {
	if now.a <= old.a || now.b < old.b || now.a-old.a < now.b-old.b {
		return nil
	}
	return value(100 * (1 - float64(now.b-old.b)/float64(now.a-old.a)))
}

func networkCounters(contents string, selected []string) map[string]pair {
	result := map[string]pair{}
	for _, line := range strings.Split(contents, "\n") {
		device, stats, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		device = strings.TrimSpace(device)
		if len(selected) > 0 {
			matched := false
			for _, name := range selected {
				if name == device {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		} else if device == "lo" || strings.HasPrefix(device, "docker") || strings.HasPrefix(device, "veth") || strings.HasPrefix(device, "br-") {
			continue
		}
		fields := strings.Fields(stats)
		if len(fields) >= 16 {
			result[device] = pair{number(fields[0]), number(fields[8])}
		}
	}
	return result
}
func diskCounters(contents string) map[string]pair {
	result := map[string]pair{}
	for _, line := range strings.Split(contents, "\n") {
		f := strings.Fields(line)
		if len(f) < 14 {
			continue
		}
		name := f[2]
		if !physical(name) {
			continue
		}
		result[name] = pair{number(f[5]) * 512, number(f[9]) * 512}
	}
	return result
}
func physical(name string) bool {
	info, err := os.Stat("/sys/block/" + name)
	if err != nil || !info.IsDir() {
		return false
	}
	_, err = os.Stat("/sys/block/" + name + "/device")
	return err == nil
}
func throughput(current, previous map[string]pair, seconds float64) (*float64, *float64) {
	if seconds <= 0 || seconds > 60 {
		return nil, nil
	}
	var a, b uint64
	count := 0
	for name, now := range current {
		if last, ok := previous[name]; ok && now.a >= last.a && now.b >= last.b {
			a += now.a - last.a
			b += now.b - last.b
			count++
		}
	}
	if count == 0 {
		return nil, nil
	}
	return value(float64(a) / seconds), value(float64(b) / seconds)
}
func memory(contents string, s *Snapshot) {
	m := map[string]uint64{}
	for _, line := range strings.Split(contents, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 {
			m[strings.TrimSuffix(f[0], ":")] = number(f[1]) * 1024
		}
	}
	if total, ok := m["MemTotal"]; ok {
		s.RAMTotal = value(total)
		if available, ok := m["MemAvailable"]; ok && available <= total {
			s.RAMUsed = value(total - available)
		}
	}
	if swap, ok := m["SwapTotal"]; ok {
		s.SwapTotal = value(swap)
		if free, ok := m["SwapFree"]; ok && free <= swap {
			s.SwapUsed = value(swap - free)
		}
	}
}
func unescapeMount(value string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(value)
}
func filesystemEntries(contents string, selected []string) []Mount {
	result := []Mount{}
	for _, line := range strings.Split(contents, "\n") {
		left, right, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		l, r := strings.Fields(left), strings.Fields(right)
		if len(l) < 6 || len(r) < 2 {
			continue
		}
		path, device := unescapeMount(l[4]), unescapeMount(r[1])
		if len(selected) > 0 {
			include := false
			for _, candidate := range selected {
				if candidate == path {
					include = true
					break
				}
			}
			if !include {
				continue
			}
		} else if path != "/" && !strings.HasPrefix(device, "/dev/") {
			continue
		}
		result = append(result, Mount{Path: path, Device: device, Type: r[0]})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	return result
}
func mounts(selected []string) []Mount {
	entries := filesystemEntries(read("/proc/self/mountinfo"), selected)
	for i := range entries {
		var stats unix.Statfs_t
		if unix.Statfs(entries[i].Path, &stats) == nil && stats.Bfree <= stats.Blocks {
			unit := uint64(stats.Frsize)
			if unit == 0 {
				unit = uint64(stats.Bsize)
			}
			entries[i].Total = value(stats.Blocks * unit)
			entries[i].Used = value((stats.Blocks - stats.Bfree) * unit)
			entries[i].Available = value(stats.Bavail * unit)
		}
	}
	return entries
}
func osName() string {
	for _, path := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		for _, line := range strings.Split(read(path), "\n") {
			if val, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
				return strings.Trim(val, `"'`)
			}
		}
	}
	return "Linux"
}
func temperature(paths []string) *float64 {
	var peak *float64
	for _, path := range paths {
		n, err := strconv.ParseFloat(read(path), 64)
		if err == nil && n >= -40000 && n <= 150000 {
			n /= 1000
			if peak == nil || n > *peak {
				peak = value(n)
			}
		}
	}
	return peak
}
func cpuTemperature() *float64 {
	chips, _ := filepath.Glob("/sys/class/hwmon/hwmon*")
	var readings []string
	for _, chip := range chips {
		switch read(chip + "/name") {
		case "coretemp", "k10temp", "zenpower", "cpu_thermal", "cpu-thermal":
			paths, _ := filepath.Glob(chip + "/temp*_input")
			readings = append(readings, paths...)
		}
	}
	if len(readings) == 0 {
		zones, _ := filepath.Glob("/sys/class/thermal/thermal_zone*")
		for _, zone := range zones {
			label := strings.ToLower(read(zone + "/type"))
			if strings.Contains(label, "cpu") || strings.Contains(label, "package") {
				readings = append(readings, zone+"/temp")
			}
		}
	}
	return temperature(readings)
}

type smartEntry struct {
	Temperature *float64 `json:"temperature"`
	Health      string   `json:"health"`
}

func smart(path string) map[string]smartEntry {
	result := map[string]smartEntry{}
	if path == "" {
		return result
	}
	f, err := os.Open(path)
	if err != nil {
		return result
	}
	defer f.Close()
	var data struct {
		At    int64                 `json:"time"`
		Disks map[string]smartEntry `json:"disks"`
	}
	if json.NewDecoder(io.LimitReader(f, 65536)).Decode(&data) != nil || time.Since(time.Unix(data.At, 0)) > 30*time.Minute || data.At > time.Now().Add(time.Minute).Unix() {
		return result
	}
	return data.Disks
}
func disks(smartFile string) []Disk {
	items := []Disk{}
	paths, _ := filepath.Glob("/sys/block/*")
	smartEntries := smart(smartFile)
	for _, p := range paths {
		name := filepath.Base(p)
		if !physical(name) {
			continue
		}
		paths, _ := filepath.Glob(p + "/device/hwmon/hwmon*/temp*_input")
		s := smartEntries[name]
		temp := temperature(paths)
		if temp == nil && s.Temperature != nil && *s.Temperature >= -40 && *s.Temperature <= 150 {
			temp = s.Temperature
		}
		if s.Health != "passed" && s.Health != "failed" {
			s.Health = ""
		}
		items = append(items, Disk{Name: name, Model: read(p + "/device/model"), Size: number(read(p+"/size")) * 512, Temperature: temp, Smart: s.Health})
	}
	return items
}
func arrays() ([]Array, bool) {
	items := []Array{}
	paths, _ := filepath.Glob("/sys/block/*/md")
	_, err := os.Stat("/proc/mdstat")
	for _, p := range paths {
		a := Array{Name: filepath.Base(filepath.Dir(p)), Level: read(p + "/level"), State: read(p + "/array_state"),
			Degraded: readNumber(p + "/degraded"), Sync: read(p + "/sync_action"), Members: []Member{}}
		parts := strings.Fields(read(p + "/sync_completed"))
		if len(parts) == 3 && parts[1] == "/" && number(parts[2]) > 0 {
			a.Progress = value(min(100, 100*float64(number(parts[0]))/float64(number(parts[2]))))
		}
		members, _ := filepath.Glob(p + "/dev-*")
		for _, m := range members {
			a.Members = append(a.Members, Member{strings.TrimPrefix(filepath.Base(m), "dev-"), read(m + "/state")})
		}
		items = append(items, a)
	}
	return items, err == nil || len(items) > 0
}

func (c *Collector) current() Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if now.Sub(c.previous.at) < time.Second {
		return c.snapshot
	}
	p := c.previous
	n := counters{now, cpuCounters(read("/proc/stat")), networkCounters(read("/proc/net/dev"), c.config.NetworkInterfaces), diskCounters(read("/proc/diskstats"))}
	s := Snapshot{Time: now.Unix(), OS: osName(), Kernel: read("/proc/sys/kernel/osrelease"), Cores: []Core{}, Load: []float64{}}
	s.Hostname, _ = os.Hostname()
	elapsed := now.Sub(p.at).Seconds()
	names := make([]string, 0, len(n.cpu))
	for name := range n.cpu {
		if name != "cpu" {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool { return number(names[i][3:]) < number(names[j][3:]) })
	if now, ok := n.cpu["cpu"]; ok {
		if old, ok := p.cpu["cpu"]; ok && elapsed <= 60 {
			s.CPU = cpuPercent(now, old)
		}
	}
	for _, name := range names {
		core := Core{Name: name}
		if old, ok := p.cpu[name]; ok && elapsed <= 60 {
			core.Usage = cpuPercent(n.cpu[name], old)
		}
		s.Cores = append(s.Cores, core)
	}
	for _, val := range strings.Fields(read("/proc/loadavg")) {
		if len(s.Load) == 3 {
			break
		}
		if f, err := strconv.ParseFloat(val, 64); err == nil {
			s.Load = append(s.Load, f)
		}
	}
	if f := strings.Fields(read("/proc/uptime")); len(f) > 0 {
		if up, err := strconv.ParseFloat(f[0], 64); err == nil {
			s.Uptime = &up
		}
	}
	s.Temperature = cpuTemperature()
	memory(read("/proc/meminfo"), &s)
	s.Read, s.Write = throughput(n.disk, p.disk, elapsed)
	s.RX, s.TX = throughput(n.net, p.net, elapsed)
	s.Mounts = mounts(c.config.Mounts)
	s.Disks = disks(c.config.SmartFile)
	s.Arrays, s.RAIDAvailable = arrays()
	c.previous, c.snapshot = n, s
	return s
}

func (c *Collector) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /snapshot", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(c.current())
	})
	return mux
}

type Point struct {
	Time        int64    `json:"time"`
	CPU         *float64 `json:"cpu"`
	RAM         *float64 `json:"ram"`
	Temperature *float64 `json:"temperature"`
	RX          *float64 `json:"rx"`
	TX          *float64 `json:"tx"`
	Read        *float64 `json:"read"`
	Write       *float64 `json:"write"`
}
type Monitor struct {
	c         config.Config
	db        *store.DB
	client    *http.Client
	mu        sync.RWMutex
	snapshot  *Snapshot
	available bool
}

func NewMonitor(c config.Config, d *store.DB) *Monitor {
	return &Monitor{c: c, db: d, client: ipc.Client(c.HostSocket, 3*time.Second)}
}
func (m *Monitor) Current() (*Snapshot, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snapshot, m.available
}
func snapshotPoint(s *Snapshot) Point {
	p := Point{Time: s.Time, CPU: s.CPU, Temperature: s.Temperature, RX: s.RX, TX: s.TX, Read: s.Read, Write: s.Write}
	if s.RAMTotal != nil && *s.RAMTotal > 0 && s.RAMUsed != nil {
		p.RAM = value(100 * float64(*s.RAMUsed) / float64(*s.RAMTotal))
	}
	return p
}

type accumulator struct {
	sum    [7]float64
	count  [7]int
	bucket int64
}

func (a *accumulator) add(p Point) {
	values := []*float64{p.CPU, p.RAM, p.Temperature, p.RX, p.TX, p.Read, p.Write}
	for i, v := range values {
		if v != nil {
			a.sum[i] += *v
			a.count[i]++
		}
	}
}
func (a accumulator) point() Point {
	get := func(i int) *float64 {
		if a.count[i] == 0 {
			return nil
		}
		return value(a.sum[i] / float64(a.count[i]))
	}
	return Point{a.bucket, get(0), get(1), get(2), get(3), get(4), get(5), get(6)}
}
func (m *Monitor) sample(ctx context.Context) (*Snapshot, error) {
	if m.c.HostSocket == "" {
		return nil, errors.New("host collector disabled")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://host/snapshot", nil)
	if err != nil {
		return nil, err
	}
	res, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("collector returned %d", res.StatusCode)
	}
	var s Snapshot
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&s); err != nil {
		return nil, err
	}
	if age := time.Now().Unix() - s.Time; age > 20 || age < -5 {
		return nil, errors.New("stale collector snapshot")
	}
	return &s, nil
}
func (m *Monitor) Run(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var agg accumulator
	update := func() {
		s, err := m.sample(ctx)
		m.mu.Lock()
		m.available = err == nil
		if s != nil {
			m.snapshot = s
		}
		m.mu.Unlock()
		if s == nil {
			return
		}
		bucket := s.Time / 60 * 60
		if agg.bucket != 0 && bucket != agg.bucket {
			data, _ := json.Marshal(agg.point())
			if _, err := m.db.ExecContext(ctx, "INSERT OR REPLACE INTO metrics(ts,sample) VALUES(?,?)", agg.bucket, string(data)); err != nil {
				slog.Warn("save metrics", "error", err)
			}
			agg = accumulator{}
		}
		agg.bucket = bucket
		agg.add(snapshotPoint(s))
	}
	update()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			update()
		}
	}
}

func (m *Monitor) History(ctx context.Context, window string) ([]Point, error) {
	type limits struct{ seconds, step int64 }
	windows := map[string]limits{"1h": {3600, 60}, "24h": {86400, 300}, "7d": {604800, 1800}, "30d": {2592000, 7200}}
	selected, ok := windows[window]
	if !ok {
		return nil, errors.New("unsupported time range")
	}
	rows, err := m.db.QueryContext(ctx, "SELECT ts,sample FROM metrics WHERE ts>=? ORDER BY ts", time.Now().Unix()-selected.seconds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := []Point{}
	var agg accumulator
	for rows.Next() {
		var ts int64
		var data string
		var p Point
		if err := rows.Scan(&ts, &data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &p); err != nil {
			return nil, err
		}
		bucket := ts / selected.step * selected.step
		if agg.bucket != 0 && agg.bucket != bucket {
			points = append(points, agg.point())
			agg = accumulator{}
		}
		agg.bucket = bucket
		agg.add(p)
	}
	if agg.bucket != 0 {
		points = append(points, agg.point())
	}
	return points, rows.Err()
}
