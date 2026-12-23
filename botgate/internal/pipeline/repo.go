package pipeline

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbots/botgate/internal/core"
)

// Repo is a pure in-memory PipelineRepository (zero direct filesystem or DB IO)
// delegating pipeline loading and listing to an injected core.PipelineStore.
type Repo struct {
	backing core.PipelineStore
}

// NewRepo creates a PipelineRepository backed by backing.
func NewRepo(backing core.PipelineStore) *Repo {
	return &Repo{
		backing: backing,
	}
}

func (r *Repo) Get(ctx context.Context, name string) (*core.Pipeline, error) {
	if r.backing != nil {
		return r.backing.Get(ctx, name)
	}
	return nil, fmt.Errorf("%w: pipeline %q", core.ErrNotFound, name)
}

func (r *Repo) List(ctx context.Context) ([]*core.Pipeline, error) {
	if r.backing == nil {
		return []*core.Pipeline{}, nil
	}
	pipes, err := r.backing.List(ctx)
	if err != nil {
		return nil, err
	}
	if pipes == nil {
		return []*core.Pipeline{}, nil
	}
	return pipes, nil
}
