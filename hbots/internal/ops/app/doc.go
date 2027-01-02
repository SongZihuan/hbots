// Package app 组装 HBots 管理员客户端（ops）：负责解析独立配置文件 ~/.hbots/ops.yaml、
// 构造远端 Ops HTTP 客户端、执行配对前可写预检与凭据落盘、解析批量推送目标及离线模板导出。
//
// 依赖边界：
//   - 可依赖 internal/ops/config、internal/ops/client、internal/common/opsapi 与 templates；
//   - 禁止依赖 botgate、internal/server、internal/client 或 cmd/。
//
// 主要入口：
//   - [Connect]：解析配置并构造 [Client]；
//   - [ResolveConfigPath]、[CheckConfig]、[ResolveConfiguredURL]：供诊断命令读取与校验管理员配置；
//   - [Pair]：预检配置文件可写性后兑换配对码并写入 ops.yaml；
//   - [ResolvePushTargets]：解析单个或批量 .star 流水线推送目标；
//   - [ListTemplates]、[ExportTemplate]：离线列出与导出内置流水线模板。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - app.go：连接装配、配对流程、推送目标解析与模板管理入口；
//   - app_test.go：外部测试，覆盖配对、未配置令牌拒绝与批量推送目标解析。
package app
