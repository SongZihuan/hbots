// Package hook 是入站 Webhook 回调子系统的对外入口门面，与定时调度模块 cron 对称：
// cron 按计划触发流水线，hook 在外部服务向 POST /v1/hooks/{name} 发送回调时触发流水线。
// 本包仅接收已填充的 [Config]，不自行读取文件或环境变量，由 hbots 注入密钥查询与 [Runner]
// 并挂载 HTTP 处理器。
//
// 依赖边界（见 .go-arch-lint.yml 与 .golangci.yml）：
//   - 根包可依赖 internal/service、internal/plugin、github.com/SongZihuan/hbots/contract 与 net/http；
//   - internal/service 与 internal/plugin 之间互不导入；
//   - 禁止导入其他平级子系统、botgate、hbots 及配置加载或 CLI 解析库。
//
// 主要入口：
//   - [DefaultConfig]、[NewService]：获取默认配置并打开入站回调服务；
//   - [Handler]：返回处理 POST /v1/hooks/{name} 的 http.Handler；
//   - [NewPlugin]：将服务实例适配为注册 hook.status 步骤的 [contract.Plugin]。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - hook.go：对外类型转发、[DefaultConfig]、[NewService]、[NewPlugin] 与 [Handler]
package hook
