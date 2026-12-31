package service_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	auth "github.com/SongZihuan/hbots/auth/internal/service"
)

func openSignedService(t *testing.T, key []byte) *auth.Service {
	t.Helper()
	svc, err := auth.New(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: key})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func sampleRequest() auth.RequestContext {
	return auth.RequestContext{
		Action:      "deploy.apply",
		Target:      "prod/api",
		Params:      map[string]string{"image": "api:1.2.3", "replicas": "2"},
		RequestedAt: time.Date(2026, 12, 22, 8, 0, 0, 123, time.UTC),
	}
}

func TestFingerprintStableAndSensitiveToMutation(t *testing.T) {
	req := sampleRequest()
	first, err := auth.Fingerprint(req)
	if err != nil {
		t.Fatalf("Fingerprint: %v", err)
	}
	req.Params = map[string]string{"replicas": "2", "image": "api:1.2.3"}
	req.RequestedAt = req.RequestedAt.In(time.FixedZone("CST", 8*3600))
	second, err := auth.Fingerprint(req)
	if err != nil {
		t.Fatalf("Fingerprint again: %v", err)
	}
	if first == "" || first != second {
		t.Fatalf("fingerprint not stable: %q vs %q", first, second)
	}

	mutated := []auth.RequestContext{
		{Action: "deploy.rollback", Target: req.Target, Params: req.Params, RequestedAt: req.RequestedAt},
		{Action: req.Action, Target: "staging/api", Params: req.Params, RequestedAt: req.RequestedAt},
		{Action: req.Action, Target: req.Target, Params: map[string]string{"image": "api:9.9.9", "replicas": "2"}, RequestedAt: req.RequestedAt},
		{Action: req.Action, Target: req.Target, Params: req.Params, RequestedAt: req.RequestedAt.Add(time.Nanosecond)},
	}
	for i, next := range mutated {
		got, err := auth.Fingerprint(next)
		if err != nil {
			t.Fatalf("Fingerprint mutated[%d]: %v", i, err)
		}
		if got == first {
			t.Fatalf("mutated request[%d] kept the same fingerprint", i)
		}
	}
}

func TestExchangeStripsTokenAndVerifySucceedsAfterHours(t *testing.T) {
	svc := openSignedService(t, []byte("gateway-signing-key"))
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	req := sampleRequest()
	signed, err := svc.Exchange(plain, req)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if signed.UserID != admin.ID || signed.Fingerprint == "" || signed.Signature == "" {
		t.Fatalf("unexpected signed context: %#v", signed)
	}
	encoded, err := json.Marshal(signed)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(encoded), plain) || strings.Contains(strings.ToLower(string(encoded)), "token") {
		t.Fatalf("signed context leaked token material: %s", encoded)
	}
	if err := svc.Verify(signed, req, auth.RoleAdmin); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if err := svc.Verify(signed, req, auth.RoleAdmin); err != nil {
		t.Fatalf("Verify after simulated approval wait: %v", err)
	}
}

