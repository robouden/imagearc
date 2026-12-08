package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/robouden/imagearc/internal/captioner"
	"github.com/robouden/imagearc/internal/config"
	"github.com/robouden/imagearc/internal/metadata"
	"github.com/robouden/imagearc/internal/pipeline"
	"github.com/robouden/imagearc/internal/template"
)

func newCaptionCmd() *cobra.Command {
	var (
		provider     string
		model        string
		recurse      bool
		templatePath string
		workers      int
		dryRun       bool
		ollamaHost   string
		tagsOnly     bool
		skipTagged   bool
	)

	cmd := &cobra.Command{
		Use:   "caption <dir|file>",
		Short: "Caption photos with AI and write IPTC/XMP metadata",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root := args[0]
			cfg, _ := config.Load()
			if provider == "" {
				provider = cfg.DefaultProvider
			}
			if model == "" {
				model = cfg.DefaultModel
			}
			if ollamaHost == "" {
				ollamaHost = cfg.OllamaHost
			}
			if workers == 0 {
				workers = cfg.Workers
			}
			if provider == "ollama" && workers == 0 {
				workers = 1 // one local GPU serves the vision model serially; avoid timeouts
			}

			if !dryRun || skipTagged {
				if err := metadata.CheckExifTool(); err != nil {
					return err
				}
			}

			var tmpl *template.Template
			if templatePath != "" {
				t, err := template.Load(templatePath)
				if err != nil {
					return fmt.Errorf("loading template: %w", err)
				}
				tmpl = t
			}

			cap, err := captioner.New(provider, model, ollamaHost, config.APIKey(provider))
			if err != nil {
				return err
			}
			fmt.Printf("provider=%s model=%s dry-run=%v tags-only=%v skip-tagged=%v\n", cap.Name(), model, dryRun, tagsOnly, skipTagged)

			ctx := context.Background()
			o := captionOpts{Tagger: cap.Name() + "/" + model, TagsOnly: tagsOnly, DryRun: dryRun, SkipTagged: skipTagged, Tmpl: tmpl}
			process := func(ctx context.Context, path string) (string, error) {
				return captionOne(ctx, cap, path, o)
			}

			files, err := pipeline.Walk(root, recurse)
			if err != nil {
				return err
			}
			total := len(files)
			width := len(strconv.Itoa(total))
			fmt.Printf("found %d image(s)\n", total)

			events, err := pipeline.Run(ctx, root, recurse, workers, process)
			if err != nil {
				return err
			}
			var errs, done int
			// prog returns a "[  cur/total  42%]" progress prefix.
			prog := func(cur int) string {
				pct := 0
				if total > 0 {
					pct = cur * 100 / total
				}
				return fmt.Sprintf("[%*d/%d %3d%%]", width, cur, total, pct)
			}
			for ev := range events {
				switch ev.Status {
				case pipeline.StatusStarted:
					fmt.Printf("%s started %s\n", prog(done+1), ev.Path)
				case pipeline.StatusDone:
					done++
					p := prog(done)
					lines := strings.Split(ev.Caption, "\n")
					fmt.Printf("%s done    %s -> %s\n", p, ev.Path, lines[0])
					for _, l := range lines[1:] {
						fmt.Printf("%*s %s\n", len(p)+7, "", l)
					}
				case pipeline.StatusError:
					errs++
					done++
					fmt.Printf("%s error   %s: %v\n", prog(done), ev.Path, ev.Err)
				case pipeline.StatusSkipped:
					done++
					why := ""
					if ev.Err != nil {
						why = ": " + ev.Err.Error()
					}
					fmt.Printf("%s skipped %s%s\n", prog(done), ev.Path, why)
				}
			}
			if errs > 0 {
				return fmt.Errorf("%d file(s) failed", errs)
			}
			return nil
		},
	}

	// Empty defaults so config.json's defaultProvider/defaultModel apply.
	cmd.Flags().StringVar(&provider, "provider", "", "captioning provider: ollama, anthropic, openai, gemini, openai-compatible (default from config, else ollama)")
	cmd.Flags().StringVar(&model, "model", "", "model name, e.g. llava, qwen2.5vl, qwen3-vl (default from config, else llava)")
	cmd.Flags().BoolVar(&recurse, "recurse", false, "recurse into subdirectories")
	cmd.Flags().StringVar(&templatePath, "template", "", "path to a client template JSON file")
	cmd.Flags().IntVar(&workers, "workers", 0, "number of parallel workers (default NumCPU)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "caption without writing metadata")
	cmd.Flags().BoolVar(&tagsOnly, "tags-only", false, "write only search tags (keywords), no caption")
	cmd.Flags().BoolVar(&skipTagged, "skip-tagged", false, "skip files ImageArc already tagged (default: re-tag them)")
	cmd.Flags().StringVar(&ollamaHost, "ollama-host", "", "Ollama server URL (default http://localhost:11434)")

	return cmd
}

// captionOpts controls captionOne.
type captionOpts struct {
	Tagger     string // provider/model, stored with the tags ImageArc adds
	TagsOnly   bool   // write only tags, no caption
	DryRun     bool   // write nothing
	SkipTagged bool   // skip files ImageArc already tagged
	Tmpl       *template.Template
}

// captionOne captions one image and writes its metadata. A re-tag replaces
// the tags ImageArc added last time and keeps all other keywords, so tags set
// in other apps stay. It returns the caption and a "tags: ..." line, for
// progress output.
func captionOne(ctx context.Context, cap captioner.Captioner, path string, o captionOpts) (string, error) {
	var old metadata.Meta
	if !o.DryRun || o.SkipTagged {
		var err error
		if old, err = metadata.Read(path); err != nil {
			return "", fmt.Errorf("reading existing keywords: %w", err)
		}
		if o.SkipTagged && old.AITagger != "" {
			return "", pipeline.Skip("already tagged by " + old.AITagger)
		}
	}
	res, err := cap.Caption(ctx, captioner.Request{ImagePath: path, TagsOnly: o.TagsOnly})
	if err != nil {
		return "", err
	}
	if o.TagsOnly && len(res.Keywords) == 0 {
		return "", errors.New("model returned no tags")
	}
	m := metadata.Meta{Caption: res.Caption, Keywords: res.Keywords}
	if o.Tmpl != nil {
		c, kw, byline, loc := o.Tmpl.Apply(res.Caption, res.Keywords)
		m.Caption, m.Keywords, m.Byline, m.Location = c, kw, byline, loc
	}
	if !o.DryRun {
		user := metadata.RemoveKeywords(old.Keywords, old.AITags)
		m.Keywords = metadata.MergeKeywords(user, m.Keywords)
		if len(res.Keywords) > 0 {
			m.AITagger = o.Tagger
			m.AITags = metadata.RemoveKeywords(res.Keywords, user) // only what we added
		}
		if err := metadata.Write(path, m); err != nil {
			return "", err
		}
	}
	var out []string
	if m.Caption != "" {
		out = append(out, m.Caption)
	}
	tags := strings.Join(res.Keywords, ", ")
	if tags == "" {
		tags = "(none)"
	}
	out = append(out, "tags: "+tags)
	return strings.Join(out, "\n"), nil
}
