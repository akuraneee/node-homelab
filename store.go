package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	maxScriptBytes = 512 << 10
	maxRunHistory  = 100
	maxStreamBytes = 128 << 10
)

type action struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Source      string   `json:"source"`
	Path        string   `json:"path,omitempty"`
	Contents    []byte   `json:"contents,omitempty"`
	Pinned      bool     `json:"pinned"`
	LastRun     *runInfo `json:"lastRun,omitempty"`
}

type runInfo struct {
	ID         string     `json:"id"`
	ActionID   string     `json:"actionId"`
	ActionName string     `json:"actionName"`
	Status     string     `json:"status"`
	Started    time.Time  `json:"started"`
	Ended      *time.Time `json:"ended,omitempty"`
	ExitCode   *int       `json:"exitCode,omitempty"`
	Message    string     `json:"message,omitempty"`
}

type output struct {
	Offset int64  `json:"offset"`
	Data   []byte `json:"data"`
}

func (o *output) append(p []byte) {
	excess := len(o.Data) + len(p) - maxStreamBytes
	if excess > 0 {
		o.Offset += int64(excess)
		if excess >= len(o.Data) {
			p = p[excess-len(o.Data):]
			o.Data = o.Data[:0]
		} else {
			o.Data = append(o.Data[:0], o.Data[excess:]...)
		}
	}
	o.Data = append(o.Data, p...)
}

func (o output) since(offset int64) output {
	end := o.Offset + int64(len(o.Data))
	if offset < o.Offset || offset > end {
		offset = o.Offset
	}
	return output{Offset: offset, Data: append([]byte(nil), o.Data[offset-o.Offset:]...)}
}

type run struct {
	runInfo
	Stdout output `json:"stdout"`
	Stderr output `json:"stderr"`
	dirty  bool
	notify chan struct{}
}

type store struct {
	mu      sync.Mutex
	dir     string
	actions []action
	runs    map[string]*run
	active  map[string]string
}

var errNotFound = errors.New("Not found.")

func randomID(size int) string {
	value := make([]byte, size)
	_, _ = rand.Read(value)
	return hex.EncodeToString(value)
}

func openStore(dir string) (*store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "runs"), 0700); err != nil {
		return nil, err
	}
	s := &store{dir: dir, runs: make(map[string]*run), active: make(map[string]string)}
	err := readJSON(filepath.Join(dir, "actions.json"), &s.actions)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(dir, "runs"))
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		var r run
		if err := readJSON(filepath.Join(dir, "runs", entry.Name()), &r); err != nil {
			return nil, err
		}
		if r.ID+".json" != entry.Name() {
			return nil, fmt.Errorf("run ID does not match %s", entry.Name())
		}
		if r.Status == "running" {
			now := time.Now().UTC()
			r.Ended, r.Status = &now, "unknown"
			r.Message = "The dashboard restarted before it received an exit status."
			if err := s.saveRun(&r); err != nil {
				return nil, err
			}
		}
		r.notify = make(chan struct{})
		s.runs[r.ID] = &r
	}
	s.pruneLocked()
	return s, nil
}

func readJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

func saveJSON(path string, value any) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".writing-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := json.NewEncoder(file).Encode(value); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	// The rename already committed the new state. A directory sync error must
	// not roll back the in-memory state while the new file is visible on disk.
	directory, err := os.Open(dir)
	if err == nil {
		err = directory.Sync()
		_ = directory.Close()
	}
	if err != nil {
		log.Printf("Sync data directory: %v", err)
	}
	return nil
}

func (s *store) saveRun(r *run) error {
	return saveJSON(filepath.Join(s.dir, "runs", r.ID+".json"), r)
}

func (s *store) listActions() []action {
	s.mu.Lock()
	defer s.mu.Unlock()
	latest := make(map[string]runInfo)
	for _, r := range s.runs {
		previous := latest[r.ActionID]
		if previous.Started.Before(r.Started) {
			latest[r.ActionID] = r.runInfo
		}
	}
	items := make([]action, 0, len(s.actions))
	for _, item := range s.actions {
		item.Contents = nil
		if value, ok := latest[item.ID]; ok && (item.LastRun == nil || item.LastRun.Started.Before(value.Started)) {
			item.LastRun = &value
		}
		items = append(items, item)
	}
	return items
}

func (s *store) getAction(id string) (action, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.actions {
		if item.ID == id {
			return item, nil
		}
	}
	return action{}, errNotFound
}

