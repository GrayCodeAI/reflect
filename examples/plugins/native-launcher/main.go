// This launcher adds a transcript-length turn driver and a word count tool bundle.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/GrayCodeAI/reflect/harness"
)

func transcriptLength(ctx context.Context, session *harness.Session, events chan<- harness.StreamEvent) {
	reply := fmt.Sprintf("Transcript length is %d.", len(session.RawMessages()))
	session.AddAssistant(reply)
	for _, event := range []harness.StreamEvent{{Type: "content", Content: reply}, {Type: "done"}} {
		select {
		case events <- event:
		case <-ctx.Done():
			return
		}
	}
}

type wordCount struct{}

func (wordCount) Name() string        { return "WordCount" }
func (wordCount) Description() string { return "Count whitespace-delimited words in text." }
func (wordCount) Parameters() map[string]any {
	return map[string]any{
		"type": "object", "required": []string{"text"},
		"properties": map[string]any{"text": map[string]any{"type": "string"}},
	}
}

func (wordCount) Execute(_ context.Context, input json.RawMessage) (string, error) {
	var args struct{ Text string }
	if err := json.Unmarshal(input, &args); err != nil {
		return "", err
	}
	return strconv.Itoa(len(strings.Fields(args.Text))), nil
}

func main() {
	if err := harness.Run(
		harness.Plugin{Name: "loop.transcript-length", Loop: transcriptLength},
		harness.Plugin{Name: "tools.text", Tools: func(context.Context, harness.ToolsContext) ([]harness.Tool, error) {
			return []harness.Tool{wordCount{}}, nil
		}},
	); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
