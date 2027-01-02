package flow

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/cschleiden/go-workflows/backend"
	"github.com/cschleiden/go-workflows/backend/sqlite"
	"github.com/cschleiden/go-workflows/client"
	"github.com/cschleiden/go-workflows/worker"
	"github.com/cschleiden/go-workflows/workflow"
	_ "modernc.org/sqlite"

	"github.com/SongZihuan/hbots/botgate/common/callctx"
	commonflow "github.com/SongZihuan/hbots/botgate/common/flow"
	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonruntime "github.com/SongZihuan/hbots/botgate/common/runtime"
	"github.com/SongZihuan/hbots/contract"
)

// initAsync 打开（或创建）workflows.db 并初始化 go-workflows 客户端与 Worker，
// 同时维护用于重启安全 wait_event 路由的 event_watches 表。
func (e *Engine) initAsync(workflowsDBPath, workerName string) error {
	if workerName == "" {
		workerName = "botgate-main"
	}
	if workflowsDBPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(workflowsDBPath), 0o755); err != nil {
			return fmt.Errorf("create workflows db dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", workflowsDBPath)
	if err != nil {
		return fmt.Errorf("open workflows sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA busy_timeout=5000;"} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return fmt.Errorf("exec %s: %w", p, err)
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
		return fmt.Errorf("init event_watches table: %w", err)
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

	e.db = db
	e.backend = b
	e.client = c
	e.worker = w

	if err := e.registerAll(); err != nil {
		_ = b.Close()
		return err
	}
	return nil
}

// markReady 以幂等方式关闭 ready 通道，通知调用方工作流 Worker 已就绪。
func (e *Engine) markReady() {
	e.readyOnce.Do(func() {
		if e.ready != nil {
			close(e.ready)
		}
	})
}

// Ready 返回在持久化工作流 Worker 启动完成后关闭的通道。
func (e *Engine) Ready() <-chan struct{} {
	if e == nil {
		return nil
	}
	return e.ready
}

// Serve 启动持久化工作流与 Activity Worker，关闭 Ready 通道并阻塞至 ctx 取消，
// 返回前等待在途工作流与 Activity 排空。
func (e *Engine) Serve(ctx context.Context) error {
	if e.worker == nil {
		e.markReady()
		<-ctx.Done()
		return ctx.Err()
	}
	if err := e.worker.Start(ctx); err != nil {
		return err
	}
	e.markReady()
	<-ctx.Done()
	if err := e.worker.WaitForCompletion(); err != nil {
		return err
	}
	return ctx.Err()
}

// Close 释放底层 backend 与 workflows.db 资源。
func (e *Engine) Close() error {
	if e.backend != nil {
		return e.backend.Close()
	}
	return nil
}

// registerAll 向 go-workflows Worker 注册主工作流函数及全部 Activity。
func (e *Engine) registerAll() error {
	if err := e.worker.RegisterWorkflow(e.runPipelineWorkflow); err != nil {
		return err
	}
	acts := []any{
		e.actLog,
		e.actGetVar,
		e.actRegisterEventWatch,
		e.actClearEventWatch,
		e.actUpdateRunStatus,
		e.actExecuteStep,
		e.actQueryPipeline,
		e.actCommandPipeline,
	}
	for _, a := range acts {
		if err := e.worker.RegisterActivity(a); err != nil {
			return err
		}
	}
	return nil
}

// startAsyncRequest 执行异步前置门禁预检、创建运行记录并启动持久化异步工作流。
func (e *Engine) startAsyncRequest(ctx context.Context, pipe *commonpipeline.Pipeline, inputs map[string]any, secrets map[string]string) (*commonpipeline.ExecuteResult, error) {
	if e.client == nil {
		return nil, fmt.Errorf("async workflow engine not initialized")
	}

	var (
		startStage int
		runVars    map[string]string
		runSecrets = copySecrets(secrets)
	)
	if pipe.Script != "" {
		preRes, err := e.runPreFlightGuards(ctx, pipe, inputs, secrets)
		if err != nil {
			return nil, err
		}
		startStage = preRes.nextStage
		runVars = preRes.runVars
		runSecrets = preRes.runSecrets
	}

	run, err := e.createRun(ctx, pipe, inputs, runVars["actor_id"])
	if err != nil {
		return nil, err
	}

	if err := e.startAsyncRun(ctx, workflowInput{
		RunID:        run.ID,
		PipelineName: pipe.Name,
		Kind:         pipe.Kind,
		Mode:         pipe.Mode,
		FileName:     pipe.FileName,
		Script:       pipe.Script,
		Stages:       pipe.Stages,
		StartStage:   startStage,
		Inputs:       exactJSONMap(inputs),
		RunVars:      runVars,
		RunSecrets:   runSecrets,
		Budget:       callctx.FromContext(ctx).Snapshot(),
		CallChain:    contract.CallChainFromContext(ctx),
	}); err != nil {
		_ = e.store.UpdateRunStatus(ctx, run.ID, commonpipeline.RunFailed, err.Error())
		return nil, err
	}

	return &commonpipeline.ExecuteResult{
		RunID:  run.ID,
		Status: commonpipeline.RunPending,
	}, nil
}

// startAsyncRun 创建并启动一个持久化异步工作流实例。
func (e *Engine) startAsyncRun(ctx context.Context, in workflowInput) error {
	_, err := e.client.CreateWorkflowInstance(ctx, client.WorkflowInstanceOptions{
		InstanceID: in.RunID,
	}, e.runPipelineWorkflow, in)
	return err
}

// SignalRun 向指定运行实例投递外部信号。
func (e *Engine) SignalRun(ctx context.Context, runID string, signalName string, payload any) error {
	if e.client == nil {
		return fmt.Errorf("async workflow engine not initialized")
	}
	return e.client.SignalWorkflow(ctx, runID, signalName, payload)
}

// CancelRun 清理事件监听、标记运行已取消并取消底层工作流实例。
func (e *Engine) CancelRun(ctx context.Context, runID string, reason string) error {
	if e.client == nil {
		return fmt.Errorf("async workflow engine not initialized")
	}
	_ = e.deleteEventWatch(ctx, runID)
	_ = e.store.UpdateRunStatus(ctx, runID, commonpipeline.RunCancelled, reason)
	return e.client.CancelWorkflowInstance(ctx, &workflow.Instance{InstanceID: runID})
}

// singleAttemptOpts 是所有确定性 Activity 共用的单次执行选项（禁止隐式重试）。
var singleAttemptOpts = workflow.ActivityOptions{
	RetryOptions: workflow.RetryOptions{
		MaxAttempts: 1,
	},
}

// runPipelineWorkflow 是持久化异步流水线的主工作流函数，
// 通过 runtime.Factory 创建共用会话并注入确定性 Activity 与等待钩子，然后调用共享的 runStages 驱动执行。
func (e *Engine) runPipelineWorkflow(ctx workflow.Context, in workflowInput) error {
	_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, e.actUpdateRunStatus, updateRunStatusIn{
		RunID: in.RunID, Status: commonpipeline.RunRunning,
	}).Get(ctx)

	kind := in.Kind
	if kind == "" {
		kind = commonpipeline.KindCommand
	}
	mode := in.Mode
	if mode == "" {
		mode = commonpipeline.ModeAsync
	}
	pipe := &commonpipeline.Pipeline{
		Name:     in.PipelineName,
		Kind:     kind,
		Mode:     mode,
		FileName: in.FileName,
		Script:   in.Script,
		Stages:   in.Stages,
	}

	eventCh := workflow.NewSignalChannel[map[string]any](ctx, commonflow.SignalEvent)
	sess := e.runtime.NewSession(context.Background(), commonruntime.SessionOptions{
		RunID:          in.RunID,
		Pipeline:       pipe,
		Mode:           mode,
		Inputs:         map[string]any(in.Inputs),
		InitialVars:    in.RunVars,
		InitialSecrets: in.RunSecrets,
		Budget:         in.Budget,
		CallChain:      in.CallChain,
		Hooks: commonruntime.Hooks{
			Log: func(pipelineName, runID, msg string) error {
				_, err := workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, e.actLog, logIn{
					PipelineName: pipelineName,
					RunID:        runID,
					Message:      msg,
				}).Get(ctx)
				return err
			},
			GetVar: func(namespace, key string) (string, error) {
				return workflow.ExecuteActivity[string](ctx, singleAttemptOpts, e.actGetVar, getVarIn{
					Namespace: namespace,
					Key:       key,
				}).Get(ctx)
			},
			ExecuteStep: func(call commonruntime.StepCall) (commonruntime.StepResult, error) {
				out, err := workflow.ExecuteActivity[execStepOut](ctx, singleAttemptOpts, e.actExecuteStep, execStepIn{
					RunID:        call.RunID,
					PipelineName: call.PipelineName,
					ActorID:      call.ActorID,
					Kind:         call.Kind,
					Mode:         call.Mode,
					Inputs:       exactJSONMap(call.Inputs),
					Budget:       call.Budget,
					CallChain:    call.CallChain,
					RunVars:      call.RunVars,
					RunSecrets:   call.RunSecrets,
					Stage:        call.Stage,
					Step:         call.Step,
				}).Get(ctx)
				if err != nil {
					return commonruntime.StepResult{}, err
				}
				return commonruntime.StepResult{
					Output:          out.Output,
					RunVarsDelta:    out.RunVarsDelta,
					RunSecretsDelta: out.RunSecretsDelta,
				}, nil
			},
			QueryPipeline: func(call commonruntime.SubPipelineCall) (map[string]any, error) {
				return workflow.ExecuteActivity[map[string]any](ctx, singleAttemptOpts, e.actQueryPipeline, subPipelineIn{
					PipelineName: call.PipelineName,
					Inputs:       exactJSONMap(call.Inputs),
					Secrets:      call.Secrets,
					Budget:       call.Budget,
					CallChain:    call.CallChain,
				}).Get(ctx)
			},
			CommandPipeline: func(call commonruntime.SubPipelineCall) (map[string]any, error) {
				return workflow.ExecuteActivity[map[string]any](ctx, singleAttemptOpts, e.actCommandPipeline, subPipelineIn{
					PipelineName: call.PipelineName,
					Inputs:       exactJSONMap(call.Inputs),
					Secrets:      call.Secrets,
					Budget:       call.Budget,
					CallChain:    call.CallChain,
				}).Get(ctx)
			},
			Sleep: func(d time.Duration) error {
				return e.asyncSleep(ctx, in.RunID, d)
			},
			WaitEvent: func(eventName, matchKey string, timeout time.Duration) (map[string]any, bool, error) {
				return e.asyncWaitEvent(ctx, eventCh, in.RunID, eventName, matchKey, timeout)
			},
		},
	})

	endStage := len(in.Stages)
	if endStage == 0 {
		endStage = len(pipe.EffectiveStages())
	}
	if _, err := e.runStages(pipe, map[string]any(in.Inputs), sess, in.StartStage, endStage); err != nil {
		_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, e.actUpdateRunStatus, updateRunStatusIn{
			RunID: in.RunID, Status: commonpipeline.RunFailed, ErrMsg: err.Error(),
		}).Get(ctx)
		return err
	}

	_, _ = workflow.ExecuteActivity[bool](ctx, singleAttemptOpts, e.actUpdateRunStatus, updateRunStatusIn{
		RunID: in.RunID, Status: commonpipeline.RunCompleted,
	}).Get(ctx)
	return nil
}

