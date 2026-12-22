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
			_, err := kernel.Gate().Command(ctx, gate.ExecuteRequest{PipelineName: name, Inputs: job.Payload})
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
	if a == nil || a.kernel == nil {
		return fmt.Errorf("app is nil")
	}
	a.mu.Lock()
	if a.stopped || a.started {
		a.mu.Unlock()
		return fmt.Errorf("app is not startable")
	}
	a.started = true
	a.mu.Unlock()
	return a.kernel.Run(ctx)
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
	a.mu.Unlock()
	var err error
	if kernel != nil {
		err = kernel.Close()
	}
	return errors.Join(err, a.closeStores())
}

func (a *App) closeStores() error {
	var errs []error
	if a.cron != nil {
		errs = append(errs, a.cron.Close())
	}
	if a.ticket != nil {
		errs = append(errs, a.ticket.Close())
	}
	if a.notify != nil {
		errs = append(errs, a.notify.Close())
	}
	if a.secrets != nil {
		errs = append(errs, a.secrets.Close())
	}
	if a.auth != nil {
		errs = append(errs, a.auth.Close())
	}
	a.cron, a.ticket, a.notify, a.secrets, a.auth = nil, nil, nil, nil, nil
	return errors.Join(errs...)
}

func (a *App) Gate() gate.Gate {
	if a == nil || a.kernel == nil {
		return nil
	}
	return a.kernel.Gate()
}

func (a *App) Auth() *auth.Service       { return a.auth }
func (a *App) Gateway() *auth.Gateway    { return a.gateway }
func (a *App) Secrets() *secret.Store    { return a.secrets }
func (a *App) HTTP() *outhttp.Client     { return a.http }
func (a *App) Notify() *notify.Service   { return a.notify }
func (a *App) Tickets() *ticket.Service  { return a.ticket }
func (a *App) Cron() *cron.Scheduler     { return a.cron }
func (a *App) Kernel() *botgate.Instance { return a.kernel }

func (a *App) SetSecret(namespace, key, value string) error {
	if a.secrets == nil || strings.TrimSpace(key) == "" {
		return fmt.Errorf("secret key is required")
	}
	return a.secrets.Set(storeName(namespace, key), value)
}
