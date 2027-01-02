package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/cron"
	"github.com/SongZihuan/hbots/hbots/internal/server/config"
	"github.com/SongZihuan/hbots/hbots/internal/server/opsapi"
	"github.com/SongZihuan/hbots/hook"
	"github.com/SongZihuan/hbots/httpclient"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
	"github.com/SongZihuan/hbots/ticket"
)

// App 持有已打开的 7 个平级业务子系统、BotGate 内核与内存配对管理器。
type App struct {
	cfg           config.Config
	auth          *auth.Service
	secrets       *secret.Service
	notify        *notify.Service
	ticket        *ticket.Service
	cron          *cron.Service
	hook          *hook.Service
	kernel        *botgate.Instance
	pair          *opsapi.PairManager
	ns            string
	startedAt     time.Time
	mu            sync.Mutex
	started       bool
	stopped       bool
	active        atomic.Bool
	hookCloseOnce sync.Once
	hookCloseErr  error
}

// cronJobRunner 与 hookRunner 为便于单元测试替换的定时任务与回调派发钩子。
var cronJobRunner = func(a *App, ctx context.Context, job cron.JobSpec) error {
	return a.runJob(ctx, job)
}

// hookRunner 调用指定实例的入站回调执行入口。
var hookRunner = func(a *App, ctx context.Context, pipeline string, inputs map[string]any) error {
	return a.runHook(ctx, pipeline, inputs)
}

// closeOpenedStores 按打开顺序的逆序关闭已打开的存储，测试可替换以观察关闭顺序。
var closeOpenedStores = closeOpened

// New 打开 7 个业务子系统并将各自插件挂载到 BotGate 内核实例上。
func New(cfg config.Config) (*App, error) {
	if err := cfg.Resolve("."); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	a := &App{
		cfg:  cfg,
		ns:   cfg.Secret.Namespace,
		pair: opsapi.NewPairManager(),
	}
	ok := false
	defer func() {
		if !ok {
			_ = a.closeStores()
		}
	}()
	var err error
	if a.auth, err = auth.NewService(auth.Config{DBPath: cfg.Auth.DBPath, SignKey: cfg.Auth.SignKey}); err != nil {
		return nil, err
	}
	if a.secrets, err = secret.NewService(secret.Config{DBPath: cfg.Secret.DBPath, MasterKey: cfg.Secret.MasterKey, PrivateKey: cfg.Secret.PrivateKey}); err != nil {
		return nil, err
	}
	authSvc := a.auth
	if a.notify, err = notify.NewService(notify.Config{DBPath: cfg.Notify.DBPath, Webhooks: notifyHooks(cfg.Notify.Webhooks), WebhookKey: cfg.Secret.MasterKey, RoleResolver: func(ctx context.Context, role string) ([]string, error) {
		return roleMembers(authSvc, role)
	}}); err != nil {
		return nil, err
	}
	if a.ticket, err = ticket.NewService(ticket.Config{DBPath: cfg.Ticket.DBPath}, nil); err != nil {
		return nil, err
	}
	httpSvc, err := httpclient.NewService(
		httpclient.Config{Timeout: cfg.HTTP.Timeout, MaxResponseBytes: cfg.HTTP.MaxResponseBytes},
		namespacedSecrets{ns: a.ns, inner: a.secrets.Resolver()},
	)
	if err != nil {
		return nil, err
	}
	if cfg.HTTP.Transport != nil {
		httpSvc.Transport = cfg.HTTP.Transport
	}
	if a.cron, err = cron.NewService(cron.Config{
		DBPath:       cfg.Cron.DBPath,
		SyncInterval: cfg.Cron.SyncInterval,
		Jobs:         cronJobs(cfg.Cron.Jobs),
		Runner:       func(ctx context.Context, job cron.JobSpec) error { return cronJobRunner(a, ctx, job) },
	}); err != nil {
		return nil, err
	}
	if len(cfg.Hook.Endpoints) > 0 {
		hookCfg := cfg.Hook
		hookCfg.Secrets = a.secrets.Resolver()
		hookCfg.Runner = func(ctx context.Context, pipeline string, inputs map[string]any) error {
			return hookRunner(a, ctx, pipeline, inputs)
		}
		if a.hook, err = hook.NewService(hookCfg); err != nil {
			return nil, err
		}
	}
	kernelOpts := []botgate.Option{
		botgate.WithPlugin(auth.NewPlugin(a.auth, auth.WithOAuth(cfg.Server.HTTP.PublicURL))),
		botgate.WithPlugin(secret.NewPlugin(a.secrets, a.ns)),
		botgate.WithPlugin(ticket.NewPlugin(a.ticket)),
		botgate.WithPlugin(cron.NewPlugin(a.cron)),
		botgate.WithPlugin(notify.NewPlugin(a.notify)),
		botgate.WithPlugin(httpclient.NewPlugin(httpSvc)),
	}
	if a.hook != nil {
		kernelOpts = append(kernelOpts, botgate.WithPlugin(hook.NewPlugin(a.hook)))
	}
	kernel, err := botgate.New(botgate.Config{DBPath: cfg.Kernel.DBPath, WorkflowsDBPath: cfg.Kernel.WorkflowsDBPath, PipelinesDir: cfg.Kernel.PipelinesDir}, kernelOpts...)
	if err != nil {
		return nil, err
	}
	a.kernel, ok = kernel, true
	return a, nil
}

