// Package metadata wraps the exiftool CLI to read/write IPTC/XMP metadata,
// using Lightroom-style .xmp sidecars for RAW files.
package metadata

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Meta holds the metadata fields ImageArc manages.
type Meta struct {
	Caption  string
	Keywords []string
	Byline   string
	Location string
	Headline string
	Date     string
	Lat      *float64       // GPS latitude (decimal), nil if absent
	Lon      *float64       // GPS longitude (decimal), nil if absent
	Raw      map[string]any // extra/raw exiftool fields, populated on Read

	// AITagger names who wrote AITags, e.g. "ollama/llava"; empty if ImageArc
	// never tagged the file. Write stores AITagger and AITags only when
	// AITagger is set. They live in the private XMP-imagearc namespace, so
	// other apps do not show them as keywords.
	AITagger string
	AITags   []string // the keywords ImageArc added, so a re-tag can replace them
}

// rawExtensions lists file extensions that require an .xmp sidecar instead of
// in-file embedding, following Lightroom convention.
var rawExtensions = map[string]bool{
	".cr2": true, ".cr3": true, ".nef": true, ".arw": true, ".dng": true,
	".raf": true, ".orf": true, ".rw2": true, ".pef": true, ".srw": true,
	".raw": true, ".3fr": true, ".erf": true, ".kdc": true, ".mrw": true,
	".nrw": true, ".x3f": true,
}

// IsRAW reports whether path's extension requires a sidecar rather than in-file writes.
func IsRAW(path string) bool {
	return rawExtensions[strings.ToLower(filepath.Ext(path))]
}

// CheckExifTool verifies exiftool is on PATH, returning an install hint error if not.
func CheckExifTool() error {
	if _, err := exec.LookPath("exiftool"); err != nil {
		return fmt.Errorf(
			"exiftool not found on PATH.\nInstall it: Linux (apt install libimage-exiftool-perl), " +
				"macOS (brew install exiftool), Windows (https://exiftool.org, add to PATH)")
	}
	return nil
}

// SidecarPath returns the .xmp sidecar path used for RAW files.
func SidecarPath(path string) string { return path + ".xmp" }

// ModTime returns a change stamp for the index freshness check: the file's
// modification time (Unix seconds). For a RAW file with a sidecar it mixes in
// the sidecar's time, so a change to either file, or adding or removing the
// sidecar, changes the stamp. It returns 0 if path cannot be read.
func ModTime(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	mt := fi.ModTime().Unix()
	if IsRAW(path) {
		if si, err := os.Stat(SidecarPath(path)); err == nil {
			h := fnv.New64a()
			fmt.Fprintf(h, "%d/%d", fi.ModTime().UnixNano(), si.ModTime().UnixNano())
			mt = int64(h.Sum64()>>1) | 1 // positive and never 0
		}
	}
	return mt
}

// Read runs exiftool -j on path and parses IPTC/XMP fields into a Meta. For a
// RAW file with a sidecar, fields in the sidecar take precedence; date and GPS
// fall back to the RAW file itself.
func Read(path string) (Meta, error) {
	files := []string{path}
	if IsRAW(path) {
		if _, err := os.Stat(SidecarPath(path)); err == nil {
			files = append(files, SidecarPath(path))
		}
	}
	args := append([]string{"-j", "-n",
		"-DateTimeOriginal", "-Composite:GPSLatitude", "-Composite:GPSLongitude",
		"-IPTC:All", "-XMP:All"}, files...)
	cmd, err := exiftoolCmd(args...)
	if err != nil {
		return Meta{}, err
	}
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return Meta{}, fmt.Errorf("exiftool read failed: %w: %s", err, stderr.String())
	}
	var results []map[string]any
	if err := json.Unmarshal(out.Bytes(), &results); err != nil {
		return Meta{}, fmt.Errorf("parsing exiftool output: %w", err)
	}
	if len(results) == 0 {
		return Meta{}, fmt.Errorf("no exiftool result for %s", path)
	}
	m := fromMap(results[0])
	if len(results) > 1 {
		r := results[1]
		sc := fromMap(r)
		m.Raw = sc.Raw
		// A field that is in the sidecar wins, even when empty: the editor
		// clears a RAW field by writing an empty value to the sidecar, and
		// the value embedded in the RAW must not come back.
		pick := func(sv, mv string, keys ...string) string {
			if hasAny(r, keys...) {
				return sv
			}
			return mv
		}
		m.Caption = pick(sc.Caption, m.Caption, "Caption-Abstract", "Description")
		m.Byline = pick(sc.Byline, m.Byline, "By-line", "Creator")
		m.Location = pick(sc.Location, m.Location, "Sub-location", "Location")
		m.Headline = pick(sc.Headline, m.Headline, "Headline")
		m.Date = firstNonEmpty(sc.Date, m.Date)
		if hasAny(r, "Keywords", "Subject") {
			m.Keywords = sc.Keywords
		}
		if sc.AITagger != "" {
			m.AITagger, m.AITags = sc.AITagger, sc.AITags
		}
		if sc.Lat != nil && sc.Lon != nil {
			m.Lat, m.Lon = sc.Lat, sc.Lon
		}
	}
	return m, nil
}

