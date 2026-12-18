package pulp

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/maruel/natural"
	"golang.org/x/sync/errgroup"
	_ "modernc.org/sqlite"
)

type Publication struct {
	Id           string
	Name         string
	Path         string // Relative to the library root.
	Size         int64
	ModTime      time.Time
	MimeType     string
	PageCount    int
	PageMimeType string
}

type Series struct {
	Id      string
	Title   string
	ModTime time.Time
}

type Index struct {
	rebuildMu       sync.Mutex
	libraryPath     string
	suwayomiPath    string // An empty suwayomiPath disables importing.
	reader          *sqlx.DB
	writer          *sqlx.DB
	stopMaintenance context.CancelFunc
	maintenance     sync.WaitGroup
}

func NewIndex(ctx context.Context, dbPath, libraryPath, suwayomiPath string) (*Index, error) {
	dsn := dbPath + "?_pragma=busy_timeout(1000)&_pragma=foreign_keys(on)"

	// Separating readers and writers lets us achieve
	// more concurrency when reading, as SQLite only
	// supports one writer at a time.

	writer, err := sqlx.ConnectContext(ctx, "sqlite", dsn+"&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, fmt.Errorf("open writer: %w", err)
	}
	writer.SetMaxOpenConns(1)

	reader, err := sqlx.ConnectContext(ctx, "sqlite", dsn+"&mode=ro")
	if err != nil {
		writer.Close()
		return nil, fmt.Errorf("open reader: %w", err)
	}
	reader.SetMaxOpenConns(4)
	reader.SetMaxIdleConns(4)

	stmts := []string{
		`CREATE TABLE IF NOT EXISTS series (
			id    TEXT PRIMARY KEY,
			title TEXT NOT NULL UNIQUE
		) WITHOUT ROWID;`,
		`CREATE TABLE IF NOT EXISTS publications (
			id            TEXT    PRIMARY KEY,
			series_id     TEXT    NOT NULL,
			name          TEXT    NOT NULL,
			path          TEXT    NOT NULL,
			size          INTEGER NOT NULL,
			modtime       INTEGER NOT NULL,
			mimetype      TEXT    NOT NULL,
			page_count    INTEGER NOT NULL,
			page_mimetype TEXT    NOT NULL,
			generation    INTEGER NOT NULL,
			thumbnail     BLOB,

			-- Constraints.
			UNIQUE (series_id, path),

			-- Relationships.
			FOREIGN KEY (series_id)
				REFERENCES series (id)
				ON DELETE CASCADE
		) WITHOUT ROWID;`,
	}
	for _, stmt := range stmts {
		if _, err := writer.ExecContext(ctx, stmt); err != nil {
			reader.Close()
			writer.Close()
			return nil, err
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	i := &Index{
		libraryPath:     libraryPath,
		suwayomiPath:    suwayomiPath,
		reader:          reader,
		writer:          writer,
		stopMaintenance: cancel,
	}

	i.maintenance.Go(func() {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()

		i.maintain(ctx, false)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				i.maintain(ctx, true)
			}
		}
	})

	return i, nil
}

func (i *Index) maintain(ctx context.Context, vacuum bool) {
	if ctx.Err() != nil {
		return
	}

	start := time.Now()
	err := i.tryRebuild(ctx)
	if err == nil {
		slog.Info("index rebuilt", slog.Duration("elapsed", time.Since(start)))
	} else if !errors.Is(err, errRebuildBusy) && !errors.Is(err, context.Canceled) {
		slog.Error("index rebuild failed", slog.Any("error", err))
	}

	if !vacuum || ctx.Err() != nil {
		return
	}

	for _, stmt := range []string{"VACUUM", "PRAGMA wal_checkpoint(TRUNCATE)"} {
		if _, err := i.writer.ExecContext(ctx, stmt); err != nil {
			if ctx.Err() == nil {
				slog.Error("database maintenance failed", slog.String("statement", stmt), slog.Any("error", err))
			}
			return
		}
	}
}

