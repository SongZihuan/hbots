package pipeline

import "errors"

// 内核与各插件、绑定共享的标准哨兵错误。
var (
	// ErrUnauthorized 表示调用未通过身份认证。
	ErrUnauthorized = errors.New("unauthorized")
	// ErrForbidden 表示调用方没有执行权限。
	ErrForbidden = errors.New("forbidden")
	// ErrNotFound 表示目标流水线或运行记录不存在。
	ErrNotFound = errors.New("not found")
	// ErrInvalidState 表示当前状态不允许执行请求的操作。
	ErrInvalidState = errors.New("invalid state")
	// ErrInvalidKind 表示流水线类型或模式不合法，或与调用入口不匹配。
	ErrInvalidKind = errors.New("invalid pipeline kind")
	// ErrNotImplemented 表示功能尚未实现。
	ErrNotImplemented = errors.New("not implemented")
	// ErrCallLimitExceeded 表示超出调用深度或调用次数上限。
	ErrCallLimitExceeded = errors.New("call limit exceeded")
	// ErrGuardDenied 表示流水线的 guard* 门禁阶段拒绝了本次执行。
	ErrGuardDenied = errors.New("guard denied")
)
