package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/SongZihuan/hbots/botgate/internal/core"
)

// PipelineParser parses raw pipeline source into a core.Pipeline.
type PipelineParser func(fileName, source string) (*core.Pipeline, error)

// FSPipelineStore implements core.PipelineStore backed by a local directory of *.star files.
// All filesystem I/O is encapsulated here; Core and internal/pipeline remain 100% I/O-free.
type FSPipelineStore struct {
	dir    string
	parse  PipelineParser
	mu     sync.RWMutex
	cached map[string]*core.Pipeline
}

var _ core.PipelineStore = (*FSPipelineStore)(nil)

// OpenFSPipelineStore loads all *.star pipelines from dir into memory at startup.
func OpenFSPipelineStore(dir string, parse PipelineParser) (*FSPipelineStore, error) {
	s := &FSPipelineStore{
		dir:    dir,
		parse:  parse,
		cached: make(map[string]*core.Pipeline),
	}
	if err := s.Reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// Reload re-reads all *.star files from dir atomically.
func (s *FSPipelineStore) Reload() error {
	if s.dir == "" {
		return nil
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read pipelines dir: %w", err)
	}

	next := make(map[string]*core.Pipeline)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.ToLower(filepath.Ext(e.Name())) != ".star" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			return err
		}
		p, err := s.parse(e.Name(), string(data))
		if err != nil {
			return fmt.Errorf("parse %s: %w", e.Name(), err)
		}
		if prev, dup := next[p.Name]; dup {
			return fmt.Errorf("duplicate pipeline %q in %s and %s", p.Name, prev.FileName, e.Name())
		}
		next[p.Name] = p
	}

	s.mu.Lock()
	s.cached = next
	s.mu.Unlock()
	return nil
}

func (s *FSPipelineStore) Get(_ context.Context, name string) (*core.Pipeline, error) {
	s.mu.RLock()
	p, ok := s.cached[name]
	s.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: pipeline %q", core.ErrNotFound, name)
	}
	return p, nil
}

func (s *FSPipelineStore) List(_ context.Context) ([]*core.Pipeline, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*core.Pipeline, 0, len(s.cached))
	for _, p := range s.cached {
		out = append(out, p)
	}
	return out, nil
}
