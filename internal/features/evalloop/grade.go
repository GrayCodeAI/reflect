package evalloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

const (
	maxGradeSource = 64 << 10
	maxGradeJSON   = 1 << 20
	maxGradeModule = 32 << 20
)

// The driver receives inputs only. The host keeps the expected output and
// evaluates it even when the guest exits successfully before main returns.
const gradeDriver = `package main

import (
	"encoding/json"
	"os"
	"reflect.invalid/grader/solution"
)

func run[I, O any](f func(I) O) {
	var inputs []I
	if err := json.NewDecoder(os.Stdin).Decode(&inputs); err != nil { panic(err) }
	outputs := make([]O, len(inputs))
	for i, input := range inputs { outputs[i] = f(input) }
	if err := json.NewEncoder(os.Stdout).Encode(outputs); err != nil { panic(err) }
}

func main() { run(solution.%s) }
`

// Grade checks a single-file Go solution against a trusted JSON test vector.
// A failed solution returns a detail with nil error. Setup failures and caller
// cancellation return errors so they cannot silently lower a model's score.
func Grade(ctx context.Context, src []byte, function string, inputs, expected json.RawMessage) (passed bool, detail string, err error) {
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	if !token.IsIdentifier(function) || function == "_" {
		return false, "", fmt.Errorf("invalid grader function %q", function)
	}
	var vectors []json.RawMessage
	want, err := gradeJSONArray(expected)
	if err != nil || len(inputs) > maxGradeJSON || json.Unmarshal(inputs, &vectors) != nil || len(vectors) == 0 || len(vectors) != len(want) {
		return false, "", errors.New("grader needs nonempty matching input and expected arrays within 1 MiB")
	}

	candidate, entry, err := gradeSource(src, function)
	if err != nil {
		return false, err.Error(), nil
	}

	dir, err := os.MkdirTemp("", "reflect-grade-*")
	if err != nil {
		return false, "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.Mkdir(filepath.Join(dir, "solution"), 0o700); err != nil {
		return false, "", err
	}
	files := map[string]string{
		"go.mod":                "module reflect.invalid/grader\n\ngo 1.22\n",
		"solution/candidate.go": candidate,
		"driver.go":             fmt.Sprintf(gradeDriver, entry),
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			return false, "", err
		}
	}

	module, detail, err := buildGradeModule(ctx, dir)
	if detail != "" || err != nil {
		return false, detail, err
	}
	return runGradeModule(ctx, module, inputs, want)
}

func gradeSource(src []byte, function string) (source, entry string, err error) {
	if len(src) > maxGradeSource {
		return "", "", errors.New("candidate exceeds 64 KiB")
	}
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, "candidate.go", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return "", "", err
	}
	for _, group := range f.Comments {
		for _, comment := range group.List {
			for _, directive := range []string{"//go:", "//gccgo:", "//line ", "/*line ", "// +build ", "//export "} {
				if strings.HasPrefix(comment.Text, directive) {
					return "", "", errors.New("compiler directives are unavailable in eval candidates")
				}
			}
		}
	}

	// A separate package prevents declarations in the solution from changing
	// the driver's imports or predeclared identifiers. The alias also permits
	// evaluation of unexported functions and solutions that define main.
	entry = "ReflectEvalFunction"
	for i := 1; bytes.Contains(src, []byte(entry)); i++ {
		entry = "ReflectEvalFunction" + strconv.Itoa(i)
	}
	start, end := fs.Position(f.Name.Pos()).Offset, fs.Position(f.Name.End()).Offset
	return string(src[:start]) + "solution" + string(src[end:]) + "\nvar " + entry + " = " + function + "\n", entry, nil
}

// cappedOutput drains the full stream while storing at most limit bytes.
type cappedOutput struct {
	buffer   bytes.Buffer
	limit    int
	overflow bool
}

func (w *cappedOutput) Write(p []byte) (int, error) {
	n := min(len(p), w.limit-w.buffer.Len())
	_, _ = w.buffer.Write(p[:n])
	w.overflow = w.overflow || n < len(p)
	return len(p), nil
}

