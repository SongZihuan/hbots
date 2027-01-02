package botgate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/thejerf/suture/v4"

	commonflow "github.com/SongZihuan/hbots/botgate/common/flow"
	"github.com/SongZihuan/hbots/botgate/flow"
	"github.com/SongZihuan/hbots/botgate/pipeline"
	"github.com/SongZihuan/hbots/botgate/store"
	"github.com/SongZihuan/hbots/contract"
)

const (
	// stateInit 表示实例已完成构造，尚未调用 Serve。
	stateInit = iota
	// stateStarting 表示实例正在 Serve 中打开资源并等待工作流 Worker 就绪。
	stateStarting
	// stateRunning 表示实例已在 Serve 中就绪并对外提供服务。
	stateRunning
	// stateStopped 表示实例的 Serve 已退出并完成资源清理，不可再运行。
	stateStopped
)

// backgroundTask 保存一个在 Serve 前或挂载阶段注册的具名后台任务。
type backgroundTask struct {
	name string
	fn   func(context.Context) error
}

// trackedBackgroundTask 记录插件在 Serve 挂载阶段注册的后台任务及其是否已被 suture 启动。
type trackedBackgroundTask struct {
	task    backgroundTask
	started *atomic.Bool
}

// drainUnstartedBackgrounds 使用已取消的上下文并发排空尚未被 suture 启动的插件后台任务，
// 确保插件在 Register 中申请的资源在 Serve 提前失败或 ctx 就绪前取消时也能得到释放。
func drainUnstartedBackgrounds(tasks []trackedBackgroundTask) {
	if len(tasks) == 0 {
		return
	}
	drainCtx, cancel := context.WithCancel(context.Background())
	cancel()
	var wg sync.WaitGroup
	for _, t := range tasks {
		if t.started.Load() {
			continue
		}
		wg.Add(1)
		go func(fn func(context.Context) error) {
			defer wg.Done()
			_ = fn(drainCtx)
		}(t.task.fn)
	}
	wg.Wait()
}

// flowService 将 common/flow.Engine 适配为 suture.Service。
// 当底层异步编排引擎在 ctx 未取消时启动失败或异常退出，将返回包装了
// suture.ErrTerminateSupervisorTree 的错误以终止整个 Serve 托管树。
type flowService struct {
	engine  commonflow.Engine
	onReady func()
}

// String 返回编排引擎服务的日志名称。
func (s flowService) String() string { return "botgate.flow" }

// Serve 监听底层编排引擎就绪信号并阻塞执行其 Serve 循环。
func (s flowService) Serve(ctx context.Context) error {
	done := make(chan struct{})
	var readyWG sync.WaitGroup
	readyWG.Add(1)
	go func() {
		defer readyWG.Done()
		select {
		case <-s.engine.Ready():
			if ctx.Err() == nil && s.onReady != nil {
				s.onReady()
			}
		case <-done:
		}
	}()
	err := s.engine.Serve(ctx)
	close(done)
	readyWG.Wait()
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("%w: flow engine: %w", suture.ErrTerminateSupervisorTree, err)
	}
	return err
}

// bgService 将 func(ctx) error 后台任务适配为 suture.Service，
// 并在实例就绪后再启动任务以避免任务初始化阶段触发 ErrInvalidState。
type bgService struct {
	name  string
	ready <-chan struct{}
	fn    func(context.Context) error
}

// String 返回后台任务的日志名称。
func (s bgService) String() string {
	if s.name == "" {
		return "botgate.background"
	}
	return s.name
}

// Serve 等待内核就绪或 ctx 取消，随后执行受 suture 托管的后台任务函数。
// 若任务正常返回 nil，则向 suture 返回 suture.ErrDoNotRestart 表示任务已完成且不再重启；
// 返回其它错误时原样透传给 suture，由其按默认退避策略重启或按哨兵错误终止。
func (s bgService) Serve(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ready:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.fn(ctx); err != nil {
		return err
	}
	return suture.ErrDoNotRestart
}

