package main

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestActiveRunAndRestart(t *testing.T) {
	dir := t.TempDir()
	data, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/bash\r\nprintf '\\377'\n\n")
	item, err := data.changeAction("", &action{Name: "Script", Source: "content", Contents: script})
	if err != nil {
		t.Fatal(err)
	}
	var commands atomic.Int32
	ids := make(chan string, 16)
	var callers sync.WaitGroup
	for range cap(ids) {
		callers.Go(func() {
			info, command, err := data.start(item.ID)
			if err != nil {
				t.Error(err)
				return
			}
			if command != nil {
				commands.Add(1)
			}
			ids <- info.ID
		})
	}
	callers.Wait()
	close(ids)
	if commands.Load() != 1 {
		t.Fatalf("started %d commands", commands.Load())
	}
	var id string
	for candidate := range ids {
		if id != "" && candidate != id {
			t.Fatalf("created duplicate run %s", candidate)
		}
		id = candidate
	}
	out := []byte(strings.Repeat("x", maxStreamBytes) + "tail")
	_, _ = (runWriter{data, id, "stdout"}).Write(out)
	_, _ = (runWriter{data, id, "stderr"}).Write([]byte("stderr"))
	data.flush()

	restarted, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := restarted.getAction(item.ID)
	if err != nil || !bytes.Equal(saved.Contents, script) {
		t.Fatalf("script was changed: %q, %v", saved.Contents, err)
	}
	run, _, err := restarted.runDelta(id, 0, 0)
	if err != nil || run.Status != "unknown" || run.Ended == nil || run.ExitCode != nil {
		t.Fatalf("interrupted run did not become unknown: %+v, %v", run.runInfo, err)
	}
	if run.Stdout.Offset != 4 || !bytes.Equal(run.Stdout.Data, out[4:]) || string(run.Stderr.Data) != "stderr" {
		t.Fatal("streams were not retained independently")
	}
	update, _, err := restarted.runDelta(id, int64(len(out)-4), 6)
	if err != nil || string(update.Stdout.Data) != "tail" || len(update.Stderr.Data) != 0 {
		t.Fatal("resume did not replay the expected byte ranges")
	}
}

func TestRunHistoryLimit(t *testing.T) {
	data, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	item, err := data.changeAction("", &action{Name: "Script"})
	if err != nil {
		t.Fatal(err)
	}
	occasional, err := data.changeAction("", &action{Name: "Occasional script"})
	if err != nil {
		t.Fatal(err)
	}
	var first runInfo
	for index := range maxRunHistory + 1 {
		id := item.ID
		if index == 0 {
			id = occasional.ID
		}
		info, _, err := data.start(id)
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			first = info
		}
		code := 3
		data.finish(info.ID, "failed", &code, "")
	}
	if len(data.listRuns()) != maxRunHistory {
		t.Fatal("completed run history exceeded its limit")
	}
	if _, err := data.getRun(first.ID); !errors.Is(err, errNotFound) {
		t.Fatal("oldest run was not pruned")
	}
	reopened, err := openStore(data.dir)
	if err != nil || len(reopened.listRuns()) != maxRunHistory {
		t.Fatalf("retention did not survive restart: %v", err)
	}
	status := reopened.listActions()[1].LastRun
	if status == nil || status.ID != first.ID || status.Status != "failed" {
		t.Fatal("pruning removed the action's last status")
	}
}