func (i *Index) Close() error {
	i.stopMaintenance()
	i.maintenance.Wait()
	return errors.Join(i.reader.Close(), i.writer.Close())
}

func (i *Index) Rebuild(ctx context.Context) error {
	i.rebuildMu.Lock()
	defer i.rebuildMu.Unlock()
	return i.rebuild(ctx)
}

var errRebuildBusy = errors.New("indexing already in progress")

func (i *Index) tryRebuild(ctx context.Context) error {
	if !i.rebuildMu.TryLock() {
		return errRebuildBusy
	}
	defer i.rebuildMu.Unlock()
	return i.rebuild(ctx)
}

func (i *Index) rebuild(ctx context.Context) error {
	if i.suwayomiPath != "" {
		if err := importSuwayomi(i.suwayomiPath, i.libraryPath); err != nil {
			slog.Error("suwayomi import failed", slog.Any("error", err))
		}
	}

	tx, err := i.writer.Begin()
	if err != nil {
		return fmt.Errorf("begin rebuild: %w", err)
	}
	defer tx.Rollback()

	ix, err := newIndexer(tx)
	if err != nil {
		return err
	}

	if err := ix.indexCatalog(ctx, i.libraryPath); err != nil {
		return fmt.Errorf("scan catalog: %w", err)
	}

	if err := ix.prune(); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit rebuild: %w", err)
	}
	return nil
}