// fromMap builds a Meta from one exiftool -j result object.
func fromMap(raw map[string]any) Meta {
	var m Meta
	m.Raw = raw
	m.Caption = firstString(raw, "Caption-Abstract", "Description")
	// IPTC Keywords and XMP Subject can differ when other apps wrote only one.
	m.Keywords = MergeKeywords(toStringSlice(raw["Keywords"]), toStringSlice(raw["Subject"]))
	m.Byline = firstString(raw, "By-line", "Creator")
	m.Location = firstString(raw, "Sub-location", "Location")
	m.Headline = firstString(raw, "Headline")
	m.AITagger = firstString(raw, "ImageArcTagger")
	m.AITags = toStringSlice(raw["ImageArcTags"])
	m.Date = normalizeDate(firstString(raw, "DateTimeOriginal", "DateCreated", "CreateDate"))
	if lat, ok := firstFloat(raw, "GPSLatitude"); ok {
		m.Lat = &lat
	}
	if lon, ok := firstFloat(raw, "GPSLongitude"); ok {
		m.Lon = &lon
	}
	return m
}

// MergeKeywords returns old followed by the keywords of add that old lacks.
// Matching ignores case; empty keywords are dropped.
func MergeKeywords(old, add []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, list := range [][]string{old, add} {
		for _, k := range list {
			k = strings.TrimSpace(k)
			if k == "" || seen[strings.ToLower(k)] {
				continue
			}
			seen[strings.ToLower(k)] = true
			out = append(out, k)
		}
	}
	return out
}

// RemoveKeywords returns list without the keywords in drop. Matching ignores case.
func RemoveKeywords(list, drop []string) []string {
	skip := map[string]bool{}
	for _, k := range drop {
		skip[strings.ToLower(strings.TrimSpace(k))] = true
	}
	var out []string
	for _, k := range list {
		if !skip[strings.ToLower(strings.TrimSpace(k))] {
			out = append(out, k)
		}
	}
	return out
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// firstFloat returns the first key parseable as a float64.
func firstFloat(m map[string]any, keys ...string) (float64, bool) {
	switch v := firstVal(m, keys...).(type) {
	case float64:
		return v, true
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

// normalizeDate converts exiftool's "YYYY:MM:DD HH:MM:SS" to ISO "YYYY-MM-DD HH:MM:SS"
// (date portion), which sorts lexically and is friendlier to display.
func normalizeDate(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 10 && s[4] == ':' && s[7] == ':' {
		return s[0:4] + "-" + s[5:7] + "-" + s[8:]
	}
	return s
}

func firstVal(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v
		}
	}
	return nil
}

// firstString returns the first of keys in m as text. A list (exiftool
// returns XMP dc:creator as an array when it has more than one name) is
// joined with ", ".
func firstString(m map[string]any, keys ...string) string {
	v := firstVal(m, keys...)
	if _, ok := v.([]any); ok {
		return strings.Join(toStringSlice(v), ", ")
	}
	s, _ := asString(v)
	return s
}

// hasAny reports whether any of keys is in m, even with an empty value.
func hasAny(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

// asString converts an exiftool JSON value to text. exiftool emits values that
// look numeric (a caption "1984", a keyword "2024") as JSON numbers.
func asString(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(t), true
	}
	return "", false
}

func toStringSlice(v any) []string {
	switch t := v.(type) {
	case nil:
		return nil
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			if s, ok := asString(e); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		if s, ok := asString(t); ok && s != "" {
			return []string{s}
		}
		return nil
	}
}

// buildWriteArgs constructs the exiftool argument list for writing m to targetPath.
// Factored out from Write so it can be unit-tested without exiftool installed.
// targetPath is the file exiftool should be invoked against (sidecar .xmp for RAW,
// the original file otherwise). An .xmp target gets only XMP tags. With clear
// set, empty Caption, Keywords, Byline and Location delete the existing values.
func buildWriteArgs(targetPath string, m Meta, overwriteOriginal, clear bool) []string {
	iptc := !strings.EqualFold(filepath.Ext(targetPath), ".xmp")
	args := []string{}
	if iptc {
		// Store IPTC text as UTF-8; the default (Latin) turns other scripts into "?".
		args = append(args, "-IPTC:CodedCharacterSet=UTF8")
	}
	set := func(iptcTag, xmpTag, val string) {
		if val == "" && !clear {
			return
		}
		if iptc && iptcTag != "" {
			args = append(args, "-IPTC:"+iptcTag+"="+val)
		}
		if xmpTag != "" {
			op := "="
			if val == "" && !iptc {
				// In a sidecar, store an empty value instead of deleting
				// the tag, so Read does not fall back to the RAW's value.
				op = "^="
			}
			args = append(args, "-"+xmpTag+op+val)
		}
	}
	set("Caption-Abstract", "XMP-dc:Description", m.Caption)
	if len(m.Keywords) > 0 {
		for _, kw := range m.Keywords {
			set("Keywords", "XMP-dc:Subject", kw)
		}
	} else {
		set("Keywords", "XMP-dc:Subject", "")
	}
	set("By-line", "XMP-dc:Creator", m.Byline)
	set("Sub-location", "XMP-iptcCore:Location", m.Location)
	if m.Headline != "" {
		set("Headline", "XMP-photoshop:Headline", m.Headline)
	}
	if m.Date != "" {
		set("DateCreated", "", m.Date)
	}
	if m.AITagger != "" {
		args = append(args, "-XMP-imagearc:ImageArcTagger="+m.AITagger,
			"-XMP-imagearc:ImageArcDate="+time.Now().Format(time.RFC3339))
		if len(m.AITags) == 0 {
			args = append(args, "-XMP-imagearc:ImageArcTags=")
		}
		for _, t := range m.AITags {
			args = append(args, "-XMP-imagearc:ImageArcTags="+t)
		}
	}
	if overwriteOriginal {
		args = append(args, "-overwrite_original")
	}
	args = append(args, targetPath)
	return args
}

// Write persists m for path via exiftool. Empty fields leave existing values
// alone. RAW files get an .xmp sidecar written alongside them (<path>.xmp);
// JPEG/TIFF are edited in place.
func Write(path string, m Meta) error { return write(path, m, false) }

// Replace is like Write but empty Caption, Keywords, Byline and Location clear
// the stored values, as when a user empties a field in the editor.
func Replace(path string, m Meta) error { return write(path, m, true) }

func write(path string, m Meta, clear bool) error {
	if err := CheckExifTool(); err != nil {
		return err
	}
	if IsRAW(path) {
		sidecar := SidecarPath(path)
		// Create the sidecar from scratch if it doesn't exist yet.
		if _, err := os.Stat(sidecar); os.IsNotExist(err) {
			create, err := exiftoolCmd("-o", sidecar, path)
			if err != nil {
				return err
			}
			var stderr bytes.Buffer
			create.Stderr = &stderr
			if err := create.Run(); err != nil {
				return fmt.Errorf("creating xmp sidecar: %w: %s", err, stderr.String())
			}
		}
		return runExifTool(buildWriteArgs(sidecar, m, true, clear))
	}
	return runExifTool(buildWriteArgs(path, m, true, clear))
}

func runExifTool(args []string) error {
	cmd, err := exiftoolCmd(args...)
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("exiftool write failed: %w: %s", err, stderr.String())
	}
	return nil
}

