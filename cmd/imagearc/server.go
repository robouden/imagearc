package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/robouden/imagearc/internal/captioner"
	"github.com/robouden/imagearc/internal/catalog"
	"github.com/robouden/imagearc/internal/config"
	"github.com/robouden/imagearc/internal/metadata"
	"github.com/robouden/imagearc/internal/pipeline"
	"github.com/robouden/imagearc/internal/store"
	"github.com/robouden/imagearc/web"
)

// streamEvent is the JSON shape sent over /api/stream (SSE).
type streamEvent struct {
	Path    string `json:"path"`
	Status  string `json:"status"`
	Caption string `json:"caption,omitempty"`
	Error   string `json:"error,omitempty"`
	Total   int    `json:"total,omitempty"`
}

// broadcaster fans out batch progress events to any connected SSE clients.
type broadcaster struct {
	mu   sync.Mutex
	subs map[chan streamEvent]struct{}
}

func newBroadcaster() *broadcaster {
	return &broadcaster{subs: make(map[chan streamEvent]struct{})}
}

// subBuffer is each SSE client's queue. publish waits up to subTimeout for room;
// a client still full after that is disconnected (EventSource reconnects).
const (
	subBuffer  = 1024
	subTimeout = 2 * time.Second
)

func (b *broadcaster) subscribe() chan streamEvent {
	ch := make(chan streamEvent, subBuffer)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

func (b *broadcaster) unsubscribe(ch chan streamEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.subs[ch]; ok {
		delete(b.subs, ch)
		close(ch)
	}
}

// publish delivers ev to every subscriber without dropping it. A subscriber
// that stays full for subTimeout is disconnected instead.
func (b *broadcaster) publish(ev streamEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- ev:
			continue
		default:
		}
		t := time.NewTimer(subTimeout)
		select {
		case ch <- ev:
		case <-t.C:
			delete(b.subs, ch)
			close(ch)
		}
		t.Stop()
	}
}

type server struct {
	bcast    *broadcaster
	st       *store.Store
	wc       *watcher   // nil when live watching is off
	loopback bool       // bound to a loopback address only
	jobMu    sync.Mutex // one caption/index/refresh job at a time
}

// tryJob takes the job lock or answers 409 Conflict.
func (s *server) tryJob(w http.ResponseWriter) bool {
	if s.jobMu.TryLock() {
		return true
	}
	http.Error(w, "another caption or index job is running; wait for it to finish", http.StatusConflict)
	return false
}

func (s *server) endJob() { s.jobMu.Unlock() }

// addSource remembers a folder and starts watching it live.
func (s *server) addSource(path string, recurse bool) {
	if s.st == nil {
		return
	}
	s.st.AddSource(path, recurse)
	if s.wc != nil {
		s.wc.setRoot(path, recurse)
	}
}

// absPath returns path cleaned and made absolute.
func absPath(path string) (string, error) {
	if path == "" {
		return "", errors.New("missing path")
	}
	return filepath.Abs(path)
}

// imagePath validates a client-supplied file path: it must be an existing
// regular file with an image extension, also after symlinks are resolved (a
// link named leak.jpg can point at any file). This keeps the file-serving and
// metadata endpoints from reading or writing arbitrary files.
func imagePath(path string) (string, error) {
	p, err := absPath(path)
	if err != nil {
		return "", err
	}
	bad := fmt.Errorf("not an image file: %s", filepath.Base(p))
	if !pipeline.IsImage(p) {
		return "", bad
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", bad
	}
	if fi, err := os.Stat(real); err != nil || !fi.Mode().IsRegular() || !pipeline.IsImage(real) {
		return "", bad
	}
	return p, nil
}

