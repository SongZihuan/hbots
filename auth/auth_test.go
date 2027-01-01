package auth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/contract"
)

func TestNewServiceAndNewPluginShareStore(t *testing.T) {
	t.Parallel()

	if err := auth.NewPlugin(nil).Register(&captureRegistrar{steps: map[string]contract.StepExecutor{}}); err == nil {
		t.Fatal("expected nil service to fail Register")
	}

	svc, err := auth.NewService(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db")})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	plain, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	p := auth.NewPlugin(svc)
	if p.Name() != "auth" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	state := &contract.StepState{Secrets: tokenSecrets{token: plain}}
	out, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "admin"}}, state)
	if err != nil || out["id"] != admin.ID {
		t.Fatalf("auth.verify = %#v, %v", out, err)
	}
	me, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, state)
	if err != nil || me["name"] != "root" {
		t.Fatalf("auth.me = %#v, %v", me, err)
	}
}

func TestNewPluginWithOAuth(t *testing.T) {
	t.Parallel()

	const publicURL = "https://hbots.example.com"
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	svc, err := auth.NewService(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db")})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	staticToken, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	alice, err := svc.CreateUser("alice", []string{"bot"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	client, err := svc.RegisterOAuthClient(auth.OAuthClient{
		ClientName:   "Test MCP",
		RedirectURIs: []string{"https://client.example.com/cb"},
	})
	if err != nil {
		t.Fatalf("RegisterOAuthClient: %v", err)
	}
	code, err := svc.IssueOAuthAuthCode(auth.OAuthAuthCode{
		ClientID:            client.ClientID,
		UserID:              alice.ID,
		RedirectURI:         "https://client.example.com/cb",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		Resource:            publicURL + "/mcp",
		Scope:               "mcp",
	})
	if err != nil {
		t.Fatalf("IssueOAuthAuthCode: %v", err)
	}
	tok, err := svc.ExchangeOAuthAuthCode(auth.OAuthCodeExchangeRequest{
		Code:             code,
		ClientID:         client.ClientID,
		RedirectURI:      "https://client.example.com/cb",
		CodeVerifier:     verifier,
		ExpectedResource: publicURL + "/mcp",
	})
	if err != nil {
		t.Fatalf("ExchangeOAuthAuthCode: %v", err)
	}

	// Plugin without WithOAuth rejects OAuth access tokens.
	plainReg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := auth.NewPlugin(svc).Register(plainReg); err != nil {
		t.Fatalf("Register plain: %v", err)
	}
	oauthState := &contract.StepState{Secrets: tokenSecrets{token: tok.AccessToken}}
	if _, err := plainReg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, oauthState); err == nil {
		t.Fatal("plugin without WithOAuth must reject OAuth access token")
	}

	// Plugin with WithOAuth accepts both static and OAuth access tokens.
	oauthReg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := auth.NewPlugin(svc, auth.WithOAuth(publicURL)).Register(oauthReg); err != nil {
		t.Fatalf("Register oauth: %v", err)
	}
	out, err := oauthReg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, &contract.StepState{Secrets: tokenSecrets{token: staticToken}})
	if err != nil || out["id"] != admin.ID {
		t.Fatalf("static auth.me = %#v, err=%v", out, err)
	}

	// Service.VerifyToken must never accept OAuth access tokens.
	if _, err := svc.VerifyToken(tok.AccessToken); err == nil {
		t.Fatal("svc.VerifyToken must reject OAuth access token")
	}

	me, err := oauthReg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, oauthState)
	if err != nil || me["id"] != alice.ID || me["name"] != "alice" || me["status"] != "active" {
		t.Fatalf("oauth auth.me = %#v, err=%v", me, err)
	}
	verified, err := oauthReg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "bot"}}, oauthState)
	if err != nil || verified["id"] != alice.ID {
		t.Fatalf("oauth auth.verify(bot) = %#v, err=%v", verified, err)
	}
	if _, err := oauthReg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "admin"}}, oauthState); err == nil {
		t.Fatal("oauth bot identity must fail admin role check")
	}

	// Plugin with mismatched publicURL rejects the token.
	wrongResReg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := auth.NewPlugin(svc, auth.WithOAuth("https://other.example.com")).Register(wrongResReg); err != nil {
		t.Fatalf("Register wrongRes: %v", err)
	}
	if _, err := wrongResReg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, oauthState); err == nil {
		t.Fatal("plugin with wrong publicURL must reject OAuth access token")
	}

	// Freezing the user immediately invalidates the OAuth access token.
	if _, err := svc.FreezeUser(alice.ID); err != nil {
		t.Fatalf("FreezeUser: %v", err)
	}
	if _, err := oauthReg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, oauthState); err == nil {
		t.Fatal("frozen user OAuth token must be rejected")
	}

	// Admin OAuth access token works on the execution-plane plugin (including role=admin),
	// while Service.VerifyToken still strictly rejects it.
	adminCode, err := svc.IssueOAuthAuthCode(auth.OAuthAuthCode{
		ClientID:            client.ClientID,
		UserID:              admin.ID,
		RedirectURI:         "https://client.example.com/cb",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		Resource:            publicURL + "/mcp",
		Scope:               "mcp",
	})
	if err != nil {
		t.Fatalf("IssueOAuthAuthCode(admin): %v", err)
	}
	adminTok, err := svc.ExchangeOAuthAuthCode(auth.OAuthCodeExchangeRequest{
		Code:             adminCode,
		ClientID:         client.ClientID,
		RedirectURI:      "https://client.example.com/cb",
		CodeVerifier:     verifier,
		ExpectedResource: publicURL + "/mcp",
	})
	if err != nil {
		t.Fatalf("ExchangeOAuthAuthCode(admin): %v", err)
	}
	if _, err := svc.VerifyToken(adminTok.AccessToken); err == nil {
		t.Fatal("svc.VerifyToken must reject admin OAuth access token")
	}
	adminOAuthState := &contract.StepState{Secrets: tokenSecrets{token: adminTok.AccessToken}}
	adminMe, err := oauthReg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, adminOAuthState)
	if err != nil || adminMe["id"] != admin.ID || adminMe["name"] != "root" {
		t.Fatalf("admin oauth auth.me = %#v, err=%v", adminMe, err)
	}
	adminVerified, err := oauthReg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "admin"}}, adminOAuthState)
	if err != nil || adminVerified["id"] != admin.ID {
		t.Fatalf("admin oauth auth.verify(admin) = %#v, err=%v", adminVerified, err)
	}
	if _, err := oauthReg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"role": "admin", "capacity": "requester", "issuer": "gateway",
	}}, adminOAuthState); err != nil {
		t.Fatalf("oauth admin token must match gateway/requester: %v", err)
	}
	if _, err := oauthReg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"role": "admin", "capacity": "approver",
	}}, adminOAuthState); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("declared approver capacity must reject raw oauth admin token, err=%v", err)
	}

	// Unknown token returns unauthorized.
	if _, err := oauthReg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, &contract.StepState{Secrets: tokenSecrets{token: "unknown"}}); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("unknown token err = %v, want unauthorized", err)
	}
}

