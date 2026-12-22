package plugin

import (
	"context"

	"github.com/SongZihuan/hbots/contract"
)

const (
	SecretMarkerKey    = contract.SecretMarkerKey
	SecretTplMarkerKey = contract.SecretTplMarkerKey
)

type SecretRef = contract.SecretRef
type SecretTemplate = contract.SecretTemplate

func ResolveSecrets(ctx context.Context, v any, resolver ValueResolver) (any, error) {
	return contract.ResolveSecrets(ctx, v, resolver)
}