// Config 返回装配实例使用的配置副本。
func (a *App) Config() config.Config {
	if a == nil {
		return config.Config{}
	}
	return a.cfg
}

// Close 幂等地关闭未运行或已退出的 [*App] 所持有的子系统资源。
func (a *App) Close() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return nil
	}
	a.stopped = true
	a.active.Store(false)
	hookSvc, cronSvc, tickets, inbox, store, users := a.hook, a.cron, a.ticket, a.notify, a.secrets, a.auth
	a.kernel, a.hook, a.cron, a.ticket, a.notify, a.secrets, a.auth = nil, nil, nil, nil, nil, nil, nil
	a.mu.Unlock()

	var hookErr error
	if hookSvc != nil {
		a.hookCloseOnce.Do(func() {
			a.hookCloseErr = hookSvc.Close()
		})
		hookErr = a.hookCloseErr
	}
	return errors.Join(hookErr, closeOpenedStores(cronSvc, tickets, inbox, store, users))
}

// closeHook 停止接收新的 hook 请求并排空处理中的 hook worker，可安全重复调用。
func (a *App) closeHook() error {
	a.hookCloseOnce.Do(func() {
		a.mu.Lock()
		hookSvc := a.hook
		a.mu.Unlock()
		if hookSvc != nil {
			a.hookCloseErr = hookSvc.Close()
		}
	})
	return a.hookCloseErr
}

// closeStores 关闭当前实例持有的 hook 与全部其他子系统存储。
func (a *App) closeStores() error {
	var err error
	if a.hook != nil {
		a.hookCloseOnce.Do(func() {
			a.hookCloseErr = a.hook.Close()
		})
		err = a.hookCloseErr
	}
	return errors.Join(err, closeOpenedStores(a.cron, a.ticket, a.notify, a.secrets, a.auth))
}

// closeOpened 依次关闭非空的 cron、ticket、notify、secret 与 auth 服务。
func closeOpened(cronSvc *cron.Service, tickets *ticket.Service, inbox *notify.Service, store *secret.Service, users *auth.Service) error {
	var errs []error
	if cronSvc != nil {
		errs = append(errs, cronSvc.Close())
	}
	if tickets != nil {
		errs = append(errs, tickets.Close())
	}
	if inbox != nil {
		errs = append(errs, inbox.Close())
	}
	if store != nil {
		errs = append(errs, store.Close())
	}
	if users != nil {
		errs = append(errs, users.Close())
	}
	return errors.Join(errs...)
}

// Ready 返回内核持久化工作流 Worker 启动完成后关闭的通道。
func (a *App) Ready() <-chan struct{} {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	stopped, kernel := a.stopped, a.kernel
	a.mu.Unlock()
	if stopped || kernel == nil {
		return nil
	}
	return kernel.Ready()
}

// Running 报告内核是否已就绪且当前实例仍在运行。
func (a *App) Running() bool {
	if a == nil || !a.active.Load() {
		return false
	}
	a.mu.Lock()
	stopped, kernel := a.stopped, a.kernel
	a.mu.Unlock()
	if stopped || kernel == nil {
		return false
	}
	select {
	case <-kernel.Ready():
		return true
	default:
		return false
	}
}

// Gate 返回底层 BotGate 实例。
func (a *App) Gate() *botgate.Instance {
	return lockGet(a, func() *botgate.Instance { return a.kernel })
}

// Kernel 返回底层 BotGate 实例。
func (a *App) Kernel() *botgate.Instance {
	return lockGet(a, func() *botgate.Instance { return a.kernel })
}

// Auth 返回身份认证子系统服务。
func (a *App) Auth() *auth.Service { return lockGet(a, func() *auth.Service { return a.auth }) }

// Secrets 返回密文密钥子系统服务。
func (a *App) Secrets() *secret.Service {
	return lockGet(a, func() *secret.Service { return a.secrets })
}

// Notify 返回通知子系统服务。
func (a *App) Notify() *notify.Service { return lockGet(a, func() *notify.Service { return a.notify }) }

// Tickets 返回审批工单子系统服务。
func (a *App) Tickets() *ticket.Service {
	return lockGet(a, func() *ticket.Service { return a.ticket })
}

// Cron 返回定时任务子系统服务。
func (a *App) Cron() *cron.Service { return lockGet(a, func() *cron.Service { return a.cron }) }

