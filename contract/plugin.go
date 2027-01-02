package contract

import "context"

// Host 是系统启动后向插件提供的宿主句柄。
type Host interface{}

// Registrar 允许插件注册步骤执行器、变量/密钥提供者或后台任务。
type Registrar interface {
	Host() Host
	RegisterStep(exec StepExecutor)
	RegisterVarProvider(namespace string, p ValueProvider)
	RegisterSecretProvider(namespace string, p ValueProvider)
	AddBackground(name string, fn func(ctx context.Context, host Host) error)
}

// Plugin 表示可插拔的能力模块。
type Plugin interface {
	Name() string
	Register(r Registrar) error
}

// BackgroundLoop 表示由进程内托管树监管的后台循环函数。
type BackgroundLoop func(ctx context.Context) error

// BackgroundHost 定义仅依赖标准库的后台循环注册接口。
type BackgroundHost interface {
	AddBackground(name string, fn func(ctx context.Context) error)
}

// EventSink 定义事件发布接口。
type EventSink interface {
	Publish(ctx context.Context, name, matchKey string, payload map[string]any) error
}

// EventHandler 定义事件消费接口。
type EventHandler interface {
	Handle(ctx context.Context, name, matchKey string, payload map[string]any) error
}

// NotifySink 定义通知投递接口。
type NotifySink interface {
	Notify(ctx context.Context, to, kind string, payload map[string]any) error
}

// Notifier 定义进程内通知投递契约。
type Notifier interface {
	Notify(ctx context.Context, to, kind string, payload map[string]any) error
}

// NotifierProvider 由通知插件实现，用于向其他插件暴露 [Notifier]。
type NotifierProvider interface {
	Notifier() Notifier
}

// NotifierConsumer 由需要发送通知事件的插件实现。
type NotifierConsumer interface {
	SetNotifier(Notifier)
}

// AdaptBackground 将标准库后台循环适配为 [Registrar] 所需的后台回调。
// 传入 nil 时返回空操作回调，避免运行时空指针 panic。
func AdaptBackground(fn BackgroundLoop) func(ctx context.Context, host Host) error {
	if fn == nil {
		return func(context.Context, Host) error { return nil }
	}
	return func(ctx context.Context, _ Host) error { return fn(ctx) }
}
