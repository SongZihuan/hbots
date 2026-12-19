package pipeline

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
)

// Repo is a pure in-memory PipelineRepository (zero direct filesystem or DB IO)
// delegating pipeline loading and listing to an injected gate.PipelineStore.
type Repo struct {
	backing gate.PipelineStore
}

// NewRepo creates a PipelineRepository backed by backing.
func NewRepo(backing gate.PipelineStore) *Repo {
	return &Repo{
		backing: backing,
	}
}

func (r *Repo) Get(ctx context.Context, name string) (*gate.Pipeline, error) {
	if r.backing != nil {
		return r.backing.Get(ctx, name)
	}
	return nil, fmt.Errorf("%w: pipeline %q", gate.ErrNotFound, name)
}

func (r *Repo) List(ctx context.Context) ([]*gate.Pipeline, error) {
	if r.backing == nil {
		return []*gate.Pipeline{}, nil
	}
	pipes, err := r.backing.List(ctx)
	if err != nil {
		return nil, err
	}
	if pipes == nil {
		return []*gate.Pipeline{}, nil
	}
	return pipes, nil
}
