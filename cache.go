package pulp

import (
	"log/slog"
	"sync"
	"sync/atomic"
)

type Cache struct {
	mu      sync.Mutex
	current *cacheEntry
}

type cacheEntry struct {
	path string
	file *Archive
	refs atomic.Int64
}

func (e *cacheEntry) acquire() {
	e.refs.Add(1)
}

func (e *cacheEntry) release() error {
	if e.refs.Add(-1) == 0 {
		return e.file.Close()
	}
	return nil
}

func (c *Cache) Acquire(path string, p Publication) (*Archive, func() error, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	old := c.current
	if old != nil && old.path == path {
		info := old.file.Info()
		// If the underlying archive has changed even though
		// the path is the same, then don't acquire it.
		if info.Size == p.Size && info.ModTime.Equal(p.ModTime) {
			old.acquire()
			return old.file, old.release, nil
		}
	}

	f, err := openArchive(path)
	if err != nil {
		return nil, nil, err
	}
	if old != nil {
		if err := old.release(); err != nil {
			slog.Error("failed to close archive", slog.String("path", old.path), slog.Any("error", err))
		}
	}

	e := &cacheEntry{path: path, file: f}
	e.acquire() // Acquire for the cache itself first.
	c.current = e
	e.acquire() // Acquire for the caller.
	return f, e.release, nil
}

func (c *Cache) Close() error {
	c.mu.Lock()
	e := c.current
	c.current = nil
	c.mu.Unlock()
	if e != nil {
		return e.release()
	}
	return nil
}
