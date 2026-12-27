package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/appverify"
	"github.com/GrayCodeAI/reflect/internal/procgroup"
	"github.com/GrayCodeAI/reflect/internal/safewrite"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
)

// AppVerifyTool implements the "prove it works" workflow: detect a recipe,
// persist it as the project manifest contract, and boot-smoke the app with
// bounded readiness polling. It complements ProjectVerify (build/test/lint)
// by covering the part that actually proves the app runs.
//
// Bootsmoke source priority (highest first):
//  1. .reflect/services.yaml — a project-declared dev server/build command
//     plus readiness URL, port, or log line (see appverify.Service).
//  2. The persisted manifest .reflect/verify/environment.json.
//  3. Deterministic detection from project markers.
//
// The smoke always tears the process group down (defer, every path) and
// writes a redacted evidence artifact under .reflect/verify/artifacts/.
type AppVerifyTool struct{}

// AppVerifyInput is the typed input for AppVerifyTool.
type AppVerifyInput struct {
	Action           string `json:"action"`
	Path             string `json:"path"`
	Service          string `json:"service"`
	ReadinessSeconds int    `json:"readiness_seconds"`
}

func (AppVerifyTool) Name() string      { return "AppVerify" }
func (AppVerifyTool) RiskLevel() string { return "medium" }
func (AppVerifyTool) Aliases() []string { return []string{"app-verify", "verify_app"} }
func (AppVerifyTool) Description() string {
	return "Detect how this project boots and prove it runs: infer an install/build/test/start recipe, persist it to .reflect/verify/environment.json as the verification contract, and run a bounded boot smoke check with readiness polling. A project may instead declare .reflect/services.yaml (command, build_command, readiness_url/port/readiness_log); that declaration wins. Use action=detect to inspect, action=manifest to write/update the contract, action=smoke to boot the app, poll readiness, HTTP-smoke it, always kill the process group, and record a redacted evidence artifact."
}

// Schema returns the typed input schema. Parameters() delegates to it so the
// two cannot diverge.
func (AppVerifyTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"action":            {Type: "string", Enum: []interface{}{"detect", "manifest", "smoke"}, Description: "detect infers the recipe (services.yaml wins when declared); manifest loads-or-detects and persists .reflect/verify/environment.json; smoke boots the app using the start command and polls readiness."},
			"path":              {Type: "string", Description: "Project directory (default: session working directory)."},
			"service":           {Type: "string", Description: "Named service from .reflect/services.yaml to smoke (default: first declared)."},
			"readiness_seconds": {Type: "integer", Minimum: 1, Maximum: 300, Description: "Max seconds to wait for the app to become ready during smoke (default: service timeout, else 60)."},
		},
		Required: []string{"action"},
	}
}

func (AppVerifyTool) Parameters() map[string]interface{} {
	return appVerifySchema.ToJSONSchema()
}

// appVerifySchema is the single source of truth for AppVerify's input schema.
var appVerifySchema = AppVerifyTool{}.Schema()

type smokeResult struct {
	Status          string `json:"status"` // passed | failed | skipped
	Service         string `json:"service,omitempty"`
	Source          string `json:"source,omitempty"`
	StartCmd        string `json:"start_command,omitempty"`
	SmokeKind       string `json:"smoke_kind"`
	Target          string `json:"smoke_target,omitempty"`
	HTTPStatus      int    `json:"http_status,omitempty"`
	LatencyMS       int64  `json:"latency_ms,omitempty"`
	ResponseSnippet string `json:"response_snippet,omitempty"`
	EvidencePath    string `json:"evidence_path,omitempty"`
	Duration        string `json:"duration,omitempty"`
	Error           string `json:"error,omitempty"`
}

// bootsmokeEvidence is the on-disk artifact written for every smoke run.
type bootsmokeEvidence struct {
	Status          string `json:"status"`
	Service         string `json:"service,omitempty"`
	Source          string `json:"source,omitempty"`
	StartCommand    string `json:"start_command,omitempty"`
	BuildCommand    string `json:"build_command,omitempty"`
	SmokeKind       string `json:"smoke_kind"`
	Target          string `json:"smoke_target,omitempty"`
	HTTPStatus      int    `json:"http_status,omitempty"`
	LatencyMS       int64  `json:"latency_ms,omitempty"`
	Duration        string `json:"duration,omitempty"`
	ResponseSnippet string `json:"response_snippet,omitempty"`
	LogTail         string `json:"log_tail,omitempty"`
	Error           string `json:"error,omitempty"`
	StartedAt       string `json:"started_at"`
}

