package opsapi_test

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
	"github.com/SongZihuan/hbots/notify"
)

func setupOpsWebhookHarness(t *testing.T, withKey bool) (http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	signKey := make([]byte, 32)
	if _, err := rand.Read(signKey); err != nil {
		t.Fatal(err)
	}
	authSvc, err := auth.NewService(auth.Config{DBPath: filepath.Join(dir, "auth.db"), SignKey: signKey})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authSvc.Close() })
	admin, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := authSvc.IssueToken(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg := notify.Config{
		DBPath:                      filepath.Join(dir, "notify.db"),
		WebhookMaxRetries:           0,
		WebhookRetryInitialInterval: time.Millisecond,
	}
	if withKey {
		cfg.WebhookKey = make([]byte, 32)
		if _, err := rand.Read(cfg.WebhookKey); err != nil {
			t.Fatal(err)
		}
	}
	notifySvc, err := notify.NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = notifySvc.Close() })
	handler := opsapi.NewHandler(opsapi.Options{Auth: authSvc, Notify: notifySvc, Version: "test", Addr: "127.0.0.1:0", StartedAt: time.Now().UTC()})
	return handler, token
}

func doOpsHandlerReq(t *testing.T, h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestOpsWebhooksLifecycleAndSecurity(t *testing.T) {
	handler, token := setupOpsWebhookHarness(t, true)
	secretVal := "whsec_" + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	hdrVal := "super-secret-header-token-value"

	var mu sync.Mutex
	var gotPath, gotAuth, gotSig, gotPayload string
	statusToReturn := http.StatusOK
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("X-Custom-Auth")
		gotSig = r.Header.Get("webhook-signature")
		gotPayload = string(raw)
		st := statusToReturn
		mu.Unlock()
		w.WriteHeader(st)
	}))
	t.Cleanup(receiver.Close)

	// Empty list returns [] not null.
	listRec := doOpsHandlerReq(t, handler, http.MethodGet, "/v1/ops/webhooks", token, "")
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"webhooks":[]`) {
		t.Fatalf("empty list = %d %s", listRec.Code, listRec.Body.String())
	}

	// Create without id -> auto hex ID, default enabled=true, redacted response.
	createBody, _ := json.Marshal(map[string]any{
		"target":  "user:bot-1",
		"url":     receiver.URL + "/v1",
		"secret":  secretVal,
		"headers": map[string]string{"X-Custom-Auth": hdrVal, "X-Env": "staging"},
	})
	createRec := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks", token, string(createBody))
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", createRec.Code, createRec.Body.String())
	}
	if strings.Contains(createRec.Body.String(), secretVal) || strings.Contains(createRec.Body.String(), hdrVal) {
		t.Fatalf("create response leaked secret/header value: %s", createRec.Body.String())
	}
	var created commonopsapi.Webhook
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if len(created.ID) != 32 {
		t.Fatalf("auto id len = %d (%q), want 32", len(created.ID), created.ID)
	}
	if _, err := hex.DecodeString(created.ID); err != nil {
		t.Fatalf("auto id not hex: %q", created.ID)
	}
	if !created.Enabled || !created.HasSecret || strings.Join(created.HeaderNames, ",") != "X-Custom-Auth,X-Env" {
		t.Fatalf("unexpected created dto: %+v", created)
	}

	// List returns redacted info.
	listRec = doOpsHandlerReq(t, handler, http.MethodGet, "/v1/ops/webhooks", token, "")
	if listRec.Code != http.StatusOK || strings.Contains(listRec.Body.String(), secretVal) || strings.Contains(listRec.Body.String(), hdrVal) {
		t.Fatalf("list leaked or failed = %d %s", listRec.Code, listRec.Body.String())
	}

	// Test delivery succeeds with headers and signature.
	testRec := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks/"+created.ID+"/test", token, "")
	if testRec.Code != http.StatusOK || !strings.Contains(testRec.Body.String(), `"ok":true`) {
		t.Fatalf("test = %d %s", testRec.Code, testRec.Body.String())
	}
	mu.Lock()
	if gotPath != "/v1" || gotAuth != hdrVal || gotSig == "" || !strings.Contains(gotPayload, "webhook.test") {
		t.Fatalf("delivery mismatch path=%q auth=%q sig=%q payload=%q", gotPath, gotAuth, gotSig, gotPayload)
	}
	mu.Unlock()

	// Disable via PUT.
	putRec := doOpsHandlerReq(t, handler, http.MethodPut, "/v1/ops/webhooks/"+created.ID, token, `{"enabled":false}`)
	if putRec.Code != http.StatusOK {
		t.Fatalf("put disable = %d %s", putRec.Code, putRec.Body.String())
	}
	var updated commonopsapi.Webhook
	if err := json.Unmarshal(putRec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Enabled || !updated.HasSecret || strings.Join(updated.HeaderNames, ",") != "X-Custom-Auth,X-Env" {
		t.Fatalf("put disable lost fields: %+v", updated)
	}

	// Update URL via POST omitting enabled, headers, secret -> all preserved.
	updBody, _ := json.Marshal(map[string]any{"id": created.ID, "url": receiver.URL + "/v2"})
	updRec := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks", token, string(updBody))
	if updRec.Code != http.StatusOK {
		t.Fatalf("post update = %d %s", updRec.Code, updRec.Body.String())
	}
	if err := json.Unmarshal(updRec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Enabled || !updated.HasSecret || updated.URL != receiver.URL+"/v2" || strings.Join(updated.HeaderNames, ",") != "X-Custom-Auth,X-Env" {
		t.Fatalf("post update did not preserve fields: %+v", updated)
	}
	mu.Lock()
	gotPath, gotAuth, gotSig = "", "", ""
	mu.Unlock()
	if rec := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks/"+created.ID+"/test", token, ""); rec.Code != http.StatusOK {
		t.Fatalf("test v2 = %d %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	if gotPath != "/v2" || gotAuth != hdrVal || gotSig == "" {
		t.Fatalf("v2 delivery lost secret/headers: path=%q auth=%q sig=%q", gotPath, gotAuth, gotSig)
	}
	mu.Unlock()

	// Clear secret and verify HasSecret becomes false.
	clrRec := doOpsHandlerReq(t, handler, http.MethodPut, "/v1/ops/webhooks/"+created.ID, token, `{"clear_secret":true}`)
	if clrRec.Code != http.StatusOK {
		t.Fatalf("clear secret = %d %s", clrRec.Code, clrRec.Body.String())
	}
	if err := json.Unmarshal(clrRec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.HasSecret {
		t.Fatalf("expected secret cleared: %+v", updated)
	}

	// Test delivery failure returns 502 with neutral message.
	mu.Lock()
	statusToReturn = http.StatusInternalServerError
	mu.Unlock()
	failRec := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks/"+created.ID+"/test", token, "")
	if failRec.Code != http.StatusBadGateway || !strings.Contains(failRec.Body.String(), "webhook status 500") {
		t.Fatalf("test 500 = %d %s", failRec.Code, failRec.Body.String())
	}
	if strings.Contains(failRec.Body.String(), secretVal) || strings.Contains(failRec.Body.String(), hdrVal) {
		t.Fatalf("test failure leaked sensitive data: %s", failRec.Body.String())
	}

	// Delete twice -> 200 then 404; test missing -> 404.
	delRec := doOpsHandlerReq(t, handler, http.MethodDelete, "/v1/ops/webhooks/"+created.ID, token, "")
	if delRec.Code != http.StatusOK || !strings.Contains(delRec.Body.String(), `"deleted":true`) {
		t.Fatalf("delete = %d %s", delRec.Code, delRec.Body.String())
	}
	if rec := doOpsHandlerReq(t, handler, http.MethodDelete, "/v1/ops/webhooks/"+created.ID, token, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete = %d, want 404", rec.Code)
	}
	if rec := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks/"+created.ID+"/test", token, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("test missing = %d, want 404", rec.Code)
	}
}

func TestOpsWebhooksPlaceholderAndTelegramRedacted(t *testing.T) {
	handler, token := setupOpsWebhookHarness(t, true)
	secret := "tg-bot-token-OPS-SECRET"
	create := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks", token,
		`{"id":"tg1","target":"*","url":"https://example.com/bot{secret}/sendMessage","secret":"`+secret+`","format":"telegram","telegram_chat_id":"42","telegram_keyboard":[[{"text":"OK","callback_data":"1"}]]}`)
	if create.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", create.Code, create.Body.String())
	}
	if strings.Contains(create.Body.String(), secret) || !strings.Contains(create.Body.String(), "{secret}") || !strings.Contains(create.Body.String(), `"format":"telegram"`) {
		t.Fatalf("create leaked or missing fields: %s", create.Body.String())
	}
	list := doOpsHandlerReq(t, handler, http.MethodGet, "/v1/ops/webhooks", token, "")
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), secret) || !strings.Contains(list.Body.String(), "{secret}") {
		t.Fatalf("list = %d %s", list.Code, list.Body.String())
	}
	missing := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks", token,
		`{"target":"*","url":"https://example.com/bot{secret}/send"}`)
	if missing.Code != http.StatusBadRequest || strings.Contains(missing.Body.String(), secret) {
		t.Fatalf("missing secret = %d %s", missing.Code, missing.Body.String())
	}
}

func TestOpsWebhooksValidationAndKeyRequired(t *testing.T) {
	handler, token := setupOpsWebhookHarness(t, true)
	badSecret := "not-a-valid-whsec-value-xyz"
	hdrVal := "sensitive-header-value-abc"

	cases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"bad json", http.MethodPost, "/v1/ops/webhooks", `{bad`},
		{"bad target", http.MethodPost, "/v1/ops/webhooks", `{"target":"alice","url":"https://example.com"}`},
		{"bad url", http.MethodPost, "/v1/ops/webhooks", `{"target":"*","url":"ftp://example.com"}`},
		{"bad secret", http.MethodPost, "/v1/ops/webhooks", `{"target":"*","url":"https://example.com","secret":"` + badSecret + `"}`},
		{"secret and clear", http.MethodPost, "/v1/ops/webhooks", `{"target":"*","url":"https://example.com","secret":"` + badSecret + `","clear_secret":true}`},
		{"empty header key", http.MethodPost, "/v1/ops/webhooks", `{"target":"*","url":"https://example.com","headers":{"  ":"` + hdrVal + `"}}`},
		{"path body mismatch", http.MethodPut, "/v1/ops/webhooks/id-a", `{"id":"id-b","target":"*","url":"https://example.com"}`},
	}
	for _, tc := range cases {
		rec := doOpsHandlerReq(t, handler, tc.method, tc.path, token, tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d %s, want 400", tc.name, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), badSecret) || strings.Contains(rec.Body.String(), hdrVal) {
			t.Errorf("%s: error leaked input: %s", tc.name, rec.Body.String())
		}
	}
	for _, invalidSecret := range []string{badSecret, "Bearer static-token", "whsec_"} {
		rec := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks", token,
			`{"target":"*","url":"https://example.com","secret":"`+invalidSecret+`"}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid secret %q: got %d %s, want 400", invalidSecret, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		for _, want := range []string{"Standard Webhooks", "whsec_", "base64", "--header"} {
			if !strings.Contains(body, want) {
				t.Errorf("invalid secret %q: error %q missing %q", invalidSecret, body, want)
			}
		}
		if invalidSecret != "whsec_" && strings.Contains(body, invalidSecret) {
			t.Errorf("invalid secret %q: error leaked input: %s", invalidSecret, body)
		}
	}
	listRec := doOpsHandlerReq(t, handler, http.MethodGet, "/v1/ops/webhooks", token, "")
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"webhooks":[]`) {
		t.Fatalf("invalid secret saved webhook: %d %s", listRec.Code, listRec.Body.String())
	}

	// Keyless notify service returns 400 for ErrWebhookKeyRequired (secret or non-empty headers).
	noKeyHandler, noKeyToken := setupOpsWebhookHarness(t, false)
	validSecret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	rec := doOpsHandlerReq(t, noKeyHandler, http.MethodPost, "/v1/ops/webhooks", noKeyToken,
		`{"target":"*","url":"https://example.com","secret":"`+validSecret+`"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "encryption key") {
		t.Fatalf("key required (secret) = %d %s, want 400", rec.Code, rec.Body.String())
	}
	rec = doOpsHandlerReq(t, noKeyHandler, http.MethodPost, "/v1/ops/webhooks", noKeyToken,
		`{"target":"*","url":"https://example.com","headers":{"Authorization":"Bearer static"}}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "encryption key") {
		t.Fatalf("key required (headers) = %d %s, want 400", rec.Code, rec.Body.String())
	}
	rec = doOpsHandlerReq(t, noKeyHandler, http.MethodPost, "/v1/ops/webhooks", noKeyToken,
		`{"target":"*","url":"https://example.com","headers":{}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("empty headers without key = %d %s, want 201", rec.Code, rec.Body.String())
	}

	// Nil notify service returns 503.
	dir := t.TempDir()
	signKey := make([]byte, 32)
	_, _ = rand.Read(signKey)
	authSvc, err := auth.NewService(auth.Config{DBPath: filepath.Join(dir, "auth.db"), SignKey: signKey})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authSvc.Close() })
	adm, err := authSvc.InitFirstAdmin("admin")
	if err != nil {
		t.Fatal(err)
	}
	admTok, _, err := authSvc.IssueToken(adm.ID)
	if err != nil {
		t.Fatal(err)
	}
	nilNotify := opsapi.NewHandler(opsapi.Options{Auth: authSvc, Version: "test", Addr: "127.0.0.1:0", StartedAt: time.Now().UTC()})
	rec503 := doOpsHandlerReq(t, nilNotify, http.MethodGet, "/v1/ops/webhooks", admTok, "")
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil notify = %d %s, want 503", rec503.Code, rec503.Body.String())
	}
}

