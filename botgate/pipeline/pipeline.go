package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sync"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
	commonstore "github.com/SongZihuan/hbots/botgate/common/store"
)

// Repo 维护已解析流水线声明的内存快照，实现 common/pipeline.Repository 接口。
// 它只依赖脚本原文读取接口与脚本解析接口，不直接接触文件系统或具体的 Starlark 实现。
type Repo struct {
	source commonstore.PipelineSourceStore
	parser commonscript.Parser

	mu     sync.RWMutex
	cached map[string]*commonpipeline.Pipeline
}

var _ commonpipeline.Repository = (*Repo)(nil)

// NewRepo 创建流水线仓储并在初始化时加载一次全部流水线。
func NewRepo(source commonstore.PipelineSourceStore, parser commonscript.Parser) (*Repo, error) {
	if parser == nil {
		return nil, fmt.Errorf("pipeline parser is required")
	}
	r := &Repo{
		source: source,
		parser: parser,
		cached: make(map[string]*commonpipeline.Pipeline),
	}
	if err := r.Reload(context.Background()); err != nil {
		return nil, err
	}
	return r, nil
}

// Load 从原文存储读取、解析并校验全部流水线，同时检测重名，返回按名称索引的流水线映射。
// 任意文件读取、解析、校验失败、重名或原文存储不存在时均返回错误。
func Load(ctx context.Context, source commonstore.PipelineSourceStore, parser commonscript.Parser) (map[string]*commonpipeline.Pipeline, error) {
	if source == nil {
		return nil, fmt.Errorf("pipeline source is required")
	}
	if parser == nil {
		return nil, fmt.Errorf("pipeline parser is required")
	}
	sources, err := source.ListSources(ctx)
	if err != nil {
		return nil, err
	}

	next := make(map[string]*commonpipeline.Pipeline, len(sources))
	for _, src := range sources {
		p, err := parser.Parse(src.FileName, src.Source)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", src.FileName, err)
		}
		if err := p.Validate(); err != nil {
			return nil, fmt.Errorf("validate %s: %w", src.FileName, err)
		}
		if prev, dup := next[p.Name]; dup {
			return nil, fmt.Errorf("duplicate pipeline %q in %s and %s", p.Name, prev.FileName, src.FileName)
		}
		next[p.Name] = p
	}
	return next, nil
}

// Reload 从原文存储重新读取、解析并校验全部流水线，全部成功后原子替换内存缓存。
// 当原文存储返回 common/store.ErrSourceNotFound 时保留原有快照并返回 nil；
// 当原文存储存在但返回空列表时清空缓存；
// 任意文件读取、解析、校验失败或出现重名时返回错误，并保留原有快照不变。
func (r *Repo) Reload(ctx context.Context) error {
	if r.source == nil {
		return nil
	}
	next, err := Load(ctx, r.source, r.parser)
	if err != nil {
		if errors.Is(err, commonstore.ErrSourceNotFound) {
			return nil
		}
		return err
	}

	r.mu.Lock()
	r.cached = next
	r.mu.Unlock()
	return nil
}

// Get 按名称查询当前已加载的流水线；不存在时返回包装后的 common/pipeline.ErrNotFound。
func (r *Repo) Get(_ context.Context, name string) (*commonpipeline.Pipeline, error) {
	r.mu.RLock()
	p, ok := r.cached[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: pipeline %q", commonpipeline.ErrNotFound, name)
	}
	return p, nil
}

// List 返回当前已加载的全部流水线快照。
func (r *Repo) List(_ context.Context) ([]*commonpipeline.Pipeline, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*commonpipeline.Pipeline, 0, len(r.cached))
	for _, p := range r.cached {
		out = append(out, p)
	}
	return out, nil
}