// AddBackground 注册一个受 suture 托管的后台循环任务；仅在 Serve 调用之前生效。
// 语义：
//   - 任务返回普通错误或发生 panic 时，由 suture 按默认策略退避重启；
//   - 任务返回 suture.ErrTerminateSupervisorTree（或包装它）时，整个 Serve 托管树会终止并返回该错误；
//   - 任务返回 nil 或 suture.ErrDoNotRestart（或包装它）时，该任务正常完成且不再重启。
func (i *Instance) AddBackground(name string, fn func(context.Context) error) {
	if i == nil || fn == nil {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state != stateInit {
		return
	}
	i.backgrounds = append(i.backgrounds, backgroundTask{name: name, fn: fn})
}

// Ready 返回一个在持久化工作流 Worker 启动完成后关闭的通道。
func (i *Instance) Ready() <-chan struct{} {
	if i == nil {
		return nil
	}
	return i.ready
}

// Serve 挂载插件、打开数据库、加载流水线、启动 suture.Supervisor 托管异步编排引擎与后台任务并关闭 Ready 通道，
// 阻塞直至 ctx 被取消或发生致命错误；返回前（包括提前失败或 ctx 已取消路径）会等待所有在途操作结束并统一释放插件与内核资源。
// 同一实例只能调用一次 Serve。
// 后台托管语义：
//   - 后台任务返回普通错误或 panic 时，由 suture 按默认策略重启并退避；
//   - 后台任务返回 suture.ErrTerminateSupervisorTree（或包装它）时，整个 Serve 终止并返回该错误；
//   - 后台任务返回 nil 或 suture.ErrDoNotRestart（或包装它）时，该任务正常完成且不再重启；
//   - AddBackground 仅在 Serve 调用之前生效。
func (i *Instance) Serve(ctx context.Context) (retErr error) {
	if i == nil {
		return fmt.Errorf("%w: botgate instance is nil", ErrInvalidState)
	}
	i.mu.Lock()
	if i.state != stateInit {
		i.mu.Unlock()
		return fmt.Errorf("%w: botgate instance can only be served once", ErrInvalidState)
	}
	i.state = stateStarting
	userBackgrounds := append([]backgroundTask(nil), i.backgrounds...)
	plugins := append([]contract.Plugin(nil), i.plugins...)
	i.mu.Unlock()

	var (
		st                *store.SQLiteStore
		fl                commonflow.Engine
		pluginBackgrounds []trackedBackgroundTask
		mountedPlugins    []contract.Plugin
	)
	defer func() {
		i.mu.Lock()
		i.state = stateStopped
		i.mu.Unlock()

		i.opsWG.Wait()

		var closeErrs []error
		drainUnstartedBackgrounds(pluginBackgrounds)
		for idx := len(mountedPlugins) - 1; idx >= 0; idx-- {
			if closer, ok := mountedPlugins[idx].(io.Closer); ok {
				if err := closer.Close(); err != nil {
					closeErrs = append(closeErrs, err)
				}
			}
		}

		if i.sysListExec != nil {
			i.sysListExec.setPipelines(nil)
		}
		if i.sysEmitExec != nil {
			i.sysEmitExec.setWorkflow(nil)
		}
		i.mu.Lock()
		i.store = nil
		i.pipelines = nil
		i.flow = nil
		i.mu.Unlock()

		if fl != nil {
			if err := fl.Close(); err != nil {
				closeErrs = append(closeErrs, err)
			}
		}
		if st != nil {
			if err := st.Close(); err != nil {
				closeErrs = append(closeErrs, err)
			}
		}
		if len(closeErrs) > 0 {
			retErr = errors.Join(retErr, errors.Join(closeErrs...))
		}
	}()

	if err := ctx.Err(); err != nil {
		return err
	}

	reg := &registrar{
		host:     i,
		mounted:  make(map[string]struct{}, len(plugins)),
		onStep:   i.registry.Register,
		onVar:    i.vars.Register,
		onSecret: i.secrets.Register,
		onBackground: func(name string, fn func(ctx context.Context, host contract.Host) error) {
			pluginBackgrounds = append(pluginBackgrounds, trackedBackgroundTask{
				task: backgroundTask{
					name: name,
					fn: func(taskCtx context.Context) error {
						return fn(taskCtx, i)
					},
				},
				started: &atomic.Bool{},
			})
		},
		onMounted: func(p contract.Plugin) {
			mountedPlugins = append(mountedPlugins, p)
		},
	}
	if err := reg.mount(plugins...); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	var err error
	st, err = store.OpenSQLite(i.cfg.DBPath)
	if err != nil {
		return err
	}
	repo, err := pipeline.NewRepo(store.NewPipelineDir(i.cfg.PipelinesDir), i.scriptEngine)
	if err != nil {
		return err
	}
	fl, err = flow.New(flow.Deps{
		WorkflowsDBPath: i.cfg.WorkflowsDBPath,
		WorkerName:      i.cfg.WorkerName,
		Store:           st,
		Vars:            i.vars,
		Secrets:         i.secrets,
		Scripts:         i.scriptEngine,
		Runtime:         i.rtFactory,
	})
	if err != nil {
		return fmt.Errorf("init flow engine: %w", err)
	}

	if i.sysListExec != nil {
		i.sysListExec.setPipelines(repo)
	}
	if i.sysEmitExec != nil {
		i.sysEmitExec.setWorkflow(fl)
	}
	i.mu.Lock()
	i.store = st
	i.pipelines = repo
	i.flow = fl
	i.mu.Unlock()

	var readyOnce sync.Once
	markReady := func() {
		readyOnce.Do(func() {
			i.mu.Lock()
			if i.state == stateStarting {
				i.state = stateRunning
				close(i.ready)
			}
			i.mu.Unlock()
		})
	}

	sup := suture.NewSimple("botgate")
	sup.Add(flowService{
		engine:  fl,
		onReady: markReady,
	})
	for _, bg := range userBackgrounds {
		sup.Add(bgService{
			name:  bg.name,
			ready: i.ready,
			fn:    bg.fn,
		})
	}
	for _, t := range pluginBackgrounds {
		task := t
		sup.Add(bgService{
			name:  task.task.name,
			ready: i.ready,
			fn: func(taskCtx context.Context) error {
				task.started.Store(true)
				return task.task.fn(taskCtx)
			},
		})
	}

	serveErr := sup.Serve(ctx)
	if serveErr == nil && ctx.Err() != nil {
		serveErr = ctx.Err()
	}
	return serveErr
}
