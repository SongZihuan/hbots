// Package pipeline 负责流水线定义仓储：通过脚本解析接口将 *.star 原文解析为声明，
// 执行校验、重名检测、内存缓存、原子重新加载以及按名查询。
//
// 本包属于中层领域包，仅依赖 common/pipeline、common/script、common/store 契约包与 Go 标准库，
// 不依赖其他领域包、根包、文件系统或具体的 Starlark 实现。
//
// 对外入口为 [Load]、[Repo] 与 [NewRepo]，其中 [Repo] 实现 common/pipeline.Repository 接口并额外提供 [Repo.Reload]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - pipeline.go：[Load]、[Repo]、[NewRepo]、[Repo.Reload]、[Repo.Get] 与 [Repo.List]
package pipeline
