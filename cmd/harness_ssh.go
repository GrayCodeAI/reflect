package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/session"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/sshworkspace"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
)

func sshProfile() profile.Layer {
	off := false
	return profile.Layer{Plugins: []profile.Binding{
		{ID: "tools", Plugin: "tools.ssh"},
		{ID: "application", Plugin: "app.headless"},
		{ID: "prompt", Plugin: "prompt.text", Config: json.RawMessage(`{"text":"Work in the configured remote SSH workspace. Use RemoteList, RemoteRead and the other advertised Remote tools. Paths are relative to the remote root. The local machine only hosts this agent."}`)},
		{ID: "extensions.commands", Enabled: &off},
		{ID: "extensions.hooks", Enabled: &off},
		{ID: "extensions.skill-invocations", Enabled: &off},
		{ID: "extensions.web", Enabled: &off},
		{ID: "snapshots.git", Enabled: &off},
		{ID: "memory.project", Enabled: &off},
	}}
}

type remoteCaller interface {
	Call(context.Context, string, sshworkspace.Input) (sshworkspace.Result, error)
}

func selectedSSHWorkspace(ctx context.Context) ([]tool.Tool, error) {
	set, _, _, err := openSSHWorkspace(ctx)
	return set, err
}

// openSSHWorkspace returns the coordinates attested by the very client held by
// the mounted tools, including when the model's tool allowlist is empty.
func openSSHWorkspace(ctx context.Context) ([]tool.Tool, *session.WorkspaceIdentity, string, error) {
	host := os.Getenv("REFLECT_SSH_HOST")
	client, err := sshworkspace.NewClient(host)
	if err != nil {
		return nil, nil, "", err
	}
	hello, err := client.Call(ctx, "hello", sshworkspace.Input{})
	if err != nil {
		return nil, nil, "", err
	}
	if !path.IsAbs(hello.Directory) || path.Clean(hello.Directory) != hello.Directory || hello.Directory == "/" || hello.Workspace == "" {
		return nil, nil, "", errors.New("invalid remote workspace coordinates")
	}
	return remoteToolSet(client, hello), &session.WorkspaceIdentity{Host: host, Root: hello.Workspace}, hello.Directory, nil
}

func remoteToolSet(c remoteCaller, hello sshworkspace.Result) []tool.Tool {
	list := []remoteTool{
		{client: c, name: "RemoteList", op: "list", description: "List a directory in the remote checkout (up to 256 entries).", fields: []string{"path"}},
		{client: c, name: "RemoteRead", op: "read", description: "Read a UTF-8 text file in the remote checkout and return its SHA-256 digest.", fields: []string{"path"}, required: []string{"path"}},
	}
	if hello.CanWrite {
		list = append(list, remoteTool{client: c, name: "RemoteWrite", op: "write", description: "Atomically replace remote text after checking the digest from RemoteRead. Pass an empty expected_sha256 to create a new file.", fields: []string{"path", "text", "expected_sha256"}, required: []string{"path", "text", "expected_sha256"}})
	}
	if hello.CanRun {
		list = append(list, remoteTool{client: c, name: "RemoteRun", op: "run", description: "Run an argv on a read-only snapshot of the remote checkout. Scratch is private, network is disabled, and the process has a deadline.", fields: []string{"argv"}, required: []string{"argv"}})
	}
	out := make([]tool.Tool, 0, len(list))
	for _, t := range list {
		out = append(out, t)
	}
	return out
}

type remoteTool struct {
	client                remoteCaller
	name, op, description string
	fields, required      []string
}

func (t remoteTool) Name() string        { return t.name }
func (t remoteTool) Description() string { return t.description }
func (t remoteTool) Parameters() map[string]any {
	props := map[string]any{}
	for _, key := range t.fields {
		if key == "argv" {
			props[key] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
		} else {
			props[key] = map[string]any{"type": "string"}
		}
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(t.required) > 0 {
		schema["required"] = t.required
	}
	return schema
}

func (t remoteTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if len(raw) > 2<<20 {
		return "", errors.New("remote tool input exceeds the limit")
	}
	var in sshworkspace.Input
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return "", err
	}
	if d.Decode(new(json.RawMessage)) != io.EOF {
		return "", errors.New("unexpected trailing remote tool input")
	}
	res, err := t.client.Call(ctx, t.op, in)
	if err != nil {
		return "", fmt.Errorf("%s: %w", t.name, err)
	}
	b, err := json.Marshal(res)
	return string(b), err
}

func validateSSHWorkspacePlan(p profile.Plan) error {
	if p.Choice("tools") != "tools.ssh" {
		return nil
	}
	if p.Choice("application") != "app.headless" || p.Choice("prompt") != "prompt.text" || p.Choice("program") != "program.off" {
		return errors.New("tools.ssh requires a headless application, static prompt and program.off")
	}
	for _, id := range []string{"extensions.commands", "extensions.hooks", "extensions.skill-invocations", "snapshots.git", "memory.project"} {
		if p.Enabled(id) {
			return fmt.Errorf("tools.ssh requires local workspace component %s to be disabled", id)
		}
	}
	return nil
}

func disableLocalWorkspaceAutomation(sess *engine.Session) {
	life := sess.LifecycleSvc()
	life.SetAgentsAccumulator(nil)
	life.SetLintLoop(nil)
	life.SetTestLoop(nil)
	p := life.Pipeline()
	p.FileMentionDetector = nil
	p.ErrorRecovery = nil
	p.LintLoop.Enabled = false
	p.TestLoop.Enabled = false
	sess.SetVerifyLoopConfig(verifyloop.Config{})
	sess.SetSkillInvocationsEnabled(false)
}