func TestOpsWebhooksPUTMissingReturns404AndPOSTExplicitID(t *testing.T) {
	handler, token := setupOpsWebhookHarness(t, true)

	// PUT on non-existent id returns 404 for both full and partial bodies without creating anything.
	for _, tc := range []struct{ id, body string }{
		{"missing-full", `{"target":"*","url":"https://example.com"}`},
		{"missing-partial", `{"enabled":false}`},
	} {
		rec := doOpsHandlerReq(t, handler, http.MethodPut, "/v1/ops/webhooks/"+tc.id, token, tc.body)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "webhook not found") {
			t.Fatalf("PUT %s = %d %s, want 404 webhook not found", tc.id, rec.Code, rec.Body.String())
		}
	}
	listRec := doOpsHandlerReq(t, handler, http.MethodGet, "/v1/ops/webhooks", token, "")
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"webhooks":[]`) {
		t.Fatalf("list after missing PUTs = %d %s", listRec.Code, listRec.Body.String())
	}

	// POST with explicit new id creates (201, enabled=true); subsequent POST updates (200) and keeps omitted fields.
	createRec := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks", token,
		`{"id":"explicit-1","target":"user:bot-1","url":"https://example.com/v1","headers":{"X-Env":"prod"}}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST explicit create = %d %s, want 201", createRec.Code, createRec.Body.String())
	}
	var dto commonopsapi.Webhook
	if err := json.Unmarshal(createRec.Body.Bytes(), &dto); err != nil {
		t.Fatal(err)
	}
	if dto.ID != "explicit-1" || !dto.Enabled || strings.Join(dto.HeaderNames, ",") != "X-Env" {
		t.Fatalf("unexpected explicit create dto: %+v", dto)
	}

	updRec := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks", token, `{"id":"explicit-1","enabled":false}`)
	if updRec.Code != http.StatusOK {
		t.Fatalf("POST explicit update = %d %s, want 200", updRec.Code, updRec.Body.String())
	}
	if err := json.Unmarshal(updRec.Body.Bytes(), &dto); err != nil {
		t.Fatal(err)
	}
	if dto.Enabled || dto.Target != "user:bot-1" || dto.URL != "https://example.com/v1" || strings.Join(dto.HeaderNames, ",") != "X-Env" {
		t.Fatalf("POST explicit update lost fields: %+v", dto)
	}
}

