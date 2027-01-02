package pipeline

import (
	"context"
	"fmt"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
)

type pipelineStore interface {
	Get(ctx context.Context, name string) (*commonpipeline.Pipeline, error)
	List(ctx context.Context) ([]*commonpipeline.Pipeline, error)
}

// Repo is a pure in-memory Repository delegating pipeline loading and listing to backing.
type Repo struct {
	backing pipelineStore
}

// NewRepo creates a Repository backed by backing.
func NewRepo(backing pipelineStore) *Repo {
	return &Repo{
		backing: backing,
	}
}

func (r *Repo) Get(ctx context.Context, name string) (*commonpipeline.Pipeline, error) {
	if r.backing != nil {
		return r.backing.Get(ctx, name)
	}
	return nil, fmt.Errorf("%w: pipeline %q", commonpipeline.ErrNotFound, name)
}

func (r *Repo) List(ctx context.Context) ([]*commonpipeline.Pipeline, error) {
	if r.backing == nil {
		return []*commonpipeline.Pipeline{}, nil
	}
	pipes, err := r.backing.List(ctx)
	if err != nil {
		return nil, err
	}
	if pipes == nil {
		return []*commonpipeline.Pipeline{}, nil
	}
	return pipes, nil
}
