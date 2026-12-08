package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestImagePath(t *testing.T) {
	if _, err := imagePath("/etc/passwd"); err == nil {
		t.Error("non-image path accepted")
	}
	if _, err := imagePath(""); err == nil {
		t.Error("empty path accepted")
	}
	if p, err := imagePath("/x/../y/a.JPG"); err != nil || p != "/y/a.JPG" {
		t.Errorf("got %q, %v", p, err)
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
	resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content-type %q", ct)
	}
}
