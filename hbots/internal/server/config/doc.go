// Package config 定义 HBots 服务端装配配置结构、默认值、路径与密钥解析、校验，
// 以及基于 koanf 的多层配置加载器。
//
// 依赖边界：
//   - 可依赖标准库、koanf/mapstructure/pflag 以及 hook.Config（用于配置段透传）；
//   - 禁止依赖 botgate、internal/server/app、internal/server/gateway、internal/server/opsapi、
//     internal/ops 或 internal/client。
//
// 主要入口：
//   - [Config]、[DefaultConfig]、[LoadFile]、[Config.Resolve]、[Config.Validate]：服务端装配配置；
//   - [ResolveHome]、[DefaultHome]、[ConfigPath]：服务端数据目录与配置文件路径解析；
//   - [Version]、[SetVersion]：服务端构建版本号读写；
//   - [Load]、[Decode]、[DecodeInto]：通用多层配置合并与解码。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界、主要入口与阅读顺序；
//   - config.go：服务端配置结构体、路径解析、密钥注入与合法性校验；
//   - loader.go：基于 koanf 的通用四层配置加载与解码器；
//   - config_test.go：外部测试，覆盖 public_url 规范化与 hook 配置校验；
//   - loader_test.go：多层优先级与插件配置块解码测试。
package config
