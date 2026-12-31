package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/cron"
	"github.com/SongZihuan/hbots/hook"
	"github.com/SongZihuan/hbots/httpclient"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
	"github.com/SongZihuan/hbots/ticket"
)

// App assembles the six peer subsystems onto the BotGate facade.
type App struct {
	auth      *auth.Service
	secrets   *secret.Service
	notify    *notify.Service
	ticket    *ticket.Service
	cron      *cron.Service
	hook      *hook.Service
	kernel    *botgate.Instance
	ns        string
	mu        sync.Mutex
	started   bool
	stopping  bool
	stopped   bool
	stopDone  chan struct{}
	runCancel context.CancelFunc
	runDone   chan struct{}
}

var cronJobRunner = func(a *App, ctx context.Context, job cron.JobSpec) error {
	return a.runJob(ctx, job)
}

// New opens the six subsystems and mounts their NewPlugin adapters on botgate.
func New(cfg Config) (*App, error) {
	if err := cfg.resolve("."); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	a := &App{ns: cfg.Secret.Namespace}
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
			return a.runHook(ctx, pipeline, inputs)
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

func (a *App) Start(ctx context.Context) error {
	if a == nil {
		return fmt.Errorf("app is nil")
	}
	a.mu.Lock()
	if a.stopped || a.stopping || a.started || a.kernel == nil {
		a.mu.Unlock()
		return fmt.Errorf("app is not startable")
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	a.started = true
	a.runCancel = cancel
	a.runDone = done
	kernel := a.kernel
	a.mu.Unlock()
	defer func() {
		cancel()
		close(done)
	}()
	return kernel.Run(runCtx)
}

func (a *App) Stop(context.Context) error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return nil
	}
	if a.stopping {
		done := a.stopDone
		a.mu.Unlock()
		<-done
		return nil
	}
	a.stopping = true
	stopDone := make(chan struct{})
	a.stopDone = stopDone
	runCancel, runDone := a.runCancel, a.runDone
	a.mu.Unlock()
	defer close(stopDone)

	// Stop supervised background loops (including cron) and wait for in-flight
	// jobs to drain while Gate()/Kernel() remain open and accessible.
	if runCancel != nil {
		runCancel()
	}
	if runDone != nil {
		<-runDone
	}

	// Drain hook workers while Gate() is still available.
	a.mu.Lock()
	hookSvc := a.hook
	a.mu.Unlock()
	var err error
	if hookSvc != nil {
		err = hookSvc.Close()
	}

	a.mu.Lock()
	a.stopped = true
	kernel := a.kernel
	cronSvc, tickets, inbox, store, users := a.cron, a.ticket, a.notify, a.secrets, a.auth
	a.kernel, a.cron, a.hook, a.ticket, a.notify, a.secrets, a.auth = nil, nil, nil, nil, nil, nil, nil
	a.mu.Unlock()

	if kernel != nil {
		err = errors.Join(err, kernel.Close())
	}
	return errors.Join(err, closeOpened(cronSvc, tickets, inbox, store, users))
}

func (a *App) closeStores() error {
	var err error
	if a.hook != nil {
		err = a.hook.Close()
	}
	return errors.Join(err, closeOpened(a.cron, a.ticket, a.notify, a.secrets, a.auth))
}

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

// Ready returns a channel that is closed once the kernel workflow worker has started.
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

// Running reports whether the kernel workflow worker has started and the app is still running.
func (a *App) Running() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	started, stopping, stopped, kernel, runDone := a.started, a.stopping, a.stopped, a.kernel, a.runDone
	a.mu.Unlock()
	if !started || stopping || stopped || kernel == nil {
		return false
	}
	if runDone != nil {
		select {
		case <-runDone:
			return false
		default:
		}
	}
	select {
	case <-kernel.Ready():
		return true
	default:
		return false
	}
}

func (a *App) Gate() *botgate.Instance {
	return lockGet(a, func() *botgate.Instance { return a.kernel })
}

func (a *App) Auth() *auth.Service { return lockGet(a, func() *auth.Service { return a.auth }) }
func (a *App) Secrets() *secret.Service {
	return lockGet(a, func() *secret.Service { return a.secrets })
}
func (a *App) Notify() *notify.Service { return lockGet(a, func() *notify.Service { return a.notify }) }
func (a *App) Tickets() *ticket.Service {
	return lockGet(a, func() *ticket.Service { return a.ticket })
}
func (a *App) Cron() *cron.Service { return lockGet(a, func() *cron.Service { return a.cron }) }
func (a *App) Hook() *hook.Service { return lockGet(a, func() *hook.Service { return a.hook }) }

// HookHandler returns the HTTP handler assembled from the hook module.
func (a *App) HookHandler() http.Handler {
	svc := a.Hook()
	if svc == nil {
		return nil
	}
	return hook.Handler(svc)
}

// ReplayHooks reprocesses hook events that were persisted but not finished.
func (a *App) ReplayHooks() {
	if svc := a.Hook(); svc != nil {
		svc.Replay()
	}
}

func (a *App) Kernel() *botgate.Instance {
	return lockGet(a, func() *botgate.Instance { return a.kernel })
}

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

// namespacedSecrets adapts secret.Resolver (a single-namespace ValueProvider)
// to the contract.ValueResolver required by httpclient.
type namespacedSecrets struct {
	ns    string
	inner secret.Resolver
}

func (s namespacedSecrets) Get(ctx context.Context, namespace, key string) (string, error) {
	if namespace != "" && namespace != s.ns {
		return "", fmt.Errorf("secret namespace %q is not available", namespace)
	}
	return s.inner.Get(ctx, key)
}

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

func notifyHooks(in []NotifyWebhook) []notify.WebhookConfig {
	out := make([]notify.WebhookConfig, len(in))
	for i, hook := range in {
		out[i] = notify.WebhookConfig{URL: hook.URL, Secret: hook.Secret, Headers: hook.Headers}
	}
	return out
}

func cronJobs(in []CronJob) []cron.JobSpec {
	out := make([]cron.JobSpec, len(in))
	for i, job := range in {
		out[i] = cron.JobSpec{Name: job.Name, Schedule: job.Schedule, Interval: job.Interval, Immediate: job.Immediate, Payload: job.Payload}
	}
	return out
}

var _ contract.ValueResolver = namespacedSecrets{}