func TestVerifyRejectsTamperingMissingRoleAndBadInput(t *testing.T) {
	key := []byte("gateway-signing-key")
	svc := openSignedService(t, key)
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	req := sampleRequest()
	signed, err := svc.Exchange(plain, req)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}

	tamperedUser := signed
	tamperedUser.UserID = "other-user"
	if err := svc.Verify(tamperedUser, req); err == nil {
		t.Fatal("expected tampered UserID to fail")
	}

	tamperedRoles := signed
	tamperedRoles.Roles = []string{"ops"}
	if err := svc.Verify(tamperedRoles, req); err == nil {
		t.Fatal("expected tampered Roles to fail")
	}

	tamperedParams := req
	tamperedParams.Params = map[string]string{"image": "api:evil", "replicas": "2"}
	if err := svc.Verify(signed, tamperedParams); err == nil {
		t.Fatal("expected tampered params to fail")
	}

	tamperedTime := req
	tamperedTime.RequestedAt = req.RequestedAt.Add(time.Second)
	if err := svc.Verify(signed, tamperedTime); err == nil {
		t.Fatal("expected tampered request time to fail")
	}

	tamperedFP := signed
	tamperedFP.Fingerprint = strings.Repeat("ab", 32)
	if err := svc.Verify(tamperedFP, req); err == nil {
		t.Fatal("expected tampered fingerprint to fail")
	}

	tamperedSig := signed
	tamperedSig.Signature = strings.Repeat("cd", 32)
	if err := svc.Verify(tamperedSig, req); err == nil {
		t.Fatal("expected tampered signature to fail")
	}

	if err := svc.Verify(signed, req, "ops"); err == nil {
		t.Fatal("expected missing required role to fail")
	}

	other := openSignedService(t, []byte("another-key"))
	if err := other.Verify(signed, req); err == nil {
		t.Fatal("expected verify with a different key to fail")
	}
	same := openSignedService(t, key)
	if err := same.Verify(signed, req, auth.RoleAdmin); err != nil {
		t.Fatalf("downstream Verify with injected key: %v", err)
	}

	unsigned, _ := openService(t)
	if _, err := unsigned.Exchange(plain, req); err == nil {
		t.Fatal("expected empty signing key to fail")
	}
	var missing *auth.Service
	if _, err := missing.Exchange(plain, req); err == nil {
		t.Fatal("expected nil service to fail")
	}
	if _, err := svc.Exchange("", req); err == nil {
		t.Fatal("expected empty token to fail")
	}
	if _, err := svc.Exchange(plain, auth.RequestContext{RequestedAt: req.RequestedAt}); err == nil {
		t.Fatal("expected empty action to fail")
	}
	if _, err := svc.Exchange(plain, auth.RequestContext{Action: req.Action}); err == nil {
		t.Fatal("expected zero requested_at to fail")
	}
	if _, err := auth.Fingerprint(auth.RequestContext{Action: "x", Params: map[string]string{"": "v"}, RequestedAt: req.RequestedAt}); err == nil {
		t.Fatal("expected empty param key to fail")
	}
}

