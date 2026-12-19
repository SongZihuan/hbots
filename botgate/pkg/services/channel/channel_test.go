package channel_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/pkg/gate"
	"github.com/SongZihuan/hbots/botgate/pkg/services/channel"
)

type handlerTransport struct {
	handler http.Handler
}

type pipeResponseWriter struct {
	header http.Header
	pw     *io.PipeWriter
	status int
	ready  chan struct{}
	once   bool
}

func (w *pipeResponseWriter) Header() http.Header { return w.header }

func (w *pipeResponseWriter) WriteHeader(code int) {
	if !w.once {
		w.status = code
		w.once = true
		close(w.ready)
	}
}

func (w *pipeResponseWriter) Write(p []byte) (int, error) {
	if !w.once {
		w.WriteHeader(http.StatusOK)
	}
	return w.pw.Write(p)
}

func (w *pipeResponseWriter) Flush() {
	if !w.once {
		w.WriteHeader(http.StatusOK)
	}
}

func (t *handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("Accept") == "text/event-stream" {
		pr, pw := io.Pipe()
		rw := &pipeResponseWriter{
			header: make(http.Header),
			pw:     pw,
			status: http.StatusOK,
			ready:  make(chan struct{}),
		}
		go func() {
			defer func() { _ = pw.Close() }()
			t.handler.ServeHTTP(rw, r)
		}()
		<-rw.ready
		return &http.Response{
			StatusCode: rw.status,
			Header:     rw.header,
			Body:       pr,
		}, nil
	}

	rec := httptest.NewRecorder()
	t.handler.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func TestChannelHTTPAndSSE(t *testing.T) {
	svc := channel.New(filepath.Join(t.TempDir(), "inbox.db"))
	if err := svc.Open(); err != nil {
		t.Fatalf("open channel service: %v", err)
	}
	defer func() { _ = svc.Close() }()

	resolver := func(_ context.Context, token string) (string, error) {
		if token == "tok_bot" {
			return "sales-bot", nil
		}
		return "", gate.ErrUnauthorized
	}

	mux := http.NewServeMux()
	mux.Handle("/channel/", http.StripPrefix("/channel", svc.Handler(resolver)))

	hc := &http.Client{Transport: &handlerTransport{handler: mux}}
	client := channel.NewClient("http://demo.local/channel", hc)

	watchCtx, cancelWatch := context.WithCancel(context.Background())
	defer cancelWatch()

	connected := make(chan struct{}, 1)
	received := make(chan channel.SSEEvent, 1)
	watchErr := make(chan error, 1)

	go func() {
		watchErr <- client.Watch(watchCtx, "tok_bot", func(ev channel.SSEEvent) error {
			if ev.Event == "connected" {
				select {
				case connected <- struct{}{}:
				default:
				}
				return nil
			}
			received <- ev
			cancelWatch()
			return nil
		})
	}()

	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for SSE connected event")
	}

	res, err := client.Send(context.Background(), "sales-bot", "work_completed", map[string]any{"ok": true})
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if res["to"] != "sales-bot" || res["kind"] != "work_completed" {
		t.Fatalf("unexpected Send response: %+v", res)
	}

	select {
	case ev := <-received:
		if ev.Event != "work_completed" || ev.ID == "" {
			t.Fatalf("unexpected SSE event: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for SSE broadcast event")
	}

	if err := <-watchErr; err != nil {
		t.Fatalf("Watch returned error: %v", err)
	}

	msgs, err := client.List(context.Background(), "sales-bot", "", 10)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Kind != "work_completed" {
		t.Fatalf("unexpected List result: %+v", msgs)
	}

	// Notify must broadcast over SSE without writing duplicate rows to SQLite.
	if err := client.Notify(context.Background(), &channel.Message{
		ID:       "msg-notify-1",
		TargetID: "sales-bot",
		Kind:     "ping_only",
	}); err != nil {
		t.Fatalf("Notify failed: %v", err)
	}
	msgsAfter, err := client.List(context.Background(), "sales-bot", "", 10)
	if err != nil {
		t.Fatalf("List after Notify failed: %v", err)
	}
	if len(msgsAfter) != 1 {
		t.Fatalf("expected Notify not to insert into SQLite, got %d messages", len(msgsAfter))
	}
}
