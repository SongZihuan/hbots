package pipeline_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonstore "github.com/SongZihuan/hbots/botgate/common/store"
	"github.com/SongZihuan/hbots/botgate/pipeline"
	"github.com/SongZihuan/hbots/botgate/store"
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

func TestRepoReloadMissingSourcePreservesCacheAndEmptyClearsCache(t *testing.T) {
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
		},
	}

	repo, err := pipeline.NewRepo(src, parser)
	if err != nil {
		t.Fatalf("NewRepo: %v", err)
	}
	if _, err := repo.Get(ctx, "ping"); err != nil {
		t.Fatalf("Get(ping) before reload: %v", err)
	}

	// 源不存在时 Reload 返回 nil 并保留已有缓存
	src.err = fmt.Errorf("%w: removed", commonstore.ErrSourceNotFound)
	if err := repo.Reload(ctx); err != nil {
		t.Fatalf("Reload with ErrSourceNotFound: %v", err)
	}
	if _, err := repo.Get(ctx, "ping"); err != nil {
		t.Fatalf("expected cached pipeline preserved when source missing: %v", err)
	}

	// 源存在但为空时 Reload 返回 nil 并清空缓存
	src.err = nil
	src.sources = nil
	if err := repo.Reload(ctx); err != nil {
		t.Fatalf("Reload with empty sources: %v", err)
	}
	if list, err := repo.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("expected empty cache after empty reload, got %+v, %v", list, err)
	}
	if _, err := repo.Get(ctx, "ping"); !errors.Is(err, commonpipeline.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after empty reload, got %v", err)
	}
}

func TestRepoReloadWithPipelineDirMissingVsEmpty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	dir := filepath.Join(t.TempDir(), "pipelines")
	parser := &stubParser{
		items: map[string]*commonpipeline.Pipeline{
			"ping": {Name: "ping", Kind: commonpipeline.KindQuery, Mode: commonpipeline.ModeSync},
		},
	}

	// 初始目录不存在时 NewRepo 成功且缓存为空
	repo, err := pipeline.NewRepo(store.NewPipelineDir(dir), parser)
	if err != nil {
		t.Fatalf("NewRepo with missing dir: %v", err)
	}
	if list, err := repo.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("expected empty initial cache, got %+v, %v", list, err)
	}

	// 创建目录并写入 ping.star 后可正常加载
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ping.star"), []byte("ping"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := repo.Reload(ctx); err != nil {
		t.Fatalf("Reload after creating ping.star: %v", err)
	}
	if _, err := repo.Get(ctx, "ping"); err != nil {
		t.Fatalf("Get(ping): %v", err)
	}

	// 删除整个目录后 Reload 返回 nil 且保留缓存
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := repo.Reload(ctx); err != nil {
		t.Fatalf("Reload after removing dir: %v", err)
	}
	if _, err := repo.Get(ctx, "ping"); err != nil {
		t.Fatalf("expected cached pipeline preserved after removing dir: %v", err)
	}

	// 重建不含 .star 的目录后 Reload 返回 nil 且清空缓存
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("ignore"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := repo.Reload(ctx); err != nil {
		t.Fatalf("Reload with empty dir: %v", err)
	}
	if list, err := repo.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("expected empty cache after empty dir reload, got %+v, %v", list, err)
	}
	if _, err := repo.Get(ctx, "ping"); !errors.Is(err, commonpipeline.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after empty dir reload, got %v", err)
	}
}

func TestLoadPropagatesSourceNotFoundAndRejectsInvalidOrDuplicate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	parser := &stubParser{
		items: map[string]*commonpipeline.Pipeline{
			"ping": {Name: "ping", Kind: commonpipeline.KindQuery, Mode: commonpipeline.ModeSync},
			"dup":  {Name: "ping", Kind: commonpipeline.KindQuery, Mode: commonpipeline.ModeSync},
			"bad":  {Name: "bad", Kind: commonpipeline.KindQuery, Mode: commonpipeline.ModeAsync},
		},
	}

	if _, err := pipeline.Load(ctx, nil, parser); err == nil {
		t.Fatal("expected error when source is nil")
	}
	if _, err := pipeline.Load(ctx, &stubSource{}, nil); err == nil {
		t.Fatal("expected error when parser is nil")
	}

	missingSrc := &stubSource{err: fmt.Errorf("%w: missing dir", commonstore.ErrSourceNotFound)}
	if _, err := pipeline.Load(ctx, missingSrc, parser); !errors.Is(err, commonstore.ErrSourceNotFound) {
		t.Fatalf("Load missing source err = %v, want ErrSourceNotFound", err)
	}

	okSrc := &stubSource{
		sources: []commonstore.PipelineSource{
			{FileName: "ping.star", Source: "ping"},
		},
	}
	loaded, err := pipeline.Load(ctx, okSrc, parser)
	if err != nil {
		t.Fatalf("Load valid source: %v", err)
	}
	if len(loaded) != 1 || loaded["ping"] == nil || loaded["ping"].FileName != "ping.star" {
		t.Fatalf("Load valid source = %+v", loaded)
	}

	parseErrSrc := &stubSource{
		sources: []commonstore.PipelineSource{
			{FileName: "unknown.star", Source: "unknown"},
		},
	}
	if _, err := pipeline.Load(ctx, parseErrSrc, parser); err == nil {
		t.Fatal("expected error on parse failure")
	}

	invalidSrc := &stubSource{
		sources: []commonstore.PipelineSource{
			{FileName: "bad.star", Source: "bad"},
		},
	}
	if _, err := pipeline.Load(ctx, invalidSrc, parser); err == nil {
		t.Fatal("expected error on validation failure")
	}

	dupSrc := &stubSource{
		sources: []commonstore.PipelineSource{
			{FileName: "ping.star", Source: "ping"},
			{FileName: "dup.star", Source: "dup"},
		},
	}
	if _, err := pipeline.Load(ctx, dupSrc, parser); err == nil {
		t.Fatal("expected error on duplicate pipeline")
	}
}
