package pulp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Router struct {
	index *Index
	cache Cache
	mux   http.Handler
}

func NewRouter(index *Index) *Router {
	rt := &Router{index: index}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /index", rt.handleIndex)
	mux.HandleFunc("GET "+opdsRoot+"/search", rt.handleSearch)
	mux.HandleFunc("GET "+opdsRoot+"/series", rt.handleCatalog)
	mux.HandleFunc("GET "+opdsRoot+"/series/{id}", rt.handleSeries)
	mux.HandleFunc("GET "+opdsRoot+"/publications/{id}", rt.handlePublication)
	mux.HandleFunc("GET "+opdsRoot+"/publications/{id}/thumbnail", rt.handleThumbnail)
	mux.HandleFunc("GET "+opdsRoot+"/publications/{id}/pages/{num}", rt.handlePage)

	rt.mux = httpLogger(mux)
	return rt
}

func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rt.mux.ServeHTTP(w, r)
}

func (rt *Router) Close() error {
	return errors.Join(rt.cache.Close(), rt.index.Close())
}

type indexResponse struct {
	Status    string `json:"status,omitempty"`
	ElapsedMs *int64 `json:"elapsed_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (rt *Router) handleIndex(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	err := rt.index.tryRebuild(r.Context())

	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)

	switch {
	case err == nil:
		elapsed := time.Since(start).Milliseconds()
		enc.Encode(indexResponse{Status: "completed", ElapsedMs: &elapsed})
	case errors.Is(err, context.Canceled):
		w.WriteHeader(http.StatusServiceUnavailable)
		enc.Encode(indexResponse{Error: "indexing cancelled"})
	case errors.Is(err, errRebuildBusy):
		w.WriteHeader(http.StatusConflict)
		enc.Encode(indexResponse{Error: errRebuildBusy.Error()})
	default:
		slog.Error("indexing failed", slog.Any("error", err))
		w.WriteHeader(http.StatusInternalServerError)
		enc.Encode(indexResponse{Error: "indexing failed"})
	}
}

func (rt *Router) handleSearch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", mimeOpenSearch)
	io.WriteString(w, opdsSearch)
}

func (rt *Router) handleCatalog(w http.ResponseWriter, r *http.Request) {
	series, err := rt.index.Catalog()
	if err != nil {
		sendError(w, err)
		return
	}

	feed := newCatalogFeed(series, r.URL.Query().Get("search"))
	if len(series) == 0 {
		feed.Updated = time.Now()
	}
	sendFeed(w, feed)
}

func (rt *Router) handleSeries(w http.ResponseWriter, r *http.Request) {
	s, pubs, err := rt.index.Series(r.PathValue("id"))
	if err != nil {
		sendError(w, err)
		return
	}

	sendFeed(w, newSeriesFeed(s, pubs))
}

func (rt *Router) handlePublication(w http.ResponseWriter, r *http.Request) {
	p, err := rt.index.Publication(r.PathValue("id"))
	if err != nil {
		sendError(w, err)
		return
	}

	f, err := os.Open(rt.index.Path(p))
	if err != nil {
		sendError(w, err)
		return
	}
	defer f.Close()

	name := filepath.Base(p.Path)
	w.Header().Set("Content-Type", p.MimeType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{
		"filename": name,
	}))
	http.ServeContent(w, r, name, p.ModTime, f)
}

func (rt *Router) handleThumbnail(w http.ResponseWriter, r *http.Request) {
	data, typ, err := rt.index.Thumbnail(r.PathValue("id"))
	if err != nil {
		sendError(w, err)
		return
	}

	w.Header().Set("Content-Type", typ)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

func (rt *Router) handlePage(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.PathValue("num"))
	if err != nil {
		http.Error(w, "invalid page number", http.StatusBadRequest)
		return
	}

	p, err := rt.index.Publication(r.PathValue("id"))
	if err != nil {
		sendError(w, err)
		return
	}

	f, release, err := rt.cache.Acquire(rt.index.Path(p), p)
	if err != nil {
		sendError(w, err)
		return
	}
	defer release()

	if n < 0 || n >= f.Info().PageCount {
		http.NotFound(w, r)
		return
	}

	page, mimeType, err := f.Page(n)
	if err != nil {
		sendError(w, err)
		return
	}
	defer page.Close()

	w.Header().Set("Content-Type", mimeType)
	if _, err := io.Copy(w, page); err != nil {
		slog.Error("failed to stream page", slog.Any("error", err))
	}
}

func sendFeed(w http.ResponseWriter, feed opdsFeed) {
	data, err := xml.Marshal(feed)
	if err != nil {
		sendError(w, err)
		return
	}

	w.Header().Set("Content-Type", mimeAtom)
	w.Write(data)
}

func sendError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, os.ErrNotExist) {
		code = http.StatusNotFound
	} else {
		slog.Error("request failed", slog.Any("error", err))
	}
	http.Error(w, strings.ToLower(http.StatusText(code)), code)
}

type responseWriter struct {
	http.ResponseWriter
	status int
}

func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *responseWriter) WriteHeader(code int) {
	if w.status != 0 {
		// Ensure we don't write the header twice.
		return
	}
	if code >= 200 || code == 101 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *responseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		// Default to OK if no header specified yet.
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func httpLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := &responseWriter{ResponseWriter: w}
		defer func() {
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}

			level := statusLevel(ww.status)
			if ww.status == http.StatusServiceUnavailable && r.Context().Err() != nil {
				level = slog.LevelInfo
			}

			slog.LogAttrs(r.Context(), level, strconv.Itoa(ww.status),
				slog.String("url", scheme+"://"+r.Host+r.URL.RequestURI()),
				slog.String("method", r.Method),
				slog.String("ip", r.RemoteAddr),
				slog.Duration("elapsed", time.Since(start).Round(time.Millisecond)),
			)
		}()

		next.ServeHTTP(ww, r)

		// In case nothing is written, we assume that the request succeeded.
		if ww.status == 0 {
			ww.status = http.StatusOK
		}
	})
}

func statusLevel(code int) slog.Level {
	if code <= 0 {
		return slog.LevelWarn
	}
	if code >= 500 {
		return slog.LevelError
	}
	return slog.LevelInfo
}
