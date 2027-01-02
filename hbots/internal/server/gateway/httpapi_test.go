package gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/hbots/internal/common/gateapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/gateway"
)

type captureGate struct {
	called  bool
	lastReq botgate.ExecuteRequest
	err     error
	status  botgate.RunStatus
}

func (g *captureGate) Command(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	g.called = true
	g.lastReq = req
	if g.err != nil {
		return nil, g.err
	}
	st := g.status
	if st == "" {
		st = botgate.RunCompleted
	}
	return &botgate.ExecuteResult{Status: st}, nil
}

func (g *captureGate) Query(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	g.called = true
	g.lastReq = req
	if g.err != nil {
		return nil, g.err
	}
	st := g.status
	if st == "" {
		st = botgate.RunCompleted
	}
	return &botgate.ExecuteResult{Status: st}, nil
}

type fakeExchanger struct {
	tokens   map[string]*auth.User
	lastPipe string
	lastIn   map[string]any
}

func (f *fakeExchanger) AuthenticateExternalToken(plain, _ string) (*auth.User, error) {
	if auth.IsSignedContext(plain) {
		return nil, auth.ErrUnauthorized
	}
	if u, ok := f.tokens[plain]; ok {
		return u, nil
	}
	return nil, auth.ErrUnauthorized
}

func (f *fakeExchanger) SignPipelineContext(user auth.User, pipeline string, inputs map[string]any) (string, error) {
	if strings.TrimSpace(pipeline) == "" {
		return "", auth.ErrUnauthorized
	}
	f.lastPipe = pipeline
	f.lastIn = inputs
	return "hbsc1:" + user.ID + ":" + pipeline, nil
}

func TestReadinessGateReturnsNotReadyBeforeKernelReady(t *testing.T) {
	var ready atomic.Bool
	g := &captureGate{}
	hookCalled := false
	h := gateway.NewHandler(gateway.Options{
		Gate:      g,
		Exchanger: &fakeExchanger{tokens: map[string]*auth.User{"ok": {ID: "u1", Status: "active"}}},
		HookHandler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hookCalled = true
			w.WriteHeader(http.StatusOK)
		}),
		Ready: ready.Load,
	})

	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/healthz", ""},
		{http.MethodPost, "/v1/command", `{"pipeline":"demo"}`},
		{http.MethodPost, "/v1/query", `{"pipeline":"demo"}`},
		{http.MethodPost, "/mcp", `{}`},
		{http.MethodPost, "/v1/hooks/demo", `{}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s when not ready: status=%d body=%s, want 503", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), gateway.ServiceNotReadyMessage) {
			t.Fatalf("%s %s body=%s, want %q", tc.method, tc.path, rec.Body.String(), gateway.ServiceNotReadyMessage)
		}
	}
	if g.called || hookCalled {
		t.Fatal("gate and hook must not be called while not ready")
	}

	ready.Store(true)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz after ready = %d %s", rec.Code, rec.Body.String())
	}
	var hr gateapi.HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &hr); err != nil || hr.Status != "ok" {
		t.Fatalf("healthz response = %+v err=%v", hr, err)
	}

	hRec := httptest.NewRecorder()
	h.ServeHTTP(hRec, httptest.NewRequest(http.MethodPost, "/v1/hooks/demo", nil))
	if hRec.Code != http.StatusOK || !hookCalled {
		t.Fatalf("hook after ready = %d called=%v", hRec.Code, hookCalled)
	}
}

func TestErrInvalidStateMapsToServiceNotReady(t *testing.T) {
	g := &captureGate{err: botgate.ErrInvalidState}
	h := gateway.NewHandler(gateway.Options{Gate: g})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/query", strings.NewReader(`{"pipeline":"auth.me"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s, want 503", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), gateway.ServiceNotReadyMessage) {
		t.Fatalf("body=%s, want %q", rec.Body.String(), gateway.ServiceNotReadyMessage)
	}
}

func TestRESTHandlerForwardsCaseInsensitiveBearerToken(t *testing.T) {
	ex := &fakeExchanger{tokens: map[string]*auth.User{"secret-1": {ID: "u1", Status: "active"}}}
	for _, hdr := range []string{"Bearer secret-1", "bearer secret-1", "BEARER secret-1"} {
		g := &captureGate{}
		h := gateway.NewHandler(gateway.Options{Gate: g, Exchanger: ex})
		req := httptest.NewRequest(http.MethodPost, "/v1/query", strings.NewReader(`{"pipeline":"auth.me","inputs":{"k":"v"}}`))
		req.Header.Set("Authorization", hdr)
		req.Header.Set("X-Signature", "sig-1")
		req.Header.Set("X-Hub-Signature-256", "sig-256")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: status = %d, body = %s", hdr, rec.Code, rec.Body.String())
		}
		if got := g.lastReq.Secrets["token"]; got != "hbsc1:u1:auth.me" {
			t.Fatalf("%q: forwarded token = %q, want hbsc1:u1:auth.me", hdr, got)
		}
		if ex.lastPipe != "auth.me" || ex.lastIn["k"] != "v" {
			t.Fatalf("%q: signed wrong request pipe=%q in=%#v", hdr, ex.lastPipe, ex.lastIn)
		}
		if g.lastReq.Secrets["signature"] != "sig-1" || g.lastReq.Secrets["hub_signature_256"] != "sig-256" {
			t.Fatalf("%q: signature headers altered: %#v", hdr, g.lastReq.Secrets)
		}
	}
}

