package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
)

func TestExtractSecretsBearerScheme(t *testing.T) {
	tests := []struct {
		name      string
		authHdr   string
		query     string
		sig       string
		sig256    string
		wantToken string
	}{
		{
			name:      "standard Bearer",
			authHdr:   "Bearer tok-123",
			wantToken: "tok-123",
		},
		{
			name:      "lowercase bearer",
			authHdr:   "bearer tok-lower",
			wantToken: "tok-lower",
		},
		{
			name:      "uppercase BEARER",
			authHdr:   "BEARER tok-upper",
			wantToken: "tok-upper",
		},
		{
			name:      "mixed case with extra spaces",
			authHdr:   "  BeArEr   tok-mixed  ",
			wantToken: "tok-mixed",
		},
		{
			name:      "tab separator",
			authHdr:   "bearer\ttok-tab",
			wantToken: "tok-tab",
		},
		{
			name:      "scheme only without token",
			authHdr:   "Bearer",
			wantToken: "",
		},
		{
			name:      "lowercase scheme with trailing spaces only",
			authHdr:   "bearer   ",
			wantToken: "",
		},
		{
			name:      "empty bearer falls back to query token",
			authHdr:   "BEARER   ",
			query:     "?token=query-tok",
			wantToken: "query-tok",
		},
		{
			name:      "missing whitespace after Bearer does not strip prefix",
			authHdr:   "Bearertok-nospace",
			wantToken: "Bearertok-nospace",
		},
		{
			name:      "missing whitespace after lowercase bearer does not strip prefix",
			authHdr:   "bearertok-nospace",
			wantToken: "bearertok-nospace",
		},
		{
			name:      "raw token without scheme",
			authHdr:   "raw-tok",
			wantToken: "raw-tok",
		},
		{
			name:      "query token fallback when header absent",
			query:     "?token=from-query",
			wantToken: "from-query",
		},
		{
			name:      "empty header and query",
			wantToken: "",
		},
		{
			name:      "lowercase bearer with signature headers",
			authHdr:   "bearer tok-sig",
			sig:       "sha1=abc",
			sig256:    "sha256=def",
			wantToken: "tok-sig",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/query"+tc.query, nil)
			if tc.authHdr != "" {
				req.Header.Set("Authorization", tc.authHdr)
			}
			if tc.sig != "" {
				req.Header.Set("X-Signature", tc.sig)
			}
			if tc.sig256 != "" {
				req.Header.Set("X-Hub-Signature-256", tc.sig256)
			}

			got := extractSecrets(req)
			if tc.wantToken == "" && tc.sig == "" && tc.sig256 == "" {
				if got != nil {
					t.Fatalf("extractSecrets = %#v, want nil", got)
				}
				return
			}
			if got["token"] != tc.wantToken {
				t.Fatalf("token = %q, want %q", got["token"], tc.wantToken)
			}
			if got["signature"] != tc.sig {
				t.Fatalf("signature = %q, want %q", got["signature"], tc.sig)
			}
			if got["hub_signature_256"] != tc.sig256 {
				t.Fatalf("hub_signature_256 = %q, want %q", got["hub_signature_256"], tc.sig256)
			}
		})
	}
}

type captureGate struct {
	called  bool
	lastReq botgate.ExecuteRequest
}

func (g *captureGate) Command(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	g.called = true
	g.lastReq = req
	return &botgate.ExecuteResult{Status: botgate.RunCompleted}, nil
}

func (g *captureGate) Query(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	g.called = true
	g.lastReq = req
	return &botgate.ExecuteResult{Status: botgate.RunCompleted}, nil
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

func TestRESTHandlerForwardsCaseInsensitiveBearerToken(t *testing.T) {
	ex := &fakeExchanger{tokens: map[string]*auth.User{"secret-1": {ID: "u1", Status: "active"}}}
	for _, hdr := range []string{"Bearer secret-1", "bearer secret-1", "BEARER secret-1"} {
		g := &captureGate{}
		h := newRESTHandler(g, ex, "")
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

func TestRESTHandlerSignedContextBoundaries(t *testing.T) {
	ex := &fakeExchanger{tokens: map[string]*auth.User{"ok": {ID: "u1", Status: "active"}}}

	// Rejects external hbsc1: and invalid token on both /v1/command and /v1/query without invoking gate.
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
				h := newRESTHandler(g, ex, "")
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

	// Missing token preserves existing forwarding behavior and signature headers.
	gMissing := &captureGate{}
	h := newRESTHandler(gMissing, ex, "")
	req := httptest.NewRequest(http.MethodPost, "/v1/command", strings.NewReader(`{"pipeline":"webhook.in"}`))
	req.Header.Set("X-Hub-Signature-256", "sha256=abc")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !gMissing.called || gMissing.lastReq.Secrets["hub_signature_256"] != "sha256=abc" {
		t.Fatalf("missing token = %d called=%v secrets=%#v", rec.Code, gMissing.called, gMissing.lastReq.Secrets)
	}

	// Nil exchanger fails closed when token is provided.
	gNil := &captureGate{}
	hNil := newRESTHandler(gNil, nil, "")
	reqNil := httptest.NewRequest(http.MethodPost, "/v1/query", strings.NewReader(`{"pipeline":"auth.me"}`))
	reqNil.Header.Set("Authorization", "Bearer ok")
	recNil := httptest.NewRecorder()
	hNil.ServeHTTP(recNil, reqNil)
	if recNil.Code != http.StatusUnauthorized || gNil.called {
		t.Fatalf("nil exchanger = %d called=%v, want 401 and gate not called", recNil.Code, gNil.called)
	}
}

func TestRESTHandlerPreservesLargeIntegerPrecision(t *testing.T) {
	// Verify UseNumber() preserves json.Number on both /v1/query and /v1/command.
	for _, path := range []string{"/v1/query", "/v1/command"} {
		t.Run(path, func(t *testing.T) {
			ex := &fakeExchanger{tokens: map[string]*auth.User{"ok": {ID: "u1", Status: "active"}}}
			g := &captureGate{}
			h := newRESTHandler(g, ex, "")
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

	// Verify real auth.Service signs distinct non-interchangeable tokens for 2^53 and 2^53+1.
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
	h := newRESTHandler(g, svc, "")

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
