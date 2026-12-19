package tui

import (
	"context"
	"time"

	"github.com/SongZihuan/hbots/botgate/cmd/botgate/render"
	"github.com/SongZihuan/hbots/botgate/internal/demo"
	"github.com/SongZihuan/hbots/botgate/pkg/client/httpapi"
)

// ServeRequest captures parsed flags from `botgate demo server run`.
type ServeRequest struct {
	Dir         string
	ConfigFile  string
	GatewayAddr string
	SetList     []string
}

// WatchRequest captures parsed flags from `botgate demo client inbox watch`.
type WatchRequest struct {
	ServerURL  string
	GatewayURL string
	Token      string
	ActorLabel string
	Timeout    time.Duration
}

// ExecHooks intercepts CLI command outputs and long-running commands when executed inside the TUI.
// When nil (normal CLI invocation), commands behave strictly as standard Cobra CLI subcommands.
type ExecHooks struct {
	OnResponse    func(meta render.ResponseMeta, resp *httpapi.Response, err error) error
	OnInitSummary func(summary demo.InitSummary) error
	OnServe       func(ctx context.Context, req ServeRequest) error
	OnWatchInbox  func(ctx context.Context, req WatchRequest) error
}
