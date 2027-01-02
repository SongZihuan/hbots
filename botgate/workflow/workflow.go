package workflow

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cschleiden/go-workflows/backend"
	"github.com/cschleiden/go-workflows/backend/sqlite"
	"github.com/cschleiden/go-workflows/client"
	"github.com/cschleiden/go-workflows/worker"
	"github.com/cschleiden/go-workflows/workflow"
	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/botgate/common/script"
	commonstore "github.com/SongZihuan/hbots/botgate/common/store"
	"github.com/SongZihuan/hbots/contract"
)

// StartRunRequest 携带启动持久化异步工作流所需的输入、变量、密钥与调用预算。
type StartRunRequest struct {
	RunID      string
	Pipeline   *commonpipeline.Pipeline
	Inputs     map[string]any
	RunVars    map[string]string
	RunSecrets map[string]string
	Budget     *callctx.Snapshot
	CallChain  []contract.CallFrame
	StartStage int
}

// RunnerDeps 汇总构造 Runner 所需的外部依赖与契约接口。
type RunnerDeps struct {
	WorkflowsDBPath string
	WorkerName      string
	Store           commonstore.RunStore
	Vars            contract.ValueResolver
	Secrets         contract.ValueResolver
	Scripts         script.Engine
	Registry        commonruntime.StepRegistry
}

// Runner 是基于 go-workflows 与独立 SQLite 数据库（workflows.db）的持久化工作流执行器。
type Runner struct {
	db       *sql.DB
	backend  backend.Backend
	client   *client.Client
	worker   *worker.Worker
	store    commonstore.RunStore
	vars     contract.ValueResolver
	secrets  contract.ValueResolver
	scripts  script.Engine
	registry commonruntime.StepRegistry
	gate     commonpipeline.Gate

	workerCancel  context.CancelFunc
	workerStarted bool
}

