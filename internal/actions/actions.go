package actions

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"node.local/node/internal/config"
	"node.local/node/internal/sshutil"
	"node.local/node/internal/store"
)

var ErrBusy = errors.New("this command already has an active run")
var ErrConfirmation = errors.New("confirmation is required")
var ErrUnavailable = errors.New("registered command is unavailable")

type Shortcut struct {
	ID          int64  `json:"id"`
	Command     string `json:"command"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Category    string `json:"category"`
	Pinned      bool   `json:"pinned"`
	Confirm     bool   `json:"confirm"`
	Position    int    `json:"position"`
}
type CommandInfo struct {
	ID      string `json:"id"`
	Target  string `json:"target"`
	Timeout int    `json:"timeout"`
}
type Run struct {
	ID       string `json:"id"`
	Shortcut int64  `json:"shortcut"`
	Command  string `json:"command"`
	Actor    string `json:"actor"`
	Started  int64  `json:"started"`
	Ended    *int64 `json:"ended"`
	Status   string `json:"status"`
	Exit     *int   `json:"exitCode"`
	Detail   string `json:"detail"`
}
type liveRun struct {
	mu     sync.Mutex
	events []Event
	seq    int64
	closed bool
	cancel context.CancelFunc
}

func (r *liveRun) add(e Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	e.Seq = r.seq
	if len(r.events) == 128 {
		copy(r.events, r.events[1:])
		r.events = r.events[:127]
	}
	r.events = append(r.events, e)
	if e.Type == "complete" {
		r.closed = true
	}
}
func (r *liveRun) after(seq int64) ([]Event, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []Event{}
	for _, ev := range r.events {
		if ev.Seq > seq {
			out = append(out, ev)
		}
	}
	return out, r.closed
}

type Service struct {
	config    config.Config
	db        *store.DB
	ctx       context.Context
	mu        sync.Mutex
	active    map[string]string
	live      map[string]*liveRun
	completed []string
	wg        sync.WaitGroup
}

func Open(ctx context.Context, c config.Config, d *store.DB) (*Service, error) {
	if _, err := d.Exec("UPDATE runs SET status='interrupted',ended=unixepoch(),detail='NODE restarted during execution' WHERE status='running'"); err != nil {
		return nil, err
	}
	return &Service{config: c, db: d, ctx: ctx, active: map[string]string{}, live: map[string]*liveRun{}}, nil
}
func (s *Service) Wait() { s.wg.Wait() }
func (s *Service) Commands(ctx context.Context) []CommandInfo {
	items := make([]CommandInfo, 0, len(s.config.Commands))
	for id, c := range s.config.Commands {
		items = append(items, CommandInfo{id, c.Target, c.Timeout})
	}
	for _, id := range s.localScripts(ctx) {
		if c, ok := scriptCommand(id); ok {
			items = append(items, CommandInfo{id, c.Target, c.Timeout})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items
}

const shortcutFields = "id,command,name,description,icon,category,pinned,confirm,position"

type scanner interface{ Scan(...any) error }

func scanShortcut(row scanner) (Shortcut, error) {
	var item Shortcut
	err := row.Scan(&item.ID, &item.Command, &item.Name, &item.Description, &item.Icon, &item.Category, &item.Pinned, &item.Confirm, &item.Position)
	return item, err
}
func (s *Service) Shortcuts() ([]Shortcut, error) {
	rows, err := s.db.Query("SELECT " + shortcutFields + " FROM shortcuts ORDER BY position,id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Shortcut{}
	for rows.Next() {
		v, err := scanShortcut(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}
func (s *Service) Save(item Shortcut) (Shortcut, error) {
	item.Name = strings.TrimSpace(item.Name)
	item.Category = strings.TrimSpace(item.Category)
	if _, ok := s.command(item.Command); !ok {
		return item, ErrUnavailable
	}
	if item.Name == "" || len(item.Name) > 96 || len(item.Description) > 512 || len(item.Category) > 64 || item.Position < 0 || item.Position > 100000 {
		return item, errors.New("invalid shortcut name, description, category or position")
	}
	switch item.Icon {
	case "terminal", "music", "refresh", "archive", "drive":
	default:
		item.Icon = "terminal"
	}
	args := []any{item.Command, item.Name, item.Description, item.Icon, item.Category, item.Pinned, item.Confirm, item.Position}
	if item.ID == 0 {
		var count int
		if err := s.db.QueryRow("SELECT count(*) FROM shortcuts").Scan(&count); err != nil {
			return item, err
		}
		if count >= 256 {
			return item, errors.New("shortcut limit reached")
		}
		res, err := s.db.Exec("INSERT INTO shortcuts(command,name,description,icon,category,pinned,confirm,position) VALUES(?,?,?,?,?,?,?,?)", args...)
		if err != nil {
			return item, err
		}
		item.ID, err = res.LastInsertId()
		return item, err
	}
	res, err := s.db.Exec("UPDATE shortcuts SET command=?,name=?,description=?,icon=?,category=?,pinned=?,confirm=?,position=? WHERE id=?", append(args, item.ID)...)
	if err != nil {
		return item, err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return item, sql.ErrNoRows
	}
	return item, err
}
func (s *Service) Reorder(ids []int64) error {
	if len(ids) > 256 {
		return errors.New("too many shortcuts")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRow("SELECT count(*) FROM shortcuts").Scan(&count); err != nil {
		return err
	}
	if count != len(ids) {
		return errors.New("shortcut list changed, refresh and retry")
	}
	seen := map[int64]bool{}
	for index, id := range ids {
		if seen[id] {
			return errors.New("duplicate shortcut")
		}
		seen[id] = true
		res, err := tx.Exec("UPDATE shortcuts SET position=? WHERE id=?", index, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			return errors.New("shortcut list changed, refresh and retry")
		}
	}
	return tx.Commit()
}
func scanRun(row scanner) (Run, error) {
	var v Run
	err := row.Scan(&v.ID, &v.Shortcut, &v.Command, &v.Actor, &v.Started, &v.Ended, &v.Status, &v.Exit, &v.Detail)
	return v, err
}

const runFields = "id,shortcut,command,actor,started,ended,status,exit_code,detail"

func (s *Service) History(shortcut int64) ([]Run, error) {
	query := "SELECT " + runFields + " FROM runs"
	args := []any{}
	if shortcut > 0 {
		query += " WHERE shortcut=?"
		args = append(args, shortcut)
	}
	rows, err := s.db.Query(query+" ORDER BY started DESC,rowid DESC LIMIT 100", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Run{}
	for rows.Next() {
		v, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}
func (s *Service) Start(id int64, actor string, confirmed bool) (Run, error) {
	item, err := scanShortcut(s.db.QueryRow("SELECT "+shortcutFields+" FROM shortcuts WHERE id=?", id))
	if err != nil {
		return Run{}, err
	}
	if item.Confirm && !confirmed {
		return Run{}, ErrConfirmation
	}
	c, ok := s.command(item.Command)
	if !ok {
		return Run{}, ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return Run{}, ErrUnavailable
	}
	key := c.Target + ":" + c.Lock
	if s.active[key] != "" || len(s.active) >= 8 {
		return Run{}, ErrBusy
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return Run{}, err
	}
	run := Run{ID: hex.EncodeToString(raw), Shortcut: id, Command: item.Command, Actor: actor, Status: "running", Started: time.Now().Unix()}
	if _, err := s.db.Exec("INSERT INTO runs(id,shortcut,command,actor,started,status) VALUES(?,?,?,?,?,'running')", run.ID, id, item.Command, actor, run.Started); err != nil {
		return Run{}, err
	}
	ctx, cancel := context.WithCancel(s.ctx)
	stream := &liveRun{cancel: cancel}
	s.active[key] = run.ID
	s.live[run.ID] = stream
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		event := s.dispatch(ctx, run.Command, c, stream)
		if _, err := s.db.Exec("UPDATE runs SET ended=unixepoch(),status=?,exit_code=?,detail=? WHERE id=?", event.Status, event.Exit, event.Text, run.ID); err != nil {
			slog.Error("update run result", "id", run.ID, "error", err)
			event = result("failed", "Execution result could not be saved", event.Exit)
		}
		if err := s.db.Audit(actor, "action.finish", run.ID, event.Status); err != nil {
			slog.Error("audit action result", "error", err)
		}
		stream.add(event)
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.active, key)
		s.completed = append(s.completed, run.ID)
		if len(s.completed) > 8 {
			delete(s.live, s.completed[0])
			s.completed = s.completed[1:]
		}
	}()
	return run, nil
}
func (s *Service) Cancel(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, active := range s.active {
		if active == id {
			s.live[id].cancel()
			return nil
		}
	}
	return sql.ErrNoRows
}
func (s *Service) Events(id string, after int64) ([]Event, bool, error) {
	s.mu.Lock()
	live := s.live[id]
	s.mu.Unlock()
	if live != nil {
		events, done := live.after(after)
		return events, done, nil
	}
	run, err := scanRun(s.db.QueryRow("SELECT "+runFields+" FROM runs WHERE id=?", id))
	if err != nil {
		return nil, true, err
	}
	e := result(run.Status, run.Detail, run.Exit)
	e.Seq = max(after+1, 1)
	return []Event{e}, true, nil
}

func (s *Service) dispatch(ctx context.Context, id string, c config.Command, run *liveRun) Event {
	ctx, stop := context.WithTimeout(ctx, time.Duration(c.Timeout+15)*time.Second)
	defer stop()
	var in io.Writer
	var out io.Reader
	var closeTransport func()
	if c.Target == "local" {
		dialer := net.Dialer{Timeout: 3 * time.Second}
		conn, err := dialer.DialContext(ctx, "unix", s.config.RunnerSocket)
		if err != nil {
			return result("failed", "Local runner unavailable", nil)
		}
		in, out, closeTransport = conn, conn, func() { conn.Close() }
	} else {
		client, err := sshutil.Dial(ctx, s.config.ActionHosts[c.Target])
		if err != nil {
			return result("failed", "SSH runner connection or host verification failed", nil)
		}
		defer client.Close()
		cancelDial := context.AfterFunc(ctx, func() { client.Close() })
		session, err := client.NewSession()
		if err != nil {
			cancelDial()
			return result("failed", "SSH runner session could not open", nil)
		}
		defer session.Close()
		in, err = session.StdinPipe()
		if err != nil {
			cancelDial()
			return result("failed", "SSH runner input unavailable", nil)
		}
		out, err = session.StdoutPipe()
		if err != nil {
			cancelDial()
			return result("failed", "SSH runner output unavailable", nil)
		}
		session.Stderr = io.Discard
		if err := session.Start(RemoteCommand); err != nil {
			cancelDial()
			return result("failed", "SSH runner dispatcher could not start", nil)
		}
		cancelDial()
		closeTransport = func() { client.Close() }
	}
	defer closeTransport()
	if err := json.NewEncoder(in).Encode(startMessage{Command: id}); err != nil {
		return result("failed", "Runner request failed", nil)
	}
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-finished:
			return
		case <-ctx.Done():
			forced := time.AfterFunc(4*time.Second, closeTransport)
			defer forced.Stop()
			_, _ = io.WriteString(in, "cancel\n")
			select {
			case <-finished:
			case <-time.After(4 * time.Second):
				closeTransport()
			}
		}
	}()
	scan := bufio.NewScanner(out)
	scan.Buffer(make([]byte, 4096), 128<<10)
	for scan.Scan() {
		var ev Event
		if err := json.Unmarshal(scan.Bytes(), &ev); err != nil {
			return result("failed", "Invalid runner response", nil)
		}
		switch ev.Type {
		case "stdout", "stderr":
			if len(ev.Text) > 8192 {
				ev.Text = ev.Text[:8192]
				for !utf8.ValidString(ev.Text) {
					ev.Text = ev.Text[:len(ev.Text)-1]
				}
			}
			run.add(ev)
		case "complete":
			switch ev.Status {
			case "succeeded", "failed", "busy", "cancelled", "timed_out":
				return ev
			default:
				return result("failed", "Invalid runner status", nil)
			}
		}
	}
	if ctx.Err() != nil {
		return result("interrupted", "Runner disconnected before confirming termination", nil)
	}
	return result("failed", "Runner disconnected before reporting a result", nil)
}