func (s *store) changeAction(id string, value *action) (action, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	actions := append([]action{}, s.actions...)
	if id == "" {
		value.ID = randomID(16)
		value.LastRun = nil
		actions = append(actions, *value)
	} else {
		index := -1
		for i, item := range actions {
			if item.ID == id {
				index = i
				break
			}
		}
		if index < 0 {
			return action{}, errNotFound
		}
		if value == nil {
			actions = append(actions[:index], actions[index+1:]...)
		} else {
			value.ID = id
			value.LastRun = actions[index].LastRun
			actions[index] = *value
		}
	}
	if err := saveJSON(filepath.Join(s.dir, "actions.json"), actions); err != nil {
		return action{}, err
	}
	s.actions = actions
	if value == nil {
		return action{}, nil
	}
	return *value, nil
}

func (s *store) start(actionID string) (runInfo, *action, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id := s.active[actionID]; id != "" {
		return s.runs[id].runInfo, nil, nil
	}
	for _, item := range s.actions {
		if item.ID != actionID {
			continue
		}
		r := &run{
			runInfo: runInfo{
				ID: randomID(16), ActionID: actionID, ActionName: item.Name,
				Status: "running", Started: time.Now().UTC(),
			},
			notify: make(chan struct{}),
		}
		if err := s.saveRun(r); err != nil {
			return runInfo{}, nil, err
		}
		s.runs[r.ID], s.active[actionID] = r, r.ID
		return r.runInfo, &item, nil
	}
	return runInfo{}, nil, errNotFound
}

func (r *run) changed() {
	r.dirty = true
	close(r.notify)
	r.notify = make(chan struct{})
}

func (s *store) finish(id, status string, exitCode *int, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[id]
	now := time.Now().UTC()
	r.Status, r.ExitCode, r.Message, r.Ended = status, exitCode, message, &now
	r.changed()
	s.flushRun(r)
	delete(s.active, r.ActionID)
	s.pruneLocked()
}

func (s *store) flushRun(r *run) {
	if err := s.saveRun(r); err != nil {
		log.Printf("Save run %s: %v", r.ID, err)
		return
	}
	r.dirty = false
}

func (s *store) sortedRunsLocked() []runInfo {
	runs := make([]runInfo, 0, len(s.runs))
	for _, r := range s.runs {
		runs = append(runs, r.runInfo)
	}
	sort.Slice(runs, func(i, j int) bool {
		return runs[i].Started.After(runs[j].Started)
	})
	return runs
}

func (s *store) pruneLocked() {
	completed := 0
	latest := make(map[string]string)
	expired := make([]runInfo, 0)
	expiringLatest := make(map[string]runInfo)
	for _, r := range s.sortedRunsLocked() {
		if latest[r.ActionID] == "" {
			latest[r.ActionID] = r.ID
		}
		if r.Status == "running" {
			continue
		}
		completed++
		if completed > maxRunHistory {
			expired = append(expired, r)
			if latest[r.ActionID] == r.ID {
				expiringLatest[r.ActionID] = r
			}
		}
	}
	// Keep the status of an action's last run even after its output ages out.
	actions := append([]action(nil), s.actions...)
	changed := false
	for i, item := range actions {
		if r, ok := expiringLatest[item.ID]; ok && (item.LastRun == nil || item.LastRun.Started.Before(r.Started)) {
			actions[i].LastRun = &r
			changed = true
		}
	}
	if changed {
		if err := saveJSON(filepath.Join(s.dir, "actions.json"), actions); err != nil {
			log.Printf("Save last action status: %v", err)
			return
		}
		s.actions = actions
	}
	for _, r := range expired {
		err := os.Remove(filepath.Join(s.dir, "runs", r.ID+".json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("Remove expired run %s: %v", r.ID, err)
			continue
		}
		delete(s.runs, r.ID)
	}
}

func (s *store) listRuns() []runInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sortedRunsLocked()
}

func (s *store) getRun(id string) (runInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.runs[id]; r != nil {
		return r.runInfo, nil
	}
	return runInfo{}, errNotFound
}

type runUpdate struct {
	runInfo
	Stdout output `json:"stdout"`
	Stderr output `json:"stderr"`
}

func (s *store) runDelta(id string, stdout, stderr int64) (runUpdate, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[id]
	if r == nil {
		return runUpdate{}, nil, errNotFound
	}
	return runUpdate{r.runInfo, r.Stdout.since(stdout), r.Stderr.since(stderr)}, r.notify, nil
}

type runWriter struct {
	store      *store
	id, stream string
}

var _ io.Writer = runWriter{}

func (w runWriter) Write(data []byte) (int, error) {
	s := w.store
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[w.id]
	if w.stream == "stdout" {
		r.Stdout.append(data)
	} else {
		r.Stderr.append(data)
	}
	r.changed()
	return len(data), nil
}

func (s *store) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runs {
		if r.dirty {
			s.flushRun(r)
		}
	}
	if len(s.runs) > maxRunHistory+len(s.active) {
		s.pruneLocked()
	}
}

func (s *store) checkpoint(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.flush()
		}
	}
}
