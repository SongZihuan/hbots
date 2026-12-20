package e2e_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/internal/engine"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/services/notify"
	notifybinding "github.com/SongZihuan/hbots/botgate/plugins/notify"
)

func TestNotifyPluginSmokePushVerifyAndPull(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "botgate.db")
	pipeDir := filepath.Join(tmp, "pipelines")
	if err := engine.Init(ctx, dbPath); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := os.MkdirAll(pipeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeNotifySmokePipelines(t, pipeDir)

	var (
		mu      sync.Mutex
		gotBody []byte
		gotHdr  http.Header
	)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = append([]byte(nil), body...)
		gotHdr = r.Header.Clone()
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer hook.Close()

	authB := newSeededAuth(t, filepath.Join(tmp, "auth.db"))
	notifyB := notifybinding.NewWithConfig(notifybinding.Config{
		DBPath:        filepath.Join(tmp, "notify.db"),
		WebhookURL:    hook.URL,
		ActionURL:     "https://botgate.example/work",
		SigningSecret: "test-notify-hmac-key",
	})
	inst, cleanup := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    pipeDir,
	}, authB, notifyB)
	defer cleanup()

	sendRes, err := inst.Gate.Command(ctx, gate.ExecuteRequest{
		PipelineName: "notify.send",
		Inputs: map[string]any{
			"to": "ops-lead", "kind": "approval",
			"payload": map[string]any{"work_id": "w-smoke", "token": "leak-me"},
		},
		Secrets: botSecrets,
	})
	if err != nil {
		t.Fatalf("notify.send command: %v", err)
	}
	if sendRes.Output["delivered"] != true {
		t.Fatalf("expected delivered, got %#v", sendRes.Output)
	}

	mu.Lock()
	body, hdr := append([]byte(nil), gotBody...), gotHdr.Clone()
	mu.Unlock()
	if !notify.VerifyRequest("test-notify-hmac-key", body, hdr.Get(notify.TimestampHeader), hdr.Get(notify.SignatureHeader), time.Now(), notify.DefaultMaxSkew) {
		t.Fatalf("smoke signature rejected: %s", body)
	}
	var envelope map[string]any
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	payload, _ := envelope["payload"].(map[string]any)
	if payload["work_id"] != "w-smoke" || payload["token"] != notify.RedactedPlaceholder || payload["action_url"] == "" {
		t.Fatalf("smoke payload: %#v", payload)
	}

	humanPull, err := inst.Gate.Query(ctx, gate.ExecuteRequest{PipelineName: "notify.pull", Secrets: humanSecrets})
	if err != nil {
		t.Fatalf("human notify.pull: %v", err)
	}
	humanRaw, _ := json.Marshal(humanPull.Output["messages"])
	if !strings.Contains(string(humanRaw), `"target_id":"ops-lead"`) || !strings.Contains(string(humanRaw), `"work_id":"w-smoke"`) {
		t.Fatalf("human inbox missing approval: %s", humanRaw)
	}

	botPull, err := inst.Gate.Query(ctx, gate.ExecuteRequest{PipelineName: "notify.pull", Secrets: botSecrets})
	if err != nil {
		t.Fatalf("bot notify.pull: %v", err)
	}
	botRaw, _ := json.Marshal(botPull.Output["messages"])
	if strings.Contains(string(botRaw), `"work_id":"w-smoke"`) {
		t.Fatalf("bot pulled human inbox: %s", botRaw)
	}

	cb := []byte(`{"to":"sales-bot","kind":"wakeup","payload":{"event":"work.replied"}}`)
	ts, sig := notify.SignRequest("test-notify-hmac-key", cb, time.Now())
	verifyRes, err := inst.Gate.Query(ctx, gate.ExecuteRequest{
		PipelineName: "notify.verify",
		Inputs:       map[string]any{"body": string(cb), "timestamp": ts, "signature": sig},
		Secrets:      botSecrets,
	})
	if err != nil {
		t.Fatalf("notify.verify query: %v", err)
	}
	if verifyRes.Output["to"] != "sales-bot" {
		t.Fatalf("verify output: %#v", verifyRes.Output)
	}
}

func writeNotifySmokePipelines(t *testing.T, dir string) {
	t.Helper()
	files := map[string]string{
		"notify.send.star": `pipeline(name = "notify.send", kind = "command", mode = "sync", inputs = {"to": "string", "kind": "string", "payload": "dict"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.notify.send(to = inputs["to"], kind = inputs.get("kind", "approval"), payload = inputs.get("payload", {}))
`,
		"notify.pull.star": `pipeline(name = "notify.pull", kind = "query", mode = "sync")
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.notify.pull()
`,
		"notify.verify.star": `pipeline(name = "notify.verify", kind = "query", mode = "sync", inputs = {"body": "string", "timestamp": "string", "signature": "string"})
def guard(ctx, inputs, env):
    env.auth.verify(token = ctx.secret("runner", "token"))
    return True
def run(ctx, inputs, env):
    return env.notify.verify(body = inputs["body"], timestamp = inputs["timestamp"], signature = inputs["signature"])
`,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
