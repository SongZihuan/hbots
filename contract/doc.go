// Package contract 定义工作区共享且不依赖 botgate 的插件、步骤、密钥与调用链契约，
// 供平级子系统、botgate 内核与 hbots 装配模块共同引用而不产生内核耦合。
//
// 依赖边界：
//   - 仅允许导入 Go 标准库（见 .golangci.yml 的 depguard 规则与 .go-arch-lint.yml）；
//   - 禁止导入仓库内任何其他模块或第三方库。
//
// 主要入口：
//   - [Plugin]、[Registrar]、[Host]：插件注册与后台任务托管契约；
//   - [StepExecutor]、[StepSpec]、[StepCapabilities]：步骤执行与能力声明契约；
//   - [SecretRef]、[SecretTemplate]、[ResolveSecrets]：不透明密钥引用与延迟解析；
//   - [ValueProvider]、[ValueResolver]、[SecretLookup]、[NamespacedSecretLookup]：键值解析接口；
//   - [CallFrame]、[ContextWithCallChain]、[CallChainFromContext]：祖先调用链传递。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - contract.go：契约包入口说明
//   - plugin.go：[Plugin]、[Registrar] 以及事件与通知回调接口
//   - step.go：[StepExecutor]、[StepSpec]、[StepCapabilities] 与运行元数据
//   - values.go：[ValueProvider]、[ValueResolver] 与密钥查询接口
//   - secret.go：[SecretRef]、[SecretTemplate] 与 [ResolveSecrets] 递归解析
//   - callchain.go：[CallFrame] 及引擎持有的祖先调用链上下文工具
package contract
