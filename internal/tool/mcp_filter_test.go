package tool

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/mcp"
)

type fakeMCPClient struct {
	calls []string
	delay time.Duration
}

func (f *fakeMCPClient) CallTool(ctx context.Context, name string, args map[string]interface{}) (string, error) {
	f.calls = append(f.calls, name)
	if f.delay > 0 {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(f.delay):
		}
	}
	return "ok", nil
}

func (f *fakeMCPClient) Close() error { return nil }

func boolp(b bool) *bool { return &b }

func namesOf(tools []Tool) []string {
	var out []string
	for _, t := range tools {
		out = append(out, t.Name())
	}
	return out
}

func TestFilterMCPTools_IncludeExclude(t *testing.T) {
	srv := &fakeMCPClient{}
	mk := func(name string) Tool {
		return NewMCPTool("demo", srv, mcp.Tool{Name: name, Description: name})
	}
	all := []Tool{mk("read_file"), mk("write_file"), mk("deploy")}

	if got := namesOf(filterMCPTools(all, nil, nil)); len(got) != 3 {
		t.Fatalf("no filter should keep all: %v", got)
	}
	// Include by remote name.
	got := namesOf(filterMCPTools(all, []string{"read_file", "deploy"}, nil))
	if len(got) != 2 || got[0] != "mcp__demo__read_file" || got[1] != "mcp__demo__deploy" {
		t.Fatalf("include by remote name: %v", got)
	}
	// Include by wire name.
	got = namesOf(filterMCPTools(all, []string{"mcp__demo__write_file"}, nil))
	if len(got) != 1 || got[0] != "mcp__demo__write_file" {
		t.Fatalf("include by wire name: %v", got)
	}
	// Exclude wins over include.
	got = namesOf(filterMCPTools(all, []string{"read_file", "deploy"}, []string{"deploy"}))
	if len(got) != 1 || got[0] != "mcp__demo__read_file" {
		t.Fatalf("exclude should win: %v", got)
	}
	// Exclude-only.
	got = namesOf(filterMCPTools(all, nil, []string{"write_file"}))
	if len(got) != 2 {
		t.Fatalf("exclude-only: %v", got)
	}
}

func TestMCPTool_ApprovalCategoryFromAnnotations(t *testing.T) {
	srv := &fakeMCPClient{}
	cases := []struct {
		name string
		tool Tool
		want string
	}{
		{"no annotations", NewMCPTool("s", srv, mcp.Tool{Name: "a"}), ApprovalUntrusted},
		{"readonly", NewMCPTool("s", srv, mcp.Tool{Name: "a", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: boolp(true)}}), ApprovalReadOnly},
		{"destructive", NewMCPTool("s", srv, mcp.Tool{Name: "a", Annotations: &mcp.ToolAnnotations{DestructiveHint: boolp(true), ReadOnlyHint: boolp(true)}}), ApprovalDestructive},
		{"open world", NewMCPTool("s", srv, mcp.Tool{Name: "a", Annotations: &mcp.ToolAnnotations{OpenWorldHint: boolp(true)}}), ApprovalNetwork},
	}
	for _, tc := range cases {
		mt, ok := tc.tool.(*MCPTool)
		if !ok {
			t.Fatalf("%s: not *MCPTool", tc.name)
		}
		if got := mt.ApprovalCategory(); got != tc.want {
			t.Errorf("%s: category=%q want %q", tc.name, got, tc.want)
		}
		// Every category stays untrusted for the permission engine.
		if !mt.Untrusted() || mt.RiskLevel() != "high" {
			t.Errorf("%s: MCP tools must stay untrusted/high-risk", tc.name)
		}
	}
}

func TestMCPTool_PerServerTimeoutApplies(t *testing.T) {
	srv := &fakeMCPClient{delay: 200 * time.Millisecond}
	mt := NewMCPTool("slow", srv, mcp.Tool{Name: "wait"})
	mt.timeout = 20 * time.Millisecond
	if _, err := mt.Execute(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("per-server timeout should cancel a slow call")
	}
}
