package plugin

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/installtxn"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// installedPackage is the winning installation for a manifest identity. An
// activation preference is bound to this package's location so trusting a
// managed or user installation cannot activate a same-name project copy.
type installedPackage struct {
	scope    Scope
	dir      string
	manifest *ManifestV2
	state    PluginState
}

func preferencePath(dir, name string) string {
	key := sha256.Sum256([]byte(filepath.Clean(dir) + "\x00" + name))
	return filepath.Join(storage.StateDir(), "plugin-activation", fmt.Sprintf("%x", key))
}

func lockPreferences() (func(), error) {
	dir := filepath.Join(storage.StateDir(), "plugin-activation")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return installtxn.Lock(dir)
}

func packagePreference(dir, name string) (PluginState, error) {
	path := preferencePath(dir, name)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return StateDiscovered, nil
	}
	if err != nil {
		return "", err
	}
	switch state := PluginState(strings.TrimSpace(string(data))); state {
	case StateActive, StateDisabled:
		return state, nil
	default:
		return "", fmt.Errorf("invalid plugin activation state in %s", path)
	}
}

func installedPackages(projectRoot string) ([]installedPackage, error) {
	var out []installedPackage
	seen := make(map[string]bool)
	for _, scope := range DiscoverScopeDirs(projectRoot) {
		base, err := filepath.Abs(scope.Path)
		if err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(base)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			dir := filepath.Join(base, entry.Name())
			m, err := ParseManifestV2(dir)
			if err != nil || len(ValidateManifestIdentity(m.Name, m.Version)) != 0 || seen[m.Name] {
				continue
			}
			seen[m.Name] = true
			state, err := packagePreference(dir, m.Name)
			if err != nil {
				return nil, err
			}
			out = append(out, installedPackage{scope.Scope, dir, m, state})
		}
	}
	return out, nil
}

var installedToolName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// ValidToolName reports whether an extension name can be used on the tool wire.
func ValidToolName(name string) bool { return installedToolName.MatchString(name) }

func (p installedPackage) validateTools() error {
	m := p.manifest
	if m.Mode != "subprocess" && m.Mode != "daemon" {
		return fmt.Errorf("plugin %q has unknown mode %q", m.Name, m.Mode)
	}
	if m.Mode == "daemon" {
		if m.Entrypoint == "" {
			return fmt.Errorf("plugin %q has no daemon entrypoint", m.Name)
		}
		if err := withinPlugin(p.dir, m.Entrypoint); err != nil {
			return err
		}
	}
	seen := make(map[string]bool)
	for _, t := range m.Tools {
		key := strings.ToLower(t.Name)
		if !ValidToolName(t.Name) || seen[key] {
			return fmt.Errorf("invalid or duplicate tool %q in plugin %q", t.Name, m.Name)
		}
		seen[key] = true
		if m.Mode == "subprocess" && strings.TrimSpace(t.Command) == "" {
			return fmt.Errorf("tool %s/%s has no command", m.Name, t.Name)
		}
		if t.TimeoutSeconds < 0 || int64(t.TimeoutSeconds) > math.MaxInt64/int64(time.Second) {
			return fmt.Errorf("tool %s/%s has an invalid timeout", m.Name, t.Name)
		}
	}
	return nil
}