func TestNewPluginSignedContext(t *testing.T) {
	t.Parallel()

	svc, err := auth.NewService(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: []byte("0123456789abcdef0123456789abcdef")})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := auth.NewPlugin(svc).Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Query path (Run == nil, pipeline from sys.pipeline) and nil vs {} match.
	meSC, err := svc.SignPipelineContext(*admin, "auth.me", nil)
	if err != nil {
		t.Fatalf("SignPipelineContext(auth.me): %v", err)
	}
	vars := map[string]string{}
	queryState := &contract.StepState{
		Inputs:    map[string]any{},
		Vars:      sysVars{pipeline: "auth.me"},
		Secrets:   tokenSecrets{token: meSC},
		SetRunVar: func(k, v string) { vars[k] = v },
	}
	out, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "admin"}}, queryState)
	if err != nil || out["id"] != admin.ID || vars["actor_id"] != admin.ID {
		t.Fatalf("auth.verify(hbsc1 query) = %#v vars=%#v err=%v", out, vars, err)
	}
	me, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, queryState)
	if err != nil || me["id"] != admin.ID || me["name"] != "root" {
		t.Fatalf("auth.me(hbsc1) = %#v err=%v", me, err)
	}

	// Command path with numeric round-trip matching.
	cmdSC, err := svc.SignPipelineContext(*admin, "deploy.apply", map[string]any{"count": json.Number("42.0")})
	if err != nil {
		t.Fatalf("SignPipelineContext(deploy.apply): %v", err)
	}
	cmdState := &contract.StepState{
		Run:     &contract.RunMeta{PipelineName: "deploy.apply", Inputs: map[string]any{"count": int64(42)}},
		Inputs:  map[string]any{"count": int64(42)},
		Secrets: tokenSecrets{token: cmdSC},
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "admin"}}, cmdState); err != nil {
		t.Fatalf("auth.verify(hbsc1 cmd numeric): %v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"role": "admin", "capacity": "requester", "issuer": "gateway",
	}}, cmdState); err != nil {
		t.Fatalf("auth.verify(hbsc1 matching capacity/issuer): %v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"role": "admin", "capacity": "approver",
	}}, cmdState); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("admin requester ticket must fail capacity=approver, err=%v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"issuer": "ticket",
	}}, cmdState); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("gateway ticket must fail issuer=ticket, err=%v", err)
	}

	plain, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	plainState := &contract.StepState{Secrets: tokenSecrets{token: plain}}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"role": "admin"}}, plainState); err != nil {
		t.Fatalf("undeclared capacity must keep accepting static tokens: %v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"role": "admin", "capacity": "requester", "issuer": "gateway",
	}}, plainState); err != nil {
		t.Fatalf("raw admin token must match gateway/requester: %v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"role": "admin", "capacity": "approver",
	}}, plainState); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("declared approver capacity must reject raw admin token, err=%v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"role": "admin", "issuer": "ticket",
	}}, plainState); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("declared issuer=ticket must reject raw admin token, err=%v", err)
	}

	// Pipeline mismatch, input mutation, missing pipeline name, and tampering all fail.
	for name, st := range map[string]*contract.StepState{
		"pipeline mismatch": {Vars: sysVars{pipeline: "other.pipe"}, Secrets: tokenSecrets{token: meSC}},
		"input mutation":    {Run: &contract.RunMeta{PipelineName: "deploy.apply"}, Inputs: map[string]any{"count": 43}, Secrets: tokenSecrets{token: cmdSC}},
		"missing pipeline":  {Secrets: tokenSecrets{token: meSC}},
		"tampered token":    {Vars: sysVars{pipeline: "auth.me"}, Secrets: tokenSecrets{token: meSC + "x"}},
	} {
		if _, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, st); err == nil || err.Error() != "unauthorized" {
			t.Fatalf("%s err = %v, want unauthorized", name, err)
		}
	}

	// Aged ticket (30 days old) still passes when fingerprint matches.
	oldParams, _ := auth.CanonicalInputParams(nil)
	oldSigned, err := svc.SignContext(*admin, auth.RequestContext{Action: "auth.me", Params: oldParams, RequestedAt: time.Now().UTC().Add(-30 * 24 * time.Hour)})
	if err != nil {
		t.Fatalf("SignContext(old): %v", err)
	}
	oldSC, err := auth.EncodeSignedContext(oldSigned)
	if err != nil {
		t.Fatalf("EncodeSignedContext(old): %v", err)
	}
	if _, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, &contract.StepState{Vars: sysVars{pipeline: "auth.me"}, Secrets: tokenSecrets{token: oldSC}}); err != nil {
		t.Fatalf("aged ticket rejected: %v", err)
	}

	// Plugin with empty SignKey fails closed on hbsc1:.
	noKeySvc, err := auth.NewService(auth.Config{DBPath: filepath.Join(t.TempDir(), "nokey.db")})
	if err != nil {
		t.Fatalf("NewService(noKey): %v", err)
	}
	t.Cleanup(func() { _ = noKeySvc.Close() })
	noKeyReg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := auth.NewPlugin(noKeySvc).Register(noKeyReg); err != nil {
		t.Fatalf("Register(noKey): %v", err)
	}
	if _, err := noKeyReg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, queryState); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("noKey hbsc1 err = %v, want unauthorized", err)
	}
}

