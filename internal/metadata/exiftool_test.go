package metadata

import (
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

// TestRAWClearExifTool runs the real exiftool (skipped if not installed): a
// field cleared in a RAW's sidecar must not fall back to the RAW's own value.
func TestRAWClearExifTool(t *testing.T) {
	if CheckExifTool() != nil {
		t.Skip("exiftool not installed")
	}
	dir := t.TempDir()
	jpg := filepath.Join(dir, "a.jpg")
	f, _ := os.Create(jpg)
	jpeg.Encode(f, image.NewGray(image.Rect(0, 0, 8, 8)), nil)
	f.Close()
	if err := Write(jpg, Meta{Caption: "embedded", Byline: "Cam"}); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(dir, "a.dng") // IsRAW goes by extension
	os.Rename(jpg, raw)

	if err := Write(raw, Meta{Caption: "new"}); err != nil {
		t.Fatal(err)
	}
	m, err := Read(raw)
	if err != nil || m.Caption != "new" || m.Byline != "Cam" {
		t.Fatalf("after write: %q %q %v", m.Caption, m.Byline, err)
	}
	if err := Replace(raw, Meta{}); err != nil { // the editor clears all fields
		t.Fatal(err)
	}
	if m, _ = Read(raw); m.Caption != "" || m.Byline != "" || len(m.Keywords) != 0 {
		t.Errorf("cleared fields came back: %q %q %v", m.Caption, m.Byline, m.Keywords)
	}
}
