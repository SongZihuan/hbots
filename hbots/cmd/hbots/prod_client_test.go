package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testClientToken = "bg_secret_token_do_not_leak"

func TestClientHealthPrintsJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/healthz" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("healthz should not send Authorization, got %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)

	out, err := execute(t, "client", "health", "--url", srv.URL)
	if err != nil {
		t.Fatalf("health: %v\n%s", err, out)
	}
	assertJSONEq(t, out, `{"status":"ok"}`)
}

func TestClientQueryAndCommandUseHTTPAPI(t *testing.T) {
	var got []recordedCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, recordedCall{
			Method: r.Method,
			Path:   r.URL.Path,
			Auth:   r.Header.Get("Authorization"),
			Body:   string(body),
		})
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/command" {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"run_id":"run-1","status":"pending"}`))
			return
		}
		_, _ = w.Write([]byte(`{"output":{"ok":true}}`))
	}))
	t.Cleanup(srv.Close)

	queryOut, err := execute(t, "client", "query", "pipeline.list", "--url", srv.URL, "--token", testClientToken, "--input", `{"limit":2}`)
	if err != nil {
		t.Fatalf("query: %v\n%s", err, queryOut)
	}
	assertJSONEq(t, queryOut, `{"output":{"ok":true}}`)

	cmdOut, err := execute(t, "client", "command", "notify.send", "--url", srv.URL, "--token", testClientToken, "--input", `{"to":"ops"}`)
	if err != nil {
		t.Fatalf("command: %v\n%s", err, cmdOut)
	}
	assertJSONEq(t, cmdOut, `{"run_id":"run-1","status":"pending"}`)

	if len(got) != 2 {
		t.Fatalf("expected 2 calls, got %+v", got)
	}
	if got[0].Method != http.MethodPost || got[0].Path != "/v1/query" || got[0].Auth != "Bearer "+testClientToken {
		t.Fatalf("unexpected query call: %+v", got[0])
	}
	assertJSONEq(t, got[0].Body, `{"pipeline":"pipeline.list","inputs":{"limit":2}}`)
	if got[1].Method != http.MethodPost || got[1].Path != "/v1/command" || got[1].Auth != "Bearer "+testClientToken {
		t.Fatalf("unexpected command call: %+v", got[1])
	}
	assertJSONEq(t, got[1].Body, `{"pipeline":"notify.send","inputs":{"to":"ops"}}`)
}

func TestClientQueryReadsInputFileAndEnv(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+testClientToken {
			t.Errorf("missing bearer token")
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode: %v", err)
		}
		inputs, _ := payload["inputs"].(map[string]any)
		if payload["pipeline"] != "auth.me" || inputs["verbose"] != true {
			t.Errorf("unexpected payload %+v", payload)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"output":{"subject":"ops"}}`))
	}))
	t.Cleanup(srv.Close)

	path := filepath.Join(t.TempDir(), "inputs.json")
	if err := os.WriteFile(path, []byte(`{"verbose":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOTGATE_URL", srv.URL)
	t.Setenv("BOTGATE_TOKEN", testClientToken)

	out, err := execute(t, "client", "query", "auth.me", "--input-file", path)
	if err != nil {
		t.Fatalf("query --input-file: %v\n%s", err, out)
	}
	assertJSONEq(t, out, `{"output":{"subject":"ops"}}`)
}

func TestClientQueryAndCommandRequireToken(t *testing.T) {
	t.Setenv("BOTGATE_TOKEN", "")
	for _, args := range [][]string{
		{"client", "query", "auth.me"},
		{"client", "command", "notify.send"},
	} {
		out, err := execute(t, args...)
		if err == nil {
			t.Fatalf("%v should fail without token, got:\n%s", args, out)
		}
		if !strings.Contains(err.Error(), "missing token") {
			t.Fatalf("%v expected missing token error, got %v", args, err)
		}
		if strings.Contains(out+err.Error(), testClientToken) {
			t.Fatalf("missing-token error leaked token: out=%s err=%v", out, err)
		}
	}
}

func TestClientBlankTokenFlagDoesNotFallBackToEnv(t *testing.T) {
	t.Setenv("BOTGATE_TOKEN", testClientToken)
	out, err := execute(t, "client", "query", "auth.me", "--token", "  ")
	if err == nil {
		t.Fatalf("blank --token should fail closed, got:\n%s", out)
	}
	if !strings.Contains(err.Error(), "missing token") {
		t.Fatalf("expected missing token error, got %v", err)
	}
	if strings.Contains(out+err.Error(), testClientToken) {
		t.Fatalf("blank token error leaked env token: out=%s err=%v", out, err)
	}
}

func TestClientNon2xxExitsWithErrorWithoutLeakingToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized","token":"` + testClientToken + `"}`))
	}))
	t.Cleanup(srv.Close)

	out, err := execute(t, "client", "query", "auth.me", "--url", srv.URL, "--token", testClientToken)
	if err == nil {
		t.Fatalf("expected non-2xx failure, got:\n%s", out)
	}
	combined := out + err.Error()
	if strings.Contains(combined, testClientToken) {
		t.Fatalf("token leaked in output:\n%s", combined)
	}
	if !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected HTTP 401 in error, got %v", err)
	}
	if !json.Valid([]byte(strings.TrimSpace(out))) {
		t.Fatalf("non-2xx stdout should remain JSON, got:\n%s", out)
	}
}

