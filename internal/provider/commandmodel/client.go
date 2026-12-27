// Package commandmodel adapts an operator-selected local program to Reflect's
// model interface. A program reads one JSON request and writes one JSON response.
package commandmodel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/procgroup"
	"github.com/GrayCodeAI/reflect/internal/types"
)

type Config struct {
	Executable string   `json:"executable"`
	Args       []string `json:"args,omitempty"`
	Model      string   `json:"model"`
}

func (c Config) Validate() error {
	if !filepath.IsAbs(c.Executable) || strings.TrimSpace(c.Model) == "" {
		return fmt.Errorf("model.command requires an absolute executable path and model name")
	}
	info, err := os.Stat(c.Executable)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0) {
		return fmt.Errorf("%s must be a regular executable file", c.Executable)
	}
	return nil
}

type Client struct{ Config Config }

type request struct {
	Version  int                  `json:"version"`
	Model    string               `json:"model"`
	System   string               `json:"system"`
	Messages []types.RelayMessage `json:"messages"`
	Tools    any                  `json:"tools,omitempty"`
}
type response struct {
	Text      string            `json:"text"`
	ToolCalls []types.ToolCall  `json:"tool_calls,omitempty"`
	Usage     *types.RelayUsage `json:"usage,omitempty"`
}

type limitedOutput struct {
	data  bytes.Buffer
	limit int
}

func (w *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > w.limit-w.data.Len() {
		return 0, fmt.Errorf("model plugin output exceeded %d bytes", w.limit)
	}
	return w.data.Write(p)
}

func (c *Client) Chat(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions) (*types.RelayResponse, error) {
	data, err := json.Marshal(request{1, c.Config.Model, opts.System, messages, opts.Tools})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// #nosec G204 -- only an operator-selected absolute executable from the harness profile is accepted.
	cmd := exec.CommandContext(ctx, c.Config.Executable, c.Config.Args...)
	cmd.Dir = filepath.Dir(c.Config.Executable)
	cmd.Stdin = bytes.NewReader(data)
	stdout := limitedOutput{limit: 4 << 20}
	stderr := limitedOutput{limit: 8 << 10}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := procgroup.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("model plugin: %w: %s", err, strings.TrimSpace(stderr.data.String()))
	}
	var reply response
	dec := json.NewDecoder(&stdout.data)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&reply); err != nil {
		return nil, fmt.Errorf("model plugin response: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("model plugin must emit exactly one JSON response")
	}
	if reply.Text == "" && len(reply.ToolCalls) == 0 {
		return nil, fmt.Errorf("model plugin returned neither text nor tool calls")
	}
	if len(reply.ToolCalls) > 64 {
		return nil, fmt.Errorf("model plugin returned too many tool calls")
	}
	ids := map[string]bool{}
	for _, call := range reply.ToolCalls {
		if call.Name == "" || call.ID == "" || ids[call.ID] {
			return nil, fmt.Errorf("model plugin returned an invalid or duplicate tool call")
		}
		ids[call.ID] = true
	}
	reason := "end_turn"
	if len(reply.ToolCalls) > 0 {
		reason = "tool_use"
	}
	return &types.RelayResponse{Content: reply.Text, ToolCalls: reply.ToolCalls, Usage: reply.Usage, FinishReason: reason}, nil
}

func (c *Client) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	r, err := c.Chat(ctx, messages, opts)
	if err != nil {
		return nil, err
	}
	events := make(chan types.RelayStreamEvent, len(r.ToolCalls)+2)
	if r.Content != "" {
		events <- types.RelayStreamEvent{Type: "content", Content: r.Content}
	}
	for i := range r.ToolCalls {
		events <- types.RelayStreamEvent{Type: "tool_call", ToolCall: &r.ToolCalls[i]}
	}
	events <- types.RelayStreamEvent{Type: "done", StopReason: r.FinishReason, Usage: r.Usage}
	close(events)
	return &types.StreamResult{Events: events}, nil
}
