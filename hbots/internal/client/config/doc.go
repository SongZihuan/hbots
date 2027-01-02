// Package config 管理 HBots 普通用户客户端的独立配置文件，
// 默认路径为 ~/.hbots/client.yaml（权限 0600，目录权限 0700），与管理员配置严格分离。
// 拒绝写入或读取任何带外执行密钥字段（如 GITHUB_TOKEN）。
//
// 依赖边界：
//   - 仅依赖 Go 标准库与 gopkg.in/yaml.v3；
//   - 禁止依赖 botgate、业务子系统、internal/server 或 internal/ops。
//
// 主要入口：
//   - [ResolvePath]：按 --config > HBOTS_CONFIG > ~/.hbots/client.yaml 解析配置路径；
//   - [ResolveClient]：按参数 > 环境变量 > client.yaml > 默认值合并服务端地址与用户令牌；
//   - [Load]、[Save]、[SaveClient]、[ClearClient]、[CheckWritable]：权限与带外密钥检查下的读写操作。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - config.go：配置结构体、路径与优先级解析、权限/密钥校验及原子读写；
//   - config_test.go：外部测试，覆盖权限、带外密钥拒绝、优先级、登录与清除逻辑。
package config
