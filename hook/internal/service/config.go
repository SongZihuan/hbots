package service

import (
	"context"
	"fmt"
	"strings"
)

// Endpoint 将单个回调名称绑定到密钥请求头、密钥名、去重字段路径与目标流水线。
type Endpoint struct {
	Name         string `koanf:"name"`
	SecretHeader string `koanf:"secret_header"`
	SecretName   string `koanf:"secret_name"`
	DedupPath    string `koanf:"dedup_path"`
	Pipeline     string `koanf:"pipeline"`
}

// Runner 使用回调载荷执行目标流水线，且不得附加用户身份。
type Runner func(ctx context.Context, pipeline string, inputs map[string]any) error

// SecretLookup 按名称读取已存储的回调校验密钥。
type SecretLookup interface {
	Get(ctx context.Context, key string) (string, error)
}

// Config 配置入站 Webhook 回调服务。
type Config struct {
	DBPath       string       `koanf:"db_path"`
	MaxBodyBytes int64        `koanf:"max_body_bytes"`
	Endpoints    []Endpoint   `koanf:"endpoints"`
	Secrets      SecretLookup `koanf:"-"`
	Runner       Runner       `koanf:"-"`
}

// DefaultConfig 返回存储默认配置；路径在调用方解析前保持相对形式。
func DefaultConfig() Config {
	return Config{DBPath: "./data/hook.db", MaxBodyBytes: 1 << 20}
}

// Validate 校验回调配置与端点名称唯一性。
func (c Config) Validate() error {
	if len(c.Endpoints) == 0 {
		return nil
	}
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	seen := map[string]struct{}{}
	for _, ep := range c.Endpoints {
		name := strings.TrimSpace(ep.Name)
		if name == "" || strings.TrimSpace(ep.SecretHeader) == "" || strings.TrimSpace(ep.SecretName) == "" || strings.TrimSpace(ep.DedupPath) == "" || strings.TrimSpace(ep.Pipeline) == "" {
			return fmt.Errorf("endpoint requires name, secret_header, secret_name, dedup_path, and pipeline")
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("duplicate endpoint %q", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}
