// Package value 提供按命名空间读取变量与密钥的注册表、只读 sys 值叠加、
// 单次运行作用域内的 runner 覆盖取值以及步骤级最小权限作用域裁剪能力。
//
// 本包属于下层契约包（common/**），仅依赖 github.com/SongZihuan/hbots/contract 与 Go 标准库，
// 不依赖其他 common 子包、领域包或根包。
//
// 主要对外入口为 [Registry]、[NewRegistry]、[RunScoped]、[NewRunScoped]、[AttachSys]、
// [SysValues]、[LookupSys] 与 [ScopeStepState]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - value.go：[RunNamespace]、[SysNamespace]、[Registry] 与 [NewRegistry]
//   - sys.go：[SysValues]、[LookupSys]、[AttachSys]、[ActorIDFromState] 与 [SysFromState]
//   - run_scoped.go：[RunScoped] 与 [NewRunScoped]
//   - step_scope.go：[ScopedStepResolver] 与 [ScopeStepState]
package value