func (i *Index) Catalog() ([]Series, error) {
	rows, err := i.reader.Query(`
		SELECT s.id, s.title, MAX(p.modtime)
		FROM series s
		JOIN publications p ON p.series_id = s.id
		GROUP BY s.id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var catalog []Series
	for rows.Next() {
		var s Series
		var ns int64
		if err := rows.Scan(&s.Id, &s.Title, &ns); err != nil {
			return nil, err
		}
		s.ModTime = time.Unix(0, ns)
		catalog = append(catalog, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(catalog, func(a, b int) bool {
		return natural.Less(catalog[a].Title, catalog[b].Title)
	})
	return catalog, nil
}

func (i *Index) Series(id string) (Series, []Publication, error) {
	rows, err := i.reader.Query(`
		SELECT p.id, p.name, p.path, p.size, p.modtime,
		       p.mimetype, p.page_count, p.page_mimetype, s.title
		FROM publications p
		JOIN series s ON p.series_id = s.id
		WHERE s.id = ?
	`, id)
	if err != nil {
		return Series{}, nil, err
	}
	defer rows.Close()

	s := Series{Id: id}
	var pubs []Publication
	for rows.Next() {
		var p Publication
		var modTime int64
		err := rows.Scan(
			&p.Id, &p.Name, &p.Path, &p.Size, &modTime,
			&p.MimeType, &p.PageCount, &p.PageMimeType, &s.Title,
		)
		if err != nil {
			return Series{}, nil, fmt.Errorf("read publication: %w", err)
		}

		p.ModTime = time.Unix(0, modTime)
		if len(pubs) == 0 || p.ModTime.After(s.ModTime) {
			s.ModTime = p.ModTime
		}
		pubs = append(pubs, p)
	}
	if err := rows.Err(); err != nil {
		return Series{}, nil, err
	}
	if len(pubs) == 0 {
		return Series{}, nil, fmt.Errorf("series %q: %w", id, sql.ErrNoRows)
	}
	sort.Slice(pubs, func(a, b int) bool {
		if pubs[a].Name == pubs[b].Name {
			return pubs[a].Path < pubs[b].Path
		}
		return natural.Less(pubs[a].Name, pubs[b].Name)
	})
	return s, pubs, nil
}

func (i *Index) Publication(id string) (Publication, error) {
	var p Publication
	var modTime int64

	err := i.reader.QueryRow(`
		SELECT id, name, path, size, modtime,
		       mimetype, page_count, page_mimetype
		FROM publications
		WHERE id = ?
	`, id).Scan(
		&p.Id, &p.Name, &p.Path, &p.Size, &modTime,
		&p.MimeType, &p.PageCount, &p.PageMimeType,
	)
	if err != nil {
		return Publication{}, fmt.Errorf("look up publication: %w", err)
	}

	p.ModTime = time.Unix(0, modTime)
	return p, nil
}

func (i *Index) Thumbnail(publicationId string) ([]byte, string, error) {
	var data []byte
	err := i.reader.Get(&data, `
		SELECT thumbnail FROM publications WHERE id = ? AND thumbnail IS NOT NULL
	`, publicationId)
	if err != nil {
		return nil, "", fmt.Errorf("look up thumbnail: %w", err)
	}
	return data, "image/jpeg", nil
}

func (i *Index) Path(p Publication) string {
	return filepath.Join(i.libraryPath, filepath.FromSlash(p.Path))
}

// An indexer holds the transaction and prepared statements for a single
// rebuild, keeping temporary indexing state separate from the Index.
type indexer struct {
	tx *sql.Tx
	// Each rebuild increments the generation number. Publications seen
	// during rebuild are marked with the current generation, allowing
	// stale publications to be removed afterward.
	generation int64
	// It's more efficient to prepare these statements.
	insertSeries      *sql.Stmt
	updatePublication *sql.Stmt
	insertPublication *sql.Stmt
}

func newIndexer(tx *sql.Tx) (*indexer, error) {
	var generation int64
	err := tx.QueryRow("SELECT coalesce(max(generation), 0) + 1 FROM publications").Scan(&generation)
	if err != nil {
		return nil, fmt.Errorf("next generation: %w", err)
	}

	insertSeries, err := tx.Prepare(`
		INSERT INTO series (id, title) VALUES (?, ?)
		ON CONFLICT (id) DO NOTHING
	`)
	if err != nil {
		return nil, fmt.Errorf("prepare series insert: %w", err)
	}
	updatePublication, err := tx.Prepare(`
		UPDATE publications SET generation = ?, path = ?
		WHERE id = ? AND size = ? AND modtime = ? AND thumbnail IS NOT NULL
	`)
	if err != nil {
		return nil, fmt.Errorf("prepare publication update: %w", err)
	}
	insertPublication, err := tx.Prepare(`
		INSERT INTO publications (
			id, series_id, name, path, size, modtime, mimetype, page_count, page_mimetype, generation, thumbnail
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			series_id = excluded.series_id,
			name = excluded.name,
			path = excluded.path,
			size = excluded.size,
			modtime = excluded.modtime,
			mimetype = excluded.mimetype,
			page_count = excluded.page_count,
			page_mimetype = excluded.page_mimetype,
			generation = excluded.generation,
			thumbnail = excluded.thumbnail
	`)
	if err != nil {
		return nil, fmt.Errorf("prepare publication insert: %w", err)
	}

	return &indexer{
		tx:                tx,
		generation:        generation,
		insertSeries:      insertSeries,
		updatePublication: updatePublication,
		insertPublication: insertPublication,
	}, nil
}

func (ix *indexer) indexCatalog(ctx context.Context, path string) error {
	items, err := os.ReadDir(path)
	if err != nil {
		return err
	}

	g, groupCtx := errgroup.WithContext(ctx)
	// I did some benchmarking and this seems
	// to be an optimal speed to memory ratio.
	g.SetLimit(6)

	for _, item := range items {
		if groupCtx.Err() != nil {
			break
		}
		if !item.IsDir() || strings.HasPrefix(item.Name(), ".") {
			continue
		}

		g.Go(func() error {
			return ix.indexSeries(groupCtx, filepath.Join(path, item.Name()))
		})
	}

	if err := g.Wait(); err != nil {
		return err
	}

	// Cancellation may have stopped scheduling without any worker failing.
	return ctx.Err()
}

func (ix *indexer) indexSeries(ctx context.Context, path string) error {
	title := filepath.Base(path)
	id := generateId(title)
	if _, err := ix.insertSeries.ExecContext(ctx, id, title); err != nil {
		return fmt.Errorf("insert series %q: %w", title, err)
	}

	var walkErr error
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			walkErr = err
			return filepath.SkipAll
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}

		switch mime.TypeByExtension(filepath.Ext(d.Name())) {
		case mimeZip, mimeRar:
		default:
			return nil
		}

		return ix.indexPublication(path, id, p, d)
	})
	if err != nil {
		return err
	}
	if walkErr != nil {
		slog.Warn("skipping series", slog.String("path", path), slog.Any("error", walkErr))
		// Discard any publications indexed before the walk failed.
		if _, err := ix.tx.Exec("DELETE FROM series WHERE id = ?", id); err != nil {
			return fmt.Errorf("delete series %q: %w", title, err)
		}
	}
	return nil
}

func (ix *indexer) indexPublication(seriesPath, seriesId, path string, d fs.DirEntry) error {
	rel, err := filepath.Rel(seriesPath, path)
	if err != nil {
		slog.Warn("skipping publication", slog.String("path", path), slog.Any("error", err))
		return nil
	}
	relativePath := filepath.Base(seriesPath) + "/" + filepath.ToSlash(rel)
	id := generateId(relativePath)

	// If we already have a publication with the
	// same info, there's no need to re-add it.
	fileInfo, err := d.Info()
	if err != nil {
		slog.Warn("skipping publication", slog.String("path", path), slog.Any("error", err))
		return nil
	}

	result, err := ix.updatePublication.Exec(
		ix.generation, relativePath, id, fileInfo.Size(), fileInfo.ModTime().UnixNano(),
	)
	if err != nil {
		return fmt.Errorf("update publication %q: %w", path, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 0 {
		return nil
	}

	// Otherwise we go through the ceremony of indexing
	// the publication, including thumbnail generation.
	f, err := openArchive(path)
	if err != nil {
		slog.Warn("skipping publication", slog.String("path", path), slog.Any("error", err))
		return nil
	}
	defer f.Close()

	page, _, err := f.Page(0)
	if err != nil {
		slog.Warn("skipping publication", slog.String("path", path), slog.Any("error", err))
		return nil
	}
	defer page.Close()

	thumbnail, err := generateThumbnail(page)
	if err != nil {
		slog.Warn("skipping publication",
			slog.String("path", path),
			slog.Any("error", fmt.Errorf("generate thumbnail: %w", err)),
		)
		return nil
	}

	info := f.Info()
	name := strings.TrimSuffix(info.Name, filepath.Ext(info.Name))
	_, err = ix.insertPublication.Exec(
		id, seriesId, name, relativePath, info.Size, info.ModTime.UnixNano(),
		info.MimeType, info.PageCount, info.PageMimeType, ix.generation, thumbnail,
	)
	if err != nil {
		return fmt.Errorf("insert publication %q: %w", path, err)
	}
	return nil
}

func (ix *indexer) prune() error {
	// Delete stale publications first, then remove any series left empty.
	if _, err := ix.tx.Exec("DELETE FROM publications WHERE generation != ?", ix.generation); err != nil {
		return fmt.Errorf("delete stale publications: %w", err)
	}
	if _, err := ix.tx.Exec(`
		DELETE FROM series
		WHERE NOT EXISTS (SELECT 1 FROM publications WHERE series_id = series.id)
	`); err != nil {
		return fmt.Errorf("delete empty series: %w", err)
	}

	return nil
}

func generateId(s string) string {
	// The first 80 bits of the hash is enough uniqueness
	// for us, and allows us to keep IDs compact.
	sum := sha256.Sum256([]byte(s))
	return strings.ToLower(base32.StdEncoding.EncodeToString(sum[:10]))
}