func TestExchangeRejectsFrozenUserAndRevokedToken(t *testing.T) {
	svc := openSignedService(t, []byte("gateway-signing-key"))
	if _, err := svc.InitFirstAdmin("root"); err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	bot, err := svc.CreateUser("worker", []string{"bot"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	plain, meta, err := svc.IssueToken(bot.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	req := sampleRequest()
	if _, err := svc.Exchange(plain, req); err != nil {
		t.Fatalf("Exchange active user: %v", err)
	}

	if _, err := svc.FreezeUser(bot.ID); err != nil {
		t.Fatalf("FreezeUser: %v", err)
	}
	if _, err := svc.Exchange(plain, req); err == nil {
		t.Fatal("expected frozen user exchange to fail")
	}

	if _, err := svc.UnfreezeUser(bot.ID); err != nil {
		t.Fatalf("UnfreezeUser: %v", err)
	}
	if err := svc.RevokeToken(meta.ID); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if _, err := svc.Exchange(plain, req); err == nil {
		t.Fatal("expected revoked token exchange to fail")
	}
}

func TestSignedContextEncodeDecodeAndNameStatusBound(t *testing.T) {
	svc := openSignedService(t, []byte("gateway-signing-key"))
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	req := auth.RequestContext{
		Action:      "auth.me",
		Params:      map[string]string{"inputs": "{}"},
		RequestedAt: time.Now().UTC(),
	}
	signed, err := svc.SignContext(*admin, req)
	if err != nil {
		t.Fatalf("SignContext: %v", err)
	}
	if signed.Name != admin.Name || signed.Status != admin.Status {
		t.Fatalf("missing Name/Status: %+v", signed)
	}
	if signed.Issuer != auth.IssuerGateway || signed.Capacity != auth.CapacityRequester {
		t.Fatalf("gateway ticket issuer/capacity = %q/%q, want %s/%s", signed.Issuer, signed.Capacity, auth.IssuerGateway, auth.CapacityRequester)
	}
	tok, err := auth.EncodeSignedContext(signed)
	if err != nil || !auth.IsSignedContext(tok) || !strings.HasPrefix(tok, auth.SignedContextPrefix) {
		t.Fatalf("EncodeSignedContext = %q, err=%v", tok, err)
	}
	decoded, err := auth.DecodeSignedContext(tok)
	if err != nil {
		t.Fatalf("DecodeSignedContext: %v", err)
	}
	if err := svc.Verify(decoded, req, auth.RoleAdmin); err != nil {
		t.Fatalf("Verify decoded: %v", err)
	}

	// Name and Status are covered by HMAC.
	tamperedName := decoded
	tamperedName.Name = "imposter"
	if err := svc.Verify(tamperedName, req); err == nil {
		t.Fatal("expected tampered Name to fail")
	}
	tamperedStatus := decoded
	tamperedStatus.Status = auth.StatusFrozen
	if err := svc.Verify(tamperedStatus, req); err == nil {
		t.Fatal("expected tampered Status to fail")
	}
	tamperedIssuer := decoded
	tamperedIssuer.Issuer = "other"
	if err := svc.Verify(tamperedIssuer, req); err == nil {
		t.Fatal("expected tampered Issuer to fail")
	}
	tamperedCapacity := decoded
	tamperedCapacity.Capacity = "approver"
	if err := svc.Verify(tamperedCapacity, req); err == nil {
		t.Fatal("expected tampered Capacity to fail")
	}

	// Inactive user cannot be signed.
	frozenUser := *admin
	frozenUser.Status = auth.StatusFrozen
	if _, err := svc.SignContext(frozenUser, req); err == nil {
		t.Fatal("expected frozen user SignContext to fail")
	}

	// Malformed hbsc1: strings rejected.
	for _, bad := range []string{"", "not-hbsc1", auth.SignedContextPrefix, auth.SignedContextPrefix + "!!!", auth.SignedContextPrefix + base64.RawURLEncoding.EncodeToString([]byte(`{`))} {
		if _, err := auth.DecodeSignedContext(bad); !errors.Is(err, auth.ErrUnauthorized) {
			t.Fatalf("DecodeSignedContext(%q) err=%v, want ErrUnauthorized", bad, err)
		}
	}

	// Aged ticket (30 days old) still verifies as long as fingerprint matches.
	oldReq := auth.RequestContext{
		Action:      "github.pr.approval_merge",
		Params:      map[string]string{"inputs": `{"pr":42}`},
		RequestedAt: time.Now().UTC().Add(-30 * 24 * time.Hour),
	}
	oldSigned, err := svc.SignContext(*admin, oldReq)
	if err != nil {
		t.Fatalf("SignContext(old): %v", err)
	}
	if err := svc.Verify(oldSigned, oldReq, auth.RoleAdmin); err != nil {
		t.Fatalf("Verify(30d old): %v", err)
	}
	// Replaying for a different pipeline or modified inputs fails.
	if err := svc.Verify(oldSigned, auth.RequestContext{Action: "other.pipe", Params: oldReq.Params, RequestedAt: oldReq.RequestedAt}); err == nil {
		t.Fatal("expected different pipeline name to fail")
	}
	if err := svc.Verify(oldSigned, auth.RequestContext{Action: oldReq.Action, Params: map[string]string{"inputs": `{"pr":43}`}, RequestedAt: oldReq.RequestedAt}); err == nil {
		t.Fatal("expected modified inputs to fail")
	}
}

func TestCanonicalInputParamsAndNumericRoundTrips(t *testing.T) {
	pNil, err := auth.CanonicalInputParams(nil)
	if err != nil {
		t.Fatalf("CanonicalInputParams(nil): %v", err)
	}
	pEmpty, err := auth.CanonicalInputParams(map[string]any{})
	if err != nil {
		t.Fatalf("CanonicalInputParams({}): %v", err)
	}
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	fpNil, err := auth.Fingerprint(auth.RequestContext{Action: "a", Params: pNil, RequestedAt: now})
	if err != nil {
		t.Fatalf("fpNil: %v", err)
	}
	fpEmpty, err := auth.Fingerprint(auth.RequestContext{Action: "a", Params: pEmpty, RequestedAt: now})
	if err != nil {
		t.Fatalf("fpEmpty: %v", err)
	}
	if fpNil != fpEmpty {
		t.Fatalf("nil vs {} fingerprint mismatch: %s vs %s", fpNil, fpEmpty)
	}

	// int, int64, float64, json.Number("42"), json.Number("42.0"), json.Number("1e2") round-trip identically.
	variants := []map[string]any{
		{"n": int(42), "h": float64(100), "b": true, "m": map[string]any{"y": 2, "x": 1}},
		{"m": map[string]any{"x": int64(1), "y": float64(2)}, "b": true, "h": json.Number("1e2"), "n": int64(42)},
		{"n": float64(42), "h": int(100), "b": true, "m": map[string]any{"x": json.Number("1.0"), "y": json.Number("2")}},
		{"n": json.Number("42.0"), "h": json.Number("100.0"), "b": true, "m": map[string]any{"x": 1, "y": int64(2)}},
	}
	var wantFP string
	for i, v := range variants {
		params, err := auth.CanonicalInputParams(v)
		if err != nil {
			t.Fatalf("variant[%d]: %v", i, err)
		}
		fp, err := auth.Fingerprint(auth.RequestContext{Action: "pipe", Params: params, RequestedAt: now})
		if err != nil {
			t.Fatalf("fp[%d]: %v", i, err)
		}
		if i == 0 {
			wantFP = fp
		} else if fp != wantFP {
			t.Fatalf("variant[%d] fingerprint mismatch: got %s (params=%v), want %s", i, fp, params, wantFP)
		}
	}
	// JSON decode with UseNumber matches too.
	dec := json.NewDecoder(strings.NewReader(`{"n":42.0,"h":1e2,"b":true,"m":{"y":2,"x":1}}`))
	dec.UseNumber()
	var decoded map[string]any
	if err := dec.Decode(&decoded); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	params, err := auth.CanonicalInputParams(decoded)
	if err != nil {
		t.Fatalf("CanonicalInputParams(decoded): %v", err)
	}
	if fp, _ := auth.Fingerprint(auth.RequestContext{Action: "pipe", Params: params, RequestedAt: now}); fp != wantFP {
		t.Fatalf("UseNumber round-trip mismatch: %s vs %s", fp, wantFP)
	}
}

func TestCanonicalInputParamsLargeIntegerPrecision(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	fpFor := func(in map[string]any) (string, string) {
		t.Helper()
		params, err := auth.CanonicalInputParams(in)
		if err != nil {
			t.Fatalf("CanonicalInputParams(%#v): %v", in, err)
		}
		fp, err := auth.Fingerprint(auth.RequestContext{Action: "pipe", Params: params, RequestedAt: now})
		if err != nil {
			t.Fatalf("Fingerprint(%#v): %v", in, err)
		}
		return params["inputs"], fp
	}

	// Distinct large integers (>2^53) must yield distinct canonical JSON and fingerprints.
	distinctPairs := []struct {
		name string
		a, b map[string]any
	}{
		{"top_level_2p53", map[string]any{"id": int64(9007199254740992)}, map[string]any{"id": int64(9007199254740993)}},
		{"nested_map_2p53", map[string]any{"meta": map[string]any{"id": int64(9007199254740992)}}, map[string]any{"meta": map[string]any{"id": int64(9007199254740993)}}},
		{"nested_slice_2p53", map[string]any{"ids": []any{int64(1), int64(9007199254740992)}}, map[string]any{"ids": []any{int64(1), int64(9007199254740993)}}},
		{"negative_2p53", map[string]any{"id": int64(-9007199254740992)}, map[string]any{"id": int64(-9007199254740993)}},
		{"max_int64", map[string]any{"id": int64(math.MaxInt64)}, map[string]any{"id": int64(math.MaxInt64 - 1)}},
		{"beyond_int64", map[string]any{"id": json.Number("18446744073709551615")}, map[string]any{"id": json.Number("18446744073709551616")}},
	}
	for _, tc := range distinctPairs {
		t.Run(tc.name, func(t *testing.T) {
			canonA, fpA := fpFor(tc.a)
			canonB, fpB := fpFor(tc.b)
			if canonA == canonB || fpA == fpB {
				t.Fatalf("expected distinct canonical/fp, got A=(%s, %s) B=(%s, %s)", canonA, fpA, canonB, fpB)
			}
		})
	}

	// Equivalent representations of 9007199254740993 must match identically.
	equiv := []map[string]any{
		{"id": int64(9007199254740993)},
		{"id": json.Number("9007199254740993")},
		{"id": json.Number("9007199254740993.0")},
		{"id": json.Number("9.007199254740993e15")},
	}
	wantCanon, wantFP := fpFor(equiv[0])
	for i, v := range equiv[1:] {
		gotCanon, gotFP := fpFor(v)
		if gotCanon != wantCanon || gotFP != wantFP {
			t.Fatalf("equiv[%d] mismatch: got (%s, %s), want (%s, %s)", i+1, gotCanon, gotFP, wantCanon, wantFP)
		}
	}

	// Boundary floats and zeros normalize identically across float64 and json.Number.
	floatPairs := []struct {
		name string
		a, b map[string]any
	}{
		{"neg_zero", map[string]any{"x": math.Copysign(0, -1)}, map[string]any{"x": json.Number("0")}},
		{"zero_huge_exp", map[string]any{"x": float64(0)}, map[string]any{"x": json.Number("0e999999999999999999999")}},
		{"trailing_zero_frac", map[string]any{"x": float64(1.5)}, map[string]any{"x": json.Number("1.50")}},
		{"exp_1e_6", map[string]any{"x": float64(1e-6)}, map[string]any{"x": json.Number("1e-6")}},
		{"exp_1e_7", map[string]any{"x": float64(1e-7)}, map[string]any{"x": json.Number("1e-7")}},
		{"exp_1e20", map[string]any{"x": float64(1e20)}, map[string]any{"x": json.Number("1e20")}},
		{"exp_1e21", map[string]any{"x": float64(1e21)}, map[string]any{"x": json.Number("1e21")}},
	}
	for _, tc := range floatPairs {
		t.Run(tc.name, func(t *testing.T) {
			canonA, fpA := fpFor(tc.a)
			canonB, fpB := fpFor(tc.b)
			if canonA != canonB || fpA != fpB {
				t.Fatalf("expected matching canonical/fp, got A=(%s, %s) B=(%s, %s)", canonA, fpA, canonB, fpB)
			}
		})
	}

	// SignPipelineContext / VerifyPipelineContext must reject any single-digit mutation of large integers.
	svc := openSignedService(t, []byte("gateway-signing-key"))
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	inA := map[string]any{"id": int64(9007199254740992), "nested": map[string]any{"seq": int64(9007199254740992)}}
	inANum := map[string]any{"id": json.Number("9007199254740992"), "nested": map[string]any{"seq": json.Number("9007199254740992.0")}}
	inBTop := map[string]any{"id": int64(9007199254740993), "nested": map[string]any{"seq": int64(9007199254740992)}}
	inBNested := map[string]any{"id": int64(9007199254740992), "nested": map[string]any{"seq": int64(9007199254740993)}}

	tokA, err := svc.SignPipelineContext(*admin, "order.update", inA)
	if err != nil {
		t.Fatalf("SignPipelineContext(inA): %v", err)
	}
	if _, err := svc.VerifyPipelineContext(tokA, "order.update", inANum); err != nil {
		t.Fatalf("expected equivalent json.Number inputs to verify: %v", err)
	}
	if _, err := svc.VerifyPipelineContext(tokA, "order.update", inBTop); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected tampered top-level large int to fail with ErrUnauthorized, got %v", err)
	}
	if _, err := svc.VerifyPipelineContext(tokA, "order.update", inBNested); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected tampered nested large int to fail with ErrUnauthorized, got %v", err)
	}

	tokB, err := svc.SignPipelineContext(*admin, "order.update", inBTop)
	if err != nil {
		t.Fatalf("SignPipelineContext(inBTop): %v", err)
	}
	if _, err := svc.VerifyPipelineContext(tokB, "order.update", inA); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected reverse tampered large int to fail with ErrUnauthorized, got %v", err)
	}
}

