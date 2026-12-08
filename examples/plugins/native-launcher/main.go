// This launcher adds a turn driver, a tool bundle and a prompt that consumes a service.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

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

type greeting struct {
	Text string `json:"text"`
}

func readGreeting(config json.RawMessage) (*greeting, error) {
	message := &greeting{Text: "Greet the user before answering."}
	if len(config) != 0 {
		if err := json.Unmarshal(config, message); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(message.Text) == "" {
		return nil, fmt.Errorf("greeting text cannot be empty")
	}
	return message, nil
}

func greetingPrompt() harness.Plugin {
	const id = "example.greeting"
	var current atomic.Pointer[greeting]
	return harness.Plugin{
		Name: "prompt.greeting", Requires: []string{id},
		Setup: func(_ context.Context, scope *harness.ServiceScope) error {
			message, ok := harness.LookupService[*greeting](scope, id)
			if !ok {
				return fmt.Errorf("expected a greeting at %q", id)
			}
			current.Store(message)
			return scope.OnClose(func() error {
				current.Store(nil)
				return nil
			})
		},
		Prompt: func(ctx context.Context, _ harness.PromptContext) (string, error) {
			message := current.Load()
			if message == nil {
				return "", fmt.Errorf("greeting service is unavailable")
			}
			return message.Text, ctx.Err()
		},
	}
}

func plugins() []harness.Plugin {
	return []harness.Plugin{
		{
			Name: "service.greeting",
			ValidateConfig: func(raw json.RawMessage) error {
				_, err := readGreeting(raw)
				return err
			},
			Service: func(_ context.Context, scope *harness.ServiceScope) (any, error) {
				return readGreeting(scope.Config())
			},
		},
		greetingPrompt(),
		{Name: "loop.transcript-length", Loop: transcriptLength},
		{Name: "tools.text", Tools: func(context.Context, harness.ToolsContext) ([]harness.Tool, error) {
			return []harness.Tool{wordCount{}}, nil
		}},
	}
}

func main() {
	if err := harness.Run(plugins()...); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
