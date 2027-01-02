package store_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	commonstore "github.com/SongZihuan/hbots/botgate/common/store"
	"github.com/SongZihuan/hbots/botgate/store"
)

func TestSQLiteStoreRunCRUD(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := store.OpenSQLite(":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	now := time.Now().UTC().Truncate(time.Nanosecond)
	in := &commonpipeline.Run{
		ID:           "run-1",
		PipelineName: "demo",
		ActorID:      "actor-1",
		Inputs:       map[string]any{"n": int64(42)},
		Status:       commonpipeline.RunPending,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := st.CreateRun(ctx, in); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	got, err := st.GetRun(ctx, "run-1")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.ID != "run-1" || got.PipelineName != "demo" || got.ActorID != "actor-1" || got.Status != commonpipeline.RunPending {
		t.Fatalf("GetRun = %+v", got)
	}

	if err := st.UpdateRunStatus(ctx, "run-1", commonpipeline.RunFailed, "boom"); err != nil {
		t.Fatalf("UpdateRunStatus: %v", err)
	}
	got, err = st.GetRun(ctx, "run-1")
	if err != nil {
		t.Fatalf("GetRun after update: %v", err)
	}
	if got.Status != commonpipeline.RunFailed || got.Error != "boom" {
		t.Fatalf("updated run = %+v", got)
	}

	if _, err := st.GetRun(ctx, "missing"); !errors.Is(err, commonpipeline.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestPipelineDirListsOnlyStarFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 空路径或不存在的目录应返回包装了 ErrSourceNotFound 的错误
	emptyPath := store.NewPipelineDir("")
	if sources, err := emptyPath.ListSources(ctx); !errors.Is(err, commonstore.ErrSourceNotFound) || len(sources) != 0 {
		t.Fatalf("empty path: sources=%+v err=%v, want ErrSourceNotFound", sources, err)
	}
	missing := store.NewPipelineDir(filepath.Join(t.TempDir(), "not-exist"))
	if sources, err := missing.ListSources(ctx); !errors.Is(err, commonstore.ErrSourceNotFound) || len(sources) != 0 {
		t.Fatalf("missing dir: sources=%+v err=%v, want ErrSourceNotFound", sources, err)
	}

	// 存在但为空（或仅含非 .star 文件）的目录应返回空切片与 nil 错误
	emptyDir := t.TempDir()
	if sources, err := store.NewPipelineDir(emptyDir).ListSources(ctx); err != nil || len(sources) != 0 {
		t.Fatalf("empty dir: sources=%+v err=%v, want empty nil", sources, err)
	}
	if err := os.WriteFile(filepath.Join(emptyDir, "only.txt"), []byte("ignored"), 0o644); err != nil {
		t.Fatal(err)
	}
	if sources, err := store.NewPipelineDir(emptyDir).ListSources(ctx); err != nil || len(sources) != 0 {
		t.Fatalf("dir with non-star file: sources=%+v err=%v, want empty nil", sources, err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.star"), []byte("content-a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.STAR"), []byte("content-b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ignore.txt"), []byte("ignored"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.star"), 0o755); err != nil {
		t.Fatal(err)
	}

	sources, err := store.NewPipelineDir(dir).ListSources(ctx)
	if err != nil {
		t.Fatalf("ListSources: %v", err)
	}
	if len(sources) != 2 {
		t.Fatalf("expected 2 star files, got %+v", sources)
	}
	if sources[0].FileName != "a.star" || sources[0].Source != "content-a" ||
		sources[1].FileName != "b.STAR" || sources[1].Source != "content-b" {
		t.Fatalf("sources = %+v", sources)
	}
}
