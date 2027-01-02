package localipc_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/hbots/internal/common/localipc"
)

func TestServeStatusAndJSONRoundTrip(t *testing.T) {
	sock := socketPath(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /echo", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(in)
	})

	srv, err := localipc.Listen(localipc.Options{SocketPath: sock, Handler: mux})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := serveAsync(srv, ctx)
	waitReady(t, sock)

	client := localipc.NewClient(sock, time.Second)
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("ping: %v", err)
	}
	st, err := client.Status(context.Background())
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !st.OK || st.PID != os.Getpid() {
		t.Fatalf("status = %+v", st)
	}

	var out map[string]string
	if err := client.DoJSON(context.Background(), http.MethodPost, "/echo", map[string]string{"msg": "hello"}, &out); err != nil {
		t.Fatalf("echo: %v", err)
	}
	if out["msg"] != "hello" {
		t.Fatalf("echo = %#v", out)
	}

	mux.HandleFunc("POST /fail", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "already exists"})
	})
	if err := client.DoJSON(context.Background(), http.MethodPost, "/fail", nil, nil); err == nil || err.Error() != "already exists" {
		t.Fatalf("fail err = %v, want already exists", err)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("serve: %v", err)
	}
}

func TestSecondInstanceRejectedAndLiveSocketKept(t *testing.T) {
	sock := socketPath(t)
	srv, err := localipc.Listen(localipc.Options{SocketPath: sock})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := serveAsync(srv, ctx)
	waitReady(t, sock)

	_, err = localipc.Listen(localipc.Options{SocketPath: sock})
	if !errors.Is(err, localipc.ErrAlreadyRunning) {
		t.Fatalf("second listen err = %v, want ErrAlreadyRunning", err)
	}
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("live socket removed: %v", err)
	}
	if err := localipc.NewClient(sock, time.Second).Ping(context.Background()); err != nil {
		t.Fatalf("live instance ping: %v", err)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("serve: %v", err)
	}
}

func TestStaleSocketRemovedAfterLock(t *testing.T) {
	sock := socketPath(t)
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sock, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, err := localipc.Listen(localipc.Options{SocketPath: sock})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := serveAsync(srv, ctx)
	waitReady(t, sock)
	if err := localipc.NewClient(sock, time.Second).Ping(context.Background()); err != nil {
		t.Fatalf("ping after stale cleanup: %v", err)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("serve: %v", err)
	}
}

