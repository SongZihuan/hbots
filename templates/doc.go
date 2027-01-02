// Package templates 将 HBots 官方流水线模板内嵌到二进制中，并提供模板元数据查询、
// 冲突预检与导出能力。
//
// 依赖边界：
//   - 仅允许导入 Go 标准库（见 .golangci.yml 的 depguard 规则与 .go-arch-lint.yml）；
//   - 禁止导入仓库内任何其他模块或第三方库。
//
// 主要入口：
//   - [List]、[Names]、[Get]：查询内置模板元数据与名称；
//   - [Template.Files]、[Template.CheckExport]、[Template.Export]：读取内嵌脚本并执行冲突预检与导出。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - templates.go：[File] 与 [Template] 定义以及内置模板元数据查询入口
//   - embed.go：go:embed 内嵌脚本注册表、文件读取与导出预检实现
package templates
