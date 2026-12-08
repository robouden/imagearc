package store

import (
	"path/filepath"
	"testing"
)

func TestSearchOddInput(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Upsert(Photo{Path: "/a.jpg", Caption: "hello world"})
	for _, q := range []string{"hello\x00", `"`, "-", "NEAR(", "hello\x01world"} {
		if _, _, err := s.Search(Query{Text: q}); err != nil {
			t.Errorf("%q: %v", q, err)
		}
	}
	if !s.Has("/a.jpg") || s.Has("/b.jpg") {
		t.Error("Has wrong")
	}
}

func TestPathsUnder(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, p := range []string{"/p/a_b/1.jpg", "/p/a_b/sub/2.jpg", "/p/axb/3.jpg", "/p/A_B/4.jpg", "/p/a_b2/5.jpg"} {
		s.Upsert(Photo{Path: p})
	}
	got, _ := s.PathsUnder("/p/a_b", true)
	if len(got) != 2 {
		t.Errorf("recurse: %v", got)
	}
	got, _ = s.PathsUnder("/p/a_b", false)
	if len(got) != 1 || got[0] != "/p/a_b/1.jpg" {
		t.Errorf("no recurse: %v", got)
	}
	s.DeleteTree("/p/a_b")
	if s.Has("/p/a_b/sub/2.jpg") || !s.Has("/p/axb/3.jpg") || !s.Has("/p/a_b2/5.jpg") {
		t.Error("DeleteTree wrong")
	}
}

func TestPathsUnderUnicode(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	root := filepath.Join("/", "p", "café")
	for _, p := range []string{filepath.Join(root, "1.jpg"), filepath.Join(root, "sub", "2.jpg"), filepath.Join("/", "p", "cafe", "3.jpg")} {
		s.Upsert(Photo{Path: p})
	}
	if got, _ := s.PathsUnder(root, true); len(got) != 2 {
		t.Errorf("recurse: %v", got)
	}
	s.DeleteTree(root)
	if s.Has(filepath.Join(root, "1.jpg")) || !s.Has(filepath.Join("/", "p", "cafe", "3.jpg")) {
		t.Error("DeleteTree wrong for non-ASCII root")
	}
}

func TestSearchKeywordWholeTag(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Upsert(Photo{Path: "/1.jpg", Keywords: "car, red, road"})
	s.Upsert(Photo{Path: "/2.jpg", Keywords: "carpet, sports car"})
	s.Upsert(Photo{Path: "/3.jpg", Keywords: "Car"})
	s.Upsert(Photo{Path: "/4.jpg", Keywords: "a_b"})
	for q, want := range map[string]int{"car": 2, "CAR": 2, "car, red": 1, "sports car": 1, "carpet": 1, "ca": 0, "a%b": 0, "a_b": 1, "x_y": 0} {
		if _, n, err := s.Search(Query{Keyword: q}); err != nil || n != want {
			t.Errorf("%q: got %d (%v), want %d", q, n, err, want)
		}
	}
}