func TestNewPluginSignBoundUser(t *testing.T) {
	t.Parallel()

	svc, err := auth.NewService(auth.Config{DBPath: filepath.Join(t.TempDir(), "auth.db"), SignKey: []byte("0123456789abcdef0123456789abcdef")})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	if _, err := svc.InitFirstAdmin("root"); err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	user, err := svc.CreateUser("alice", []string{"bot"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := svc.PutChannelBinding("telegram", "10001", user.ID); err != nil {
		t.Fatalf("PutChannelBinding: %v", err)
	}

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := auth.NewPlugin(svc).Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	secrets := map[string]string{}
	state := &contract.StepState{
		Run:          &contract.RunMeta{PipelineName: "parent.bound"},
		SetRunSecret: func(k, v string) { secrets[k] = v },
	}
	out, err := reg.steps["auth.sign"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"channel": "telegram", "external_id": "10001", "pipeline": "child.bound", "inputs": map[string]any{"n": 1},
	}}, state)
	if err != nil || out["ok"] != true || out["secret"] != "token" {
		t.Fatalf("auth.sign = %#v, err=%v", out, err)
	}
	if _, leaked := out["token"]; leaked {
		t.Fatal("auth.sign must not return the token")
	}
	tok := secrets["token"]
	decoded, err := auth.DecodeSignedContext(tok)
	if err != nil || decoded.Issuer != "channel:telegram" || decoded.Capacity != auth.CapacityRequester || decoded.UserID != user.ID {
		t.Fatalf("signed secret = %+v, err=%v", decoded, err)
	}
	child := &contract.StepState{
		Run:     &contract.RunMeta{PipelineName: "child.bound", Inputs: map[string]any{"n": 1}},
		Inputs:  map[string]any{"n": 1},
		Secrets: tokenSecrets{token: tok},
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{}, child); err != nil {
		t.Fatalf("child auth.verify: %v", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"capacity": "approver"}}, child); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("bound ticket must fail capacity=approver, err=%v", err)
	}
	if _, err := reg.steps["auth.sign"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"channel": "telegram", "external_id": "missing", "pipeline": "child.bound",
	}}, state); err == nil {
		t.Fatal("expected unbound sign to fail")
	}
	if _, err := reg.steps["auth.sign"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"channel": "telegram", "external_id": "10001", "pipeline": "child.bound", "user_id": user.ID,
	}}, state); err == nil {
		t.Fatal("expected explicit user_id to be rejected")
	}

	big := json.Number("9007199254740993")
	secrets = map[string]string{}
	state.SetRunSecret = func(k, v string) { secrets[k] = v }
	if _, err := reg.steps["auth.sign"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{
		"channel": "telegram", "external_id": json.Number("10001"), "pipeline": "child.bound",
		"inputs": map[string]any{"n": big},
	}}, state); err != nil {
		t.Fatalf("auth.sign large inputs: %v", err)
	}
	childBig := &contract.StepState{
		Run:     &contract.RunMeta{PipelineName: "child.bound", Inputs: map[string]any{"n": big}},
		Inputs:  map[string]any{"n": big},
		Secrets: tokenSecrets{token: secrets["token"]},
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{}, childBig); err != nil {
		t.Fatalf("child auth.verify large inputs: %v", err)
	}
}

type sysVars struct{ pipeline string }

func (s sysVars) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "sys" && key == "pipeline" {
		return s.pipeline, nil
	}
	return "", errString("missing")
}

type tokenSecrets struct{ token string }

func (s tokenSecrets) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "runner" && key == "token" {
		return s.token, nil
	}
	return "", errString("missing")
}

type errString string

func (e errString) Error() string { return string(e) }

type captureRegistrar struct {
	steps map[string]contract.StepExecutor
}

func (r *captureRegistrar) Host() contract.Host                                              { return nil }
func (r *captureRegistrar) RegisterStep(exec contract.StepExecutor)                          { r.steps[exec.Type()] = exec }
func (r *captureRegistrar) RegisterVarProvider(string, contract.ValueProvider)               {}
func (r *captureRegistrar) RegisterSecretProvider(string, contract.ValueProvider)            {}
func (r *captureRegistrar) AddBackground(string, func(context.Context, contract.Host) error) {}