func checkDependencies(p installedPackage, packages []installedPackage) error {
	for _, dep := range p.manifest.Dependencies {
		found := false
		for _, other := range packages {
			if other.manifest.Name == dep && other.state == StateActive {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("plugin %q requires active plugin %q", p.manifest.Name, dep)
		}
	}
	return nil
}

// SetInstalledEnabled persists the user's choice for subsequent sessions. It
// performs no plugin execution. Tools become usable only after explicit activation.
func SetInstalledEnabled(cwd, name string, enabled bool) error {
	unlock, err := lockPreferences()
	if err != nil {
		return err
	}
	defer unlock()
	packages, err := installedPackages(cwd)
	if err != nil {
		return err
	}
	for _, p := range packages {
		if p.manifest.Name != name {
			continue
		}
		state := StateDisabled
		if enabled {
			if err := validateWebCards(p.manifest); err != nil {
				return err
			}
			if err := validateServiceDeclarations(p.manifest); err != nil {
				return err
			}
			if err := p.validateTools(); err != nil {
				return err
			}
			if err := checkDependencies(p, packages); err != nil {
				return err
			}
			// Explicit activation is the user's consent moment: record the
			// approved capability hash so a later manifest change is gated
			// at load time instead of silently taking effect.
			if err := approvePackageConsent(p.dir, p.manifest); err != nil {
				return fmt.Errorf("record extension consent for %q: %w", name, err)
			}
			state = StateActive
		}
		return installtxn.WriteFileAtomically(preferencePath(p.dir, name), []byte(string(state)+"\n"), 0o600)
	}
	return fmt.Errorf("plugin %q is not installed in a visible scope", name)
}

// InstalledStatus describes the persisted state of each visible installation.
func InstalledStatus(cwd string) ([]PluginStatus, error) {
	packages, err := installedPackages(cwd)
	if err != nil {
		return nil, err
	}
	out := make([]PluginStatus, 0, len(packages))
	for _, p := range packages {
		out = append(out, PluginStatus{Name: p.manifest.Name, Version: p.manifest.Version, State: p.state, ToolCount: len(p.manifest.Tools), HookCount: len(p.manifest.Hooks)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// InstalledTools materializes schemas without starting processes. Execute runs
// only after the normal tool dispatch and external-tool permission checks.
func InstalledTools(cwd string) ([]*PluginToolAdapter, error) {
	packages, err := installedPackages(cwd)
	if err != nil {
		return nil, err
	}
	dm := &DynamicPluginManager{plugins: make(map[string]*DynamicPlugin)}
	var out []*PluginToolAdapter
	seen := make(map[string]bool)
	for _, p := range packages {
		if p.state != StateActive || len(p.manifest.Tools) == 0 {
			continue
		}
		// Consent gate: an active package whose capability set changed
		// since approval contributes no tools this session (fail closed).
		// BaselineNew covers packages activated before consent recording
		// existed; activation itself now records the hash.
		if err := gatePackageConsent(context.Background(), p.dir, p.manifest, true); err != nil {
			slog.Warn("plugin tools withheld pending extension consent", "plugin", p.manifest.Name, "error", err)
			continue
		}
		// Turning off or updating another plugin can break this one. That
		// costs its tools, not the session.
		if err := errors.Join(p.validateTools(), checkDependencies(p, packages)); err != nil {
			slog.Warn("plugin tools left out", "plugin", p.manifest.Name, "error", err)
			continue
		}
		dp := &DynamicPlugin{Plugin: *manifestV2ToPlugin(p.manifest, p.dir), ManifestV2: p.manifest, State: StateActive}
		dm.plugins[dp.Name] = dp
		for _, t := range dp.Tools {
			adapter := &PluginToolAdapter{plugin: dp, tool: t, manager: dm}
			key := strings.ToLower(adapter.Name())
			if seen[key] {
				slog.Warn("plugin tool left out: another plugin provides it", "plugin", p.manifest.Name, "tool", adapter.Name())
				continue
			}
			seen[key] = true
			out = append(out, adapter)
		}
	}
	return out, nil
}

// ErrBundleUnavailable identifies a package that still needs installation or activation.
var ErrBundleUnavailable = errors.New("harness bundle unavailable")

// InstalledProfileBundle reads a selected profile contribution from the active
// winning package. The caller resolves the JSON as profile data, with root
// available for explicit package-relative command paths.
func InstalledProfileBundle(cwd, name string) (data []byte, root string, err error) {
	packages, err := installedPackages(cwd)
	if err != nil {
		return nil, "", err
	}
	for _, p := range packages {
		if p.manifest.Name != name {
			continue
		}
		if p.state != StateActive {
			return nil, "", fmt.Errorf("%w: plugin %q must be activated before loading its harness bundle", ErrBundleUnavailable, name)
		}
		if err := gatePackageConsent(context.Background(), p.dir, p.manifest, true); err != nil {
			return nil, "", fmt.Errorf("%w: plugin %q: %w", ErrBundleUnavailable, name, err)
		}
		if err := checkDependencies(p, packages); err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrBundleUnavailable, err)
		}
		rel := p.manifest.HarnessBundle
		if !filepath.IsLocal(rel) || filepath.Ext(rel) != ".json" {
			return nil, "", fmt.Errorf("plugin %q must declare a package-relative .json harness_bundle", name)
		}
		root, err := filepath.EvalSymlinks(p.dir)
		if err != nil {
			return nil, "", err
		}
		handle, err := os.OpenRoot(root)
		if err != nil {
			return nil, "", err
		}
		defer func() { _ = handle.Close() }()
		info, err := handle.Stat(rel)
		if err != nil {
			return nil, "", fmt.Errorf("plugin %q harness bundle: %w", name, err)
		}
		if !info.Mode().IsRegular() || info.Size() > maxManifestBytes {
			return nil, "", fmt.Errorf("plugin %q harness bundle must be a regular file of at most %d bytes", name, maxManifestBytes)
		}
		f, err := handle.Open(rel)
		if err != nil {
			return nil, "", err
		}
		defer func() { _ = f.Close() }()
		bundle, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
		if err != nil {
			return nil, "", err
		}
		if len(bundle) > maxManifestBytes {
			return nil, "", fmt.Errorf("plugin %q harness bundle exceeds %d bytes", name, maxManifestBytes)
		}
		return bundle, root, nil
	}
	return nil, "", fmt.Errorf("%w: plugin %q is not installed in a visible scope", ErrBundleUnavailable, name)
}
