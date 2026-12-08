// Package captioner defines the AI captioning provider interface and implementations.
package captioner

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Request is a captioning request for a single image.
type Request struct {
	ImagePath string
	Prompt    string
	TagsOnly  bool // ask only for search tags, no caption
}

// Result is the caption and extracted keywords for an image.
type Result struct {
	Caption  string
	Keywords []string
}

// Captioner generates captions/keywords for images.
type Captioner interface {
	Caption(ctx context.Context, r Request) (Result, error)
	Name() string
}

// tagRules tells the model how to write tags that search well in ImageArc,
// XnView MP, Lightroom, digiKam and Shotwell: one concept per tag, so a search
// for "car" finds the photo.
const tagRules = "Cover the main objects and subjects, colours, the medium (photo, drawing, " +
	"painting, illustration, render, screenshot), the style, the setting and the mood. " +
	"One lowercase, singular English word per tag. Do not repeat a word."

// DefaultPrompt asks the model for a natural-language caption plus keywords.
const DefaultPrompt = "Describe this photograph in one or two natural, vivid sentences suitable " +
	"for a photo caption. Then on a new line write 'Keywords:' followed by a comma-separated list " +
	"of 10-20 keywords. " + tagRules

// TagsPrompt asks the model for search tags only.
const TagsPrompt = "List 10-20 tags that describe this image, for search. " + tagRules +
	" Reply with only the tags, comma-separated, on one line. No sentences, no numbering."

// MaxTagBytes is the IPTC Keywords length limit.
const MaxTagBytes = 64

// MaxTags caps the tags kept per image; models that ramble add noise.
const MaxTags = 25

// stopWords are dropped when a multi-word tag is split into words.
var stopWords = map[string]bool{
	"a": true, "an": true, "the": true, "of": true, "and": true, "or": true, "with": true,
	"in": true, "on": true, "at": true, "to": true, "for": true, "by": true, "from": true,
	"as": true, "is": true, "are": true, "its": true, "this": true, "that": true,
}

var bulletRE = regexp.MustCompile(`^(?:[-*•#]+\s*|\d+[.)]\s+)`)

// CleanTags normalizes model output for keyword search: one lowercase word
// per tag, no markdown or numbering, at most MaxTagBytes, no duplicates, at
// most MaxTags. Multi-word tags are split ("bald eagle" -> "bald", "eagle"),
// so a search for one word finds the photo in any app.
func CleanTags(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, t := range in {
		t = strings.ToLower(strings.TrimSpace(t))
		t = bulletRE.ReplaceAllString(t, "")
		t = strings.NewReplacer("*", " ", "`", " ", "\"", " ", "_", " ", "/", " ").Replace(t)
		words := strings.Fields(t)
		if len(words) > 4 { // a sentence slipped in
			continue
		}
		for _, w := range words {
			w = strings.TrimSuffix(strings.TrimSuffix(w, "'s"), "’s")
			w = strings.Trim(w, ".,:;!?'#()[]-")
			if w == "" || stopWords[w] {
				continue
			}
			for len(w) > MaxTagBytes {
				_, n := utf8.DecodeLastRuneInString(w)
				w = w[:len(w)-n]
			}
			if !seen[w] && len(out) < MaxTags {
				seen[w] = true
				out = append(out, w)
			}
		}
	}
	return out
}

// ParseTags turns a tags-only reply into clean tags. It skips any lead-in
// before a "Tags:" or "Keywords:" marker.
func ParseTags(text string) []string {
	lower := strings.ToLower(text)
	for _, m := range []string{"keywords:", "tags:"} {
		if i := strings.LastIndex(lower, m); i >= 0 {
			text = text[i+len(m):]
			break
		}
	}
	return CleanTags(strings.FieldsFunc(text, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n'
	}))
}
