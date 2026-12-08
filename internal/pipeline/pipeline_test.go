package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestRunSkip(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.jpg", "b.jpg", "c.jpg"} {
		os.WriteFile(filepath.Join(dir, n), nil, 0o644)
	}
	events, err := Run(context.Background(), dir, false, 1, func(_ context.Context, p string) (string, error) {
		switch filepath.Base(p) {
		case "a.jpg":
			return "", Skip("already tagged")
		case "b.jpg":
			return "", fmt.Errorf("boom")
		}
		return "ok", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Status{}
	for ev := range events {
		if ev.Status == StatusSkipped && ev.Err.Error() != "already tagged" {
			t.Errorf("reason = %q", ev.Err)
		}
		if ev.Status != StatusStarted {
			got[filepath.Base(ev.Path)] = ev.Status
		}
	}
	if got["a.jpg"] != StatusSkipped || got["b.jpg"] != StatusError || got["c.jpg"] != StatusDone {
		t.Errorf("got %v", got)
	}
}