func (AppVerifyTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	params, err := DecodeInput[AppVerifyInput]("AppVerify", input)
	if err != nil {
		return "", err
	}
	switch params.Action {
	case "detect", "manifest", "smoke":
	default:
		return "", fmt.Errorf("unsupported action %q (use detect, manifest, or smoke)", params.Action)
	}

	root := params.Path
	if root == "" {
		if tc := GetToolContext(ctx); tc != nil && tc.WorkingDir != "" {
			root = tc.WorkingDir
		} else {
			var err error
			root, err = os.Getwd()
			if err != nil {
				return "", fmt.Errorf("resolve working directory: %w", err)
			}
		}
	}
	if err := validatePathAllowed(ctx, root); err != nil {
		return "", err
	}

	switch params.Action {
	case "detect":
		r, _, _, err := loadSmokeRecipe(root, params.Service)
		if err != nil {
			return "", err
		}
		return encodeJSON(r)
	case "manifest":
		r, existed, err := appverify.LoadOrDetect(root)
		if err != nil {
			return "", err
		}
		path := appverify.ManifestPath(root)
		source := "detected now"
		if existed {
			source = "loaded existing"
		}
		out, err := encodeJSON(map[string]interface{}{"source": source, "path": path, "recipe": r})
		if err != nil {
			return "", err
		}
		return out, nil
	default: // smoke
		return runBootSmoke(ctx, root, params.Service, params.ReadinessSeconds)
	}
}

// loadSmokeRecipe resolves the bootsmoke recipe by source priority:
// declared services.yaml > persisted manifest > detection. The returned
// timeout is the service's declared timeout (0 when none).
func loadSmokeRecipe(root, serviceName string) (appverify.Recipe, string, int, error) {
	if appverify.HasServicesConfig(root) {
		services, err := appverify.LoadServices(root)
		if err != nil {
			return appverify.Recipe{}, "", 0, err
		}
		svc, err := appverify.PickService(services, serviceName)
		if err != nil {
			return appverify.Recipe{}, "", 0, err
		}
		return appverify.RecipeFromService(svc), "services.yaml:" + svc.Name, svc.TimeoutSeconds, nil
	}
	r, _, err := appverify.LoadOrDetect(root)
	if err != nil {
		return appverify.Recipe{}, "", 0, err
	}
	return r, "manifest/detect", 0, nil
}

// logCapture is a bounded stdout+stderr sink that also watches for a
// readiness log line. The retained tail bounds memory for chatty servers.
type logCapture struct {
	mu     sync.Mutex
	tail   []byte
	needle string
	found  bool
}

const logCaptureCap = 64 << 10

func newLogCapture(needle string) *logCapture { return &logCapture{needle: needle} }

func (l *logCapture) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tail = append(l.tail, p...)
	if len(l.tail) > logCaptureCap {
		l.tail = l.tail[len(l.tail)-logCaptureCap:]
	}
	if l.needle != "" && !l.found && strings.Contains(string(l.tail), l.needle) {
		l.found = true
	}
	return len(p), nil
}

func (l *logCapture) Found() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.found
}

func (l *logCapture) Tail() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.tail)
}

