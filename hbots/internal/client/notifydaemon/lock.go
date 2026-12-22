package notifydaemon

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultLockTimeout = 30 * time.Second
	lockRetryInterval  = 25 * time.Millisecond
)

type fileLock struct {
	f *os.File
}

func (l *fileLock) Unlock() error {
	if l == nil || l.f == nil {
		return nil
	}
	uerr := unlockFile(l.f)
	cerr := l.f.Close()
	l.f = nil
	if uerr != nil {
		return uerr
	}
	return cerr
}

func acquireFileLock(ctx context.Context, lockPath string, timeout time.Duration) (*fileLock, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ensureStateDir(filepath.Dir(lockPath)); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, stateFileMode)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(stateFileMode); err != nil {
		_ = f.Close()
		return nil, err
	}

	waitCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	ticker := time.NewTicker(lockRetryInterval)
	defer ticker.Stop()
	for {
		locked, err := tryLockFile(f)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		if locked {
			return &fileLock{f: f}, nil
		}
		select {
		case <-waitCtx.Done():
			_ = f.Close()
			return nil, waitCtx.Err()
		case <-ticker.C:
		}
	}
}