func TestClientRejectsInvalidAndConflictingInput(t *testing.T) {
	t.Setenv("BOTGATE_TOKEN", testClientToken)
	for _, raw := range []string{`["not-an-object"]`, `null`} {
		out, err := execute(t, "client", "query", "auth.me", "--input", raw)
		if err == nil {
			t.Fatalf("input %s should fail, got:\n%s", raw, out)
		}
		if strings.Contains(out+err.Error(), testClientToken) {
			t.Fatalf("invalid input error leaked token: %v %s", err, out)
		}
	}

	path := filepath.Join(t.TempDir(), "inputs.json")
	if err := os.WriteFile(path, []byte(`{"a":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := execute(t, "client", "command", "notify.send", "--input", `{"a":1}`, "--input-file", path)
	if err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("expected conflict error, err=%v out=%s", err, out)
	}
}

func TestClientHelpOmitsHumanConfigAndTUI(t *testing.T) {
	out, err := execute(t, "client", "--help")
	if err != nil {
		t.Fatalf("client --help: %v\n%s", err, out)
	}
	for _, banned := range []string{".hbots", "tui", "wizard"} {
		if strings.Contains(strings.ToLower(out), banned) {
			t.Fatalf("client help should not mention %q:\n%s", banned, out)
		}
	}
}

func TestClientHelpDoesNotLeakEnvToken(t *testing.T) {
	t.Setenv("BOTGATE_TOKEN", testClientToken)
	for _, args := range [][]string{
		{"client", "--help"},
		{"client", "query", "--help"},
		{"client", "command", "--help"},
	} {
		out, err := execute(t, args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		if strings.Contains(out, testClientToken) {
			t.Fatalf("%v leaked BOTGATE_TOKEN in help:\n%s", args, out)
		}
	}
}

func TestClientEmptyBodyPrintsJSONObject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	out, err := execute(t, "client", "health", "--url", srv.URL)
	if err != nil {
		t.Fatalf("health: %v\n%s", err, out)
	}
	assertJSONEq(t, out, `{}`)
}

type recordedCall struct {
	Method string
	Path   string
	Auth   string
	Body   string
}

func assertJSONEq(t *testing.T, got, want string) {
	t.Helper()
	var gotV, wantV any
	if err := json.Unmarshal([]byte(strings.TrimSpace(got)), &gotV); err != nil {
		t.Fatalf("got is not JSON: %v\n%s", err, got)
	}
	if err := json.Unmarshal([]byte(want), &wantV); err != nil {
		t.Fatalf("want is not JSON: %v\n%s", err, want)
	}
	gotRaw, _ := json.Marshal(gotV)
	wantRaw, _ := json.Marshal(wantV)
	if string(gotRaw) != string(wantRaw) {
		t.Fatalf("JSON mismatch\ngot:  %s\nwant: %s", gotRaw, wantRaw)
	}
}
