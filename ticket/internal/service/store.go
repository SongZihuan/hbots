package service

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// prepareStoreFile 确保数据库文件已创建、非目录并设置权限为 0600。
func prepareStoreFile(path string) error {
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600); err == nil {
		_ = f.Close()
	} else if !os.IsExist(err) {
		return err
	} else if info, statErr := os.Stat(path); statErr != nil || info.IsDir() {
		return fmt.Errorf("db_path is not a file")
	}
	return os.Chmod(path, 0o600)
}

// restrictStorePerms 收紧 SQLite 主文件与 WAL/SHM 附属文件权限。
func restrictStorePerms(path string) {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(name, 0o600)
	}
}

// rowScanner 抽象单行或多行查询结果的 Scan 方法。
type rowScanner interface{ Scan(dest ...any) error }

// scanTicket 从查询行扫描并反序列化审批工单记录。
func scanTicket(row rowScanner) (Ticket, error) {
	var item Ticket
	var snap, created, updated string
	if err := row.Scan(&item.ID, &item.ApproverRole, &item.Summary, &snap, &item.Status, &item.DecidedBy, &item.DecisionNote, &created, &updated); err != nil {
		return Ticket{}, err
	}
	decoded, err := decodeMap([]byte(snap))
	if err != nil {
		return Ticket{}, err
	}
	item.Snapshot = decoded
	item.CreatedAt, err = time.Parse(timeLayout, created)
	if err != nil {
		return Ticket{}, err
	}
	item.UpdatedAt, err = time.Parse(timeLayout, updated)
	return item, err
}

// cloneTicket 深拷贝工单及其快照映射。
func cloneTicket(item Ticket) Ticket { item.Snapshot = mustCloneMap(item.Snapshot); return item }

// cloneMap 通过 JSON 往返并保留大整数精度来深拷贝映射。
func cloneMap(in map[string]any) (map[string]any, error) {
	if in == nil {
		return map[string]any{}, nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return decodeMap(raw)
}

// mustCloneMap 尝试深拷贝映射，失败时返回空映射。
func mustCloneMap(in map[string]any) map[string]any {
	out, err := cloneMap(in)
	if err != nil {
		return map[string]any{}
	}
	return out
}

// decodeMap 使用 UseNumber 解码 JSON 对象以保留整数精度。
func decodeMap(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	if out == nil {
		return map[string]any{}, nil
	}
	return out, nil
}

// randomHex 生成指定字节数的随机十六进制 ID。
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	_, err := rand.Read(buf)
	return hex.EncodeToString(buf), err
}
