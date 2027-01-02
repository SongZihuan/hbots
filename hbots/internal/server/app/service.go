package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kardianos/service"
)

type svcProgram struct {
	home, config string
	parent       context.Context
	cancel       context.CancelFunc
	done         chan error
	finished     chan struct{}
	mu           sync.Mutex
	stopping     bool
}

func (p *svcProgram) Start(service.Service) error {
	parent := p.parent
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	p.cancel, p.done, p.finished = cancel, make(chan error, 1), make(chan struct{})
	go func() {
		err := Run(ctx, p.home, p.config)
		p.done <- err
		close(p.finished)
		p.mu.Lock()
		stopping := p.stopping
		p.mu.Unlock()
		if stopping {
			return
		}
		requestServiceExit(err)
	}()
	return nil
}

func (p *svcProgram) Stop(service.Service) error {
	p.mu.Lock()
	p.stopping = true
	p.mu.Unlock()
	if p.cancel != nil {
		p.cancel()
	}
	timer := time.NewTimer(ShutdownBudgetForHome(p.home, p.config) + serviceStopMargin)
	defer timer.Stop()
	select {
	case err := <-p.done:
		return err
	case <-timer.C:
		return fmt.Errorf("server stop timeout")
	}
}

func newService(home, configPath string, parent context.Context) (service.Service, error) {
	exe, err := executablePath()
	if err != nil {
		return nil, err
	}
	args := []string{"server", "start", "--home", home}
	if path := strings.TrimSpace(configPath); path != "" {
		abs, absErr := filepath.Abs(path)
		if absErr != nil {
			return nil, absErr
		}
		args = append(args, "--config", abs)
	}
	prg := &svcProgram{home: home, config: configPath, parent: parent}
	return service.New(prg, &service.Config{Name: "hbots-server", DisplayName: "HBots Server", Description: "HBots assembly server", Executable: exe, Arguments: args, Option: service.KeyValue{"UserService": true, "Restart": "on-failure", "RunWait": func() {
		if prg.parent != nil {
			select {
			case <-prg.parent.Done():
				if prg.cancel != nil {
					prg.cancel()
				}
			case <-prg.finished:
				return
			}
		}
		if prg.finished != nil {
			<-prg.finished
		}
	}}})
}

// RunForeground 在交互终端下直接运行 [Run]；在系统服务托管下通过 kardianos/service 运行。
func RunForeground(ctx context.Context, home, configPath string) error {
	if service.Interactive() {
		return Run(ctx, home, configPath)
	}
	svc, err := newService(home, configPath, ctx)
	if err != nil {
		return err
	}
	return svc.Run()
}

// ControlService 执行用户级系统服务控制动作（install/uninstall/start/stop/restart/status）。
func ControlService(home, configPath, action string) (string, error) {
	svc, err := newService(home, configPath, nil)
	if err != nil {
		return "", err
	}
	if action != "status" {
		return "", service.Control(svc, action)
	}
	st, err := svc.Status()
	if err != nil {
		return "", err
	}
	if st == service.StatusRunning {
		return "running", nil
	}
	return "stopped", nil
}
