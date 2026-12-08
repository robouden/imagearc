package main

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/robouden/imagearc/internal/geocode"
	"github.com/robouden/imagearc/internal/imageio"
	"github.com/robouden/imagearc/internal/metadata"
	"github.com/robouden/imagearc/internal/pipeline"
	"github.com/robouden/imagearc/internal/store"
)

// photoFromMeta builds an index record, reverse-geocoding a "City, Country"
// location from GPS when the file has coordinates but no IPTC location text.
func photoFromMeta(path string, m metadata.Meta) store.Photo {
	loc := m.Location
	if loc == "" && m.Lat != nil && m.Lon != nil {
		loc = geocode.Lookup(*m.Lat, *m.Lon)
	}
	return store.Photo{
		Path: path, Caption: m.Caption, Keywords: strings.Join(m.Keywords, ", "),
		Byline: m.Byline, Location: loc, Date: m.Date, Lat: m.Lat, Lon: m.Lon,
		MTime: metadata.ModTime(path),
	}
}

const thumbMax = 320 // px, longest edge

// handleIndex walks a folder, reads IPTC/XMP metadata, and upserts into the
// library index, streaming progress over /api/stream.
func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if s.st == nil {
		http.Error(w, "library index unavailable", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Folder  string `json:"folder"`
		Recurse bool   `json:"recurse"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := metadata.CheckExifTool(); err != nil {
		http.Error(w, err.Error(), http.StatusFailedDependency)
		return
	}
	folder, err := absPath(req.Folder)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if _, err := pipeline.Walk(folder, req.Recurse); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !s.tryJob(w) {
		return
	}
	go func() {
		defer s.endJob()
		s.reindexSources([]store.Source{{Path: folder, Recurse: req.Recurse}}, s.bcast.publish)
	}()
	w.WriteHeader(http.StatusAccepted)
}

// handleRefresh re-indexes every remembered source folder, streaming progress.
func (s *server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if s.st == nil {
		http.Error(w, "library index unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := metadata.CheckExifTool(); err != nil {
		http.Error(w, err.Error(), http.StatusFailedDependency)
		return
	}
	srcs, err := s.st.Sources()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !s.tryJob(w) {
		return
	}
	go func() {
		defer s.endJob()
		s.reindexSources(srcs, s.bcast.publish)
	}()
	w.WriteHeader(http.StatusAccepted)
}

// reindexSources incrementally indexes folders as one job: unchanged files
// (same mtime) are skipped, changed/new files are re-read, entries for deleted
// files are pruned, and each folder is recorded as a source. It emits exactly
// one "start" (total over all folders) and one "complete". emit may be nil.
func (s *server) reindexSources(srcs []store.Source, emit func(streamEvent)) {
	send := func(ev streamEvent) {
		if emit != nil {
			emit(ev)
		}
	}
	defer send(streamEvent{Status: "complete"})
	if s.st == nil {
		return
	}
	type job struct {
		src   store.Source
		files []string
	}
	var jobs []job
	total := 0
	for _, src := range srcs {
		files, err := pipeline.Walk(src.Path, src.Recurse)
		if err != nil {
			send(streamEvent{Path: src.Path, Status: "error", Error: err.Error()})
			continue
		}
		jobs = append(jobs, job{src, files})
		total += len(files)
	}
	send(streamEvent{Status: "start", Total: total})
	for _, j := range jobs {
		s.indexFiles(j.src, j.files, send)
	}
}

// indexFiles indexes one source folder's files and prunes deleted entries.
func (s *server) indexFiles(src store.Source, files []string, send func(streamEvent)) {
	present := make(map[string]bool, len(files))
	for _, f := range files {
		present[f] = true
		if mt := metadata.ModTime(f); mt != 0 && s.st.IsFresh(f, mt) {
			send(streamEvent{Path: f, Status: "skipped"})
			continue
		}
		m, err := metadata.Read(f)
		if err != nil {
			send(streamEvent{Path: f, Status: "error", Error: err.Error()})
			continue
		}
		s.st.Upsert(photoFromMeta(f, m))
		send(streamEvent{Path: f, Status: "done", Caption: m.Caption})
	}
	if known, err := s.st.PathsUnder(src.Path, src.Recurse); err == nil {
		for _, p := range known {
			if !present[p] {
				s.st.Delete(p)
			}
		}
	}
	s.addSource(src.Path, src.Recurse)
}

// indexOne reads and upserts a single image (used by the live watcher).
func (s *server) indexOne(path string) {
	if s.st == nil || !pipeline.IsImage(path) {
		return
	}
	m, err := metadata.Read(path)
	if err != nil {
		return
	}
	s.st.Upsert(photoFromMeta(path, m))
}

// rescanSources incrementally re-indexes every remembered source (silent).
// Skipped when exiftool is unavailable.
func (s *server) rescanSources() {
	if s.st == nil || metadata.CheckExifTool() != nil {
		return
	}
	srcs, err := s.st.Sources()
	if err != nil {
		return
	}
	s.jobMu.Lock() // UI jobs started meanwhile get 409 instead of racing
	defer s.jobMu.Unlock()
	s.reindexSources(srcs, nil)
}

// handleSearch runs a full-text + filter query against the index.
func (s *server) handleSearch(w http.ResponseWriter, r *http.Request) {
	if s.st == nil {
		http.Error(w, "library index unavailable", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	photos, total, err := s.st.Search(store.Query{
		Text: q.Get("q"), Keyword: q.Get("keyword"),
		Location: q.Get("location"), Byline: q.Get("byline"),
		Limit: limit, Offset: offset,
	})
	if errors.Is(err, store.ErrBadQuery) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if photos == nil {
		photos = []store.Photo{}
	}
	json.NewEncoder(w).Encode(map[string]any{"photos": photos, "total": total})
}

// handleGeo returns all geotagged photos for the map view.
func (s *server) handleGeo(w http.ResponseWriter, r *http.Request) {
	if s.st == nil {
		http.Error(w, "library index unavailable", http.StatusServiceUnavailable)
		return
	}
	photos, err := s.st.Geo()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if photos == nil {
		photos = []store.Photo{}
	}
	json.NewEncoder(w).Encode(map[string]any{"photos": photos})
}

// handleStats returns dashboard aggregates.
func (s *server) handleStats(w http.ResponseWriter, r *http.Request) {
	if s.st == nil {
		http.Error(w, "library index unavailable", http.StatusServiceUnavailable)
		return
	}
	st, err := s.st.Stats()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(st)
}

// handleThumb serves a disk-cached, resized JPEG thumbnail for an image path.
func (s *server) handleThumb(w http.ResponseWriter, r *http.Request) {
	path, err := imagePath(r.URL.Query().Get("path"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cache := thumbCachePath(path)
	if !thumbFresh(cache, path) {
		if err := makeThumb(path, cache); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, cache)
}

// handleImage serves the full image; for RAW it serves the embedded preview,
// and formats browsers cannot show (TIFF) are converted to JPEG.
func (s *server) handleImage(w http.ResponseWriter, r *http.Request) {
	path, err := imagePath(r.URL.Query().Get("path"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if metadata.IsRAW(path) {
		if b, err := imageio.RawPreview(path); err == nil {
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(b)
			return
		}
	}
	if ext := strings.ToLower(filepath.Ext(path)); ext == ".tif" || ext == ".tiff" {
		if b, err := imageio.PreviewJPEG(path, 2560, 90); err == nil {
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(b)
			return
		}
	}
	http.ServeFile(w, r, path)
}

// --- thumbnail helpers ---

func thumbCachePath(src string) string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	sum := sha1.Sum([]byte(src))
	return filepath.Join(dir, "imagearc", "thumbs", hex.EncodeToString(sum[:])+".jpg")
}

// thumbFresh reports whether the cached thumb exists and is newer than the source.
func thumbFresh(cache, src string) bool {
	ci, err := os.Stat(cache)
	if err != nil {
		return false
	}
	si, err := os.Stat(src)
	if err != nil {
		return true // source gone; keep cached
	}
	return !ci.ModTime().Before(si.ModTime())
}

func makeThumb(src, cache string) error {
	b, err := imageio.PreviewJPEG(src, thumbMax, 82)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		return err
	}
	return os.WriteFile(cache, b, 0o644)
}