func TestRESTHandlerSignedContextBoundariesAndOpsIsolation(t *testing.T) {
	ex := &fakeExchanger{tokens: map[string]*auth.User{"ok": {ID: "u1", Status: "active"}}}

	for _, path := range []string{"/v1/command", "/v1/query"} {
		for _, tc := range []struct {
			name, authHdr, query string
		}{
			{"bearer hbsc1", "Bearer hbsc1:external", ""},
			{"query hbsc1", "", "?token=hbsc1:external"},
			{"invalid token", "Bearer nope", ""},
		} {
			t.Run(path+"_"+tc.name, func(t *testing.T) {
				g := &captureGate{}
				h := gateway.NewHandler(gateway.Options{Gate: g, Exchanger: ex})
				req := httptest.NewRequest(http.MethodPost, path+tc.query, strings.NewReader(`{"pipeline":"auth.me"}`))
				if tc.authHdr != "" {
					req.Header.Set("Authorization", tc.authHdr)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnauthorized || g.called {
					t.Fatalf("status=%d called=%v body=%s, want 401 and gate not called", rec.Code, g.called, rec.Body.String())
				}
			})
		}
	}

	gMissing := &captureGate{status: botgate.RunPending}
	h := gateway.NewHandler(gateway.Options{Gate: gMissing, Exchanger: ex})
	req := httptest.NewRequest(http.MethodPost, "/v1/command", strings.NewReader(`{"pipeline":"webhook.in"}`))
	req.Header.Set("X-Hub-Signature-256", "sha256=abc")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || !gMissing.called || gMissing.lastReq.Secrets["hub_signature_256"] != "sha256=abc" {
		t.Fatalf("missing token = %d called=%v secrets=%#v", rec.Code, gMissing.called, gMissing.lastReq.Secrets)
	}

	opsRec := httptest.NewRecorder()
	h.ServeHTTP(opsRec, httptest.NewRequest(http.MethodGet, "/v1/ops/status", nil))
	if opsRec.Code != http.StatusNotFound {
		t.Fatalf("gateway must not expose /v1/ops/status, got %d", opsRec.Code)
	}

	gNil := &captureGate{}
	hNil := gateway.NewHandler(gateway.Options{Gate: gNil})
	reqNil := httptest.NewRequest(http.MethodPost, "/v1/query", strings.NewReader(`{"pipeline":"auth.me"}`))
	reqNil.Header.Set("Authorization", "Bearer ok")
	recNil := httptest.NewRecorder()
	hNil.ServeHTTP(recNil, reqNil)
	if recNil.Code != http.StatusUnauthorized || gNil.called {
		t.Fatalf("nil exchanger = %d called=%v, want 401 and gate not called", recNil.Code, gNil.called)
	}
}

func TestRESTHandlerPreservesLargeIntegerPrecision(t *testing.T) {
	for _, path := range []string{"/v1/query", "/v1/command"} {
		t.Run(path, func(t *testing.T) {
			ex := &fakeExchanger{tokens: map[string]*auth.User{"ok": {ID: "u1", Status: "active"}}}
			g := &captureGate{}
			h := gateway.NewHandler(gateway.Options{Gate: g, Exchanger: ex})
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"pipeline":"order.get","inputs":{"id":9007199254740993}}`))
			req.Header.Set("Authorization", "Bearer ok")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			gotSign, ok := ex.lastIn["id"].(json.Number)
			if !ok || gotSign.String() != "9007199254740993" {
				t.Fatalf("SignPipelineContext inputs[id] = %T(%v), want json.Number(9007199254740993)", ex.lastIn["id"], ex.lastIn["id"])
			}
			gotGate, ok := g.lastReq.Inputs["id"].(json.Number)
			if !ok || gotGate.String() != "9007199254740993" {
				t.Fatalf("gate inputs[id] = %T(%v), want json.Number(9007199254740993)", g.lastReq.Inputs["id"], g.lastReq.Inputs["id"])
			}
		})
	}

	svc, err := auth.NewService(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: []byte("rest-sign-key")})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	admin, err := svc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	g := &captureGate{}
	h := gateway.NewHandler(gateway.Options{Gate: g, Auth: svc})

	issue := func(body string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/command", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+plain)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		return g.lastReq.Secrets["token"]
	}
	tokA := issue(`{"pipeline":"order.get","inputs":{"id":9007199254740992}}`)
	tokB := issue(`{"pipeline":"order.get","inputs":{"id":9007199254740993}}`)
	if tokA == tokB {
		t.Fatal("expected distinct hbsc1 tokens for 9007199254740992 and 9007199254740993")
	}
	if _, err := svc.VerifyPipelineContext(tokA, "order.get", map[string]any{"id": int64(9007199254740992)}); err != nil {
		t.Fatalf("tokA failed self-verification: %v", err)
	}
	if _, err := svc.VerifyPipelineContext(tokA, "order.get", map[string]any{"id": int64(9007199254740993)}); err == nil {
		t.Fatal("expected tokA to fail verification against 9007199254740993")
	}
	if _, err := svc.VerifyPipelineContext(tokB, "order.get", map[string]any{"id": int64(9007199254740992)}); err == nil {
		t.Fatal("expected tokB to fail verification against 9007199254740992")
	}
}
