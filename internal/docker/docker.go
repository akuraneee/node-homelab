package docker

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"node.local/node/internal/ipc"
)

var fullID = regexp.MustCompile("^[a-f0-9]{64}$")

type Port struct {
	IP      string `json:"ip"`
	Private int    `json:"private"`
	Public  int    `json:"public"`
	Type    string `json:"type"`
}
type Container struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	State   string `json:"state"`
	Status  string `json:"status"`
	Project string `json:"project"`
	Manage  bool   `json:"manage"`
	Ports   []Port `json:"ports"`
	Created int64  `json:"created"`
}
type Detail struct {
	ID           string `json:"id"`
	Image        string `json:"image"`
	State        string `json:"state"`
	Health       string `json:"health"`
	Started      string `json:"started"`
	Finished     string `json:"finished"`
	RestartCount int    `json:"restartCount"`
	ExitCode     int    `json:"exitCode"`
	Manage       bool   `json:"manage"`
	Project      string `json:"project"`
	User         string `json:"user"`
}
type Stats struct {
	CPU    *float64 `json:"cpu"`
	Memory uint64   `json:"memory"`
	Limit  uint64   `json:"limit"`
	RX     uint64   `json:"rx"`
	TX     uint64   `json:"tx"`
}
type Entry struct {
	Stream string `json:"stream"`
	Text   string `json:"text"`
}
type apiError struct {
	status  int
	message string
}

func (e *apiError) Error() string { return e.message }
func Status(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.status
	}
	return http.StatusServiceUnavailable
}

type Bridge struct {
	client   *http.Client
	listMu   sync.Mutex
	listed   []Container
	listedAt time.Time
	cacheMu  sync.Mutex
	cache    map[string]cachedStats
	work     chan struct{}
	changes  sync.Map
}
type cachedStats struct {
	stats Stats
	at    time.Time
}

func NewBridge(socket string) *Bridge {
	return &Bridge{client: ipc.Client(socket, 0), cache: map[string]cachedStats{}, work: make(chan struct{}, 8)}
}
func (b *Bridge) engine(ctx context.Context, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://engine/v1.44"+path, nil)
	if err != nil {
		return nil, err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return nil, &apiError{503, "Docker Engine unavailable"}
	}
	if res.StatusCode >= 200 && res.StatusCode < 400 {
		return res, nil
	}
	res.Body.Close()
	switch res.StatusCode {
	case 404:
		return nil, &apiError{404, "Container no longer exists"}
	case 409:
		return nil, &apiError{409, "Docker rejected this operation in the current state"}
	default:
		return nil, &apiError{502, "Docker Engine could not complete the request"}
	}
}
func (b *Bridge) get(ctx context.Context, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	res, err := b.engine(ctx, "GET", path)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out)
}
func canManage(labels map[string]string) bool {
	return labels["node.manage"] == "true" && labels["node.internal"] != "true"
}
func (b *Bridge) list(ctx context.Context) ([]Container, error) {
	b.listMu.Lock()
	defer b.listMu.Unlock()
	if time.Since(b.listedAt) < 5*time.Second {
		return b.listed, nil
	}
	var raw []struct {
		ID      string `json:"Id"`
		Names   []string
		Image   string
		State   string
		Status  string
		Created int64
		Labels  map[string]string
		Ports   []struct {
			IP          string
			PrivatePort int
			PublicPort  int
			Type        string
		}
	}
	if err := b.get(ctx, "/containers/json?all=true", &raw); err != nil {
		return nil, err
	}
	containers := make([]Container, 0, len(raw))
	for _, r := range raw {
		if !fullID.MatchString(r.ID) {
			continue
		}
		name := r.ID[:12]
		if len(r.Names) > 0 {
			name = strings.TrimPrefix(r.Names[0], "/")
		}
		mapped := Container{ID: r.ID, Name: name, Image: r.Image, State: r.State, Status: r.Status, Project: r.Labels["com.docker.compose.project"], Manage: canManage(r.Labels), Ports: []Port{}, Created: r.Created}
		for _, p := range r.Ports {
			if p.PublicPort != 0 {
				mapped.Ports = append(mapped.Ports, Port{p.IP, p.PrivatePort, p.PublicPort, p.Type})
			}
		}
		containers = append(containers, mapped)
	}
	b.listed, b.listedAt = containers, time.Now()
	return containers, nil
}
func (b *Bridge) inspect(ctx context.Context, id string) (Detail, bool, error) {
	var raw struct {
		ID           string `json:"Id"`
		Image        string
		RestartCount int
		Config       struct {
			Labels map[string]string
			Tty    bool
			User   string
		}
		State struct {
			Status, StartedAt, FinishedAt string
			ExitCode                      int
			Health                        *struct{ Status string }
		}
	}
	err := b.get(ctx, "/containers/"+id+"/json", &raw)
	if err != nil {
		return Detail{}, false, err
	}
	d := Detail{ID: raw.ID, Image: raw.Image, State: raw.State.Status, Started: raw.State.StartedAt, Finished: raw.State.FinishedAt,
		ExitCode: raw.State.ExitCode, RestartCount: raw.RestartCount, Manage: canManage(raw.Config.Labels),
		Project: raw.Config.Labels["com.docker.compose.project"], User: raw.Config.User}
	if raw.State.Health != nil {
		d.Health = raw.State.Health.Status
	}
	return d, raw.Config.Tty, nil
}

