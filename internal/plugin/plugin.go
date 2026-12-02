package plugin

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/installtxn"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Manifest defines a reflect plugin.
type Manifest struct {
	root        string
	Name        string       `json:"name"`
	Version     string       `json:"version"`
	Description string       `json:"description,omitempty"`
	Author      string       `json:"author,omitempty"`
	Commands    []CommandDef `json:"commands,omitempty"`
	Skills      []string     `json:"skills,omitempty"`
	Hooks       []HookDef    `json:"hooks,omitempty"`
	Bridge      *BridgeDef   `json:"bridge,omitempty"`
}

// BridgeDef defines a shell-based bridge plugin that wraps an external CLI binary.
// This lets community plugins integrate CLI tools without writing Go code.
type BridgeDef struct {
	Command string            `json:"command"`        // executable name or path
	Args    []string          `json:"args,omitempty"` // default arguments prepended to each call
	Env     map[string]string `json:"env,omitempty"`  // extra environment variables
}

// CommandDef defines a plugin-provided command.
type CommandDef struct {
	root        string
	Name        string `json:"name"`
	Description string `json:"description"`
	Script      string `json:"script,omitempty"`
}

// HookDef defines a plugin hook.
type HookDef struct {
	root     string
	owner    string
	Priority int    `json:"priority,omitempty"`
	Async    bool   `json:"async,omitempty"`
	Event    string `json:"event"`
	Command  string `json:"command"`
}

// Validate checks if a manifest is valid.
func (m *Manifest) Validate() error {
	if m.Name == "" {
		return fmt.Errorf("plugin name is required")
	}
	if m.Version == "" {
		return fmt.Errorf("plugin version is required")
	}
	for _, cmd := range m.Commands {
		if cmd.Name == "" {
			return fmt.Errorf("command name is required")
		}
	}
	if m.Bridge != nil && m.Bridge.Command == "" {
		return fmt.Errorf("bridge command is required when bridge is set")
	}
	return nil
}

// PluginsStateDir is the user-scope plugins install root.
func PluginsStateDir() string {
	return pluginsDir()
}

func pluginsDir() string {
	return filepath.Join(storage.StateDir(), "plugins")
}

// LoadManifest loads a plugin manifest from a directory.
func LoadManifest(dir string) (*Manifest, error) {
	path := filepath.Join(dir, "plugin.json")
	data, err := readBoundedManifestFile(path)
	if err != nil {
		return nil, fmt.Errorf("read plugin.json: %w", err)
	}
	if dup := findDuplicateJSONKey(data); dup != "" {
		return nil, fmt.Errorf("parse plugin.json: duplicate key %q", dup)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse plugin.json: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// List returns all installed plugins.
func List() ([]*Manifest, error) {
	dir := pluginsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []*Manifest
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		m, err := LoadManifest(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

// Install installs a plugin from a directory.
func Install(srcDir string) error {
	_, err := installPackage(srcDir, "", true)
	return err
}

func installPackage(srcDir, expectedName string, overwrite bool) (string, error) {
	stage, cleanup, err := installtxn.StageDir(pluginsDir())
	if err != nil {
		return "", err
	}
	defer cleanup()
	if err := copyPluginPackage(srcDir, stage); err != nil {
		return "", err
	}
	m, err := LoadManifest(stage)
	if err != nil {
		return "", err
	}
	if expectedName != "" && m.Name != expectedName {
		return "", fmt.Errorf("expected plugin %q, found manifest for %q", expectedName, m.Name)
	}
	if issues := ValidateManifestIdentity(m.Name, m.Version); len(issues) > 0 {
		return "", fmt.Errorf("invalid plugin identity: %s", strings.Join(issues, "; "))
	}
	v2, err := ParseManifestV2(stage)
	if err != nil {
		return "", err
	}
	if err := validateServiceDeclarations(v2); err != nil {
		return "", err
	}
	if err := validateWebCards(v2); err != nil {
		return "", err
	}
	if _, err := DiscoverComponents(stage); err != nil {
		return "", err
	}
	issues := criticalPluginIssues(ScanPlugin(stage))
	issues = append(issues, criticalManifestIssues(m)...)
	if len(issues) > 0 {
		return "", fmt.Errorf("plugin security scan failed: %s", strings.Join(issues, "; "))
	}
	unlock, err := installtxn.Lock(pluginsDir())
	if err != nil {
		return "", err
	}
	defer unlock()
	dest := filepath.Join(pluginsDir(), m.Name)
	if !overwrite {
		if _, err := os.Lstat(dest); err == nil {
			return "", fmt.Errorf("plugin directory already exists: %s", dest)
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
	if err := installtxn.CommitDir(dest, stage, func() error { return nil }); err != nil {
		return "", err
	}
	return dest, nil
}

// Copy the complete package, preserving MCP/skill metadata and executable
// helpers. Stage before validation so a failed update leaves the old install.
func copyPluginPackage(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if entry.Name() == ".git" && entry.IsDir() {
			return filepath.SkipDir
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("plugin package contains symlink: %s", rel)
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("plugin package contains non-regular file: %s", rel)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if info.Mode()&0o111 != 0 {
			mode = 0o700
		}
		return os.WriteFile(target, data, mode)
	})
}

func criticalPluginIssues(issues []SecurityIssue) []string {
	var out []string
	for _, issue := range issues {
		if strings.EqualFold(issue.Severity, "critical") {
			out = append(out, issue.Message)
		}
	}
	return out
}

func criticalManifestIssues(m *Manifest) []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, cmd := range m.Commands {
		if containsShellInjection(cmd.Script) {
			out = append(out, fmt.Sprintf("command %q script contains potential shell injection pattern", cmd.Name))
		}
	}
	for _, hook := range m.Hooks {
		if containsShellInjection(hook.Command) {
			out = append(out, fmt.Sprintf("hook %q command contains potential shell injection pattern", hook.Event))
		}
	}
	return out
}

// Uninstall removes a plugin.
func Uninstall(name string) error {
	if !manifestNamePattern.MatchString(name) {
		return fmt.Errorf("invalid plugin name %q", name)
	}
	dir := filepath.Join(pluginsDir(), name)
	return removePluginDir(dir, []string{pluginsDir()}, name)
}

// removePluginDir accepts only a direct child of an installation root. Pinning
// that root also prevents removal from following a swapped parent symlink.
func removePluginDir(path string, roots []string, name string) error {
	target, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	for _, dir := range roots {
		base, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(base, target)
		if err != nil || rel == "." || rel == ".." || filepath.Base(rel) != rel {
			continue
		}
		unlock, err := installtxn.Lock(base)
		if err != nil {
			return err
		}
		defer unlock()
		root, err := os.OpenRoot(base)
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		releaseState, err := lockPreferences()
		if err != nil {
			return err
		}
		defer releaseState()
		// Clear approval before removing the executable so a later installation
		// at this path starts with the normal discovery defaults.
		if err := os.Remove(preferencePath(target, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return root.RemoveAll(rel)
	}
	return fmt.Errorf("plugin path %q is outside installation roots", path)
}

// Summary returns a formatted summary of installed plugins.
func Summary() string {
	plugins, err := List()
	if err != nil || len(plugins) == 0 {
		return "No plugins installed."
	}
	var out string
	for _, p := range plugins {
		out += fmt.Sprintf("%s@%s", p.Name, p.Version)
		if p.Description != "" {
			out += " - " + p.Description
		}
		out += "\n"
	}
	return out
}
