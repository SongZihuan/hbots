package service

import (
	"fmt"
	"strings"
)

// 身份服务的状态、默认管理员角色及数据库文件权限常量。
const (
	StatusActive  = "active"
	StatusFrozen  = "frozen"
	RoleAdmin     = "admin"
	storeFileMode = 0o600
)

// Config 配置身份认证服务的数据库路径与 HMAC 签名密钥。
type Config struct {
	DBPath  string
	SignKey []byte
}

// Validate 校验身份认证配置的不变式。
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	return nil
}
