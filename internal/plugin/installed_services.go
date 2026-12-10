package plugin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
)

// InstalledService describes an active package contribution. Discovery does
// not run the executable. StopArgs is nil when no stop command was declared.
type InstalledService struct {
	Name       string
	Executable string
	Args       []string
	Requires   []string
	StopArgs   []string
}

// Short names have no dots, so the package and local service parts can be
// recovered even when the package name contains dots.
var serviceNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func validateServiceDeclarations(m *ManifestV2) error {
	names := make(map[string]bool, len(m.Services))
	for _, service := range m.Services {
		if !serviceNamePattern.MatchString(service.Name) || names[service.Name] {
			return fmt.Errorf("plugin %q: invalid or duplicate service name %q", m.Name, service.Name)
		}
		names[service.Name] = true
		if !filepath.IsLocal(service.Command) {
			return fmt.Errorf("plugin %q service %q requires a package-relative executable", m.Name, service.Name)
		}
	}
	return nil
}

// InstalledServices resolves service declarations from the active, winning
// installation of each package visible in cwd. Optional package names limit
// validation and discovery to the requested providers.
func InstalledServices(cwd string, packageNames ...string) ([]InstalledService, error) {
	packages, err := installedPackages(cwd)
	if err != nil {
		return nil, err
	}
	var out []InstalledService
	for _, p := range packages {
		m := p.manifest
		if p.state != StateActive || len(m.Services) == 0 || (len(packageNames) > 0 && !slices.Contains(packageNames, m.Name)) {
			continue
		}
		// Consent gate (see InstalledTools): changed capabilities withhold
		// the package's services at load time. This lookup is for
		// explicitly selected packages, so deny loudly rather than
		// silently dropping the declaration.
		if err := gatePackageConsent(context.Background(), p.dir, p.manifest, true); err != nil {
			return nil, fmt.Errorf("plugin %q: %w", m.Name, err)
		}
		if err := validateServiceDeclarations(m); err != nil {
			return nil, err
		}
		if err := checkDependencies(p, packages); err != nil {
			return nil, err
		}
		// installedPackages supplies absolute paths. Resolve the package root as
		// well as the entrypoint so a symlink on either side is handled consistently.
		root, err := filepath.EvalSymlinks(p.dir)
		if err != nil {
			return nil, err
		}
		for _, service := range m.Services {
			exe, err := serviceExecutable(root, service.Command)
			if err != nil {
				return nil, fmt.Errorf("plugin %q service %q: %w", m.Name, service.Name, err)
			}
			out = append(out, InstalledService{
				Name: "package." + m.Name + "." + service.Name, Executable: exe,
				Args: service.Args, Requires: service.Requires, StopArgs: service.StopArgs,
			})
		}
	}
	return out, nil
}

func serviceExecutable(root, command string) (string, error) {
	path, err := filepath.EvalSymlinks(filepath.Join(root, command))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("service executable escapes package: %s", command)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0) {
		return "", fmt.Errorf("service command must be an executable regular file: %s", command)
	}
	return path, nil
}
