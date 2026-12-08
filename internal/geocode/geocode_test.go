package geocode

import (
	"strings"
	"testing"
)

func TestLookupDateLine(t *testing.T) {
	// Suva, Fiji is at 178.4E; a point at 179.9W must not jump to a far city.
	if got := Lookup(-18.14, -179.9); !strings.Contains(got, "Fiji") {
		t.Errorf("got %q", got)
	}
}