// Hook 返回入站 Webhook 子系统服务；未配置端点时返回 nil。
func (a *App) Hook() *hook.Service { return lockGet(a, func() *hook.Service { return a.hook }) }

// Pair 返回实例默认的内存配对管理器。
func (a *App) Pair() *opsapi.PairManager {
	return lockGet(a, func() *opsapi.PairManager { return a.pair })
}

// HookHandler 返回由 hook 模块装配的 HTTP 处理器；未配置端点时返回 nil。
func (a *App) HookHandler() http.Handler {
	svc := a.Hook()
	if svc == nil {
		return nil
	}
	return hook.Handler(svc)
}

// ReplayHooks 触发已持久化但尚未完成的 hook 事件重放。
func (a *App) ReplayHooks() {
	if svc := a.Hook(); svc != nil {
		svc.Replay()
	}
}

// lockGet 在实例写锁保护下读取子系统句柄；实例为空或已停止时返回零值。
func lockGet[T any](a *App, get func() T) T {
	var zero T
	if a == nil {
		return zero
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		return zero
	}
	return get()
}

// runHook 以不附加用户身份的方式触发入站回调流水线。
func (a *App) runHook(ctx context.Context, pipeline string, inputs map[string]any) error {
	gateAPI := a.Gate()
	if gateAPI == nil {
		return fmt.Errorf("kernel is closed")
	}
	req := botgate.ExecuteRequest{PipelineName: pipeline, Inputs: inputs}
	_, err := gateAPI.Command(ctx, req)
	if errors.Is(err, botgate.ErrInvalidKind) {
		_, err = gateAPI.Query(ctx, req)
	}
	return err
}

// runJob 附加进程内 cron 触发令牌并执行定时任务流水线。
func (a *App) runJob(ctx context.Context, job cron.JobSpec) error {
	name, _ := job.Payload["pipeline"].(string)
	if strings.TrimSpace(name) == "" {
		name = job.Name
	}
	gateAPI := a.Gate()
	if gateAPI == nil {
		return fmt.Errorf("kernel is closed")
	}
	inputs := make(map[string]any, len(job.Payload))
	for key, value := range job.Payload {
		if key != "pipeline" {
			inputs[key] = value
		}
	}
	var secrets map[string]string
	if cronSvc := a.Cron(); cronSvc != nil {
		if tok := cronSvc.TriggerToken(); tok != "" {
			secrets = map[string]string{"cron_token": tok}
		}
	}
	req := botgate.ExecuteRequest{PipelineName: name, Inputs: inputs, Secrets: secrets}
	_, err := gateAPI.Command(ctx, req)
	if errors.Is(err, botgate.ErrInvalidKind) {
		_, err = gateAPI.Query(ctx, req)
	}
	return err
}

// namespacedSecrets 将单命名空间密钥解析器包装为带命名空间校验的 [contract.ValueResolver]。
type namespacedSecrets struct {
	ns    string
	inner secret.Resolver
}

// Get 校验命名空间匹配后委托给底层密钥解析器。
func (s namespacedSecrets) Get(ctx context.Context, namespace, key string) (string, error) {
	if namespace != "" && namespace != s.ns {
		return "", fmt.Errorf("secret namespace %q is not available", namespace)
	}
	return s.inner.Get(ctx, key)
}

// roleMembers 查询并返回拥有指定角色的全部活跃用户 ID。
func roleMembers(authSvc *auth.Service, role string) ([]string, error) {
	if authSvc == nil {
		return nil, fmt.Errorf("auth service unavailable")
	}
	users, err := authSvc.ListUsers()
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0)
	for _, user := range users {
		if user.Status != "active" {
			continue
		}
		for _, have := range user.Roles {
			if have == role {
				ids = append(ids, user.ID)
				break
			}
		}
	}
	return ids, nil
}

// notifyHooks 将装配层静态 Webhook 配置转换为 notify 子系统配置切片。
func notifyHooks(in []config.NotifyWebhook) []notify.WebhookConfig {
	out := make([]notify.WebhookConfig, len(in))
	for i, h := range in {
		out[i] = notify.WebhookConfig{URL: h.URL, Secret: h.Secret, Headers: h.Headers}
	}
	return out
}

// cronJobs 将装配层静态定时任务配置转换为 cron 子系统任务规格切片。
func cronJobs(in []config.CronJob) []cron.JobSpec {
	out := make([]cron.JobSpec, len(in))
	for i, job := range in {
		out[i] = cron.JobSpec{Name: job.Name, Schedule: job.Schedule, Interval: job.Interval, Immediate: job.Immediate, Payload: job.Payload}
	}
	return out
}

// 编译期断言 namespacedSecrets 满足 contract.ValueResolver 接口。
var _ contract.ValueResolver = namespacedSecrets{}
