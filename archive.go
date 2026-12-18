package pulp

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/maruel/natural"
	"github.com/nwaples/rardecode/v2"
	"golang.org/x/text/encoding/charmap"
)

const (
	mimeRar = "application/vnd.rar"
	mimeZip = "application/zip"
)

var (
	errUnsupportedArchive = errors.New("archive: unsupported archive")
	errEmptyArchive       = errors.New("archive: archive contains no pages")
	errPageOutOfRange     = errors.New("archive: page out of range")
)

func init() {
	mime.AddExtensionType(".rar", mimeRar)
	mime.AddExtensionType(".cbr", mimeRar)
	mime.AddExtensionType(".zip", mimeZip)
	mime.AddExtensionType(".cbz", mimeZip)
}

type ArchiveInfo struct {
	Name         string
	Size         int64
	ModTime      time.Time
	MimeType     string
	PageCount    int
	PageMimeType string
}

type Archive struct {
	file  *os.File
	info  ArchiveInfo
	pages []page
}

type page struct {
	name string
	open func() (io.ReadCloser, error)
}

func openArchive(path string) (*Archive, error) {
	fd, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("archive: %w", err)
	}
	ok := false // Easy way to close the descriptor on error.
	defer func() {
		if !ok {
			fd.Close()
		}
	}()

	stat, err := fd.Stat()
	if err != nil {
		return nil, fmt.Errorf("archive: %w", err)
	}
	file := &Archive{
		file: fd,
		info: ArchiveInfo{
			Name:     stat.Name(),
			Size:     stat.Size(),
			ModTime:  stat.ModTime(),
			MimeType: mime.TypeByExtension(filepath.Ext(path)),
		},
	}

	switch file.info.MimeType {
	case mimeZip:
		r, err := zip.NewReader(fd, stat.Size())
		if err != nil {
			return nil, fmt.Errorf("archive: %w", err)
		}

		file.pages = make([]page, 0, len(r.File))
		for _, entry := range r.File {
			if !entry.Mode().IsRegular() {
				continue
			}
			name := zipFilename(entry)
			if !isPage(name) {
				continue
			}
			if entry.Flags&1 != 0 {
				return nil, fmt.Errorf("%w: encrypted zip", errUnsupportedArchive)
			}
			file.pages = append(file.pages, page{name: name, open: entry.Open})
		}
	case mimeRar:
		files, err := rardecode.List(
			stat.Name(),
			rardecode.FileSystem(singleFileFS{file: fd, stat: stat}),
		)
		if errors.Is(err, errUnsupportedArchive) {
			return nil, err
		}
		if err != nil {
			return nil, fmt.Errorf("archive: %w", err)
		}

		file.pages = make([]page, 0, len(files))
		for _, entry := range files {
			if entry.Solid {
				return nil, fmt.Errorf("%w: solid rar", errUnsupportedArchive)
			}
			if entry.Encrypted || entry.HeaderEncrypted {
				return nil, fmt.Errorf("archive: %w", rardecode.ErrArchivedFileEncrypted)
			}
			if entry.Mode().IsRegular() && isPage(entry.Name) {
				file.pages = append(file.pages, page{name: entry.Name, open: entry.Open})
			}
		}
	default:
		return nil, fmt.Errorf("%w: %s", errUnsupportedArchive, path)
	}

	if len(file.pages) == 0 {
		return nil, errEmptyArchive
	}

	key := func(name string) string {
		return strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
	}
	sort.SliceStable(file.pages, func(i, j int) bool {
		return natural.Less(key(file.pages[i].name), key(file.pages[j].name))
	})

	file.info.PageCount = len(file.pages)
	file.info.PageMimeType = mime.TypeByExtension(filepath.Ext(file.pages[0].name))

	ok = true
	return file, nil
}

func (f *Archive) Info() ArchiveInfo {
	return f.info
}

func (f *Archive) Page(n int) (io.ReadCloser, string, error) {
	if n < 0 || n >= len(f.pages) {
		return nil, "", errPageOutOfRange
	}

	p := f.pages[n]
	r, err := p.open()
	if err != nil {
		return nil, "", fmt.Errorf("archive: open page %d: %w", n, err)
	}
	return r, mime.TypeByExtension(filepath.Ext(p.name)), nil
}

func (f *Archive) Close() error {
	if err := f.file.Close(); err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	return nil
}

func isPage(name string) bool {
	isHidden := strings.HasPrefix(name, ".") ||
		strings.Contains(name, "/.") ||
		strings.HasPrefix(name, "__MACOSX/")
	if isHidden {
		return false
	}

	switch mime.TypeByExtension(filepath.Ext(name)) {
	case "image/jpeg", "image/png", "image/webp", "image/tiff", "image/bmp":
		return true
	default:
		return false
	}
}

func zipFilename(f *zip.File) string {
	if !f.NonUTF8 {
		return f.Name
	}
	name, _ := charmap.CodePage437.NewDecoder().String(f.Name)
	return name
}

// rardecode opens the archive through fs.FS each time a page is accessed.
// To avoid re-opening the archive for every page, we expose the existing
// file descriptor through a single-file filesystem.
//
// Each Open() returns an independent section reader, allowing concurrent
// page reads while leaving ownership of the descriptor with the archive.
type singleFileFS struct {
	file *os.File
	stat fs.FileInfo
}

func (fsys singleFileFS) Open(name string) (fs.File, error) {
	// Reject attempts to access additional RAR volumes.
	if name != fsys.stat.Name() {
		return nil, fmt.Errorf("%w: multi-volume rar", errUnsupportedArchive)
	}

	return &sectionFile{
		SectionReader: io.NewSectionReader(fsys.file, 0, fsys.stat.Size()),
		stat:          fsys.stat,
	}, nil
}

// sectionFile adapts an io.SectionReader to fs.File.
type sectionFile struct {
	*io.SectionReader
	stat fs.FileInfo
}

func (f *sectionFile) Stat() (fs.FileInfo, error) { return f.stat, nil }
func (f *sectionFile) Close() error               { return nil }
