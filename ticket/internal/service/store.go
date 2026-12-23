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

func restrictStorePerms(path string) {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(name, 0o600)
	}
}

type rowScanner interface{ Scan(dest ...any) error }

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

func cloneTicket(item Ticket) Ticket { item.Snapshot = mustCloneMap(item.Snapshot); return item }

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

func mustCloneMap(in map[string]any) map[string]any {
	out, err := cloneMap(in)
	if err != nil {
		return map[string]any{}
	}
	return out
}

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

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	_, err := rand.Read(buf)
	return hex.EncodeToString(buf), err
}
