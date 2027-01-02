package botgate

import (
	"context"
	"fmt"
	"sort"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonflow "github.com/SongZihuan/hbots/botgate/common/flow"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/pipeline"
)

// beginOp 校验实例处于运行态并登记一个在途外部调用，返回当次调用可用的仓储与编排引擎。
func (i *Instance) beginOp() (*pipeline.Repo, commonflow.Engine, func(), error) {
	if i == nil {
		return nil, nil, nil, fmt.Errorf("%w: botgate instance is nil", ErrInvalidState)
	}
	i.mu.Lock()
	if i.state != stateRunning || i.pipelines == nil || i.flow == nil {
		i.mu.Unlock()
		return nil, nil, nil, fmt.Errorf("%w: botgate instance is not running", ErrInvalidState)
	}
	pipelines := i.pipelines
	fl := i.flow
	i.opsWG.Add(1)
	i.mu.Unlock()
	return pipelines, fl, i.opsWG.Done, nil
}

// ListPipelines 按名称排序返回当前已加载的全部流水线。
func (i *Instance) ListPipelines(ctx context.Context) ([]*Pipeline, error) {
	pipelines, _, done, err := i.beginOp()
	if err != nil {
		return nil, err
	}
	defer done()
	pipes, err := pipelines.List(ctx)
	if err == nil {
		sort.Slice(pipes, func(a, b int) bool { return pipes[a].Name < pipes[b].Name })
	}
	return pipes, err
}

// GetPipeline 按名称返回当前已加载的流水线。
func (i *Instance) GetPipeline(ctx context.Context, name string) (*Pipeline, error) {
	pipelines, _, done, err := i.beginOp()
	if err != nil {
		return nil, err
	}
	defer done()
	return pipelines.Get(ctx, name)
}

// ReloadPipelines 从配置目录原子地重新加载全部 *.star 流水线。
func (i *Instance) ReloadPipelines() error {
	pipelines, _, done, err := i.beginOp()
	if err != nil {
		return err
	}
	defer done()
	return pipelines.Reload(context.Background())
}

// Command 执行会变更状态的命令型流水线（同步快路径或持久化异步执行）。
func (i *Instance) Command(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	pipelines, fl, done, err := i.beginOp()
	if err != nil {
		return nil, err
	}
	defer done()
	pipe, err := i.resolvePipeline(ctx, pipelines, req.PipelineName, commonpipeline.KindCommand)
	if err != nil {
		return nil, err
	}
	ctx = i.prepareCallContext(ctx, pipe)
	return fl.Run(ctx, commonflow.RunRequest{
		Pipeline: pipe,
		Inputs:   req.Inputs,
		Secrets:  req.Secrets,
	})
}

// Query 同步执行只读的查询型流水线。
func (i *Instance) Query(ctx context.Context, req ExecuteRequest) (*ExecuteResult, error) {
	pipelines, fl, done, err := i.beginOp()
	if err != nil {
		return nil, err
	}
	defer done()
	pipe, err := i.resolvePipeline(ctx, pipelines, req.PipelineName, commonpipeline.KindQuery)
	if err != nil {
		return nil, err
	}
	ctx = i.prepareCallContext(ctx, pipe)
	return fl.Run(ctx, commonflow.RunRequest{
		Pipeline: pipe,
		Inputs:   req.Inputs,
		Secrets:  req.Secrets,
	})
}

// resolvePipeline 按名称从缓存加载流水线并校验其声明及与期望类型是否匹配。
func (i *Instance) resolvePipeline(ctx context.Context, pipelines *pipeline.Repo, name string, expectedKind commonpipeline.PipelineKind) (*Pipeline, error) {
	pipe, err := pipelines.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := pipe.Validate(); err != nil {
		return nil, fmt.Errorf("%w: pipeline %q: %v", ErrInvalidKind, pipe.Name, err)
	}
	if pipe.EffectiveKind() != expectedKind {
		return nil, fmt.Errorf("%w: pipeline %q is a %s, cannot invoke as %s",
			ErrInvalidKind, pipe.Name, pipe.EffectiveKind(), expectedKind)
	}
	return pipe, nil
}

// prepareCallContext 为本次调用挂载或收紧调用预算。
func (i *Instance) prepareCallContext(ctx context.Context, pipe *Pipeline) context.Context {
	budget := callctx.FromContext(ctx)
	if budget == nil {
		budget = callctx.New(i.callLimits)
	}
	budget = budget.Tighten(pipe.MaxDepth, pipe.MaxCalls)
	return callctx.WithBudget(ctx, budget)
}
