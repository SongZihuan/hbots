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
//   - value.go：保留命名空间常量与按命名空间取值注册表 [Registry]
//   - sys.go：只读 sys 运行元数据构建、叠加视图与 actor 提取
//   - run_scoped.go：[RunScoped] 单次运行私有 runner 作用域隔离与回退查询
//   - step_scope.go：[ScopeStepState] 按绑定命名空间与密钥句柄裁剪步骤最小权限
package value
