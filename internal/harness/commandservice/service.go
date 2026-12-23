// Package commandservice runs installed service providers using a versioned
// JSON request on stdin and one JSON value on stdout.
package commandservice

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/harness/services"
	"github.com/GrayCodeAI/reflect/internal/procgroup"
)

const (
	maxOutput      = 1 << 20
	maxDiagnostic  = 8 << 10
	processTimeout = 30 * time.Second
)

type request struct {
	Version      int                        `json:"version"`
	Phase        string                     `json:"phase"`
	Config       json.RawMessage            `json:"config"`
	Dependencies map[string]json.RawMessage `json:"dependencies"`
	Value        json.RawMessage            `json:"value,omitempty"`
}

// Factory creates a graph provider backed by a trusted absolute executable.
// Non-nil stopArgs enables a second invocation on teardown, even if the
// process started but never returned a valid service value. The child
// inherits the parent environment.
func Factory(executable string, args, requires, stopArgs []string) services.Factory {
	return factory(executable, args, requires, stopArgs, nil)
}

// FactoryWithEnv is Factory with an explicit child environment. Plugin
// package services use it with env.ExtensionEnv() so parent provider keys
// and REFLECT_* control vars never leak into plugin executables.
func FactoryWithEnv(executable string, args, requires, stopArgs, env []string) services.Factory {
	return factory(executable, args, requires, stopArgs, env)
}

func factory(executable string, args, requires, stopArgs, env []string) services.Factory {
	args, requires, stopArgs = slices.Clone(args), slices.Clone(requires), slices.Clone(stopArgs)
	return func(ctx context.Context, scope *services.Scope) (any, error) {
		if !filepath.IsAbs(executable) {
			return nil, fmt.Errorf("service executable must be an absolute path")
		}
		req := request{Version: 1, Phase: "start", Config: scope.Config(), Dependencies: make(map[string]json.RawMessage, len(requires))}
		for _, id := range requires {
			value, ok := scope.Lookup(id)
			if !ok {
				return nil, fmt.Errorf("missing service dependency %q", id)
			}
			data, err := json.Marshal(value)
			if err != nil {
				return nil, fmt.Errorf("encode dependency %q: %w", id, err)
			}
			req.Dependencies[id] = data
		}
		var started bool
		if stopArgs != nil {
			if err := scope.OnClose(func() error {
				if !started {
					return nil
				}
				req.Phase = "stop"
				if req.Value == nil {
					req.Value = json.RawMessage("null")
				}
				_, _, err := run(context.WithoutCancel(ctx), executable, stopArgs, req, env)
				return err
			}); err != nil {
				return nil, err
			}
		}
		var output json.RawMessage
		var err error
		output, started, err = run(ctx, executable, args, req, env)
		if err != nil {
			return nil, err
		}
		req.Value = bytes.Clone(output)
		return output, nil
	}
}

type cappedOutput struct {
	data     bytes.Buffer
	limit    int
	exceeded bool
}

func (w *cappedOutput) Write(p []byte) (int, error) {
	room := w.limit - w.data.Len()
	if len(p) > room {
		w.exceeded = true
		n, _ := w.data.Write(p[:room])
		return n, fmt.Errorf("service output exceeds %d bytes", w.limit)
	}
	return w.data.Write(p)
}

func run(parent context.Context, executable string, args []string, req request, env []string) (json.RawMessage, bool, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return nil, false, fmt.Errorf("encode service %s request: %w", req.Phase, err)
	}
	ctx, cancel := context.WithTimeout(parent, processTimeout)
	defer cancel()
	// #nosec G204 -- the operator activates a trusted installation and selects its provider.
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = filepath.Dir(executable)
	if env != nil {
		cmd.Env = env
	}
	cmd.Stdin = bytes.NewReader(data)
	out, diagnostic := cappedOutput{limit: maxOutput}, cappedOutput{limit: maxDiagnostic}
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	if err := procgroup.Start(cmd); err != nil {
		return nil, false, fmt.Errorf("service %s: %w", req.Phase, err)
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return nil, true, fmt.Errorf("service %s: %w", req.Phase, ctx.Err())
	}
	if out.exceeded || diagnostic.exceeded {
		return nil, true, fmt.Errorf("service %s exceeded stdout or stderr limit", req.Phase)
	}
	if err != nil {
		return nil, true, fmt.Errorf("service %s: %w: %s", req.Phase, err, strings.TrimSpace(diagnostic.data.String()))
	}
	value := bytes.TrimSpace(out.data.Bytes())
	if len(value) == 0 && req.Phase == "stop" {
		return nil, true, nil
	}
	if !json.Valid(value) {
		return nil, true, fmt.Errorf("service %s must emit one JSON value", req.Phase)
	}
	return json.RawMessage(value), true, nil
}
