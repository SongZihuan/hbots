package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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

			gotToken := extractRequestToken(req)
			gotHooks := extractWebhookSecrets(req)
			if tc.wantToken == "" && tc.sig == "" && tc.sig256 == "" {
				if gotToken != "" || gotHooks != nil {
					t.Fatalf("token=%q hooks=%#v, want empty/nil", gotToken, gotHooks)
				}
				return
			}
			if gotToken != tc.wantToken {
				t.Fatalf("token = %q, want %q", gotToken, tc.wantToken)
			}
			if gotHooks["signature"] != tc.sig {
				t.Fatalf("signature = %q, want %q", gotHooks["signature"], tc.sig)
			}
			if gotHooks["hub_signature_256"] != tc.sig256 {
				t.Fatalf("hub_signature_256 = %q, want %q", gotHooks["hub_signature_256"], tc.sig256)
			}
		})
	}
}

type captureGate struct {
	called  bool
	lastReq botgate.ExecuteRequest
	err     error
}

func (g *captureGate) Command(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	g.called = true
	g.lastReq = req
	if g.err != nil {
		return nil, g.err
	}
	return &botgate.ExecuteResult{Status: botgate.RunCompleted}, nil
}

func (g *captureGate) Query(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	g.called = true
	g.lastReq = req
	if g.err != nil {
		return nil, g.err
	}
	return &botgate.ExecuteResult{Status: botgate.RunCompleted}, nil
}

type fakeExchanger struct {
	tokens map[string]string
	err    error
}

func (e fakeExchanger) ExchangeSignedContext(raw string) (string, error) {
	if e.err != nil {
		return "", e.err
	}
	if sc, ok := e.tokens[raw]; ok {
		return sc, nil
	}
	return "", errors.New("unauthorized")
}

func TestRESTHandlerExchangesBearerAndQueryTokenWithoutPlaintext(t *testing.T) {
	const signed = auth.SignedContextPrefix + `{"user_id":"u1","username":"alice","roles":["admin"],"status":"active","expires_at":"2027-01-01T00:00:00Z","signature":"sig"}`
	ex := fakeExchanger{tokens: map[string]string{"secret-1": signed}}
	for _, tc := range []struct {
		name string
		path string
		hdr  string
		body string
	}{
		{"query Bearer", "/v1/query", "Bearer secret-1", `{"pipeline":"auth.me"}`},
		{"query lowercase bearer", "/v1/query", "bearer secret-1", `{"pipeline":"auth.me"}`},
		{"command BEARER", "/v1/command", "BEARER secret-1", `{"pipeline":"admin.action"}`},
		{"query param token", "/v1/query?token=secret-1", "", `{"pipeline":"auth.me"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &captureGate{}
			h := newRESTHandler(g, ex)
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			if tc.hdr != "" {
				req.Header.Set("Authorization", tc.hdr)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			for k, v := range g.lastReq.Secrets {
				if strings.Contains(v, "secret-1") {
					t.Fatalf("plaintext token leaked into ExecuteRequest.Secrets[%q]: %q", k, v)
				}
			}
			if got := g.lastReq.Secrets[auth.SignedContextSecretKey]; got != signed {
				t.Fatalf("signed_context = %q, want %q", got, signed)
			}
			if got := g.lastReq.Secrets["token"]; got != signed {
				t.Fatalf("token = %q, want signed context %q", got, signed)
			}
		})
	}

	// Invalid token returns 401 before calling Gate.
	gBad := &captureGate{}
	hBad := newRESTHandler(gBad, ex)
	badReq := httptest.NewRequest(http.MethodPost, "/v1/query", strings.NewReader(`{"pipeline":"auth.me"}`))
	badReq.Header.Set("Authorization", "Bearer nope")
	badRec := httptest.NewRecorder()
	hBad.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized || gBad.called {
		t.Fatalf("invalid token: code=%d called=%v body=%s", badRec.Code, gBad.called, badRec.Body.String())
	}

	// Missing exchanger or ErrSigningKeyRequired fails closed with 503.
	for _, tc := range []struct {
		name string
		ex   TokenExchanger
	}{
		{"nil exchanger", nil},
		{"missing sign key", fakeExchanger{err: auth.ErrSigningKeyRequired}},
	} {
		g := &captureGate{}
		h := newRESTHandler(g, tc.ex)
		req := httptest.NewRequest(http.MethodPost, "/v1/command", strings.NewReader(`{"pipeline":"admin.action"}`))
		req.Header.Set("Authorization", "Bearer secret-1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || g.called {
			t.Fatalf("%s: code=%d called=%v body=%s", tc.name, rec.Code, g.called, rec.Body.String())
		}
	}

	// Guard error status semantics: invalid/expired signed context -> 401, role denied -> 403.
	for _, tc := range []struct {
		err  error
		want int
	}{
		{fmt.Errorf("%w: stage %q: invalid signed context", botgate.ErrGuardDenied, "guard"), http.StatusUnauthorized},
		{fmt.Errorf("%w: stage %q: signed context expired", botgate.ErrGuardDenied, "guard"), http.StatusUnauthorized},
		{fmt.Errorf("%w: stage %q: identity %q lacks role %q", botgate.ErrGuardDenied, "guard", "u1", "admin"), http.StatusForbidden},
	} {
		g := &captureGate{err: tc.err}
		h := newRESTHandler(g, ex)
		req := httptest.NewRequest(http.MethodPost, "/v1/command", strings.NewReader(`{"pipeline":"admin.action"}`))
		req.Header.Set("Authorization", "Bearer secret-1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("err=%v status=%d, want %d", tc.err, rec.Code, tc.want)
		}
	}
}
