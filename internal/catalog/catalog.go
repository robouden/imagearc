// Package catalog reads/writes a CSV catalog of captioned/tagged photos and
// supports simple substring search.
package catalog

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"strings"
)

// Row is one catalog entry.
type Row struct {
	Path     string
	Filename string
	Caption  string
	Keywords string // comma-separated
	Byline   string
	Location string
	Date     string
}

var header = []string{"path", "filename", "caption", "keywords", "byline", "location", "date"}

// Write writes rows to a CSV file at path, replacing any existing file. It
// writes a temporary file in the same folder and renames it to path. A rename
// replaces a symlink at path, not its target, so a link swapped in at path
// cannot make Write overwrite another file.
func Write(path string, rows []Row) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".catalog-*.csv")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	w := csv.NewWriter(f)
	if err = w.Write(header); err != nil {
		return err
	}
	for _, r := range rows {
		rec := []string{r.Path, r.Filename, r.Caption, r.Keywords, r.Byline, r.Location, r.Date}
		if err = w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush() // flush and close errors (e.g. disk full) must reach the caller
	if err = w.Error(); err != nil {
		return err
	}
	if err = f.Chmod(0o644); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Read parses a CSV catalog file back into Rows.
func Read(path string) ([]Row, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	records, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}
	rows := make([]Row, 0, len(records)-1)
	for _, rec := range records[1:] { // skip header
		if len(rec) < 7 {
			continue
		}
		rows = append(rows, Row{
			Path:     rec[0],
			Filename: rec[1],
			Caption:  rec[2],
			Keywords: rec[3],
			Byline:   rec[4],
			Location: rec[5],
			Date:     rec[6],
		})
	}
	return rows, nil
}

// Search returns rows whose caption or keywords contain query (case-insensitive substring match).
func Search(rows []Row, query string) []Row {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return rows
	}
	var out []Row
	for _, r := range rows {
		if strings.Contains(strings.ToLower(r.Caption), q) || strings.Contains(strings.ToLower(r.Keywords), q) {
			out = append(out, r)
		}
	}
	return out
}
