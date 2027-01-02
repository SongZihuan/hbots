package pipeline_test

import (
	"context"
	"errors"
	"testing"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonstore "github.com/SongZihuan/hbots/botgate/common/store"
	"github.com/SongZihuan/hbots/botgate/pipeline"
)

type stubSource struct {
	sources []commonstore.PipelineSource
	err     error
}

func (s *stubSource) ListSources(context.Context) ([]commonstore.PipelineSource, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.sources, nil
}

type stubParser struct {
	items map[string]*commonpipeline.Pipeline
	err   error
}

func (p *stubParser) Parse(fileName, source string) (*commonpipeline.Pipeline, error) {
	if p.err != nil {
		return nil, p.err
	}
	pipe, ok := p.items[source]
	if !ok {
		return nil, errors.New("unknown source")
	}
	cp := *pipe
	cp.FileName = fileName
	return &cp, nil
}

func TestRepoLoadQueryAndReloadKeepsOldSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	src := &stubSource{
		sources: []commonstore.PipelineSource{
			{FileName: "ping.star", Source: "ping"},
		},
	}
	parser := &stubParser{
		items: map[string]*commonpipeline.Pipeline{
			"ping": {Name: "ping", Kind: commonpipeline.KindQuery, Mode: commonpipeline.ModeSync},
			"dup":  {Name: "ping", Kind: commonpipeline.KindQuery, Mode: commonpipeline.ModeSync},
			"bad":  {Name: "bad", Kind: commonpipeline.KindQuery, Mode: commonpipeline.ModeAsync},
		},
	}

	repo, err := pipeline.NewRepo(src, parser)
	if err != nil {
		t.Fatalf("NewRepo: %v", err)
	}

	got, err := repo.Get(ctx, "ping")
	if err != nil || got.FileName != "ping.star" {
		t.Fatalf("Get(ping) = %+v, %v", got, err)
	}
	if _, err := repo.Get(ctx, "missing"); !errors.Is(err, commonpipeline.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// 重名导致 Reload 失败，应保留原有缓存
	src.sources = []commonstore.PipelineSource{
		{FileName: "ping.star", Source: "ping"},
		{FileName: "dup.star", Source: "dup"},
	}
	if err := repo.Reload(ctx); err == nil {
		t.Fatal("expected duplicate pipeline error")
	}
	if list, err := repo.List(ctx); err != nil || len(list) != 1 {
		t.Fatalf("expected old snapshot preserved, got %+v, %v", list, err)
	}

	// 校验失败同样应保留原有缓存
	src.sources = []commonstore.PipelineSource{
		{FileName: "bad.star", Source: "bad"},
	}
	if err := repo.Reload(ctx); err == nil {
		t.Fatal("expected validation error")
	}
	if _, err := repo.Get(ctx, "ping"); err != nil {
		t.Fatalf("expected old snapshot preserved after validation failure: %v", err)
	}
}
