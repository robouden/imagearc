package captioner

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/robouden/imagearc/internal/imageio"
	"github.com/robouden/imagearc/internal/metadata"
)

// OllamaProvider captions images via a local Ollama server's /api/generate endpoint
// using a vision-capable model (llava, qwen2.5vl, qwen3-vl, ...).
type OllamaProvider struct {
	Host   string // e.g. http://localhost:11434
	Model  string // e.g. llava, qwen2.5vl, qwen3-vl
	Client *http.Client
}

// NewOllamaProvider builds a provider with sane defaults.
func NewOllamaProvider(host, model string) *OllamaProvider {
	if host == "" {
		host = "http://localhost:11434"
	}
	if model == "" {
		model = "llava"
	}
	return &OllamaProvider{
		Host:   host,
		Model:  model,
		Client: &http.Client{Timeout: 10 * time.Minute}, // first model load + inference can be slow
	}
}

func (p *OllamaProvider) Name() string { return "ollama" }

type ollamaGenerateRequest struct {
	Model     string         `json:"model"`
	Prompt    string         `json:"prompt"`
	Images    []string       `json:"images"`
	Stream    bool           `json:"stream"`
	KeepAlive string         `json:"keep_alive"` // keep model resident between batch images
	Options   map[string]any `json:"options,omitempty"`
}

type ollamaGenerateResponse struct {
	Response   string `json:"response"`
	Done       bool   `json:"done"`
	DoneReason string `json:"done_reason"` // "length" when num_predict cut it off
}

// Token limits. Some models (llava) do not stop listing tags; without a limit
// one image can run for many minutes.
const (
	captionMaxTokens = 500
	tagsMaxTokens    = 200
)

// Caption sends the image (base64-encoded) and prompt to Ollama and parses the
// response into a Caption and Keywords list.
func (p *OllamaProvider) Caption(ctx context.Context, r Request) (Result, error) {
	var res Result

	data, err := loadImage(r.ImagePath)
	if err != nil {
		return res, err
	}
	encoded := base64.StdEncoding.EncodeToString(data)

	prompt := r.Prompt
	if prompt == "" {
		prompt = DefaultPrompt
		if r.TagsOnly {
			prompt = TagsPrompt
		}
	}

	maxTokens := captionMaxTokens
	if r.TagsOnly {
		maxTokens = tagsMaxTokens
	}
	reqBody := ollamaGenerateRequest{
		Model:     p.Model,
		Prompt:    prompt,
		Images:    []string{encoded},
		Stream:    false,
		KeepAlive: "15m",
		Options:   map[string]any{"num_predict": maxTokens},
	}
	buf, err := json.Marshal(reqBody)
	if err != nil {
		return res, err
	}

	url := strings.TrimRight(p.Host, "/") + "/api/generate"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return res, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := p.Client.Do(httpReq)
	if err != nil {
		return res, fmt.Errorf("connecting to Ollama at %s: %w\nis Ollama running? try `ollama serve` and `ollama pull %s`", p.Host, err, p.Model)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return res, fmt.Errorf("reading Ollama response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return res, fmt.Errorf("Ollama returned %d: %s\nis the model pulled? try `ollama pull %s`", resp.StatusCode, string(body), p.Model)
	}

	var genResp ollamaGenerateResponse
	if err := json.Unmarshal(body, &genResp); err != nil {
		return res, fmt.Errorf("parsing Ollama response: %w", err)
	}

	text := genResp.Response
	if genResp.DoneReason == "length" {
		// Cut off mid-list: drop the last, maybe partial, tag.
		if i := strings.LastIndexAny(text, ",\n"); i > 0 {
			text = text[:i]
		}
	}
	if r.TagsOnly {
		return Result{Keywords: ParseTags(text)}, nil
	}
	return ParseOllamaText(text), nil
}

// maxImageEdge caps the longest edge sent to vision models. They downscale
// internally anyway; sending full-size RAWs as base64 wastes memory and time.
const maxImageEdge = 1568

// loadImage returns a downscaled JPEG of the image. RAW files use their
// embedded preview. If decoding fails, a non-RAW file is sent as-is.
func loadImage(path string) ([]byte, error) {
	b, err := imageio.PreviewJPEG(path, maxImageEdge, 90)
	if err == nil {
		return b, nil
	}
	if metadata.IsRAW(path) {
		return nil, fmt.Errorf("reading image: %w", err)
	}
	b, rerr := os.ReadFile(path)
	if rerr != nil {
		return nil, fmt.Errorf("reading image: %w", rerr)
	}
	return b, nil
}

// ParseOllamaText splits a model's free-text response into Caption and Keywords,
// looking for a "Keywords:" marker line (case-insensitive).
func ParseOllamaText(text string) Result {
	text = strings.TrimSpace(text)
	lower := strings.ToLower(text)
	idx := strings.Index(lower, "keywords:")
	if idx == -1 {
		return Result{Caption: text}
	}
	caption := strings.TrimRight(text[:idx], " \t\r\n*#")
	return Result{Caption: caption, Keywords: ParseTags(text[idx:])}
}
