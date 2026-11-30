package docker

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"node.local/node/internal/ipc"
)

func TestBridgeHidesSecretsAndEnforcesOptIn(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "engine.sock")
	listener, err := ipc.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 64)
	var allow atomic.Bool
	var calls atomic.Int32
	engine := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.44/containers/" + id + "/json":
			labels := map[string]string{}
			if allow.Load() {
				labels["node.manage"] = "true"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": id, "Config": map[string]any{"Env": []string{"PASSWORD=test-secret"}, "Labels": labels}, "State": map[string]string{"Status": "running"}})
		case "/v1.44/containers/" + id + "/restart":
			if r.Method != "POST" {
				t.Errorf("incorrect engine method %s", r.Method)
			}
			calls.Add(1)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected Docker API request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})}
	defer engine.Close()
	go engine.Serve(listener)
	bridge := NewBridge(socket).Handler()
	request := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		bridge.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	if res := request("GET", "/containers/"+id); res.Code != 200 || strings.Contains(res.Body.String(), "test-secret") {
		t.Fatalf("bad inspect result %d %s", res.Code, res.Body)
	}
	if res := request("POST", "/containers/"+id+"/restart"); res.Code != 403 || calls.Load() != 0 {
		t.Fatalf("unlabeled operation allowed: %d", res.Code)
	}
	allow.Store(true)
	if res := request("POST", "/containers/"+id+"/restart"); res.Code != 200 || calls.Load() != 1 {
		t.Fatalf("enabled operation rejected: %d", res.Code)
	}
	for _, p := range []string{"/containers/" + id + "/kill", "/containers/" + id + "/exec", "/containers/create", "/containers/" + id + "/restart?x=1"} {
		if res := request("POST", p); res.Code < 400 {
			t.Fatalf("unexpected allowed Docker path %s", p)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("unexpected Docker mutation reached Engine")
	}
}

func TestDemultiplexLogs(t *testing.T) {
	header := make([]byte, 8)
	header[0] = 2
	binary.BigEndian.PutUint32(header[4:], 4)
	var events []Entry
	_ = logs(context.Background(), strings.NewReader(string(header)+"test"), false, func(e Entry) error { events = append(events, e); return nil })
	if len(events) != 1 || events[0].Stream != "stderr" || events[0].Text != "test" {
		t.Fatalf("wrong log frame: %#v", events)
	}
}
