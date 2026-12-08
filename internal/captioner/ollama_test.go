package captioner

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestParseOllamaText(t *testing.T) {
	text := "A red barn stands in a golden field at sunset.\nKeywords: barn, sunset, field, farm, golden light"
	res := ParseOllamaText(text)

	wantCaption := "A red barn stands in a golden field at sunset."
	if res.Caption != wantCaption {
		t.Errorf("Caption = %q, want %q", res.Caption, wantCaption)
	}
	wantKeywords := []string{"barn", "sunset", "field", "farm", "golden", "light"}
	if !reflect.DeepEqual(res.Keywords, wantKeywords) {
		t.Errorf("Keywords = %v, want %v", res.Keywords, wantKeywords)
	}
}

func TestParseOllamaTextNoKeywords(t *testing.T) {
	res := ParseOllamaText("Just a caption with no keyword marker.")
	if res.Caption != "Just a caption with no keyword marker." {
		t.Errorf("unexpected caption: %q", res.Caption)
	}
	if len(res.Keywords) != 0 {
		t.Errorf("expected no keywords, got %v", res.Keywords)
	}
}

func TestOllamaGenerateResponseJSON(t *testing.T) {
	sample := `{"model":"llava","response":"A misty mountain lake at dawn.\nKeywords: lake, mountains, mist, dawn","done":true}`
	var resp ollamaGenerateResponse
	if err := json.Unmarshal([]byte(sample), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	res := ParseOllamaText(resp.Response)
	if res.Caption != "A misty mountain lake at dawn." {
		t.Errorf("Caption = %q", res.Caption)
	}
	if len(res.Keywords) != 4 {
		t.Errorf("expected 4 keywords, got %v", res.Keywords)
	}
}

func TestParseOllamaTextMarkdown(t *testing.T) {
	res := ParseOllamaText("A dragon mandala.\n\n**Keywords:** Mandala, Dragon., **red**, 1. yellow, mandala")
	if res.Caption != "A dragon mandala." {
		t.Errorf("Caption = %q", res.Caption)
	}
	want := []string{"mandala", "dragon", "red", "yellow"}
	if !reflect.DeepEqual(res.Keywords, want) {
		t.Errorf("Keywords = %v, want %v", res.Keywords, want)
	}
}

func TestParseTags(t *testing.T) {
	cases := map[string][]string{
		"car, Red, keyboard, 2024.":                       {"car", "red", "keyboard", "2024"},
		"Here are the tags:\n- car\n- road\n- car":        {"car", "road"},
		"tags: dark; dragon; bald eagle; symbol of power": {"dark", "dragon", "bald", "eagle", "symbol", "power"},
		"car, this is a long sentence about the car":      {"car"},
		"close-up, black/white, (car)":                    {"close-up", "black", "white", "car"},
	}
	for in, want := range cases {
		if got := ParseTags(in); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseTags(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestCleanTagsLength(t *testing.T) {
	long := strings.Repeat("ą", 40) // 2 bytes each
	got := CleanTags([]string{long})
	if len(got) != 1 || len(got[0]) > MaxTagBytes || !utf8.ValidString(got[0]) {
		t.Errorf("got %q (%d bytes)", got, len(got[0]))
	}
}

func TestCleanTagsMax(t *testing.T) {
	var in []string
	for i := 0; i < 40; i++ {
		in = append(in, strings.Repeat("x", i+1))
	}
	if got := CleanTags(in); len(got) != MaxTags {
		t.Errorf("got %d tags, want %d", len(got), MaxTags)
	}
}