// runBootSmoke starts the recipe's start command, polls readiness until it
// succeeds or the budget expires, then always stops the process group —
// success, failure, timeout, and early-exit paths alike. Only fixed argv
// lists from the (normalized) recipe/service config are executed — no shell.
func runBootSmoke(ctx context.Context, root, serviceName string, readinessSeconds int) (string, error) {
	r, source, serviceTimeout, err := loadSmokeRecipe(root, serviceName)
	if err != nil {
		return "", err
	}
	startedAt := time.Now()
	res := smokeResult{SmokeKind: string(r.SmokeKind), Target: r.SmokeTarget(), Source: source}
	if strings.HasPrefix(source, "services.yaml:") {
		res.Service = strings.TrimPrefix(source, "services.yaml:")
	}
	evidence := bootsmokeEvidence{
		Service: res.Service, Source: source, SmokeKind: res.SmokeKind,
		Target: res.Target, StartedAt: startedAt.Format(time.RFC3339),
	}
	finish := func() (string, error) {
		res.Duration = time.Since(startedAt).Round(time.Millisecond).String()
		evidence.Duration = res.Duration
		evidence.Status = res.Status
		evidence.Error = res.Error
		evidence.HTTPStatus = res.HTTPStatus
		evidence.LatencyMS = res.LatencyMS
		evidence.ResponseSnippet = res.ResponseSnippet
		path, werr := writeBootsmokeEvidence(root, evidence)
		if werr == nil {
			res.EvidencePath = path
		}
		return encodeJSON(res)
	}

	if len(r.Start) == 0 {
		res.Status = "skipped"
		res.Error = "no start command in recipe; declare one in .reflect/services.yaml or run action=manifest after confirming how the app boots"
		return finish()
	}
	res.StartCmd = joinArgs(r.Start)
	evidence.StartCommand = res.StartCmd
	if len(r.Build) > 0 {
		evidence.BuildCommand = joinArgs(r.Build)
	}

	timeoutSecs := readinessSeconds
	if timeoutSecs <= 0 {
		timeoutSecs = serviceTimeout
	}
	if timeoutSecs <= 0 {
		timeoutSecs = 60
	}
	if timeoutSecs > 300 {
		timeoutSecs = 300
	}
	timeout := time.Duration(timeoutSecs) * time.Second

	// Optional declared build step runs before boot; a build failure is a
	// smoke failure with evidence, and nothing is started.
	if len(r.Build) > 0 {
		buildCtx, buildCancel := context.WithTimeout(ctx, timeout)
		if err := runSmokeBuild(buildCtx, root, r.Build); err != nil {
			buildCancel()
			res.Status = "failed"
			res.Error = fmt.Sprintf("build failed: %v", err)
			return finish()
		}
		buildCancel()
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout+30*time.Second)
	defer cancel()
	started := time.Now()

	cmd := exec.CommandContext(runCtx, r.Start[0], r.Start[1:]...) // #nosec G204 -- fixed argv from normalized recipe/service config; no shell
	cmd.Dir = root
	capture := newLogCapture(r.ReadinessLog)
	cmd.Stdout = capture
	cmd.Stderr = capture
	if err := procgroup.Start(cmd); err != nil {
		res.Status = "failed"
		res.Error = fmt.Sprintf("start failed: %v", err)
		return finish()
	}

	// Monitor exit without blocking readiness: a long-lived server must be
	// judged by readiness, not by Wait() (which would hang until timeout).
	doneCh := make(chan error, 1)
	go func() { doneCh <- cmd.Wait() }()
	exited := false
	var exitErr error
	// Always tear the whole process group down before returning, on every
	// path. procgroup.Kill reaps grandchildren (e.g. a shell's server
	// child) that Process.Kill would orphan holding the port.
	defer func() {
		if !exited {
			_ = procgroup.Kill(cmd.Process)
			<-doneCh
		}
	}()

	ready := false
	if r.SmokeKind == appverify.SmokeCLI {
		select {
		case exitErr = <-doneCh:
			exited = true
		case <-time.After(timeout):
			res.Error = fmt.Sprintf("command did not exit within %s", timeout)
		case <-runCtx.Done():
			if !exited {
				select {
				case exitErr = <-doneCh:
					exited = true
				default:
				}
			}
		}
	} else {
		client := &http.Client{Timeout: 2 * time.Second}
		deadline := started.Add(timeout)
	poll:
		for {
			if capture.Found() {
				ready = true
				break
			}
			if res.Target != "" {
				reqStart := time.Now()
				req, reqErr := http.NewRequestWithContext(runCtx, http.MethodGet, res.Target, nil)
				if reqErr != nil {
					res.Error = fmt.Sprintf("build readiness request: %v", reqErr)
					break poll
				}
				resp, doErr := client.Do(req)
				if doErr == nil {
					res.LatencyMS = time.Since(reqStart).Milliseconds()
					res.HTTPStatus = resp.StatusCode
					body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
					_ = resp.Body.Close()
					res.ResponseSnippet = verifyloop.Snippet(string(body), 500)
					ready = true
					break poll
				}
			}
			if time.Now().After(deadline) {
				break
			}
			select {
			case exitErr = <-doneCh:
				exited = true
				break poll
			case <-runCtx.Done():
				break poll
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	evidence.LogTail = verifyloop.Snippet(capture.Tail(), 2000)
	res.Duration = time.Since(started).Round(time.Millisecond).String()

	switch {
	case r.SmokeKind == appverify.SmokeCLI && exitErr == nil && exited:
		res.Status = "passed"
	case ready && !exited:
		res.Status = "passed"
	case exited && exitErr != nil:
		res.Status = "failed"
		ee := &exec.ExitError{}
		if errors.As(exitErr, &ee) {
			res.Error = fmt.Sprintf("app exited with code %d before/during readiness", ee.ExitCode())
		} else {
			res.Error = exitErr.Error()
		}
	case exited:
		res.Status = "failed"
		res.Error = "app exited before readiness was observed"
	default:
		res.Status = "failed"
		if res.Error == "" {
			res.Error = fmt.Sprintf("readiness not observed within %s", timeout)
		}
	}
	return finish()
}

func runSmokeBuild(ctx context.Context, root string, argv []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- fixed argv from service config; no shell
	cmd.Dir = root
	capture := newLogCapture("")
	cmd.Stdout = capture
	cmd.Stderr = capture
	if err := procgroup.Run(cmd); err != nil {
		return fmt.Errorf("%w: %s", err, verifyloop.Snippet(capture.Tail(), 1000))
	}
	return nil
}

// writeBootsmokeEvidence persists the redacted evidence artifact and
// returns its workspace-relative path.
func writeBootsmokeEvidence(root string, ev bootsmokeEvidence) (string, error) {
	data, err := json.MarshalIndent(ev, "", "  ")
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, appverify.EvidenceDir)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "bootsmoke.json")
	if err := safewrite.WriteFile(path, append(data, '\n')); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path, nil
	}
	return rel, nil
}

func joinArgs(args []string) string {
	out := ""
	for i, a := range args {
		if i > 0 {
			out += " "
		}
		out += a
	}
	return out
}