// asyncSleep 将运行状态置为 waiting 并调度持久化定时器挂起指定时长。
func (e *Engine) asyncSleep(wfCtx workflow.Context, runID string, d time.Duration) error {
	_, _ = workflow.ExecuteActivity[bool](wfCtx, singleAttemptOpts, e.actUpdateRunStatus, updateRunStatusIn{
		RunID: runID, Status: commonpipeline.RunWaiting,
	}).Get(wfCtx)

	_, err := workflow.ScheduleTimer(wfCtx, d).Get(wfCtx)

	_, _ = workflow.ExecuteActivity[bool](wfCtx, singleAttemptOpts, e.actUpdateRunStatus, updateRunStatusIn{
		RunID: runID, Status: commonpipeline.RunRunning,
	}).Get(wfCtx)
	return err
}

// asyncWaitEvent 持久化事件监听并等待外部信号到达或超时，随后清理监听并恢复 running 状态。
func (e *Engine) asyncWaitEvent(wfCtx workflow.Context, eventCh workflow.Channel[map[string]any], runID, eventName, matchKey string, timeout time.Duration) (map[string]any, bool, error) {
	if _, err := workflow.ExecuteActivity[bool](wfCtx, singleAttemptOpts, e.actRegisterEventWatch, registerEventWatchIn{
		RunID:     runID,
		EventName: eventName,
		MatchKey:  matchKey,
	}).Get(wfCtx); err != nil {
		return nil, false, err
	}

	var (
		timedOut bool
		payload  map[string]any
	)
	if timeout > 0 {
		tCtx, cancelTimer := workflow.WithCancel(wfCtx)
		tFuture := workflow.ScheduleTimer(tCtx, timeout)
		workflow.Select(wfCtx,
			workflow.Await(tFuture, func(_ workflow.Context, _ workflow.Future[any]) {
				timedOut = true
			}),
			workflow.Receive(eventCh, func(_ workflow.Context, p map[string]any, _ bool) {
				cancelTimer()
				payload = p
			}),
		)
	} else {
		p, _ := eventCh.Receive(wfCtx)
		payload = p
	}

	_, _ = workflow.ExecuteActivity[bool](wfCtx, singleAttemptOpts, e.actClearEventWatch, runID).Get(wfCtx)
	_, _ = workflow.ExecuteActivity[bool](wfCtx, singleAttemptOpts, e.actUpdateRunStatus, updateRunStatusIn{
		RunID: runID, Status: commonpipeline.RunRunning,
	}).Get(wfCtx)

	return payload, timedOut, nil
}
