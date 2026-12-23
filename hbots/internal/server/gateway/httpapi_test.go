package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	lastReq botgate.ExecuteRequest
}

func (g *captureGate) Command(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	g.lastReq = req
	return &botgate.ExecuteResult{Status: botgate.RunCompleted}, nil
}

func (g *captureGate) Query(_ context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error) {
	g.lastReq = req
	return &botgate.ExecuteResult{Status: botgate.RunCompleted}, nil
}

func TestRESTHandlerForwardsCaseInsensitiveBearerToken(t *testing.T) {
	for _, hdr := range []string{"Bearer secret-1", "bearer secret-1", "BEARER secret-1"} {
		g := &captureGate{}
		h := newRESTHandler(g)
		req := httptest.NewRequest(http.MethodPost, "/v1/query", strings.NewReader(`{"pipeline":"auth.me"}`))
		req.Header.Set("Authorization", hdr)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: status = %d, body = %s", hdr, rec.Code, rec.Body.String())
		}
		if got := g.lastReq.Secrets["token"]; got != "secret-1" {
			t.Fatalf("%q: forwarded token = %q, want %q", hdr, got, "secret-1")
		}
	}
}
