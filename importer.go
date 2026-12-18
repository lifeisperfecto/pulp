package pulp

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// importSuwayomi hard-links downloaded chapters into the library.
//
// Source layout: <src>/<source>/<series>/<chapter>.cbz
//
//	downloads/
//	└── MangaDex (EN)/          source
//	    ├── Berserk/            series
//	    │   ├── Chapter 001.cbz chapter
//	    │   └── Chapter 002.cbz
//	    └── Monster/
//	        └── Chapter 001.cbz
//
// Library layout: <dst>/<series>/<chapter>.cbz
//
//	library/
//	├── Berserk/
//	│   ├── Chapter 001.cbz
//	│   └── Chapter 002.cbz
//	└── Monster/
//	    └── Chapter 001.cbz
func importSuwayomi(src, dst string) error {
	src = filepath.Clean(src)

	var failures []error
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			failures = append(failures, err)
			return nil
		}
		if path == src {
			if !d.IsDir() {
				return fmt.Errorf("%s is not a downloads directory", src)
			}
			return nil
		}

		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}

		depth := strings.Count(rel, string(filepath.Separator))
		hidden := strings.HasPrefix(d.Name(), ".")
		if d.IsDir() {
			if hidden || depth >= 2 {
				return filepath.SkipDir
			}
			return nil
		}
		if hidden || depth != 2 || !d.Type().IsRegular() || !strings.EqualFold(filepath.Ext(path), ".cbz") {
			return nil
		}

		series := filepath.Base(filepath.Dir(path))
		if err := linkChapter(path, filepath.Join(dst, series, d.Name())); err != nil {
			failures = append(failures, fmt.Errorf("import %s: %w", path, err))
		}
		return nil
	})
	return errors.Join(append(failures, err)...)
}

func linkChapter(src, dst string) error {
	if existing, err := os.Lstat(dst); err == nil {
		original, err := os.Lstat(src)
		if err != nil {
			return err
		}
		if os.SameFile(original, existing) {
			return nil
		}
		return fmt.Errorf("destination %s: %w", dst, fs.ErrExist)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	// Suwayomi writes directly to the destination CBZ. An unfinished
	// archive will lack the ZIP central directory and fail to open.
	book, err := openArchive(src)
	if err != nil {
		return err
	}
	if err := book.Close(); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	return os.Link(src, dst)
}
