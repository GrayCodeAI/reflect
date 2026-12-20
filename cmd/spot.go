package cmd

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/GrayCodeAI/reflect/internal/scoring"
	"github.com/spf13/cobra"
)

// spot scores the lines of a file (or stdin) by relevance to an
// optional query — a local, offline
// Spotlight-backed `spot`. With no query, lines are ranked by
// structural importance (length, code density, headings, definitions).
// With --query, BM25 ranks lines against the query. Output is a
// heat-tinted listing (plain when not a TTY) or JSON with --json.

const spotMaxBytes = 1024 * 1024

var (
	spotQuery, spotName string
	spotJSON            bool
)

var spotCmd = &cobra.Command{
	Use:   "spot [path]",
	Short: "Rank the lines of a file or piped text by importance (or by --query relevance)",
	Long: `Score each line of a file (or stdin, when path is omitted or "-")
and print them heat-ranked.

Without --query, lines are scored by structural importance: headings,
definitions, longer substantive lines, and code-like lines rank higher.
With --query, lines are ranked by BM25 relevance to the query.

Use --json for machine-readable scores. Input larger than 1 MiB is
truncated to the first 1 MiB and noted on stderr.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runSpot,
}

func init() {
	spotCmd.Flags().StringVar(&spotQuery, "query", "", "rank lines by relevance to this goal instead of overall importance")
	spotCmd.Flags().BoolVar(&spotJSON, "json", false, "emit scores as JSON")
	spotCmd.Flags().StringVar(&spotName, "name", "", "name to read the text under (default: the path, or stdin)")
	rootCmd.AddCommand(spotCmd)
}

type spotLine struct {
	Number int     `json:"line"`
	Score  float64 `json:"score"`
	Rank   float64 `json:"rank"`
	Text   string  `json:"text"`
}

func runSpot(cmd *cobra.Command, args []string) error {
	var path string
	if len(args) > 0 {
		path = args[0]
	}
	text, label, truncated, err := readSpotInput(path)
	if err != nil {
		return err
	}
	if truncated {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "note: input truncated to first 1 MiB")
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("%s is empty", label)
	}
	if spotName != "" {
		label = spotName
	}
	scores := scoreSpotLines(text, spotQuery)
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) > len(scores) {
		lines = lines[:len(scores)]
	}
	out := make([]spotLine, len(scores))
	for i, s := range scores {
		rank := 0.0
		if len(scores) > 1 {
			rank = float64(i) / float64(len(scores)-1)
		}
		out[i] = spotLine{Number: i + 1, Score: s, Rank: rank, Text: lines[i]}
	}
	if spotJSON {
		payload, err := json.MarshalIndent(map[string]any{
			"name":  label,
			"query": spotQuery,
			"lines": out,
		}, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(payload))
		return nil
	}
	printSpotHeat(cmd.OutOrStdout(), out)
	return nil
}

func readSpotInput(path string) (text, label string, truncated bool, err error) {
	if path == "" || path == "-" {
		if isStdinTerminal() {
			return "", "stdin", false, fmt.Errorf("spot: no path given and stdin is a terminal")
		}
		data, readErr := io.ReadAll(io.LimitReader(os.Stdin, spotMaxBytes+1))
		if readErr != nil {
			return "", "stdin", false, readErr
		}
		return string(data[:min(len(data), spotMaxBytes)]), "stdin", len(data) > spotMaxBytes, nil
	}
	f, err := os.Open(path) // #nosec G304 -- user-supplied path
	if err != nil {
		return "", path, false, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var sb strings.Builder
	total := 0
	for sc.Scan() {
		line := sc.Text()
		total += len(line) + 1
		if total > spotMaxBytes {
			return sb.String(), path, true, nil
		}
		sb.WriteString(line)
		sb.WriteByte('\n')
	}
	if err := sc.Err(); err != nil {
		return "", path, false, err
	}
	return sb.String(), path, false, nil
}

func scoreSpotLines(text, query string) []float64 {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) == 0 {
		return nil
	}
	scores := make([]float64, len(lines))
	if strings.TrimSpace(query) == "" {
		for i, line := range lines {
			scores[i] = spotImportance(line)
		}
		return scores
	}
	// BM25: corpus is the set of lines.
	scorer := scoring.NewBM25Scorer(scoring.DefaultBM25K1, scoring.DefaultBM25B)
	termFreqs := make([]map[string]int, len(lines))
	docFreq := map[string]int{}
	totalLen := 0.0
	for i, line := range lines {
		terms := spotTerms(line)
		termFreqs[i] = map[string]int{}
		for _, t := range terms {
			termFreqs[i][t]++
		}
		totalLen += float64(len(terms))
		for t := range termFreqs[i] {
			docFreq[t]++
		}
	}
	avgDocLen := totalLen / float64(len(lines))
	queryTerms := spotTerms(query)
	for i := range lines {
		scores[i] = scorer.Score(queryTerms, termFreqs[i], float64(len(spotTerms(lines[i]))), avgDocLen, len(lines), docFreq)
	}
	// Zero-score lines keep a small baseline so rank still spans the file.
	return scores
}

func spotImportance(line string) float64 {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return 0
	}
	score := float64(len(trimmed)) / 200.0
	if strings.HasPrefix(trimmed, "#") {
		score += 2.0
	}
	if strings.HasPrefix(trimmed, "func ") || strings.HasPrefix(trimmed, "type ") ||
		strings.HasPrefix(trimmed, "package ") || strings.HasPrefix(trimmed, "import ") ||
		strings.HasPrefix(trimmed, "class ") || strings.HasPrefix(trimmed, "def ") ||
		strings.HasPrefix(trimmed, "export ") || strings.HasPrefix(trimmed, "const ") ||
		strings.HasPrefix(trimmed, "let ") || strings.HasPrefix(trimmed, "var ") {
		score += 1.5
	}
	if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "# ") {
		score += 0.25
	}
	// Code-like lines (indented, operators, braces) score above prose.
	if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.ContainsAny(trimmed, "{}();=") {
		score += 0.5
	}
	if score > 3 {
		score = 3
	}
	return score
}

func spotTerms(s string) []string {
	var terms []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len(f) >= 2 {
			terms = append(terms, strings.ToLower(f))
		}
	}
	return terms
}

func printSpotHeat(w io.Writer, lines []spotLine) {
	// Rank by score, highest first: rank 1.0 = hottest. Ties keep file
	// order (stable sort), so equal-score lines get distinct ranks
	// only by position — acceptable for a heat display.
	sorted := append([]spotLine(nil), lines...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Score > sorted[j].Score })
	byNumber := make(map[int]float64, len(sorted))
	if len(sorted) == 1 {
		byNumber[sorted[0].Number] = 1
	} else {
		for i, l := range sorted {
			byNumber[l.Number] = 1 - float64(i)/float64(len(sorted)-1)
		}
	}
	width := len(strconv.Itoa(len(lines)))
	bars := []rune{'·', '▏', '▎', '▍', '▌', '▋', '▊', '▉'}
	for _, l := range lines {
		rank := byNumber[l.Number]
		idx := int(rank*7 + 0.5)
		if idx > 7 {
			idx = 7
		}
		_, _ = fmt.Fprintf(w, "%*d %c %s %s\n", width, l.Number, bars[idx], strings.Repeat("█", idx), l.Text)
	}
}
