package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestImagePath(t *testing.T) {
	if _, err := imagePath("/etc/passwd"); err == nil {
		t.Error("non-image path accepted")
	}
	if _, err := imagePath(""); err == nil {
		t.Error("empty path accepted")
	}
	dir := t.TempDir()
	img := filepath.Join(dir, "a.JPG")
	os.WriteFile(img, []byte("x"), 0o644)
	if p, err := imagePath(filepath.Join(dir, "sub", "..", "a.JPG")); err != nil || p != img {
		t.Errorf("got %q, %v", p, err)
	}
	if _, err := imagePath(filepath.Join(dir, "missing.jpg")); err == nil {
		t.Error("missing file accepted")
	}
	leak := filepath.Join(dir, "leak.jpg")
	os.Symlink("/etc/passwd", leak)
	if _, err := imagePath(leak); err == nil {
		t.Error("symlink to non-image accepted")
	}
	os.Mkdir(filepath.Join(dir, "d.jpg"), 0o755)
	if _, err := imagePath(filepath.Join(dir, "d.jpg")); err == nil {
		t.Error("directory accepted")
	}
	link := filepath.Join(dir, "b.jpg")
	os.Symlink(img, link)
	if _, err := imagePath(link); err != nil {
		t.Errorf("symlink to image refused: %v", err)
	}
}

func TestCatalogOutput(t *testing.T) {
	dir := t.TempDir()
	if p, err := catalogOutput(dir, ""); err != nil || p != filepath.Join(dir, "catalog.csv") {
		t.Errorf("default: %q, %v", p, err)
	}
	if _, err := catalogOutput(dir, "/etc/passwd"); err == nil {
		t.Error("non-csv accepted")
	}
	link := filepath.Join(dir, "l.csv")
	os.Symlink("/etc/hosts", link)
	if _, err := catalogOutput(dir, link); err == nil {
		t.Error("symlink accepted")
	}
}

func TestGuard(t *testing.T) {
	s := &server{loopback: true}
	h := s.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	cases := []struct {
		host, method, origin, site string
		want                       int
	}{
		{"localhost:8733", "GET", "", "", 200},
		{"127.0.0.1:8733", "POST", "http://127.0.0.1:8733", "same-origin", 200},
		{"evil.example:8733", "GET", "", "", 403},
		{"localhost:8733", "POST", "http://evil.example", "", 403},
		{"localhost:8733", "GET", "", "cross-site", 403},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, "/api/metadata", nil)
		r.Host = c.host
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%+v: got %d", c, w.Code)
		}
	}
}

func TestBroadcasterNoDrop(t *testing.T) {
	b := newBroadcaster()
	ch := b.subscribe()
	done := make(chan int)
	go func() {
		n := 0
		for range ch {
			n++
		}
		done <- n
	}()
	for i := 0; i < subBuffer*3; i++ {
		b.publish(streamEvent{Status: "done"})
	}
	b.unsubscribe(ch)
	if n := <-done; n != subBuffer*3 {
		t.Errorf("got %d events, want %d", n, subBuffer*3)
	}
}

func TestStreamOpensImmediately(t *testing.T) {
	s := &server{bcast: newBroadcaster()}
	ts := httptest.NewServer(http.HandlerFunc(s.handleStream))
	defer ts.Close()
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(ts.URL) // headers must arrive before any event is published
	if err != nil {
		t.Fatal(err)
	}
	// The subscriber must exist once the client sees the headers: the UI
	// starts a job on onopen, and the job's first events must not be lost.
	s.bcast.mu.Lock()
	n := len(s.bcast.subs)
	s.bcast.mu.Unlock()
	resp.Body.Close()
	if n != 1 {
		t.Errorf("%d subscribers when headers arrived, want 1", n)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content-type %q", ct)
	}
}

func TestIsUnder(t *testing.T) {
	root := filepath.Join("p", "photos")
	for path, want := range map[string]bool{
		filepath.Join(root, "new"):     true,
		filepath.Join(root, "a", "b"):  true,
		root:                           false,
		filepath.Join("p", "photos2"):  false,
		filepath.Join("p", "other"):    false,
		filepath.Join(root, "..", "x"): false,
	} {
		if got := isUnder(path, root); got != want {
			t.Errorf("isUnder(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestWatcherNonRecursive(t *testing.T) {
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		t.Skip(err)
	}
	defer fw.Close()
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	os.Mkdir(sub, 0o755)
	wc := &watcher{fw: fw, pending: map[string]*time.Timer{}, roots: map[string]bool{}}
	wc.setRoot(root, true)
	if !wc.wantDir(sub) || len(fw.WatchList()) != 2 {
		t.Fatalf("recursive: want %v, watches %v", wc.wantDir(sub), fw.WatchList())
	}
	wc.setRoot(root, false) // the source stops being recursive
	if wc.wantDir(sub) || !wc.wantDir(root) {
		t.Error("subfolder still wanted")
	}
	if w := fw.WatchList(); len(w) != 1 || w[0] != root {
		t.Errorf("watches %v, want only %s", w, root)
	}
}
