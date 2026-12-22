package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/hbots/internal/client/config"
	"github.com/SongZihuan/hbots/hbots/internal/client/notifydaemon"
)

type stubNotifier struct {
	calls [][2]string
}

func (s *stubNotifier) Notify(_ context.Context, title, body string) error {
	s.calls = append(s.calls, [2]string{title, body})
	return nil
}

func TestNotifyDaemonHelp(t *testing.T) {
	out, err := execute(t, "notify-daemon", "--help")
	if err != nil {
		t.Fatalf("notify-daemon --help: %v", err)
	}
	for _, want := range []string{"notify-daemon", "--config", "--gateway-url", "--interval", "--once", "--state-file"} {
		if !strings.Contains(out, want) {
			t.Errorf("notify-daemon --help missing %q:\n%s", want, out)
		}
	}
}

func TestNotifyDaemonRejectsNonPositiveInterval(t *testing.T) {
	if _, err := execute(t, "notify-daemon", "--interval", "0s"); err == nil {
		t.Fatal("expected error for --interval 0s")
	}
	if _, err := execute(t, "notify-daemon", "--interval", "-5s"); err == nil {
		t.Fatal("expected error for --interval -5s")
	}
}

func TestNotifyDaemonOnceEndToEndAndDedup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Pipeline string `json:"pipeline"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Pipeline {
		case "notify.pull":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{
					"messages": []map[string]any{{
						"id":   "msg-42",
						"kind": "pr_release_approval",
						"payload": map[string]any{
							"flow_id":         "flow-42",
							"repo":            "acme/app",
							"pr_number":       42,
							"title":           "ship phase 4b",
							"locked_head_sha": "deadbeef",
							"merge_method":    "squash",
						},
					}},
				},
			})
		case "githubflow.get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{
					"flow_id":      "flow-42",
					"status":       "pending",
					"owner":        "acme",
					"repo":         "app",
					"pr_number":    42,
					"head_sha":     "deadbeef",
					"merge_method": "squash",
				},
			})
		default:
			http.Error(w, "unknown pipeline", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, ".hbots", "config.yaml")
	if err := config.Save(cfgPath, config.Config{GatewayURL: srv.URL, AccessToken: "tok-test"}); err != nil {
		t.Fatalf("save config: %v", err)
	}
	statePath := filepath.Join(tmp, "notify-state.json")

	stub := &stubNotifier{}
	orig := newDaemonNotifier
	newDaemonNotifier = func(io.Writer) notifydaemon.Notifier { return stub }
	t.Cleanup(func() { newDaemonNotifier = orig })

	if _, err := execute(t, "notify-daemon", "--config", cfgPath, "--state-file", statePath, "--once"); err != nil {
		t.Fatalf("first notify-daemon --once: %v", err)
	}
	if len(stub.calls) != 1 {
		t.Fatalf("first run notifications = %d, want 1: %+v", len(stub.calls), stub.calls)
	}
	if !strings.Contains(stub.calls[0][0], "acme/app #42") || !strings.Contains(stub.calls[0][1], "ship phase 4b") {
		t.Fatalf("unexpected notification: %+v", stub.calls[0])
	}
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %04o, want 0600", info.Mode().Perm())
	}

	// Second run with same state file should deduplicate.
	if _, err := execute(t, "notify-daemon", "--config", cfgPath, "--state-file", statePath, "--once"); err != nil {
		t.Fatalf("second notify-daemon --once: %v", err)
	}
	if len(stub.calls) != 1 {
		t.Fatalf("second run should not re-notify, got %d calls: %+v", len(stub.calls), stub.calls)
	}
}