func TestOpsWebhooksConcurrentUpdatesPreserveFields(t *testing.T) {
	handler, token := setupOpsWebhookHarness(t, true)

	for i := range 15 {
		id := "race-" + string(rune('a'+i))
		createBody, _ := json.Marshal(map[string]any{
			"id": id, "target": "user:orig", "url": "https://example.com/orig",
			"headers": map[string]string{"X-Keep": "v"},
		})
		if rec := doOpsHandlerReq(t, handler, http.MethodPost, "/v1/ops/webhooks", token, string(createBody)); rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", id, rec.Code, rec.Body.String())
		}

		start := make(chan struct{})
		codes := make(chan int, 3)
		reqs := []struct{ method, path, body string }{
			{http.MethodPut, "/v1/ops/webhooks/" + id, `{"enabled":false}`},
			{http.MethodPut, "/v1/ops/webhooks/" + id, `{"url":"https://example.com/new"}`},
			{http.MethodPost, "/v1/ops/webhooks", `{"id":"` + id + `","target":"role:new"}`},
		}
		var wg sync.WaitGroup
		for _, r := range reqs {
			wg.Add(1)
			go func(r struct{ method, path, body string }) {
				defer wg.Done()
				<-start
				codes <- doOpsHandlerReq(t, handler, r.method, r.path, token, r.body).Code
			}(r)
		}
		close(start)
		wg.Wait()
		close(codes)
		for code := range codes {
			if code != http.StatusOK {
				t.Fatalf("round %d concurrent update status = %d, want 200", i, code)
			}
		}

		listRec := doOpsHandlerReq(t, handler, http.MethodGet, "/v1/ops/webhooks", token, "")
		var list struct {
			Webhooks []commonopsapi.Webhook `json:"webhooks"`
		}
		if err := json.Unmarshal(listRec.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		var found *commonopsapi.Webhook
		for idx := range list.Webhooks {
			if list.Webhooks[idx].ID == id {
				found = &list.Webhooks[idx]
				break
			}
		}
		if found == nil {
			t.Fatalf("round %d missing webhook %s", i, id)
		}
		if found.Enabled || found.Target != "role:new" || found.URL != "https://example.com/new" || strings.Join(found.HeaderNames, ",") != "X-Keep" {
			t.Fatalf("round %d lost concurrent field: %+v", i, *found)
		}
	}
}