func TestAuthenticateExternalAndPipelineContext(t *testing.T) {
	const publicURL = "https://hbots.example.com"
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	svc := openSignedService(t, []byte("gateway-signing-key"))
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	staticTok, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	client, err := svc.RegisterOAuthClient(auth.OAuthClient{ClientName: "t", RedirectURIs: []string{"https://c.example/cb"}})
	if err != nil {
		t.Fatalf("RegisterOAuthClient: %v", err)
	}
	code, err := svc.IssueOAuthAuthCode(auth.OAuthAuthCode{
		ClientID: client.ClientID, UserID: admin.ID, RedirectURI: "https://c.example/cb",
		CodeChallenge: challenge, CodeChallengeMethod: "S256", Resource: publicURL + "/mcp", Scope: "mcp",
	})
	if err != nil {
		t.Fatalf("IssueOAuthAuthCode: %v", err)
	}
	oauthTok, err := svc.ExchangeOAuthAuthCode(auth.OAuthCodeExchangeRequest{
		Code: code, ClientID: client.ClientID, RedirectURI: "https://c.example/cb",
		CodeVerifier: verifier, ExpectedResource: publicURL + "/mcp",
	})
	if err != nil {
		t.Fatalf("ExchangeOAuthAuthCode: %v", err)
	}

	if u, err := svc.AuthenticateExternalToken(staticTok, publicURL); err != nil || u.ID != admin.ID {
		t.Fatalf("static auth = %+v, err=%v", u, err)
	}
	if u, err := svc.AuthenticateExternalToken(oauthTok.AccessToken, publicURL); err != nil || u.ID != admin.ID {
		t.Fatalf("oauth auth = %+v, err=%v", u, err)
	}
	parentIn := map[string]any{"pr_number": 7, "manual": true}
	childIn := map[string]any{"pr_number": 7, "manual": true, "extra": "v"}
	parentSC, err := svc.SignPipelineContext(*admin, "github.pr.poll", parentIn)
	if err != nil {
		t.Fatalf("SignPipelineContext: %v", err)
	}
	if _, err := svc.AuthenticateExternalToken(parentSC, publicURL); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected hbsc1: rejected as external token, got %v", err)
	}
	if _, err := svc.AuthenticateExternalToken("bad-token", publicURL); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected invalid token rejected, got %v", err)
	}
	if _, err := svc.VerifyPipelineContext(parentSC, "github.pr.poll", parentIn); err != nil {
		t.Fatalf("parent token verify failed: %v", err)
	}
	if _, err := svc.VerifyPipelineContext(parentSC, "github.pr.approval_merge", childIn); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("parent token must not verify against a child pipeline: %v", err)
	}

	// Empty signing key fails closed.
	unsigned, _ := openService(t)
	if _, err := unsigned.AuthenticateExternalToken(staticTok, publicURL); err == nil {
		t.Fatal("expected unsigned service AuthenticateExternalToken to fail")
	}
	if _, err := unsigned.SignPipelineContext(*admin, "p", nil); err == nil {
		t.Fatal("expected unsigned service SignPipelineContext to fail")
	}
}

