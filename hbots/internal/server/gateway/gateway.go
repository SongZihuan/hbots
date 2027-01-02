package gateway

import (
	"context"
	"net/http"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/hbots/internal/common/gateapi"
	"github.com/SongZihuan/hbots/hbots/internal/server/mcp"
	"github.com/SongZihuan/hbots/hbots/internal/server/oauth"
)

// ServiceNotReadyMessage 是内核尚未就绪时执行面与接入层统一返回的中文错误文案。
const ServiceNotReadyMessage = "服务未就绪"

// Gate 是执行面处理器依赖的 BotGate 最小调用接口。
type Gate interface {
	Command(ctx context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error)
	Query(ctx context.Context, req botgate.ExecuteRequest) (*botgate.ExecuteResult, error)
}

// TokenExchanger 负责校验外部凭据并签发绑定当前请求的 hbsc1: 上下文令牌。
type TokenExchanger interface {
	AuthenticateExternalToken(plain, oauthPublicURL string) (*auth.User, error)
	SignPipelineContext(user auth.User, pipeline string, inputs map[string]any) (string, error)
}

// Options 配置 [NewHandler] 构建的执行面 HTTP 处理器。
type Options struct {
	// Gate 提供流水线 Command 与 Query 调用能力；为 nil 时接口返回 503「服务未就绪」。
	Gate Gate
	// Auth 提供 OAuth 路由所需存储；为 nil 时不注册 OAuth 路由。
	Auth *auth.Service
	// Exchanger 用于 REST 与 MCP 入口的外部令牌校验与 hbsc1: 上下文签发；
	// 为 nil 且 Auth 非 nil 时默认复用 Auth。
	Exchanger TokenExchanger
	// PublicURL 是规范化后的对外源地址，用于 OAuth 元数据与 WWW-Authenticate 挑战。
	PublicURL string
	// HookHandler 是可选的 /v1/hooks/ 回调处理器；为 nil 时不挂载该前缀。
	HookHandler http.Handler
	// Ready 返回内核当前是否就绪；为 nil 时视为始终就绪。
	Ready func() bool
}

// RequireReady 包装 next：当 ready 非 nil 且返回 false 时返回 503 与「服务未就绪」。
func RequireReady(ready func() bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ready != nil && !ready() {
			writeJSON(w, http.StatusServiceUnavailable, gateapi.ErrorResponse{Error: ServiceNotReadyMessage})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// NewHandler 装配 /healthz、/v1/command、/v1/query、/mcp、OAuth 与可选 /v1/hooks/ 路由。
func NewHandler(opts Options) http.Handler {
	exchanger := opts.Exchanger
	if exchanger == nil && opts.Auth != nil {
		exchanger = opts.Auth
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if opts.Ready != nil && !opts.Ready() {
			writeJSON(w, http.StatusServiceUnavailable, gateapi.HealthResponse{
				Status: "not_ready",
				Error:  ServiceNotReadyMessage,
			})
			return
		}
		writeJSON(w, http.StatusOK, gateapi.HealthResponse{Status: "ok"})
	})

	rest := newRESTHandler(opts.Gate, exchanger, opts.PublicURL, opts.Ready)
	mux.Handle("POST /v1/command", rest)
	mux.Handle("POST /v1/query", rest)

	if opts.Auth != nil {
		resolver := oauth.NewClientResolver(opts.Auth)
		oauth.RegisterMetadataRoutes(mux, opts.PublicURL)
		oauth.RegisterRegistrationRoute(mux, opts.Auth)
		oauth.RegisterAuthorizeRoute(mux, opts.Auth, resolver, opts.PublicURL)
		oauth.RegisterTokenRoute(mux, opts.Auth, opts.PublicURL)
		oauth.RegisterRevokeRoute(mux, opts.Auth)
	}

	mcpHandler := mcp.New(opts.Gate, mcp.WithPublicURL(opts.PublicURL), mcp.WithTokenExchanger(exchanger))
	mux.Handle("/mcp", RequireReady(opts.Ready, mcpHandler))

	if opts.HookHandler != nil {
		mux.Handle("/v1/hooks/", RequireReady(opts.Ready, opts.HookHandler))
	}
	return mux
}
