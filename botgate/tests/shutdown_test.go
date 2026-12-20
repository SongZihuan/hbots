package e2e_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/SongZihuan/hbots/botgate/internal/app"
	"github.com/SongZihuan/hbots/botgate/internal/engine"
	"github.com/SongZihuan/hbots/botgate/pkg/plugin"
	channelbinding "github.com/SongZihuan/hbots/botgate/plugins/channel"
	workbinding "github.com/SongZihuan/hbots/botgate/plugins/work"
)

type failPlugin struct{}

func (failPlugin) Name() string { return "fail" }

func (failPlugin) Register(plugin.Registrar) error {
	return errors.New("forced register failure")
}

func TestEngineCloseWithoutStartReturnsPromptly(t *testing.T) {
	tmp := t.TempDir()
	inst, err := engine.New(engine.Config{
		DBPath:          filepath.Join(tmp, "botgate.db"),
		WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
		PipelinesDir:    filepath.Join(tmp, "pipelines"),
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- inst.Close() }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("engine.Close blocked when workflow worker was never started")
	}
}

func TestAppNewMountFailureDoesNotBlockClose(t *testing.T) {
	tmp := t.TempDir()
	done := make(chan error, 1)
	go func() {
		_, err := app.New(engine.Config{
			DBPath:          filepath.Join(tmp, "botgate.db"),
			WorkflowsDBPath: filepath.Join(tmp, "workflows.db"),
			PipelinesDir:    filepath.Join(tmp, "pipelines"),
		}, failPlugin{})
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected app.New to fail when plugin registration fails")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("app.New cleanup blocked after plugin mount failure")
	}
}

func TestRestartClosesPluginDatabasesBeforeReboot(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "botgate.db")
	wfDBPath := filepath.Join(tmp, "workflows.db")
	authDBPath := filepath.Join(tmp, "auth.db")
	inboxDBPath := filepath.Join(tmp, "inbox.db")
	worksDBPath := filepath.Join(tmp, "works.db")
	pipeDir := filepath.Join(tmp, "pipelines")

	if err := engine.Init(ctx, dbPath); err != nil {
		t.Fatalf("Init: %v", err)
	}
	writeTestPipelines(t, pipeDir)

	auth1 := newSeededAuth(t, authDBPath)
	_, cleanup1 := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: wfDBPath,
		PipelinesDir:    pipeDir,
	}, auth1, workbinding.New(worksDBPath), channelbinding.New(inboxDBPath))
	cleanup1()

	auth2 := newSeededAuth(t, authDBPath)
	_, cleanup2 := bootTestInstance(t, engine.Config{
		DBPath:          dbPath,
		WorkflowsDBPath: wfDBPath,
		PipelinesDir:    pipeDir,
	}, auth2, workbinding.New(worksDBPath), channelbinding.New(inboxDBPath))
	cleanup2()
}
