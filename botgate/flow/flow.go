package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/cschleiden/go-workflows/backend"
	"github.com/cschleiden/go-workflows/client"
	"github.com/cschleiden/go-workflows/worker"

	commonflow "github.com/SongZihuan/hbots/botgate/common/flow"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	commonscript "github.com/SongZihuan/hbots/botgate/common/script"
	commonstore "github.com/SongZihuan/hbots/botgate/common/store"
	"github.com/SongZihuan/hbots/botgate/common/value"
	"github.com/SongZihuan/hbots/contract"
)

// idGenerator 用于生成新的运行记录 ID。
type idGenerator func() string

// Deps 汇总构造统一编排引擎 Engine 所需的全部依赖与契约接口。
type Deps struct {
	WorkflowsDBPath string
	WorkerName      string
	Store           commonstore.RunStore
	Vars            contract.ValueResolver
	Secrets         contract.ValueResolver
	Scripts         commonscript.Engine
	Runtime         commonruntime.Factory
	Registry        commonruntime.StepRegistry
	NewID           idGenerator
}

// Engine 实现 common/flow.Engine，在同一编排层内统一处理同步 query/command 与持久化异步 command。
type Engine struct {
	db       *sql.DB
	backend  backend.Backend
	client   *client.Client
	worker   *worker.Worker
	store    commonstore.RunStore
	vars     contract.ValueResolver
	secrets  contract.ValueResolver
	scripts  commonscript.Engine
	runtime  commonruntime.Factory
	registry commonruntime.StepRegistry
	newID    idGenerator

	workerCancel  context.CancelFunc
	workerStarted bool
}

var _ commonflow.Engine = (*Engine)(nil)

// New 创建统一编排引擎，并初始化 workflows.db 及持久化异步工作流 Worker。
func New(deps Deps) (*Engine, error) {
	if deps.Scripts == nil {
		return nil, fmt.Errorf("flow script engine is required")
	}
	if deps.Runtime == nil {
		return nil, fmt.Errorf("flow runtime factory is required")
	}
	idGen := deps.NewID
	if idGen == nil {
		idGen = func() string {
			return fmt.Sprintf("%d", time.Now().UnixNano())
		}
	}
	e := &Engine{
		store:    deps.Store,
		vars:     deps.Vars,
		secrets:  deps.Secrets,
		scripts:  deps.Scripts,
		runtime:  deps.Runtime,
		registry: deps.Registry,
		newID:    idGen,
	}
	if deps.WorkflowsDBPath != "" {
		if err := e.initAsync(deps.WorkflowsDBPath, deps.WorkerName); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// Run 根据流水线声明的类型与执行模式统一调度执行：
//   - query：同步内联执行，不创建 runs 记录，返回 RunCompleted 与 Output；
//   - async command：先同步跑前置 guard_* 预检，创建运行记录后投递持久化工作流，返回 RunPending 与 RunID；
//   - sync command：创建运行记录后同步内联执行，返回 RunCompleted、RunID 与 Output。
func (e *Engine) Run(ctx context.Context, req commonflow.RunRequest) (*commonpipeline.ExecuteResult, error) {
	pipe := req.Pipeline
	if pipe == nil {
		return nil, fmt.Errorf("%w: pipeline is nil", commonpipeline.ErrInvalidKind)
	}
	if pipe.EffectiveKind() == commonpipeline.KindQuery {
		return e.runSyncQuery(ctx, pipe, req.Inputs, req.Secrets)
	}
	if pipe.ShouldRunAsync() {
		return e.startAsyncRequest(ctx, pipe, req.Inputs, req.Secrets)
	}
	run, err := e.createRun(ctx, pipe, req.Inputs, "")
	if err != nil {
		return nil, err
	}
	return e.executeSyncCommand(ctx, pipe, run, req.Secrets)
}

// createRun 创建一条 pending 状态的运行记录并写入存储。
func (e *Engine) createRun(ctx context.Context, pipe *commonpipeline.Pipeline, inputs map[string]any, actorID string) (*commonpipeline.Run, error) {
	if e.store == nil {
		return nil, fmt.Errorf("run store not configured")
	}
	now := time.Now().UTC()
	run := &commonpipeline.Run{
		ID:           e.newID(),
		PipelineName: pipe.Name,
		ActorID:      actorID,
		Inputs:       inputs,
		Status:       commonpipeline.RunPending,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := e.store.CreateRun(ctx, run); err != nil {
		return nil, err
	}
	return run, nil
}

// runStages 按顺序执行流水线的 [startIdx, endIdx) 阶段区间，
// 为每个阶段包装运行时并实施 Fail-Closed 门禁判断（使用 errors.Is）与审计日志。
func (e *Engine) runStages(pipe *commonpipeline.Pipeline, inputs map[string]any, rt commonruntime.Runtime, startIdx, endIdx int) (map[string]any, error) {
	stages := pipe.EffectiveStages()
	if startIdx < 0 {
		startIdx = 0
	}
	if endIdx > len(stages) {
		endIdx = len(stages)
	}
	var lastOut map[string]any
	for i := startIdx; i < endIdx; i++ {
		st := stages[i]
		isGuard := st.Kind == commonpipeline.StageGuard
		stageRT := e.runtime.ForStage(rt, st.Name, isGuard)
		res, err := e.scripts.RunStage(pipe, st, inputs, stageRT)
		if isGuard {
			actor, _ := rt.GetVar(value.RunNamespace, "actor_id")
			if err != nil {
				_ = rt.Log(fmt.Sprintf("[audit] stage=%s actor=%s result=deny reason=%v", st.Name, actor, err))
				if !errors.Is(err, commonpipeline.ErrGuardDenied) {
					return nil, fmt.Errorf("%w: stage %q: %w", commonpipeline.ErrGuardDenied, st.Name, err)
				}
				return nil, err
			}
			if !res.Allowed {
				reason := fmt.Sprintf("stage %q must explicitly return True (got %s)", st.Name, res.ReturnType)
				_ = rt.Log(fmt.Sprintf("[audit] stage=%s actor=%s result=deny reason=%s", st.Name, actor, reason))
				return nil, fmt.Errorf("%w: %s", commonpipeline.ErrGuardDenied, reason)
			}
			_ = rt.Log(fmt.Sprintf("[audit] stage=%s actor=%s result=allow", st.Name, actor))
			continue
		}
		if err != nil {
			return nil, err
		}
		lastOut = res.Output
	}
	if lastOut == nil {
		return map[string]any{}, nil
	}
	return lastOut, nil
}
