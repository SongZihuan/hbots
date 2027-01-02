package service

import (
	"fmt"
	"os"
)

// reload 从 SQLite 重新加载并解密全部密钥到内存缓存。
func (s *Service) reload() error {
	if s.db == nil {
		return fmt.Errorf("secret store is closed")
	}
	rows, err := s.db.Query(`SELECT name, nonce, ciphertext FROM secrets`)
	if err != nil {
		return err
	}
	items := map[string]string{}
	for rows.Next() {
		var name string
		var nonce, ciphertext []byte
		if err := rows.Scan(&name, &nonce, &ciphertext); err != nil {
			_ = rows.Close()
			return err
		}
		plain, err := gcmOpen(s.master, nonce, ciphertext, []byte(name))
		if err != nil {
			_ = rows.Close()
			return err
		}
		items[name] = string(plain)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	s.items = items
	return nil
}

// put 加密并以 upsert 方式将密钥写入 SQLite。
func (s *Service) put(name, value string) error {
	nonce, ct, err := gcmSeal(s.master, []byte(value), []byte(name))
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO secrets(name, nonce, ciphertext) VALUES(?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET nonce = excluded.nonce, ciphertext = excluded.ciphertext`, name, nonce, ct)
	return err
}

// ready 检查底层 SQLite 连接是否仍处于打开状态。
func (s *Service) ready() error {
	if s.db == nil {
		return fmt.Errorf("secret store is closed")
	}
	return nil
}

// chmodStore 收紧 SQLite 主文件及其 WAL/SHM 附属文件的权限。
func chmodStore(path string) error {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(name, filePerm); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
