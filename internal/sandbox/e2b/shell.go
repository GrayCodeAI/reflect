// Package e2b runs individual Bash calls in short-lived E2B cloud sandboxes.
package e2b

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const api = "https://api.e2b.app"

// Config describes the remote environment. Credentials come from E2B_API_KEY.
type Config struct {
	Template       string `json:"template,omitempty"`
	RemoteCWD      string `json:"remote_cwd,omitempty"`
	TimeoutSeconds uint32 `json:"timeout_seconds,omitempty"`
}

type Shell struct {
	config Config
	client *http.Client
}

// New validates the profile without contacting E2B or reading credentials.
func New(config Config) (*Shell, error) {
	config.Template = strings.TrimSpace(config.Template)
	if config.Template == "" {
		config.Template = "base"
	}
	if config.RemoteCWD != "" && (!path.IsAbs(config.RemoteCWD) || strings.ContainsRune(config.RemoteCWD, 0)) {
		return nil, errors.New("E2B remote_cwd must be an absolute Linux path")
	}
	if config.TimeoutSeconds == 0 {
		config.TimeoutSeconds = 300
	}
	return &Shell{config: config, client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}}, nil
}

type instance struct {
	ID      string `json:"sandboxID"`
	Domain  string `json:"domain"`
	Token   string `json:"envdAccessToken"`
	Version string `json:"envdVersion"`
}

var sandboxID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// Run provisions one sandbox, streams a command there, and releases it.
// The local workspace argument is deliberately excluded from every request.
func (s *Shell) Run(ctx context.Context, _ string, command string) (output string, runErr error) {
	key := strings.TrimSpace(os.Getenv("E2B_API_KEY"))
	if key == "" {
		return "", errors.New("shell.e2b requires E2B_API_KEY")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.config.TimeoutSeconds)*time.Second)
	defer cancel()
	payload := struct {
		Template string `json:"templateID"`
		Timeout  uint32 `json:"timeout"`
	}{s.config.Template, s.config.TimeoutSeconds}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api+"/v2/sandboxes", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("X-API-KEY", key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", strings.ToLower(rand.Text()))
	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("provision E2B sandbox: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("provision E2B sandbox: HTTP %d", resp.StatusCode)
	}
	var vm instance
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&vm); err != nil {
		return "", fmt.Errorf("read E2B sandbox: %w", err)
	}
	if !sandboxID.MatchString(vm.ID) {
		return "", errors.New("E2B returned an invalid sandbox ID")
	}
	defer func() {
		// The process context can already be cancelled. Cleanup uses its own
		// bounded deadline; the sandbox timeout also limits orphaned instances
		// if a provisioning response or cleanup request is lost.
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		if err := s.kill(cleanup, key, vm.ID); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}()
	if vm.Token == "" {
		return "", errors.New("E2B returned no envd access token")
	}
	if vm.Domain == "" {
		vm.Domain = "e2b.app"
	}
	switch vm.Domain {
	case "e2b.app", "e2b.dev", "e2b.pro":
	default:
		return "", errors.New("E2B returned an unsupported hosted sandbox domain")
	}
	if !semver.IsValid("v"+vm.Version) || semver.Compare("v"+vm.Version, "v0.3.0") < 0 {
		return "", errors.New("shell.e2b requires envd 0.3.0 or newer")
	}
	return s.runProcess(ctx, vm, command)
}

func (s *Shell) kill(ctx context.Context, key, id string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, api+"/sandboxes/"+id, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-KEY", key)
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("release E2B sandbox %s: %w", id, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		return fmt.Errorf("release E2B sandbox %s: HTTP %d", id, resp.StatusCode)
	}
	return nil
}