type cpuStats struct {
	Usage struct {
		Total  uint64   `json:"total_usage"`
		PerCPU []uint64 `json:"percpu_usage"`
	} `json:"cpu_usage"`
	System uint64 `json:"system_cpu_usage"`
	Online uint64 `json:"online_cpus"`
}

func (b *Bridge) stats(ctx context.Context, id string) (Stats, error) {
	b.cacheMu.Lock()
	cached, ok := b.cache[id]
	b.cacheMu.Unlock()
	if ok && time.Since(cached.at) < 8*time.Second {
		return cached.stats, nil
	}
	select {
	case b.work <- struct{}{}:
		defer func() { <-b.work }()
	case <-ctx.Done():
		return Stats{}, ctx.Err()
	}
	var raw struct {
		CPU      cpuStats `json:"cpu_stats"`
		Previous cpuStats `json:"precpu_stats"`
		Memory   struct {
			Usage, Limit uint64
			Stats        map[string]uint64
		} `json:"memory_stats"`
		Networks map[string]struct {
			RX uint64 `json:"rx_bytes"`
			TX uint64 `json:"tx_bytes"`
		}
	}
	if err := b.get(ctx, "/containers/"+id+"/stats?stream=false", &raw); err != nil {
		return Stats{}, err
	}
	out := Stats{Memory: raw.Memory.Usage, Limit: raw.Memory.Limit}
	reclaim, ok := raw.Memory.Stats["total_inactive_file"]
	if !ok {
		reclaim = raw.Memory.Stats["inactive_file"]
	}
	if reclaim < out.Memory {
		out.Memory -= reclaim
	}
	cores := raw.CPU.Online
	if cores == 0 {
		cores = uint64(len(raw.CPU.Usage.PerCPU))
	}
	if raw.CPU.System > raw.Previous.System && raw.Previous.System > 0 && raw.CPU.Usage.Total >= raw.Previous.Usage.Total && cores > 0 {
		v := 100 * float64(cores) * float64(raw.CPU.Usage.Total-raw.Previous.Usage.Total) / float64(raw.CPU.System-raw.Previous.System)
		out.CPU = &v
	}
	for _, n := range raw.Networks {
		out.RX += n.RX
		out.TX += n.TX
	}
	b.cacheMu.Lock()
	if len(b.cache) >= 512 {
		for key, item := range b.cache {
			if time.Since(item.at) > 30*time.Second {
				delete(b.cache, key)
			}
		}
	}
	if len(b.cache) < 512 {
		b.cache[id] = cachedStats{out, time.Now()}
	}
	b.cacheMu.Unlock()
	return out, nil
}
func (b *Bridge) change(ctx context.Context, id, action string) error {
	if _, active := b.changes.LoadOrStore(id, struct{}{}); active {
		return &apiError{409, "A lifecycle operation is already running for this container"}
	}
	defer b.changes.Delete(id)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	d, _, err := b.inspect(ctx, id)
	if err != nil {
		return err
	}
	if !d.Manage {
		return &apiError{403, "This container is not enabled for lifecycle management"}
	}
	path := "/containers/" + id + "/" + action
	if action != "start" {
		path += "?t=10"
	}
	res, err := b.engine(ctx, "POST", path)
	if err != nil {
		return err
	}
	res.Body.Close()
	b.listMu.Lock()
	b.listedAt = time.Time{}
	b.listMu.Unlock()
	b.cacheMu.Lock()
	delete(b.cache, id)
	b.cacheMu.Unlock()
	return nil
}
func logs(ctx context.Context, reader io.Reader, tty bool, emit func(Entry) error) error {
	buffer := make([]byte, 16<<10)
	if tty {
		for ctx.Err() == nil {
			n, err := reader.Read(buffer)
			if n > 0 {
				if e := emit(Entry{"output", string(buffer[:n])}); e != nil {
					return e
				}
			}
			if err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	header := make([]byte, 8)
	for ctx.Err() == nil {
		if _, err := io.ReadFull(reader, header); err != nil {
			return err
		}
		size := binary.BigEndian.Uint32(header[4:])
		stream := "stdout"
		switch header[0] {
		case 1:
		case 2:
			stream = "stderr"
		default:
			return errors.New("unrecognized Docker log stream")
		}
		for size > 0 {
			n := min(int(size), len(buffer))
			if _, err := io.ReadFull(reader, buffer[:n]); err != nil {
				return err
			}
			if err := emit(Entry{stream, string(buffer[:n])}); err != nil {
				return err
			}
			size -= uint32(n)
		}
	}
	return ctx.Err()
}
func failure(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	var e *apiError
	message := "Docker bridge request failed"
	if errors.As(err, &e) {
		message = e.message
	}
	w.WriteHeader(Status(err))
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
func (b *Bridge) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	output := func(w http.ResponseWriter, v any, err error) {
		if err != nil {
			failure(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /containers", func(w http.ResponseWriter, r *http.Request) { v, e := b.list(r.Context()); output(w, v, e) })
	withID := func(f func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			if !fullID.MatchString(id) || r.URL.RawQuery != "" {
				failure(w, &apiError{400, "Invalid Docker request"})
				return
			}
			f(w, r, id)
		}
	}
	mux.HandleFunc("GET /containers/{id}", withID(func(w http.ResponseWriter, r *http.Request, id string) {
		v, _, e := b.inspect(r.Context(), id)
		output(w, v, e)
	}))
	mux.HandleFunc("GET /containers/{id}/stats", withID(func(w http.ResponseWriter, r *http.Request, id string) {
		v, e := b.stats(r.Context(), id)
		output(w, v, e)
	}))
	mux.HandleFunc("POST /containers/{id}/{action}", withID(func(w http.ResponseWriter, r *http.Request, id string) {
		action := r.PathValue("action")
		if action != "start" && action != "stop" && action != "restart" {
			failure(w, &apiError{404, "Unsupported Docker operation"})
			return
		}
		output(w, map[string]bool{"ok": true}, b.change(r.Context(), id, action))
	}))
	mux.HandleFunc("GET /containers/{id}/logs", withID(func(w http.ResponseWriter, r *http.Request, id string) {
		_, tty, err := b.inspect(r.Context(), id)
		if err != nil {
			failure(w, err)
			return
		}
		res, err := b.engine(r.Context(), "GET", "/containers/"+id+"/logs?stdout=true&stderr=true&timestamps=true&follow=true&tail=100")
		if err != nil {
			failure(w, err)
			return
		}
		defer res.Body.Close()
		w.Header().Set("Content-Type", "application/x-ndjson")
		rc := http.NewResponseController(w)
		_ = rc.Flush()
		encoder := json.NewEncoder(w)
		if err := logs(r.Context(), res.Body, tty, func(e Entry) error {
			_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := encoder.Encode(e); err != nil {
				return err
			}
			return rc.Flush()
		}); err != nil && !errors.Is(err, io.EOF) && r.Context().Err() == nil {
			_ = encoder.Encode(Entry{"error", "Docker log stream disconnected"})
		}
	}))
	return mux
}

type Client struct{ http *http.Client }

func NewClient(socket string) *Client { return &Client{ipc.Client(socket, 0)} }
func (c *Client) request(ctx context.Context, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://bridge"+path, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, &apiError{503, "Docker bridge unavailable"}
	}
	if res.StatusCode != 200 {
		defer res.Body.Close()
		var reply map[string]string
		if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&reply) == nil && reply["error"] != "" {
			return nil, &apiError{res.StatusCode, reply["error"]}
		}
		return nil, &apiError{res.StatusCode, "Docker request failed (" + strconv.Itoa(res.StatusCode) + ")"}
	}
	return res, nil
}
func (c *Client) result(ctx context.Context, method, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := c.request(ctx, method, path)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out)
}
func (c *Client) List(ctx context.Context) ([]Container, error) {
	var r []Container
	err := c.result(ctx, "GET", "/containers", &r)
	return r, err
}
func (c *Client) Inspect(ctx context.Context, id string) (Detail, error) {
	var r Detail
	err := c.result(ctx, "GET", "/containers/"+id, &r)
	return r, err
}
func (c *Client) Stats(ctx context.Context, id string) (Stats, error) {
	var r Stats
	err := c.result(ctx, "GET", "/containers/"+id+"/stats", &r)
	return r, err
}
func (c *Client) Change(ctx context.Context, id, action string) error {
	return c.result(ctx, "POST", "/containers/"+id+"/"+action, nil)
}
func (c *Client) Logs(ctx context.Context, id string) (*bufio.Scanner, io.Closer, error) {
	res, err := c.request(ctx, "GET", "/containers/"+id+"/logs")
	if err != nil {
		return nil, nil, err
	}
	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 4096), 256<<10)
	return scanner, res.Body, nil
}
func ValidateID(id string) error {
	if !fullID.MatchString(id) {
		return fmt.Errorf("invalid container ID")
	}
	return nil
}
