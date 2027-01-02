package contract_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/SongZihuan/hbots/contract"
)

func TestSecretRefRedactedAndMarker(t *testing.T) {
	t.Parallel()

	plain := contract.SecretRef{Key: "token"}
	if got := plain.Redacted(); got != "<secret:token>" {
		t.Fatalf("Redacted() = %q", got)
	}
	namespaced := contract.SecretRef{Namespace: "vault", Key: "token"}
	if got := namespaced.Redacted(); got != "<secret:vault.token>" {
		t.Fatalf("Redacted() = %q", got)
	}

	marker := namespaced.ToMarker()
	inner, ok := marker[contract.SecretMarkerKey].(map[string]any)
	if !ok {
		t.Fatalf("marker = %#v", marker)
	}
	if inner["ns"] != "vault" || inner["key"] != "token" {
		t.Fatalf("marker payload = %#v", inner)
	}
}

func TestSecretTemplateRedactedAndMarker(t *testing.T) {
	t.Parallel()

	tpl := contract.SecretTemplate{
		Template: "Bearer {} / {}",
		Refs: []contract.SecretRef{
			{Namespace: "vault", Key: "api"},
			{Key: "extra"},
		},
	}
	if got := tpl.Redacted(); got != "Bearer <secret:vault.api> / <secret:extra>" {
		t.Fatalf("Redacted() = %q", got)
	}

	marker := tpl.ToMarker()
	inner, ok := marker[contract.SecretTplMarkerKey].(map[string]any)
	if !ok {
		t.Fatalf("marker = %#v", marker)
	}
	if inner["template"] != tpl.Template {
		t.Fatalf("template = %#v", inner["template"])
	}
	refs, ok := inner["refs"].([]any)
	if !ok || len(refs) != 2 {
		t.Fatalf("refs = %#v", inner["refs"])
	}
}

func TestResolveSecretsTypedAndMarkers(t *testing.T) {
	t.Parallel()

	resolver := mapResolver{
		"vault/api": "plain-api",
		"/extra":    "plain-extra",
	}
	ctx := context.Background()

	got, err := contract.ResolveSecrets(ctx, contract.SecretRef{Namespace: "vault", Key: "api"}, resolver)
	if err != nil || got != "plain-api" {
		t.Fatalf("typed ref: got=%v err=%v", got, err)
	}

	got, err = contract.ResolveSecrets(ctx, contract.SecretTemplate{
		Template: "tok={}",
		Refs:     []contract.SecretRef{{Namespace: "vault", Key: "api"}},
	}, resolver)
	if err != nil || got != "tok=plain-api" {
		t.Fatalf("typed template: got=%v err=%v", got, err)
	}

	payload := map[string]any{
		"auth": contract.SecretRef{Namespace: "vault", Key: "api"}.ToMarker(),
		"nested": []any{
			contract.SecretTemplate{Template: "x={}", Refs: []contract.SecretRef{{Key: "extra"}}}.ToMarker(),
			"keep",
		},
	}
	got, err = contract.ResolveSecrets(ctx, payload, resolver)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"auth":   "plain-api",
		"nested": []any{"x=plain-extra", "keep"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resolved = %#v, want %#v", got, want)
	}
}

func TestResolveSecretsErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	if _, err := contract.ResolveSecrets(ctx, contract.SecretRef{Key: "token"}, nil); err == nil {
		t.Fatal("expected error for nil resolver")
	}
	if _, err := contract.ResolveSecrets(ctx, map[string]any{contract.SecretMarkerKey: "bad"}, mapResolver{}); err == nil {
		t.Fatal("expected invalid marker error")
	}
	if _, err := contract.ResolveSecrets(ctx, map[string]any{contract.SecretMarkerKey: map[string]any{"ns": "vault"}}, mapResolver{}); err == nil {
		t.Fatal("expected missing key error")
	}

	resolver := errResolver{err: errors.New("missing")}
	if _, err := contract.ResolveSecrets(ctx, contract.SecretRef{Key: "token"}, resolver); err == nil {
		t.Fatal("expected resolver error")
	}
}

type mapResolver map[string]string

func (m mapResolver) Get(_ context.Context, namespace, key string) (string, error) {
	if v, ok := m[namespace+"/"+key]; ok {
		return v, nil
	}
	return "", errors.New("not found")
}

type errResolver struct{ err error }

func (e errResolver) Get(context.Context, string, string) (string, error) {
	return "", e.err
}
