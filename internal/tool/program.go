package tool

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

// RunCodeTool runs a fresh WebAssembly guest. The engine supplies Call for this
// invocation only, after it has admitted the outer tool call.
type RunCodeTool struct {
	Tools    []string
	MaxCalls int
	Call     func(context.Context, string, map[string]any) (string, bool)
}

func (RunCodeTool) Name() string { return "RunCode" }
func (p RunCodeTool) Description() string {
	return "Run an isolated WASI program that can call these tools through the reflect host module: " + strings.Join(p.Tools, ", ") + ". Pass a base64-encoded wasm32 module. The program reads JSON input on stdin and writes its final result to stdout."
}

func (RunCodeTool) Parameters() map[string]any {
	return (ToolSchema{Type: "object", Required: []string{"module"}, Properties: map[string]SchemaProperty{
		"module": {Type: "string", Description: "Base64-encoded WebAssembly module, up to 4 MiB decoded"},
		"input":  {Description: "Optional JSON value supplied to the program on stdin"},
	}}).ToJSONSchema()
}

// A partially completed program may have performed a tool action.
func (RunCodeTool) RetryPolicy() RetryPolicy { return RetryPolicy{MaxRetries: 0} }

const (
	maxProgramModule = 4 << 20
	maxProgramResult = 1 << 20
)

type programOutput struct {
	content  bytes.Buffer
	overflow bool
}

func (o *programOutput) Write(p []byte) (int, error) {
	if len(p) > maxProgramResult-o.content.Len() {
		o.overflow = true
		return 0, errors.New("program output exceeds 1 MiB")
	}
	return o.content.Write(p)
}

type programHost struct {
	tool  RunCodeTool
	last  []byte
	count int
	err   error
}

func (h *programHost) abort(ctx context.Context, mod api.Module, message string) uint32 {
	if h.err == nil {
		h.err = errors.New(message)
	}
	_ = mod.CloseWithExitCode(ctx, 1)
	// wazero converts a panic inside a host function into a guest trap. Closing
	// the module alone permits the active Wasm function to finish its body.
	panic(h.err)
}

// call takes a JSON object with name and arguments, then returns the length of
// its JSON response. read_result copies that same response without re-execution.
func (h *programHost) call(ctx context.Context, mod api.Module, addr, size uint32) uint32 {
	if h.err != nil || ctx.Err() != nil {
		return h.abort(ctx, mod, "program stopped")
	}
	h.count++
	if h.count > h.tool.MaxCalls {
		return h.abort(ctx, mod, "program exceeded its nested tool call limit")
	}
	mem := mod.ExportedMemory("memory")
	if mem == nil || size > maxProgramResult {
		return h.abort(ctx, mod, "invalid program request memory")
	}
	data, ok := mem.Read(addr, size)
	var request struct {
		Name      string
		Arguments map[string]any
	}
	if !ok || json.Unmarshal(data, &request) != nil || request.Arguments == nil || !slices.Contains(h.tool.Tools, request.Name) {
		return h.abort(ctx, mod, "program requested an invalid or unbound tool")
	}
	output, failed := h.tool.Call(ctx, request.Name, request.Arguments)
	if len(output) > maxProgramResult {
		return h.abort(ctx, mod, "nested tool result exceeds 1 MiB")
	}
	h.last, _ = json.Marshal(struct {
		Output string `json:"output"`
		Failed bool   `json:"failed"`
	}{output, failed})
	return uint32(len(h.last)) // #nosec G115 -- input is bounded to 1 MiB before JSON escaping
}

func (h *programHost) readResult(ctx context.Context, mod api.Module, addr, capacity uint32) uint32 {
	if h.err != nil || ctx.Err() != nil {
		return h.abort(ctx, mod, "program stopped")
	}
	mem := mod.ExportedMemory("memory")
	if mem == nil || h.last == nil || uint64(capacity) < uint64(len(h.last)) || !mem.Write(addr, h.last) {
		return h.abort(ctx, mod, "invalid program result memory")
	}
	return uint32(len(h.last)) // #nosec G115 -- bounded in call
}

func (p RunCodeTool) Execute(ctx context.Context, data json.RawMessage) (string, error) {
	var request struct {
		Module string
		Input  json.RawMessage
	}
	if p.Call == nil || p.MaxCalls < 1 {
		return "", errors.New("program requires a mounted tool dispatcher")
	}
	if len(data) > base64.StdEncoding.EncodedLen(maxProgramModule)+maxProgramResult+128 || json.Unmarshal(data, &request) != nil ||
		len(request.Module) == 0 || len(request.Module) > base64.StdEncoding.EncodedLen(maxProgramModule) || len(request.Input) > maxProgramResult {
		return "", errors.New("invalid or oversized program input")
	}
	module, err := base64.StdEncoding.DecodeString(request.Module)
	if err != nil || len(module) > maxProgramModule {
		return "", errors.New("invalid base64 WebAssembly module")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cfg := wazero.NewRuntimeConfigInterpreter().WithMemoryLimitPages(1024).WithCloseOnContextDone(true)
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	defer func() { _ = rt.Close(context.Background()) }()
	if _, err = wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return "", err
	}
	host := &programHost{tool: p}
	builder := rt.NewHostModuleBuilder("reflect")
	builder.NewFunctionBuilder().WithFunc(host.call).Export("call")
	builder.NewFunctionBuilder().WithFunc(host.readResult).Export("read_result")
	if _, err = builder.Instantiate(ctx); err != nil {
		return "", err
	}
	var output programOutput
	if len(request.Input) == 0 {
		request.Input = json.RawMessage("null")
	}
	compiled, err := rt.CompileModule(ctx, module)
	if err != nil {
		return "", fmt.Errorf("compile program: %w", err)
	}
	start := compiled.ExportedFunctions()["_start"]
	if start == nil || len(start.ParamTypes()) != 0 || len(start.ResultTypes()) != 0 {
		return "", errors.New("program must export a WASI _start command without parameters or results")
	}
	_, err = rt.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithName("program").
		WithStdin(bytes.NewReader(request.Input)).WithStdout(&output))
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if host.err != nil {
		return "", host.err
	}
	if output.overflow {
		return "", errors.New("program output exceeds 1 MiB")
	}
	var exit *sys.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 0) {
		return "", fmt.Errorf("program failed: %w", err)
	}
	return output.content.String(), nil
}
