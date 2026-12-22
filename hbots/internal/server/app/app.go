package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/cron"
	outhttp "github.com/SongZihuan/hbots/http"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
	"github.com/SongZihuan/hbots/ticket"
)

type App struct {
	auth    *auth.Service
	gateway *auth.Gateway
	secrets *secret.Store
	http    *outhttp.Client
	notify  *notify.Service
	ticket  *ticket.Service
	cron    *cron.Scheduler
	kernel  *botgate.Instance
	bridge  secretBridge
	mu      sync.Mutex
	started bool
	stopped bool
}

func New(cfg Config) (*App, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	a := &App{}
	ok := false
	defer func() {
		if !ok {
			_ = a.closeStores()
		}
	}()
	var err error
	if a.auth, err = auth.New(cfg.Auth); err != nil {
		return nil, err
	}
	if a.gateway, err = auth.NewGateway(a.auth, cfg.SignKey); err != nil {
		return nil, err
	}
	if a.secrets, err = secret.Open(cfg.Secret); err != nil {
		return nil, err
	}
	a.bridge = secretBridge{store: a.secrets}
	if a.notify, err = notify.Open(cfg.Notify); err != nil {
		return nil, err
	}
	if a.ticket, err = ticket.Open(cfg.Ticket, cfg.TicketEvents); err != nil {
		return nil, err
	}
	if a.http, err = outhttp.New(cfg.HTTP, a.bridge); err != nil {
		return nil, err
	}
	var kernel *botgate.Instance
	cronCfg := cfg.Cron
	if cronCfg.Runner == nil {
		cronCfg.Runner = func(ctx context.Context, job cron.JobSpec) error {
			name, _ := job.Payload["pipeline"].(string)
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("cron job %q missing payload.pipeline", job.Name)
			}
			inputs := make(map[string]any, len(job.Payload))
			for key, value := range job.Payload {
				if key != "pipeline" {
					inputs[key] = value
				}
			}
			req := gate.ExecuteRequest{PipelineName: name, Inputs: inputs}
			_, err := kernel.Gate().Command(ctx, req)
			if errors.Is(err, gate.ErrInvalidKind) {
				_, err = kernel.Gate().Query(ctx, req)
			}
			return err
		}
	}
	if a.cron, err = cron.New(cronCfg); err != nil {
		return nil, err
	}
	opts := []botgate.Option{botgate.WithPlugin(secretPlugin{bridge: a.bridge, namespaces: cfg.secretNamespaces()})}
	for _, p := range mountLoops(a.notify, a.cron) {
		opts = append(opts, botgate.WithPlugin(p))
	}
	if kernel, err = botgate.New(cfg.Kernel, opts...); err != nil {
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
	cronSched, tickets, inbox, store, users := a.cron, a.ticket, a.notify, a.secrets, a.auth
	a.kernel, a.cron, a.ticket, a.notify, a.secrets, a.auth, a.gateway, a.http = nil, nil, nil, nil, nil, nil, nil, nil
	a.mu.Unlock()
	var err error
	if kernel != nil {
		err = kernel.Close()
	}
	return errors.Join(err, closeOpened(cronSched, tickets, inbox, store, users))
}

func (a *App) closeStores() error {
	return closeOpened(a.cron, a.ticket, a.notify, a.secrets, a.auth)
}

func closeOpened(cronSched *cron.Scheduler, tickets *ticket.Service, inbox *notify.Service, store *secret.Store, users *auth.Service) error {
	var errs []error
	if cronSched != nil {
		errs = append(errs, cronSched.Close())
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

func (a *App) locked() func() {
	if a == nil {
		return func() {}
	}
	a.mu.Lock()
	return a.mu.Unlock
}

func (a *App) Gate() gate.Gate {
	defer a.locked()()
	if a == nil || a.stopped || a.kernel == nil {
		return nil
	}
	return a.kernel.Gate()
}

func (a *App) Auth() *auth.Service {
	defer a.locked()()
	if a == nil {
		return nil
	}
	return a.auth
}
func (a *App) Gateway() *auth.Gateway {
	defer a.locked()()
	if a == nil {
		return nil
	}
	return a.gateway
}
func (a *App) Secrets() *secret.Store {
	defer a.locked()()
	if a == nil {
		return nil
	}
	return a.secrets
}
func (a *App) HTTP() *outhttp.Client {
	defer a.locked()()
	if a == nil {
		return nil
	}
	return a.http
}
func (a *App) Notify() *notify.Service {
	defer a.locked()()
	if a == nil {
		return nil
	}
	return a.notify
}
func (a *App) Tickets() *ticket.Service {
	defer a.locked()()
	if a == nil {
		return nil
	}
	return a.ticket
}
func (a *App) Cron() *cron.Scheduler {
	defer a.locked()()
	if a == nil {
		return nil
	}
	return a.cron
}
func (a *App) Kernel() *botgate.Instance {
	defer a.locked()()
	if a == nil {
		return nil
	}
	return a.kernel
}

func (a *App) SetSecret(namespace, key, value string) error {
	if a == nil {
		return fmt.Errorf("secret key is required")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.secrets == nil || strings.TrimSpace(key) == "" {
		return fmt.Errorf("secret key is required")
	}
	return a.secrets.Set(storeName(namespace, key), value)
}

func (a *App) DeleteSecret(namespace, key string) error {
	if a == nil {
		return fmt.Errorf("secret key is required")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.secrets == nil || strings.TrimSpace(key) == "" {
		return fmt.Errorf("secret key is required")
	}
	return a.secrets.Delete(storeName(namespace, key))
}

func (a *App) HasSecret(namespace, key string) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.secrets != nil && a.secrets.Has(storeName(namespace, key))
}

func (a *App) ListSecrets() [][2]string {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.secrets == nil {
		return nil
	}
	out := make([][2]string, 0)
	for _, name := range a.secrets.ListNames() {
		if ns, key, ok := parseStoreName(name); ok {
			out = append(out, [2]string{ns, key})
		}
	}
	return out
}