// exiftoolConfig defines the private XMP-imagearc namespace. It holds which
// keywords ImageArc added, so a re-tag replaces them and keeps the user's own.
// Other apps ignore it; keywords for search stay in IPTC Keywords and XMP
// dc:subject.
const exiftoolConfig = `%Image::ExifTool::UserDefined = (
    'Image::ExifTool::XMP::Main' => {
        imagearc => { SubDirectory => { TagTable => 'Image::ExifTool::UserDefined::imagearc' } },
    },
);
%Image::ExifTool::UserDefined::imagearc = (
    GROUPS    => { 0 => 'XMP', 1 => 'XMP-imagearc', 2 => 'Image' },
    NAMESPACE => { 'imagearc' => 'https://github.com/robouden/imagearc/ns/1.0/' },
    WRITABLE  => 'string',
    tagger => { Name => 'ImageArcTagger' },
    date   => { Name => 'ImageArcDate' },
    tags   => { Name => 'ImageArcTags', List => 'Bag' },
);
1;
`

var (
	configOnce sync.Once
	configPath string
	configErr  error
)

// exiftoolCmd returns an exiftool command that knows the XMP-imagearc tags.
func exiftoolCmd(args ...string) (*exec.Cmd, error) {
	configOnce.Do(func() {
		dir, err := os.UserCacheDir()
		if err != nil {
			dir = os.TempDir()
		}
		dir = filepath.Join(dir, "imagearc")
		if configErr = os.MkdirAll(dir, 0o755); configErr != nil {
			return
		}
		configPath = filepath.Join(dir, "exiftool.config")
		if b, err := os.ReadFile(configPath); err == nil && string(b) == exiftoolConfig {
			return
		}
		configErr = os.WriteFile(configPath, []byte(exiftoolConfig), 0o644)
	})
	if configErr != nil {
		return nil, fmt.Errorf("writing exiftool config: %w", configErr)
	}
	return exec.Command("exiftool", append([]string{"-config", configPath}, args...)...), nil
}
