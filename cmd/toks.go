package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/spf13/cobra"
	tiktoken "github.com/tiktoken-go/tokenizer"
)

// toksEncoding describes one BPE encoding exposed by `reflect toks`.
// Only encodings backed by the vendored tiktoken-go codec are listed;
// Claude/Qwen/DeepSeek/Kimi/GLM/MiniMax/Llama/Gemma/Gemini
// native encodings are not available in Go and are omitted rather
// than approximated.
type toksEncoding struct {
	Name   string `json:"name"`
	Models string `json:"models"`
	enc    tiktoken.Encoding
}

var toksEncodings = []toksEncoding{
	{Name: "o200k_base", Models: "GPT-4o · o1 · GPT-5+", enc: tiktoken.O200kBase},
	{Name: "cl100k_base", Models: "GPT-3.5 · GPT-4", enc: tiktoken.Cl100kBase},
	{Name: "r50k_base", Models: "Codex · text-davinci", enc: tiktoken.R50kBase},
	{Name: "p50k_base", Models: "GPT-3 · text-davinci-003", enc: tiktoken.P50kBase},
	{Name: "p50k_edit", Models: "text-davinci-edit", enc: tiktoken.P50kEdit},
}

var toksJSON bool

var toksCmd = &cobra.Command{
	Use:   "toks [input...]",
	Short: "Count tokens for a file or text in every offline BPE encoding",
	Long: `Count a file or literal text through every BPE encoding available
offline (o200k_base, cl100k_base, r50k_base, p50k_base, p50k_edit)
and print a per-encoding stats table.

When the joined input names an existing file, that file is counted;
otherwise the input itself is counted as literal text. A directory
input is an error.

Use --json for machine-readable output.`,
	Args: cobra.MinimumNArgs(1),
	RunE: runToks,
}

func init() {
	toksCmd.Flags().BoolVar(&toksJSON, "json", false, "output JSON")
	rootCmd.AddCommand(toksCmd)
}

type toksRow struct {
	Encoding string `json:"encoding"`
	Name     string `json:"name"`
	Models   string `json:"models"`
	Tokens   int    `json:"tokens"`
}

type toksSource struct {
	Kind string `json:"kind"`
	Path string `json:"path,omitempty"`
}

func runToks(cmd *cobra.Command, args []string) error {
	input := strings.Join(args, " ")
	if strings.TrimSpace(input) == "" {
		return fmt.Errorf("toks requires a file path or text")
	}
	source, text, err := resolveToksInput(input)
	if err != nil {
		return err
	}
	rows, err := countToksEncodings(text)
	if err != nil {
		return err
	}
	if toksJSON {
		out, err := json.MarshalIndent(toksJSONOutput{
			Source:    source,
			Bytes:     len(text),
			Chars:     countToksRunes(text),
			Lines:     countToksLines(text),
			Encodings: rows,
		}, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(out))
		return nil
	}
	printToksTable(cmd.OutOrStdout(), source, text, rows)
	return nil
}

type toksJSONOutput struct {
	Source    toksSource `json:"source"`
	Bytes     int        `json:"bytes"`
	Chars     int        `json:"chars"`
	Lines     int        `json:"lines"`
	Encodings []toksRow  `json:"encodings"`
}

func resolveToksInput(input string) (toksSource, string, error) {
	abs, err := filepath.Abs(input)
	if err == nil {
		if info, statErr := os.Stat(abs); statErr == nil {
			if info.IsDir() {
				return toksSource{}, "", fmt.Errorf("%s is a directory; pass a file or text", input)
			}
			data, readErr := os.ReadFile(abs) // #nosec G304 -- user-supplied path
			if readErr != nil {
				return toksSource{}, "", readErr
			}
			return toksSource{Kind: "file", Path: abs}, string(data), nil
		}
	}
	return toksSource{Kind: "text"}, input, nil
}

func countToksRunes(text string) int { return len([]rune(text)) }

func countToksLines(text string) int {
	if text == "" {
		return 0
	}
	n := strings.Count(text, "\n")
	if !strings.HasSuffix(text, "\n") {
		n++
	}
	return n
}

var (
	toksCodecMu sync.Mutex
	toksCodecs  = map[tiktoken.Encoding]tiktoken.Codec{}
)

func toksCodec(enc tiktoken.Encoding) (tiktoken.Codec, error) {
	toksCodecMu.Lock()
	defer toksCodecMu.Unlock()
	if c, ok := toksCodecs[enc]; ok {
		return c, nil
	}
	c, err := tiktoken.Get(enc)
	if err != nil {
		return nil, err
	}
	toksCodecs[enc] = c
	return c, nil
}

func countToksEncodings(text string) ([]toksRow, error) {
	rows := make([]toksRow, 0, len(toksEncodings))
	for _, e := range toksEncodings {
		codec, err := toksCodec(e.enc)
		if err != nil {
			return nil, fmt.Errorf("toks: encoding %s: %w", e.Name, err)
		}
		n, err := codec.Count(text)
		if err != nil {
			return nil, fmt.Errorf("toks: encoding %s: %w", e.Name, err)
		}
		rows = append(rows, toksRow{Encoding: e.Name, Name: e.Name, Models: e.Models, Tokens: n})
	}
	return rows, nil
}

func printToksTable(w io.Writer, source toksSource, text string, rows []toksRow) {
	label := "text"
	if source.Kind == "file" {
		if rel, err := filepath.Rel(wdOrDot(), source.Path); err == nil && !strings.HasPrefix(rel, "..") {
			label = rel
		} else {
			label = source.Path
		}
	}
	chars := countToksRunes(text)
	_, _ = fmt.Fprintf(w, "input  %s\n", label)
	_, _ = fmt.Fprintf(w, "size   %s · %d chars · %d lines\n\n", formatToksBytes(len(text)), chars, countToksLines(text))
	baseline := 0
	for _, r := range rows {
		if r.Name == "o200k_base" {
			baseline = r.Tokens
		}
	}
	modelsWidth := 0
	for _, r := range rows {
		if len(r.Models) > modelsWidth {
			modelsWidth = len(r.Models)
		}
	}
	modelsWidth += 2
	_, _ = fmt.Fprintf(w, "%-18s%-*s%10s%11s%10s\n", "encoding", modelsWidth, "models", "tokens", "chars/tok", "vs o200k")
	for _, r := range rows {
		ratio := "—"
		if r.Tokens > 0 {
			ratio = fmt.Sprintf("%.2f", float64(chars)/float64(r.Tokens))
		}
		delta := "—"
		if r.Name != "o200k_base" && baseline != 0 && r.Tokens != 0 {
			d := r.Tokens - baseline
			if d >= 0 {
				delta = fmt.Sprintf("+%d", d)
			} else {
				delta = fmt.Sprintf("%d", d)
			}
		}
		_, _ = fmt.Fprintf(w, "%-18s%-*s%10d%11s%10s\n", r.Name, modelsWidth, r.Models, r.Tokens, ratio, delta)
	}
}

func wdOrDot() string {
	if d, err := os.Getwd(); err == nil {
		return d
	}
	return "."
}

func formatToksBytes(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/(1024*1024))
}
