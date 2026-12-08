package metadata

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsRAW(t *testing.T) {
	cases := map[string]bool{
		"IMG_1234.CR2": true,
		"photo.nef":    true,
		"photo.dng":    true,
		"photo.jpg":    false,
		"photo.JPEG":   false,
		"photo.tiff":   false,
	}
	for path, want := range cases {
		if got := IsRAW(path); got != want {
			t.Errorf("IsRAW(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestBuildWriteArgsJPEG(t *testing.T) {
	m := Meta{
		Caption:  "a red barn at sunset",
		Keywords: []string{"barn", "sunset"},
		Byline:   "Jane Doe",
		Location: "Iowa",
		Headline: "Barn Story",
		Date:     "2024:05:01",
	}
	args := buildWriteArgs("/photos/img1.jpg", m, true, false)
	joined := strings.Join(args, " ")

	wantSubstrings := []string{
		"-IPTC:Caption-Abstract=a red barn at sunset",
		"-XMP-dc:Description=a red barn at sunset",
		"-IPTC:Keywords=barn",
		"-XMP-dc:Subject=barn",
		"-IPTC:Keywords=sunset",
		"-XMP-dc:Subject=sunset",
		"-IPTC:By-line=Jane Doe",
		"-XMP-dc:Creator=Jane Doe",
		"-IPTC:Sub-location=Iowa",
		"-XMP-iptcCore:Location=Iowa",
		"-IPTC:Headline=Barn Story",
		"-IPTC:DateCreated=2024:05:01",
		"-overwrite_original",
	}
	for _, want := range wantSubstrings {
		if !strings.Contains(joined, want) {
			t.Errorf("expected args to contain %q, got: %v", want, args)
		}
	}
	if args[len(args)-1] != "/photos/img1.jpg" {
		t.Errorf("expected target path as last arg, got %v", args)
	}
}

func TestBuildWriteArgsSidecarNoOverwrite(t *testing.T) {
	m := Meta{Caption: "test caption"}
	args := buildWriteArgs("/photos/img1.cr2.xmp", m, false, false)
	for _, a := range args {
		if a == "-overwrite_original" {
			t.Errorf("did not expect -overwrite_original when overwriteOriginal=false, got %v", args)
		}
	}
	if args[len(args)-1] != "/photos/img1.cr2.xmp" {
		t.Errorf("expected sidecar path as last arg, got %v", args)
	}
}

func TestBuildWriteArgsSidecarXMPOnly(t *testing.T) {
	args := buildWriteArgs("/p/a.cr2.xmp", Meta{Caption: "c", Keywords: []string{"k"}}, true, false)
	for _, a := range args {
		if strings.HasPrefix(a, "-IPTC:") {
			t.Errorf("IPTC arg for sidecar: %v", args)
		}
	}
}

func TestBuildWriteArgsClear(t *testing.T) {
	joined := strings.Join(buildWriteArgs("/p/a.jpg", Meta{}, true, true), " ")
	for _, want := range []string{"-IPTC:Caption-Abstract= ", "-XMP-dc:Subject= ", "-IPTC:By-line= ", "-XMP-iptcCore:Location= ", "-IPTC:CodedCharacterSet=UTF8"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if strings.Contains(strings.Join(buildWriteArgs("/p/a.jpg", Meta{}, true, false), " "), "Caption") {
		t.Error("non-clear write touched empty caption")
	}
}

func TestNumericValues(t *testing.T) {
	m := fromMap(map[string]any{"Caption-Abstract": float64(1984), "Keywords": []any{"cat", float64(2024)}})
	if m.Caption != "1984" || len(m.Keywords) != 2 || m.Keywords[1] != "2024" {
		t.Errorf("got %q %v", m.Caption, m.Keywords)
	}
}

func TestBuildWriteArgsSidecarClear(t *testing.T) {
	args := strings.Join(buildWriteArgs("/p/a.cr2.xmp", Meta{}, true, true), "\n")
	for _, want := range []string{"-XMP-dc:Description^=", "-XMP-dc:Subject^=", "-XMP-dc:Creator^=", "-XMP-iptcCore:Location^="} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q in %s", want, args)
		}
	}
}

func TestCreatorArray(t *testing.T) {
	m := fromMap(map[string]any{"Creator": []any{"Alice", "Bob"}, "Subject": []any{"", "car"}})
	if m.Byline != "Alice, Bob" {
		t.Errorf("byline %q", m.Byline)
	}
	if len(m.Keywords) != 1 || m.Keywords[0] != "car" {
		t.Errorf("keywords %v", m.Keywords)
	}
}

func TestModTimeSidecar(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "a.cr2")
	os.WriteFile(raw, nil, 0o644)
	plain := ModTime(raw)
	os.WriteFile(SidecarPath(raw), nil, 0o644)
	old := time.Now().Add(-time.Hour) // sidecar older than the RAW
	os.Chtimes(SidecarPath(raw), old, old)
	with := ModTime(raw)
	if with == plain || with == 0 {
		t.Errorf("adding an older sidecar did not change the stamp")
	}
	os.Remove(SidecarPath(raw))
	if ModTime(raw) != plain {
		t.Errorf("removing the sidecar did not restore the stamp")
	}
}

func TestMergeKeywords(t *testing.T) {
	got := MergeKeywords([]string{"Family", "car"}, []string{"CAR", "red", "", "family", "road"})
	want := []string{"Family", "car", "red", "road"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestFromMapKeywordsUnion(t *testing.T) {
	m := fromMap(map[string]any{"Keywords": []any{"car", "red"}, "Subject": []any{"Car", "xnview"}})
	if strings.Join(m.Keywords, ",") != "car,red,xnview" {
		t.Errorf("got %v", m.Keywords)
	}
}

func TestRemoveKeywords(t *testing.T) {
	got := RemoveKeywords([]string{"Family", "car", "red"}, []string{"CAR", "blue"})
	if strings.Join(got, ",") != "Family,red" {
		t.Errorf("got %v", got)
	}
}

func TestBuildWriteArgsAITags(t *testing.T) {
	args := strings.Join(buildWriteArgs("/p/a.jpg", Meta{Keywords: []string{"car"}, AITagger: "ollama/llava", AITags: []string{"car"}}, true, false), "\n")
	for _, want := range []string{"-XMP-imagearc:ImageArcTagger=ollama/llava", "-XMP-imagearc:ImageArcTags=car", "-XMP-imagearc:ImageArcDate="} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q in %s", want, args)
		}
	}
	// No tags of our own left: clear the old list.
	args = strings.Join(buildWriteArgs("/p/a.jpg", Meta{AITagger: "x"}, true, false), "\n")
	if !strings.Contains(args, "-XMP-imagearc:ImageArcTags=\n") {
		t.Errorf("list not cleared: %s", args)
	}
	// Not tagging (editor save): leave our fields alone.
	if args := strings.Join(buildWriteArgs("/p/a.jpg", Meta{Caption: "c"}, true, true), "\n"); strings.Contains(args, "imagearc") {
		t.Errorf("touched XMP-imagearc: %s", args)
	}
}

func TestFromMapAITags(t *testing.T) {
	m := fromMap(map[string]any{"ImageArcTagger": "ollama/llava", "ImageArcTags": []any{"car", "red"}})
	if m.AITagger != "ollama/llava" || strings.Join(m.AITags, ",") != "car,red" {
		t.Errorf("got %q %v", m.AITagger, m.AITags)
	}
}