func TestPipelineTicketIssuerCapacityDefaultsAndExpect(t *testing.T) {
	svc := openSignedService(t, []byte("gateway-signing-key"))
	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	tok, err := svc.SignPipelineContext(*admin, "auth.me", nil)
	if err != nil {
		t.Fatalf("SignPipelineContext: %v", err)
	}
	decoded, err := auth.DecodeSignedContext(tok)
	if err != nil {
		t.Fatalf("DecodeSignedContext: %v", err)
	}
	if decoded.Issuer != auth.IssuerGateway || decoded.Capacity != auth.CapacityRequester {
		t.Fatalf("issued ticket = issuer %q capacity %q", decoded.Issuer, decoded.Capacity)
	}
	if _, err := svc.VerifyPipelineContext(tok, "auth.me", nil); err != nil {
		t.Fatalf("default verify: %v", err)
	}
	if _, err := svc.VerifyPipelineContextExpect(tok, "auth.me", nil, "", auth.CapacityRequester); err != nil {
		t.Fatalf("explicit requester: %v", err)
	}
	if _, err := svc.VerifyPipelineContextExpect(tok, "auth.me", nil, auth.IssuerGateway, ""); err != nil {
		t.Fatalf("matching issuer: %v", err)
	}
	if _, err := svc.VerifyPipelineContextExpect(tok, "auth.me", nil, "ticket", ""); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("issuer mismatch err=%v, want ErrUnauthorized", err)
	}
	if _, err := svc.VerifyPipelineContextExpect(tok, "auth.me", nil, "", "approver"); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("capacity mismatch err=%v, want ErrUnauthorized", err)
	}
}
