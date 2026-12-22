package app

import (
	"strings"

	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	"github.com/SongZihuan/hbots/cron"
	"github.com/SongZihuan/hbots/notify"
)

type secretPlugin struct {
	bridge     secretBridge
	namespaces []string
}

func (secretPlugin) Name() string { return "secret" }
func (p secretPlugin) Register(r plugin.Registrar) error {
	for _, ns := range p.namespaces {
		r.RegisterSecretProvider(strings.TrimSpace(ns), nsSecrets{bridge: p.bridge, ns: ns})
	}
	return nil
}

type loopPlugin struct {
	name string
	run  plugin.BackgroundLoop
}

func (p loopPlugin) Name() string { return p.name }
func (p loopPlugin) Register(r plugin.Registrar) error {
	r.AddBackground(p.name, plugin.AdaptBackground(p.run))
	return nil
}

func mountLoops(n *notify.Service, c *cron.Scheduler) []plugin.Plugin {
	return []plugin.Plugin{
		loopPlugin{name: "notify", run: n.Run},
		loopPlugin{name: "cron", run: c.Run},
	}
}