func TestCloseRemovesSocketAndReleasesLock(t *testing.T) {
	sock := socketPath(t)
	srv, err := localipc.Listen(localipc.Options{SocketPath: sock})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := serveAsync(srv, ctx)
	waitReady(t, sock)

	if err := srv.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("serve: %v", err)
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still present after close: %v", err)
	}

	srv2, err := localipc.Listen(localipc.Options{SocketPath: sock})
	if err != nil {
		t.Fatalf("relisten after close: %v", err)
	}
	if err := srv2.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestCustomStatusFuncOverridesDefaultStatus(t *testing.T) {
	sock := socketPath(t)
	srv, err := localipc.Listen(localipc.Options{
		SocketPath: sock,
		StatusFunc: func() any {
			return map[string]any{"ok": true, "state": "running", "home": "/tmp/hbots-server"}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := serveAsync(srv, ctx)
	waitReady(t, sock)

	var st map[string]any
	if err := localipc.NewClient(sock, time.Second).DoJSON(context.Background(), http.MethodGet, "/status", nil, &st); err != nil {
		t.Fatalf("status: %v", err)
	}
	if st["state"] != "running" || st["home"] != "/tmp/hbots-server" {
		t.Fatalf("custom status = %#v", st)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("serve: %v", err)
	}
}

func TestStopRouteTriggersShutdown(t *testing.T) {
	sock := socketPath(t)
	stopped := make(chan struct{})
	srv, err := localipc.Listen(localipc.Options{
		SocketPath: sock,
		OnShutdown: func(context.Context) error {
			close(stopped)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	errCh := serveAsync(srv, context.Background())
	waitReady(t, sock)

	if err := localipc.NewClient(sock, time.Second).Stop(context.Background()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not shut down after /stop")
	}
	select {
	case <-stopped:
	default:
		t.Fatal("OnShutdown was not called")
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still present after /stop: %v", err)
	}
}

func TestStartWithOnStopKeepsSocketUntilClose(t *testing.T) {
	sock := socketPath(t)
	stopCalled := make(chan struct{}, 1)
	srv, err := localipc.Listen(localipc.Options{
		SocketPath: sock,
		OnStop: func() {
			stopCalled <- struct{}{}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	errCh := srv.Start()
	waitReady(t, sock)

	client := localipc.NewClient(sock, time.Second)
	if err := client.Stop(context.Background()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	select {
	case <-stopCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("OnStop was not called")
	}

	// 宿主显式 Close 前，控制套接字仍应存在且可查询状态。
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("socket removed before Close: %v", err)
	}
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("status after OnStop failed before Close: %v", err)
	}
	select {
	case err := <-errCh:
		t.Fatalf("Start exited before Close: %v", err)
	default:
	}

	if err := srv.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("start err: %v", err)
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still present after close: %v", err)
	}

	srv2, err := localipc.Listen(localipc.Options{SocketPath: sock})
	if err != nil {
		t.Fatalf("relisten after close: %v", err)
	}
	if err := srv2.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestClientMissingSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "missing.sock")
	err := localipc.NewClient(sock, 200*time.Millisecond).Ping(context.Background())
	if !errors.Is(err, localipc.ErrNotRunning) {
		t.Fatalf("missing socket err = %v, want ErrNotRunning", err)
	}
}

func TestClientCancelAndTimeoutNotNotRunning(t *testing.T) {
	sock := socketPath(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
		w.WriteHeader(http.StatusOK)
	})
	srv, err := localipc.Listen(localipc.Options{SocketPath: sock, Handler: mux})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := serveAsync(srv, ctx)
	waitReady(t, sock)

	canceled, stop := context.WithCancel(context.Background())
	stop()
	err = localipc.NewClient(sock, time.Second).Ping(canceled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ping err = %v, want context.Canceled", err)
	}
	if errors.Is(err, localipc.ErrNotRunning) {
		t.Fatalf("canceled ping misreported as ErrNotRunning: %v", err)
	}

	err = localipc.NewClient(sock, 50*time.Millisecond).DoJSON(context.Background(), http.MethodGet, "/slow", nil, nil)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if errors.Is(err, localipc.ErrNotRunning) {
		t.Fatalf("timeout misreported as ErrNotRunning: %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout err = %v, want context.DeadlineExceeded", err)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("serve: %v", err)
	}
}

func TestUnixSocketPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permission bits are not enforced on windows")
	}
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(parent, "nested", "control.sock")
	srv, err := localipc.Listen(localipc.Options{SocketPath: sock})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()

	parentInfo, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if parentInfo.Mode().Perm() != 0o755 {
		t.Fatalf("existing parent perm = %o, want unchanged 0755", parentInfo.Mode().Perm())
	}
	dirInfo, err := os.Stat(filepath.Dir(sock))
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("created dir perm = %o, want 0700", dirInfo.Mode().Perm())
	}
	sockInfo, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if sockInfo.Mode().Perm() != 0o600 {
		t.Fatalf("socket perm = %o, want 0600", sockInfo.Mode().Perm())
	}
}

func socketPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "control.sock")
}

func serveAsync(srv *localipc.Server, ctx context.Context) <-chan error {
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ctx) }()
	return errCh
}

func waitReady(t *testing.T, sock string) {
	t.Helper()
	client := localipc.NewClient(sock, 200*time.Millisecond)
	deadline := time.Now().Add(2 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		last = client.Ping(context.Background())
		if last == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server not ready: %v", last)
}