func buildGradeModule(ctx context.Context, dir string) ([]byte, string, error) {
	buildCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// #nosec G204 -- executable and arguments are fixed. Only the trusted driver is named.
	cmd := exec.CommandContext(buildCtx, "go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-o", "grade.wasm", "driver.go")
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	cmd.Env = []string{
		"GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0", "GOENV=off", "GOWORK=off",
		"GOFLAGS=", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOVCS=*:off",
		"GOTELEMETRY=off", "GOMAXPROCS=2", "GOMEMLIMIT=384MiB",
	}
	for _, key := range []string{"PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "LOCALAPPDATA", "TMP", "TEMP", "TMPDIR", "GOCACHE", "XDG_CACHE_HOME"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}

	log := &cappedOutput{limit: 8 << 10}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		if buildCtx.Err() != nil {
			return nil, "", fmt.Errorf("build WASI candidate: %w", buildCtx.Err())
		}
		output := strings.TrimSpace(log.buffer.String())
		var status *exec.ExitError
		if errors.As(err, &status) && (strings.Contains(output, "candidate.go:") || strings.Contains(output, "driver.go:") || strings.Contains(output, "build constraints exclude all Go files")) {
			return nil, "candidate did not compile: " + output, nil
		}
		return nil, "", fmt.Errorf("build WASI candidate: %w (%s)", err, output)
	}
	name := filepath.Join(dir, "grade.wasm")
	info, err := os.Stat(name)
	if err != nil {
		return nil, "", err
	}
	if info.Size() > maxGradeModule {
		return nil, "compiled candidate exceeds 32 MiB", nil
	}
	module, err := os.ReadFile(name) // #nosec G304 -- output of our compiler in a fresh private directory.
	return module, "", err
}

func runGradeModule(ctx context.Context, module, inputs []byte, want []any) (bool, string, error) {
	cfg := wazero.NewRuntimeConfigInterpreter().WithMemoryLimitPages(1024).WithCloseOnContextDone(true)
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	defer func() { _ = rt.Close(context.Background()) }()
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return false, "", err
	}
	compiled, err := rt.CompileModule(ctx, module)
	if err != nil {
		if ctx.Err() != nil {
			return false, "", ctx.Err()
		}
		// wazero validates the module's initial memory before instantiation.
		if strings.Contains(err.Error(), "over limit of 1024 pages") {
			return false, "candidate exceeds the 64 MiB memory limit", nil
		}
		return false, "", fmt.Errorf("prepare WASI module: %w", err)
	}

	runCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	output := &cappedOutput{limit: maxGradeJSON}
	errout := &cappedOutput{limit: 1024}
	guest := wazero.NewModuleConfig().WithStdin(bytes.NewReader(inputs)).WithStdout(output).WithStderr(errout)
	_, err = rt.InstantiateModule(runCtx, compiled, guest)
	switch {
	case ctx.Err() != nil:
		return false, "", ctx.Err()
	case runCtx.Err() != nil:
		return false, "candidate exceeded the execution deadline", nil
	case err != nil:
		return false, fmt.Sprintf("candidate execution failed: %v %s", err, errout.buffer.String()), nil
	case output.overflow:
		return false, "candidate output exceeds 1 MiB", nil
	}
	got, err := gradeJSONArray(output.buffer.Bytes())
	if err != nil || len(got) != len(want) {
		return false, "candidate did not return one JSON value per input", nil
	}
	for i := range want {
		if !equalGradeValue(want[i], got[i]) {
			return false, fmt.Sprintf("input %d: got %s, expected %s", i+1, gradePreview(got[i]), gradePreview(want[i])), nil
		}
	}
	return true, fmt.Sprintf("%d checks passed", len(want)), nil
}

func gradeJSONArray(raw []byte) ([]any, error) {
	if len(raw) > maxGradeJSON || !json.Valid(raw) {
		return nil, errors.New("expected a valid JSON array within 1 MiB")
	}
	var values []any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // Preserve integers beyond float64's exact range.
	err := dec.Decode(&values)
	return values, err
}

// Compare JSON numbers exactly across representations such as 1 and 1.0.
// Using float64 here would merge adjacent integers above 2^53.
func equalGradeValue(want, got any) bool {
	switch w := want.(type) {
	case []any:
		g, ok := got.([]any)
		return ok && slices.EqualFunc(w, g, equalGradeValue)
	case map[string]any:
		g, ok := got.(map[string]any)
		return ok && maps.EqualFunc(w, g, equalGradeValue)
	case json.Number:
		g, ok := got.(json.Number)
		if !ok || w == g {
			return ok
		}
		exact, okW := new(big.Rat).SetString(string(w))
		actual, okG := new(big.Rat).SetString(string(g))
		return okW && okG && exact.Cmp(actual) == 0
	default:
		return want == got
	}
}

func gradePreview(value any) string {
	data, _ := json.Marshal(value) // All values came from decoding valid JSON.
	text := string(data)
	prefix := truncate(text, 160)
	if len(prefix) < len(text) {
		return prefix + "…"
	}
	return prefix
}
