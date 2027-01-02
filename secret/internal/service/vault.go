package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// PublicKey 返回服务端 X25519 密封公钥的副本。
func (s *Service) PublicKey() []byte { return append([]byte(nil), s.priv.PublicKey().Bytes()...) }

// Set 加密写入或覆盖指定名称的密钥。
func (s *Service) Set(name, value string) error {
	if name = strings.TrimSpace(name); name == "" {
		return fmt.Errorf("secret name is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return err
	}
	if err := s.reload(); err != nil {
		return err
	}
	if err := s.put(name, value); err != nil {
		return err
	}
	s.items[name] = value
	return chmodStore(s.path)
}

// SetSealed 解封密文载荷后写入指定名称的密钥。
func (s *Service) SetSealed(name string, sealed []byte) error {
	plain, err := unseal(s.priv, sealed)
	if err != nil {
		return err
	}
	return s.Set(name, plain)
}

// Delete 删除指定名称的密钥记录。
func (s *Service) Delete(name string) error {
	name = strings.TrimSpace(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return err
	}
	if err := s.reload(); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM secrets WHERE name = ?`, name); err != nil {
		return err
	}
	delete(s.items, name)
	return chmodStore(s.path)
}

// ListNames 返回按字典序排列的全部已存密钥名。
func (s *Service) ListNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_ = s.reload()
	}
	names := make([]string, 0, len(s.items))
	for name := range s.items {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Has 报告指定名称的密钥是否存在。
func (s *Service) Has(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_ = s.reload()
	}
	_, ok := s.items[strings.TrimSpace(name)]
	return ok
}

// Handle 返回指向指定密钥的不透明句柄。
func (s *Service) Handle(name string) Handle { return Handle{name: strings.TrimSpace(name)} }

// Resolver 返回绑定当前密钥库的 [Resolver]。
func (s *Service) Resolver() Resolver { return Resolver{store: s} }

// Handle 表示不携带明文值的密钥占位句柄，序列化时始终输出脱敏占位符。
type Handle struct{ name string }

// placeholder 生成统一的脱敏占位文本。
func (h Handle) placeholder() string { return "<secret:" + h.name + ">" }

// String 返回脱敏占位文本。
func (h Handle) String() string { return h.placeholder() }

// GoString 返回脱敏占位文本。
func (h Handle) GoString() string { return h.placeholder() }

// MarshalJSON 将句柄序列化为脱敏占位符 JSON 字符串。
func (h Handle) MarshalJSON() ([]byte, error) { return json.Marshal(h.placeholder()) }

// MarshalText 将句柄序列化为脱敏占位符文本字节。
func (h Handle) MarshalText() ([]byte, error) { return []byte(h.placeholder()), nil }

// Resolver 按键名从密钥库读取明文密钥。
type Resolver struct{ store *Service }

// Get 读取指定键名对应的明文密钥值。
func (r Resolver) Get(_ context.Context, key string) (string, error) {
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	if r.store.db != nil {
		if err := r.store.reload(); err != nil {
			return "", err
		}
	}
	value, ok := r.store.items[strings.TrimSpace(key)]
	if !ok {
		return "", fmt.Errorf("secret %q not found", key)
	}
	return value, nil
}
