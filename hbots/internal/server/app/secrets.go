package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	outhttp "github.com/SongZihuan/hbots/http"
	"github.com/SongZihuan/hbots/secret"
)

type secretBridge struct{ store *secret.Store }

var (
	_ plugin.ValueResolver          = secretBridge{}
	_ plugin.NamespacedSecretLookup = secretBridge{}
	_ outhttp.SecretResolver        = secretBridge{}
)

func storeName(ns, key string) string {
	raw, _ := json.Marshal([2]string{strings.TrimSpace(ns), strings.TrimSpace(key)})
	return string(raw)
}

func parseStoreName(name string) (string, string, bool) {
	var pair [2]string
	if json.Unmarshal([]byte(name), &pair) != nil || strings.TrimSpace(pair[1]) == "" {
		return "", "", false
	}
	return pair[0], pair[1], true
}

func (b secretBridge) Get(ctx context.Context, ns, key string) (string, error) {
	if b.store == nil || strings.TrimSpace(key) == "" {
		return "", fmt.Errorf("secret key is required")
	}
	return b.store.Resolver().Get(ctx, storeName(ns, key))
}

func (b secretBridge) Resolve(ctx context.Context, ref outhttp.SecretRef) (string, error) {
	return b.Get(ctx, ref.Namespace, ref.Key)
}

type nsSecrets struct {
	bridge secretBridge
	ns     string
}

func (p nsSecrets) Get(ctx context.Context, key string) (string, error) {
	return p.bridge.Get(ctx, p.ns, key)
}