// NewRunner 打开（或创建）workflows.db 并初始化 go-workflows 客户端与 Worker，
// 同时维护用于重启安全 wait_event 路由的 event_watches 表。
func NewRunner(deps RunnerDeps) (*Runner, error) {
	if deps.Scripts == nil {
		return nil, fmt.Errorf("workflow script engine is required")
	}
	workerName := deps.WorkerName
	if workerName == "" {
		workerName = "botgate-main"
	}
	if deps.WorkflowsDBPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(deps.WorkflowsDBPath), 0o755); err != nil {
			return nil, fmt.Errorf("create workflows db dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", deps.WorkflowsDBPath)
	if err != nil {
		return nil, fmt.Errorf("open workflows sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA busy_timeout=5000;"} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS event_watches (
			run_id     TEXT PRIMARY KEY,
			event_name TEXT NOT NULL,
			match_key  TEXT NOT NULL,
			created_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_event_watches_lookup ON event_watches(event_name, match_key);
	`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init event_watches table: %w", err)
	}

	backendOpts := sqlite.WithBackendOptions(
		backend.WithWorkerName(workerName),
		backend.WithStickyTimeout(0),
	)
	b := sqlite.NewSqliteBackendWithDB(db, sqlite.WithApplyMigrations(true), backendOpts)

	c := client.New(b)
	opts := worker.DefaultOptions
	opts.SingleWorkerMode = true
	w := worker.New(b, &opts)

	rt := &Runner{
		db:       db,
		backend:  b,
		client:   c,
		worker:   w,
		store:    deps.Store,
		vars:     deps.Vars,
		secrets:  deps.Secrets,
		scripts:  deps.Scripts,
		registry: deps.Registry,
	}

	if err := rt.registerAll(); err != nil {
		_ = b.Close()
		return nil, err
	}
	return rt, nil
}

// SetGate 绑定异步工作流内 ctx.query 与 ctx.command 调用的 Gate。
func (r *Runner) SetGate(g commonpipeline.Gate) {
	r.gate = g
}

// Start 启动持久化工作流与 Activity Worker。
func (r *Runner) Start(ctx context.Context) error {
	wCtx, cancel := context.WithCancel(ctx)
	r.workerCancel = cancel
	if err := r.worker.Start(wCtx); err != nil {
		cancel()
		return err
	}
	r.workerStarted = true
	return nil
}

// Close 优雅停止 Worker 并关闭 workflows.db。
// 仅在 Start 成功后才可调用 WaitForCompletion，否则未启动的调度器会永久阻塞。
func (r *Runner) Close() error {
	if r.workerCancel != nil {
		r.workerCancel()
	}
	if r.workerStarted {
		_ = r.worker.WaitForCompletion()
		r.workerStarted = false
	}
	return r.backend.Close()
}

// registerAll 向 go-workflows Worker 注册主工作流函数及全部 Activity。
func (r *Runner) registerAll() error {
	if err := r.worker.RegisterWorkflow(r.runPipelineWorkflow); err != nil {
		return err
	}
	acts := []any{
		r.actLog,
		r.actGetVar,
		r.actRegisterEventWatch,
		r.actClearEventWatch,
		r.actUpdateRunStatus,
		r.actExecuteStep,
		r.actQueryPipeline,
		r.actCommandPipeline,
	}
	for _, a := range acts {
		if err := r.worker.RegisterActivity(a); err != nil {
			return err
		}
	}
	return nil
}

// StartRun 创建并启动一个持久化异步工作流实例。
func (r *Runner) StartRun(ctx context.Context, req StartRunRequest) error {
	_, err := r.client.CreateWorkflowInstance(ctx, client.WorkflowInstanceOptions{
		InstanceID: req.RunID,
	}, r.runPipelineWorkflow, workflowInput{
		RunID:        req.RunID,
		PipelineName: req.Pipeline.Name,
		Kind:         req.Pipeline.Kind,
		Mode:         req.Pipeline.Mode,
		FileName:     req.Pipeline.FileName,
		Script:       req.Pipeline.Script,
		Stages:       req.Pipeline.Stages,
		StartStage:   req.StartStage,
		Inputs:       exactJSONMap(req.Inputs),
		RunVars:      req.RunVars,
		RunSecrets:   req.RunSecrets,
		Budget:       req.Budget,
		CallChain:    req.CallChain,
	})
	return err
}

// SignalRun 向指定运行实例投递外部信号。
func (r *Runner) SignalRun(ctx context.Context, runID string, signalName string, payload any) error {
	return r.client.SignalWorkflow(ctx, runID, signalName, payload)
}

// CancelRun 清理事件监听、标记运行已取消并取消底层工作流实例。
func (r *Runner) CancelRun(ctx context.Context, runID string, reason string) error {
	_ = r.deleteEventWatch(ctx, runID)
	_ = r.store.UpdateRunStatus(ctx, runID, commonpipeline.RunCancelled, reason)
	return r.client.CancelWorkflowInstance(ctx, &workflow.Instance{InstanceID: runID})
}

// singleAttemptOpts 是所有确定性 Activity 共用的单次执行选项（禁止隐式重试）。
var singleAttemptOpts = workflow.ActivityOptions{
	RetryOptions: workflow.RetryOptions{
		MaxAttempts: 1,
	},
}

// runPipelineWorkflow 是持久化异步流水线的主工作流函数，按阶段区间驱动脚本执行并维护运行状态。
func (r *Runner) runPipelineWorkflow(ctx workflow.Context, in workflowInput) error {
	_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, r.actUpdateRunStatus, updateRunStatusIn{
		RunID: in.RunID, Status: commonpipeline.RunRunning,
	}).Get(ctx)

	pipe := &commonpipeline.Pipeline{
		Name:     in.PipelineName,
		Kind:     in.Kind,
		Mode:     in.Mode,
		FileName: in.FileName,
		Script:   in.Script,
		Stages:   in.Stages,
	}
	runVars := make(map[string]string, len(in.RunVars))
	for k, v := range in.RunVars {
		runVars[k] = v
	}
	runSecrets := make(map[string]string, len(in.RunSecrets))
	for k, v := range in.RunSecrets {
		runSecrets[k] = v
	}
	bridge := &workflowBridge{
		rt:         r,
		wfCtx:      ctx,
		in:         in,
		budget:     callctx.FromSnapshot(in.Budget),
		runVars:    runVars,
		runSecrets: runSecrets,
		eventCh:    workflow.NewSignalChannel[map[string]any](ctx, SignalEvent),
	}

	endStage := len(in.Stages)
	if endStage == 0 {
		endStage = 2
	}
	_, err := r.scripts.RunStages(pipe, map[string]any(in.Inputs), bridge, in.StartStage, endStage)
	if err != nil {
		_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, r.actUpdateRunStatus, updateRunStatusIn{
			RunID: in.RunID, Status: commonpipeline.RunFailed, ErrMsg: err.Error(),
		}).Get(ctx)
		return err
	}

	_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, r.actUpdateRunStatus, updateRunStatusIn{
		RunID: in.RunID, Status: commonpipeline.RunCompleted,
	}).Get(ctx)
	return nil
}
