package service

import (
	"fmt"
	"time"
)

// 默认请求超时时间与最大响应体字节数。
const (
	defaultTimeout          = 30 * time.Second
	defaultMaxResponseBytes = 1 << 20
)

// Config 配置受控出站 HTTPS 服务的超时时间与响应体上限。
type Config struct {
	Timeout          time.Duration
	MaxResponseBytes int64
}

// Validate 校验超时时间与响应体上限均不为负数。
func (c Config) Validate() error {
	if c.Timeout < 0 {
		return fmt.Errorf("timeout must be >= 0, got %s", c.Timeout)
	}
	if c.MaxResponseBytes < 0 {
		return fmt.Errorf("max_response_bytes must be >= 0, got %d", c.MaxResponseBytes)
	}
	return nil
}
