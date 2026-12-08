// Package sshworkspace exposes one operator-configured remote checkout over
// a fixed OpenSSH subsystem. Paths and programs are never interpreted locally.
package sshworkspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	Version        = 2
	maxText        = 256 << 10
	maxWire        = maxText*6 + 8192
	maxOutput      = 64 << 10
	operationLimit = 20 * time.Second
)

type Input struct {
	workspace string
	Path      string   `json:"path,omitempty"`
	Text      *string  `json:"text,omitempty"`
	Expected  *string  `json:"expected_sha256,omitempty"`
	Argv      []string `json:"argv,omitempty"`
}

type request struct {
	Workspace string `json:"workspace,omitempty"`
	Version   int    `json:"version"`
	Op        string `json:"op"`
	Watch     bool   `json:"watch_disconnect,omitempty"`
	Input
}

type Entry struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type Result struct {
	Directory string  `json:"directory,omitempty"`
	Workspace string  `json:"workspace,omitempty"`
	Version   int     `json:"version"`
	Error     string  `json:"error,omitempty"`
	Text      string  `json:"text,omitempty"`
	Digest    string  `json:"sha256,omitempty"`
	Entries   []Entry `json:"entries,omitempty"`
	CanWrite  bool    `json:"can_write,omitempty"`
	CanRun    bool    `json:"can_run,omitempty"`
	ExitCode  *int    `json:"exit_code,omitempty"`
	Truncated bool    `json:"truncated,omitempty"`
}

type Client struct {
	mu        sync.Mutex
	workspace string
	host      string
	start     func(context.Context, string, ...string) *exec.Cmd
}

var hostAlias = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,62}$`)

// NewClient accepts an OpenSSH alias from operator configuration.
func NewClient(alias string) (*Client, error) {
	if !hostAlias.MatchString(alias) {
		return nil, errors.New("set REFLECT_SSH_HOST to a configured OpenSSH alias (letters, digits, dash, underscore)")
	}
	return &Client{host: alias, start: exec.CommandContext}, nil
}

func (c *Client) Call(ctx context.Context, op string, in Input) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, operationLimit+5*time.Second)
	defer cancel()
	c.mu.Lock()
	workspace := c.workspace
	c.mu.Unlock()
	if op != "hello" && workspace == "" {
		return Result{}, errors.New("SSH workspace has not been opened")
	}
	data, err := json.Marshal(request{Version: Version, Workspace: workspace, Op: op, Watch: true, Input: in})
	if err != nil || len(data) >= maxWire {
		return Result{}, errors.New("SSH request exceeds the wire limit")
	}
	args := []string{"-T", "-s", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UpdateHostKeys=no", "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no", "-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ConnectTimeout=5", "-o", "ConnectionAttempts=1", "--", c.host, "reflect-workspace"}
	cmd := c.start(ctx, "ssh", args...)
	cmd.WaitDelay = time.Second
	var stdout, stderr boundedBuffer
	stdout.limit, stderr.limit = maxWire, 2048
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = stdin.Close() }()
	if err := cmd.Start(); err != nil {
		return Result{}, err
	}
	if _, err := stdin.Write(append(data, '\n')); err != nil {
		_ = stdin.Close()
		_ = cmd.Wait()
		return Result{}, err
	}
	// Keep stdin open so the helper can cancel on transport disconnect.
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, fmt.Errorf("SSH subsystem: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if stdout.truncated {
		return Result{}, errors.New("SSH response exceeds the wire limit")
	}
	var out Result
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return Result{}, fmt.Errorf("invalid SSH subsystem response: %w", err)
	}
	if out.Version != Version {
		return Result{}, errors.New("unsupported SSH helper version")
	}
	if out.Error != "" {
		return Result{}, errors.New(out.Error)
	}
	if op == "hello" {
		c.mu.Lock()
		defer c.mu.Unlock()
		if out.Workspace == "" || (c.workspace != "" && c.workspace != out.Workspace) {
			return Result{}, errors.New("SSH workspace identity changed")
		}
		c.workspace = out.Workspace
	}
	return out, nil
}

type boundedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := min(len(p), b.limit-b.buf.Len())
	_, _ = b.buf.Write(p[:n])
	if n < len(p) {
		b.truncated = true
	}
	return len(p), nil
}

type Handler func(context.Context, string, Input) (Result, error)

func (b *boundedBuffer) String() string { return b.buf.String() }
func (b *boundedBuffer) Bytes() []byte  { return b.buf.Bytes() }

// Serve handles one framed request. The client retains its stdin until reply;
// an SSH disconnect or the deadline cancels the operation.
func Serve(ctx context.Context, input io.ReadCloser, output io.Writer, handle Handler) error {
	ctx, cancel := context.WithTimeout(ctx, operationLimit)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = input.Close() })
	defer stop()
	defer func() { _ = input.Close() }()
	r := bufio.NewReaderSize(input, maxWire)
	frame, err := r.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("invalid SSH workspace frame: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(frame))
	dec.DisallowUnknownFields()
	var q request
	if err := dec.Decode(&q); err != nil {
		return err
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		return errors.New("multiple requests in a frame")
	}
	var out Result
	if q.Version != Version {
		out.Error = "unsupported SSH workspace protocol"
	} else {
		if q.Watch {
			go func() { _, _ = r.ReadByte(); cancel() }()
		}
		q.Input.workspace = q.Workspace
		out, err = handle(ctx, q.Op, q.Input)
		if err != nil {
			out = Result{Error: err.Error()}
		}
	}
	out.Version = Version
	return json.NewEncoder(output).Encode(out)
}
