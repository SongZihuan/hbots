package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/contract"
	"github.com/SongZihuan/hbots/cron"
	"github.com/SongZihuan/hbots/httpclient"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
	"github.com/SongZihuan/hbots/ticket"
)

// App assembles the six peer subsystems onto the BotGate facade.
type App struct {
	auth    *auth.Service
	secrets *secret.Service
	http    *httpclient.Service
	notify  *notify.Service
	ticket  *ticket.Service
	cron    *cron.Service
	kernel  *botgate.Instance
	ns      string
	mu      sync.Mutex
	started bool
	stopped bool
}

// New opens the six subsystems and mounts their NewPlugin adapters on botgate.
func New(cfg Config) (*App, error) {
	if cfg.Workspace != "" || !filepath.IsAbs(cfg.Kernel.DBPath) {
		base := cfg.Workspace
		if base == "" {
			base = "."
		}
		if err := cfg.resolve(base); err != nil {
			return nil, err
		}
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
	if a.auth, err = auth.New(auth.Config{DBPath: cfg.Auth.DBPath, SignKey: cfg.Auth.SignKey}); err != nil {
		return nil, err
	}
	if a.secrets, err = secret.New(secret.Config{DBPath: cfg.Secret.DBPath, MasterKey: cfg.Secret.MasterKey, PrivateKey: cfg.Secret.PrivateKey}); err != nil {
		return nil, err
	}
	if a.notify, err = notify.Open(notify.Config{DBPath: cfg.Notify.DBPath, Webhooks: notifyHooks(cfg.Notify.Webhooks)}); err != nil {
		return nil, err
	}
	if a.ticket, err = ticket.Open(ticket.Config{DBPath: cfg.Ticket.DBPath}, ticketSink{notify: a.notify}); err != nil {
		return nil, err
	}
	if a.http, err = httpclient.New(httpclient.Config{Timeout: cfg.HTTP.Timeout, MaxResponseBytes: cfg.HTTP.MaxResponseBytes, Secrets: httpRules(cfg.HTTP.Secrets)}, namespacedSecrets{ns: a.ns, inner: a.secrets.Resolver()}); err != nil {
		return nil, err
	}
	if a.cron, err = cron.New(cron.Config{DBPath: cfg.Cron.DBPath, SyncInterval: cfg.Cron.SyncInterval, Jobs: cronJobs(cfg.Cron.Jobs), Runner: a.runJob}); err != nil {
		return nil, err
	}
	kernel, err := botgate.New(botgate.Config{DBPath: cfg.Kernel.DBPath, WorkflowsDBPath: cfg.Kernel.WorkflowsDBPath, PipelinesDir: cfg.Kernel.PipelinesDir},
		botgate.WithPlugin(auth.NewPlugin(a.auth)),
		botgate.WithPlugin(secret.NewPlugin(a.secrets, a.ns)),
		botgate.WithPlugin(ticket.NewPlugin(a.ticket)),
		botgate.WithPlugin(cron.NewPlugin(a.cron)),
		botgate.WithPlugin(notify.NewPlugin(a.notify)),
		botgate.WithPlugin(httpclient.NewPlugin(a.http)),
	)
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
	if a.stopped || a.started || a.kernel == nil {
		a.mu.Unlock()
		return fmt.Errorf("app is not startable")
	}
	a.started = true
	kernel := a.kernel
	a.mu.Unlock()
	return kernel.Run(ctx)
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
	a.stopped = true
	kernel := a.kernel
	cronSvc, tickets, inbox, store, users := a.cron, a.ticket, a.notify, a.secrets, a.auth
	a.kernel, a.cron, a.ticket, a.notify, a.secrets, a.auth, a.http = nil, nil, nil, nil, nil, nil, nil
	a.mu.Unlock()
	var err error
	if kernel != nil {
		err = kernel.Close()
	}
	return errors.Join(err, closeOpened(cronSvc, tickets, inbox, store, users))
}

func (a *App) closeStores() error {
	return closeOpened(a.cron, a.ticket, a.notify, a.secrets, a.auth)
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

func (a *App) Gate() gate.Gate {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a == nil || a.stopped || a.kernel == nil {
		return nil
	}
	return a.kernel.Gate()
}

func (a *App) Auth() *auth.Service { return lockGet(a, func() *auth.Service { return a.auth }) }
func (a *App) Secrets() *secret.Service {
	return lockGet(a, func() *secret.Service { return a.secrets })
}
func (a *App) HTTP() *httpclient.Service {
	return lockGet(a, func() *httpclient.Service { return a.http })
}
func (a *App) Notify() *notify.Service { return lockGet(a, func() *notify.Service { return a.notify }) }
func (a *App) Tickets() *ticket.Service {
	return lockGet(a, func() *ticket.Service { return a.ticket })
}
func (a *App) Cron() *cron.Service { return lockGet(a, func() *cron.Service { return a.cron }) }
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
	req := gate.ExecuteRequest{PipelineName: name, Inputs: inputs}
	_, err := gateAPI.Command(ctx, req)
	if errors.Is(err, gate.ErrInvalidKind) {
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

type ticketSink struct{ notify *notify.Service }

func (s ticketSink) Publish(ctx context.Context, name, matchKey string, payload map[string]any) error {
	if s.notify == nil {
		return nil
	}
	return s.notify.Notify(ctx, matchKey, name, payload)
}

func notifyHooks(in []NotifyWebhook) []notify.WebhookConfig {
	out := make([]notify.WebhookConfig, len(in))
	for i, hook := range in {
		out[i] = notify.WebhookConfig{URL: hook.URL, Secret: hook.Secret, Headers: hook.Headers}
	}
	return out
}

func httpRules(in map[string]HTTPSecretRule) map[string]httpclient.SecretRule {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]httpclient.SecretRule, len(in))
	for name, rule := range in {
		out[name] = httpclient.SecretRule{Hosts: rule.Hosts, PathPrefixes: rule.PathPrefixes}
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