// isLoopbackHost reports whether host (with or without port) names this machine.
func isLoopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// guard blocks cross-site requests (CSRF) and, when bound to loopback,
// requests for foreign host names (DNS rebinding).
func (s *server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.loopback && !isLoopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			switch r.Header.Get("Sec-Fetch-Site") {
			case "", "same-origin", "none":
			default:
				http.Error(w, "cross-site request refused", http.StatusForbidden)
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host && o != "https://"+r.Host {
					http.Error(w, "cross-origin request refused", http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func newServer() *server {
	s := &server{bcast: newBroadcaster()}
	if st, err := store.Open(store.DefaultPath()); err == nil {
		s.st = st
	} else {
		fmt.Fprintf(os.Stderr, "warning: library index unavailable: %v\n", err)
	}
	return s
}

func (s *server) routes(mux *http.ServeMux) {
	sub, err := fs.Sub(web.Assets, ".")
	if err != nil {
		panic(err)
	}
	mux.Handle("/", http.FileServer(http.FS(sub)))
	mux.HandleFunc("/api/caption", s.handleCaption)
	mux.HandleFunc("/api/stream", s.handleStream)
	mux.HandleFunc("/api/metadata", s.handleMetadata)
	mux.HandleFunc("/api/catalog", s.handleCatalog)
	mux.HandleFunc("/api/browse", s.handleBrowse)
	mux.HandleFunc("/api/models", s.handleModels)
	mux.HandleFunc("/api/index", s.handleIndex)
	mux.HandleFunc("/api/refresh", s.handleRefresh)
	mux.HandleFunc("/api/search", s.handleSearch)
	mux.HandleFunc("/api/geo", s.handleGeo)
	mux.HandleFunc("/api/stats", s.handleStats)
	mux.HandleFunc("/api/thumb", s.handleThumb)
	mux.HandleFunc("/api/image", s.handleImage)
}

type browseResponse struct {
	Path   string   `json:"path"`   // absolute, cleaned
	Parent string   `json:"parent"` // "" when at filesystem root
	Dirs   []string `json:"dirs"`   // subdirectory names, sorted
}

// handleBrowse lists subdirectories of a server-side path for the folder picker.
func (s *server) handleBrowse(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		if home, err := os.UserHomeDir(); err == nil {
			path = home
		} else {
			path = "/"
		}
	}
	path = filepath.Clean(path)
	entries, err := os.ReadDir(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	dirs := []string{}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			dirs = append(dirs, e.Name())
		}
	}
	sort.Strings(dirs)
	parent := filepath.Dir(path)
	if parent == path {
		parent = ""
	}
	json.NewEncoder(w).Encode(browseResponse{Path: path, Parent: parent, Dirs: dirs})
}

// knownModels lists suggested models for providers that have no live listing API.
var knownModels = map[string][]string{
	"anthropic":         {"claude-sonnet-5", "claude-opus-4-8", "claude-haiku-4-5-20251001"},
	"openai":            {"gpt-4o", "gpt-4o-mini", "gpt-4.1"},
	"gemini":            {"gemini-2.5-flash", "gemini-2.5-pro", "gemini-2.0-flash"},
	"openai-compatible": {},
}

// handleModels returns available models for a provider. For ollama it queries the
// local daemon's /api/tags; other providers return a curated suggestion list.
func (s *server) handleModels(w http.ResponseWriter, r *http.Request) {
	provider := r.URL.Query().Get("provider")
	if provider != "ollama" {
		json.NewEncoder(w).Encode(map[string]any{"models": knownModels[provider]})
		return
	}
	cfg, _ := config.Load()
	host := strings.TrimRight(cfg.OllamaHost, "/")
	if host == "" {
		host = "http://localhost:11434"
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(host + "/api/tags")
	if err != nil {
		http.Error(w, "cannot reach Ollama at "+host+" (is it running?)", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tags); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	models := []string{}
	for _, m := range tags.Models {
		models = append(models, m.Name)
	}
	json.NewEncoder(w).Encode(map[string]any{"models": models})
}

type captionRequest struct {
	Folder     string `json:"folder"`
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	Recurse    bool   `json:"recurse"`
	DryRun     bool   `json:"dryRun"`
	TagsOnly   bool   `json:"tagsOnly"`
	SkipTagged bool   `json:"skipTagged"`
}

func (s *server) handleCaption(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req captionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cfg, _ := config.Load()
	if req.Provider == "" {
		req.Provider = cfg.DefaultProvider
	}
	if req.Model == "" {
		req.Model = cfg.DefaultModel
	}

	folder, err := absPath(req.Folder)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.Folder = folder
	if !req.DryRun || req.SkipTagged {
		if err := metadata.CheckExifTool(); err != nil {
			http.Error(w, err.Error(), http.StatusFailedDependency)
			return
		}
	}

	cap, err := captioner.New(req.Provider, req.Model, cfg.OllamaHost, config.APIKey(req.Provider))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if !s.tryJob(w) {
		return
	}
	go func() {
		defer s.endJob()
		ctx := context.Background()
		s.addSource(req.Folder, req.Recurse) // remember for auto-refresh/watch
		if files, err := pipeline.Walk(req.Folder, req.Recurse); err == nil {
			s.bcast.publish(streamEvent{Status: "start", Total: len(files)})
		}
		o := captionOpts{Tagger: cap.Name() + "/" + req.Model, TagsOnly: req.TagsOnly, DryRun: req.DryRun, SkipTagged: req.SkipTagged}
		process := func(ctx context.Context, path string) (string, error) {
			out, err := captionOne(ctx, cap, path, o)
			if err == nil && !req.DryRun {
				// Re-read the file so the index gets the full record (caption +
				// existing EXIF date/GPS), not just the caption we just wrote.
				s.indexOne(path)
			}
			return out, err
		}
		workers := cfg.Workers
		if req.Provider == "ollama" && workers == 0 {
			workers = 1 // one local GPU serves the vision model serially; avoid timeouts
		}
		events, err := pipeline.Run(ctx, req.Folder, req.Recurse, workers, process)
		if err != nil {
			s.bcast.publish(streamEvent{Status: "error", Error: err.Error()})
			s.bcast.publish(streamEvent{Status: "complete"})
			return
		}
		for ev := range events {
			se := streamEvent{Path: ev.Path, Status: string(ev.Status), Caption: ev.Caption}
			if ev.Err != nil {
				se.Error = ev.Err.Error()
			}
			s.bcast.publish(se)
		}
		s.bcast.publish(streamEvent{Status: "complete"})
	}()

	w.WriteHeader(http.StatusAccepted)
}

func (s *server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// Subscribe before the headers go out: the client starts a job when
	// onopen fires, and the job's first events must find this subscriber.
	ch := s.bcast.subscribe()
	defer s.bcast.unsubscribe(ch)
	w.WriteHeader(http.StatusOK)
	flusher.Flush() // send headers now so the client's onopen fires before any job starts

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			data, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}

type metadataPayload struct {
	Path     string   `json:"path"`
	Caption  string   `json:"caption"`
	Keywords []string `json:"keywords"`
	Byline   string   `json:"byline"`
	Location string   `json:"location"`
}

func (s *server) handleMetadata(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		path, err := imagePath(r.URL.Query().Get("path"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		m, err := metadata.Read(path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(metadataPayload{
			Path: path, Caption: m.Caption, Keywords: m.Keywords, Byline: m.Byline, Location: m.Location,
		})
	case http.MethodPost:
		var p metadataPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		path, err := imagePath(p.Path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		m := metadata.Meta{Caption: p.Caption, Keywords: p.Keywords, Byline: p.Byline, Location: p.Location}
		if err := metadata.Replace(path, m); err != nil { // emptied fields are cleared
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if s.st != nil && s.st.Has(path) {
			s.indexOne(path) // keep search, dashboard and map current
		}
		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
	}
}

type catalogRequest struct {
	Folder  string `json:"folder"`
	Output  string `json:"output"`
	Recurse bool   `json:"recurse"`
}

func (s *server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req catalogRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	folder, err := absPath(req.Folder)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	out, err := catalogOutput(folder, req.Output)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.Output = out
	if err := metadata.CheckExifTool(); err != nil {
		http.Error(w, err.Error(), http.StatusFailedDependency)
		return
	}
	files, err := pipeline.Walk(folder, req.Recurse)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var rows []catalog.Row
	for _, f := range files {
		m, err := metadata.Read(f)
		if err != nil {
			continue
		}
		rows = append(rows, catalog.Row{
			Path: f, Filename: filepath.Base(f), Caption: m.Caption,
			Keywords: strings.Join(m.Keywords, ", "), Byline: m.Byline, Location: m.Location, Date: m.Date,
		})
	}
	if err := catalog.Write(req.Output, rows); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"rows": len(rows), "output": req.Output})
}

// catalogOutput resolves and validates the catalog file path. A relative path
// is placed in the source folder. Only .csv files are written, and an existing
// path must be a regular file (not a symlink, directory or device).
func catalogOutput(folder, output string) (string, error) {
	if output == "" {
		output = "catalog.csv"
	}
	if !strings.EqualFold(filepath.Ext(output), ".csv") {
		return "", errors.New("catalog output must be a .csv file")
	}
	if !filepath.IsAbs(output) {
		base := folder
		if fi, err := os.Stat(folder); err == nil && !fi.IsDir() {
			base = filepath.Dir(folder)
		}
		output = filepath.Join(base, output)
	}
	output = filepath.Clean(output)
	if fi, err := os.Lstat(output); err == nil && !fi.Mode().IsRegular() {
		return "", fmt.Errorf("refusing to overwrite non-regular file %s", output)
	}
	return output, nil
}
