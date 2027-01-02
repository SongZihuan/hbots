// Package config 管理 HBots 管理员客户端（ops）的独立配置文件，
// 默认路径为 ~/.hbots/ops.yaml（权限 0600，目录权限 0700），与普通用户配置严格分离。
//
// 依赖边界：
//   - 仅依赖 Go 标准库与 gopkg.in/yaml.v3；
//   - 禁止依赖 botgate、业务子系统、internal/server 或 internal/client。
//
// 主要入口：
//   - [ResolvePath]：按 --config > HBOTS_OPS_CONFIG > ~/.hbots/ops.yaml 解析配置文件路径；
//   - [Resolve]：按参数 > 环境变量 > ops.yaml > 默认值合并 Ops 连接信息；
//   - [Load]、[Save]、[SaveOps]、[CheckWritable]：严格权限与带外密钥检查下的读写与预检。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - config.go：配置结构体、路径/优先级解析、权限与带外密钥校验及原子写入；
//   - config_test.go：外部测试，覆盖默认路径、优先级、权限校验、可写预检与带外密钥拒绝。
package config
