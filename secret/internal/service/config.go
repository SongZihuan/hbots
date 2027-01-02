package service

import (
	"fmt"
	"strings"
)

// keySize、nonceSize 与 filePerm 分别定义密钥长度、GCM 随机向量长度与数据库文件权限。
const keySize, nonceSize, filePerm = 32, 12, 0o600

// Config 是密钥服务的纯 Go 配置。
// MasterKey 与 PrivateKey 为调用方注入的必需 32 字节密钥；本包不读写或生成旁路密钥文件。
type Config struct {
	DBPath     string
	MasterKey  []byte
	PrivateKey []byte
}

// Validate 校验密钥库配置的不变式。
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("db_path is required")
	}
	if len(c.MasterKey) != keySize {
		return fmt.Errorf("master_key must be %d bytes", keySize)
	}
	if len(c.PrivateKey) != keySize {
		return fmt.Errorf("private_key must be %d bytes", keySize)
	}
	return nil
}
