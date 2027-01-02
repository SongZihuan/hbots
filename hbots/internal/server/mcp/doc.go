// Package mcp 将 BotGate 的 cmd 与 query 流水线暴露为 Streamable HTTP MCP 端点（/mcp），
// 负责 JSON-RPC 请求分发、OAuth/静态令牌鉴权、tools/list 目录生成与工具调用转发。
//
// 依赖边界（见 .go-arch-lint.yml 与 .golangci.yml）：
//   - 可依赖 auth、botgate、contract 与 internal/server/oauth；
//   - 禁止反向依赖 internal/server/app、internal/server/opsapi、internal/client 或 cmd/。
//
// 主要入口：
//   - [New]：构造处理 /mcp 请求的 [*Handler]；
//   - [WithPublicURL]、[WithTokenExchanger]：配置公网来源与外部令牌交换器。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序
//   - mcp.go：[Gate]、[TokenExchanger]、[Handler]、[New] 以及 Streamable HTTP MCP 协议实现
package mcp
