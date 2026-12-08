package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/robouden/imagearc/internal/metadata"
	"github.com/robouden/imagearc/internal/pipeline"
)

// watcher live-indexes changes under the remembered source folders.
type watcher struct {
	s       *server
	fw      *fsnotify.Watcher
	mu      sync.Mutex
	pending map[string]*time.Timer
	roots   map[string]bool // configured source folder -> recurse
}

// startWatching sets up fsnotify watches for every source folder. It is a no-op
// without a store or exiftool.
func (s *server) startWatching() {
	if s.st == nil || metadata.CheckExifTool() != nil {
		return
	}
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return
	}
	wc := &watcher{s: s, fw: fw, pending: map[string]*time.Timer{}, roots: map[string]bool{}}
	srcs, _ := s.st.Sources()
	for _, src := range srcs {
		wc.setRoot(src.Path, src.Recurse)
	}
	s.wc = wc // sources added later are watched via server.addSource
	go wc.loop()
}

// setRoot adds or updates a source folder and its watches. When a source
// stops being recursive, the watches on its subfolders are removed.
func (wc *watcher) setRoot(root string, recurse bool) {
	wc.mu.Lock()
	wc.roots[root] = recurse
	wc.mu.Unlock()
	wc.addTree(root, recurse)
	if !recurse {
		for _, p := range wc.fw.WatchList() {
			if isUnder(p, root) && !wc.wantDir(p) {
				wc.fw.Remove(p)
			}
		}
	}
}

// addTree adds watches for dir (and all subdirectories when recurse is set).
func (wc *watcher) addTree(dir string, recurse bool) {
	if !recurse {
		wc.fw.Add(dir)
		return
	}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			wc.fw.Add(p)
		}
		return nil
	})
}

// isUnder reports whether path lies strictly beneath dir. It uses the native
// path separator, so it also works on Windows.
func isUnder(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// wantDir reports whether files in dir belong to a source: dir is a source
// folder, or lies under a recursive one.
func (wc *watcher) wantDir(dir string) bool {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	for root, rec := range wc.roots {
		if dir == root || (rec && isUnder(dir, root)) {
			return true
		}
	}
	return false
}

func (wc *watcher) loop() {
	for {
		select {
		case ev, ok := <-wc.fw.Events:
			if !ok {
				return
			}
			wc.handle(ev)
		case _, ok := <-wc.fw.Errors:
			if !ok {
				return
			}
		}
	}
}

// inRecursiveRoot reports whether dir lies under a source watched recursively.
func (wc *watcher) inRecursiveRoot(dir string) bool {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	for root, rec := range wc.roots {
		if rec && isUnder(dir, root) {
			return true
		}
	}
	return false
}

func (wc *watcher) handle(ev fsnotify.Event) {
	// Ignore events from folders no source covers any more, e.g. subfolders
	// of a source that stopped being recursive. Events for a source folder
	// itself (its removal) still count.
	if !wc.wantDir(filepath.Dir(ev.Name)) && !wc.wantDir(ev.Name) {
		return
	}
	// A RAW file's metadata lives in its <file>.xmp sidecar: any change to the
	// sidecar (including its removal) means re-reading the RAW file.
	if strings.EqualFold(filepath.Ext(ev.Name), ".xmp") {
		if raw := ev.Name[:len(ev.Name)-4]; metadata.IsRAW(raw) {
			wc.debounce(raw)
		}
		return
	}
	if ev.Op&fsnotify.Create != 0 {
		if fi, err := os.Stat(ev.Name); err == nil && fi.IsDir() {
			if wc.inRecursiveRoot(ev.Name) {
				wc.addTree(ev.Name, true) // new subdirectory
				// A folder moved in arrives with files that raise no events.
				if files, err := pipeline.Walk(ev.Name, true); err == nil {
					for _, f := range files {
						wc.debounce(f)
					}
				}
			}
			return
		}
	}
	if ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
		wc.s.st.DeleteTree(ev.Name) // a file, or a whole folder
		return
	}
	if ev.Op&(fsnotify.Create|fsnotify.Write) != 0 {
		wc.debounce(ev.Name)
	}
}

// debounce coalesces rapid writes to a file into a single re-index after quiet.
func (wc *watcher) debounce(path string) {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	if t, ok := wc.pending[path]; ok {
		t.Stop()
	}
	wc.pending[path] = time.AfterFunc(1500*time.Millisecond, func() {
		wc.mu.Lock()
		delete(wc.pending, path)
		wc.mu.Unlock()
		wc.s.indexOne(path)
	})
}
