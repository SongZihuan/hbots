package demo

import (
	"embed"
	"io/fs"
	"os"
	"path/filepath"
)

//go:embed resource/pipelines/*.star
var embeddedPipelines embed.FS

// WritePipelines materializes the embedded demo Starlark pipelines into dir.
// Existing files are preserved so local edits are never overwritten.
func WritePipelines(dir string) (int, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}

	entries, err := fs.ReadDir(embeddedPipelines, "resource/pipelines")
	if err != nil {
		return 0, err
	}

	written := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		target := filepath.Join(dir, entry.Name())
		if _, err := os.Stat(target); err == nil {
			continue
		}
		data, err := embeddedPipelines.ReadFile("resource/pipelines/" + entry.Name())
		if err != nil {
			return written, err
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return written, err
		}
		written++
	}
	return written, nil
}
