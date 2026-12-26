package auth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/auth/internal/plugin"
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

	// Unknown token returns unauthorized.
	if _, err := oauthReg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{}, &contract.StepState{Secrets: tokenSecrets{token: "unknown"}}); err == nil || err.Error() != "unauthorized" {
		t.Fatalf("unknown token err = %v, want unauthorized", err)
	}
}

func TestNewPluginSignedContextEndToEnd(t *testing.T) {
	t.Parallel()

	svc, err := auth.NewService(auth.Config{
		DBPath:  filepath.Join(t.TempDir(), "auth.db"),
		SignKey: []byte("0123456789abcdef0123456789abcdef"),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	admin, err := svc.InitFirstAdmin("root")
	if err != nil {
		t.Fatalf("InitFirstAdmin: %v", err)
	}
	staticTok, _, err := svc.IssueToken(admin.ID)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	signed, err := svc.ExchangeSignedContext(staticTok, "", false, auth.DefaultSignedContextTTL)
	if err != nil {
		t.Fatalf("ExchangeSignedContext: %v", err)
	}
	expired, err := svc.IssueSignedContext(admin, time.Millisecond)
	if err != nil {
		t.Fatalf("IssueSignedContext(short): %v", err)
	}
	time.Sleep(5 * time.Millisecond)

	if !auth.IsSignedContext(signed) || !plugin.IsSignedContext(signed) {
		t.Fatalf("expected IsSignedContext(%q) = true in both auth and plugin", signed)
	}
	if auth.SignedContextPrefix != "hbsc1:" {
		t.Fatalf("auth.SignedContextPrefix = %q, want hbsc1:", auth.SignedContextPrefix)
	}
	if plugin.SignedContextPrefix != "hbsc1:" {
		t.Fatalf("plugin.SignedContextPrefix = %q, want hbsc1:", plugin.SignedContextPrefix)
	}

	reg := &captureRegistrar{steps: map[string]contract.StepExecutor{}}
	if err := auth.NewPlugin(svc).Register(reg); err != nil {
		t.Fatalf("Register: %v", err)
	}
	marker := contract.SecretRef{Namespace: "runner", Key: "token"}.ToMarker()
	state := &contract.StepState{Secrets: signedAndTokenSecrets{signed: signed}}
	out, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker, "role": "admin"}}, state)
	if err != nil || out["id"] != admin.ID {
		t.Fatalf("auth.verify signed_context = %#v, %v", out, err)
	}
	me, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, state)
	if err != nil || me["id"] != admin.ID || me["name"] != "root" {
		t.Fatalf("auth.me signed_context = %#v, %v", me, err)
	}

	// Forwarding ONLY runner.token (after explicit secrets=["token"] filtering) succeeds end-to-end.
	tokenOnlyState := &contract.StepState{Secrets: tokenSecrets{token: signed}}
	outTok, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker, "role": "admin"}}, tokenOnlyState)
	if err != nil || outTok["id"] != admin.ID {
		t.Fatalf("auth.verify via runner.token hbsc1: = %#v, %v", outTok, err)
	}
	meTok, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, tokenOnlyState)
	if err != nil || meTok["id"] != admin.ID {
		t.Fatalf("auth.me via runner.token hbsc1: = %#v, %v", meTok, err)
	}

	// Expired signed context fails on normal verify even if a valid plaintext token is also present.
	expState := &contract.StepState{Secrets: signedAndTokenSecrets{signed: expired, token: staticTok}}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, expState); !errors.Is(err, auth.ErrExpiredSignedContext) {
		t.Fatalf("expired signed_context err = %v, want ErrExpiredSignedContext", err)
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, &contract.StepState{Secrets: tokenSecrets{token: expired}}); !errors.Is(err, auth.ErrExpiredSignedContext) {
		t.Fatalf("expired runner.token hbsc1: err = %v, want ErrExpiredSignedContext", err)
	}
	// Resumed async run succeeds when Run.ActorID matches the signed context subject.
	resumedState := &contract.StepState{
		Run:     &contract.RunMeta{ID: "run-123", PipelineName: "async", ActorID: admin.ID},
		Secrets: signedAndTokenSecrets{signed: expired},
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker, "role": "admin"}}, resumedState); err != nil {
		t.Fatalf("resumed run verify: %v", err)
	}
	// Nested child pipeline succeeds via ParentActorID and same-run post-guard via AdmittedActorID.
	parentState := &contract.StepState{
		ParentActorID: admin.ID,
		Secrets:       tokenSecrets{token: expired},
	}
	if _, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, parentState); err != nil {
		t.Fatalf("nested child verify via ParentActorID: %v", err)
	}
	admittedState := &contract.StepState{
		AdmittedActorID: admin.ID,
		Secrets:         tokenSecrets{token: expired},
	}
	if _, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, admittedState); err != nil {
		t.Fatalf("same-run verify via AdmittedActorID: %v", err)
	}
	// Mutable runner.actor_id in Vars alone must NOT bypass signed context expiry.
	varsState := &contract.StepState{
		Vars:    runnerActorVars(admin.ID),
		Secrets: tokenSecrets{token: expired},
	}
	if _, err := reg.steps["auth.me"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, varsState); !errors.Is(err, auth.ErrExpiredSignedContext) {
		t.Fatalf("mutable vars actor_id err = %v, want ErrExpiredSignedContext", err)
	}
	wrongActorState := &contract.StepState{
		Run:     &contract.RunMeta{ID: "run-123", PipelineName: "async", ActorID: "other"},
		Secrets: signedAndTokenSecrets{signed: expired},
	}
	if _, err := reg.steps["auth.verify"].Execute(context.Background(), contract.StepSpec{Config: map[string]any{"token": marker}}, wrongActorState); !errors.Is(err, auth.ErrInvalidSignedContext) {
		t.Fatalf("resumed run wrong actor err = %v, want ErrInvalidSignedContext", err)
	}
}

type runnerActorVars string

func (v runnerActorVars) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "runner" && key == "actor_id" {
		return string(v), nil
	}
	return "", errString("missing")
}

type signedAndTokenSecrets struct {
	signed string
	token  string
}

func (s signedAndTokenSecrets) Get(_ context.Context, ns, key string) (string, error) {
	if ns == "runner" {
		if key == auth.SignedContextSecretKey {
			return s.signed, nil
		}
		if key == "token" && s.token != "" {
			return s.token, nil
		}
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
