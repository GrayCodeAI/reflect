package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var marketplaceRepoPart = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

// GenerateMarketplaceIndex builds the native discovery index from explicit local package roots or plugin.json files.
func GenerateMarketplaceIndex(ctx context.Context, paths []string) ([]byte, error) {
	if len(paths) == 0 {
		return nil, errors.New("provide at least one plugin directory or plugin.json")
	}
	index := MarketplaceIndex{Version: 1}
	seen := make(map[string]bool)
	for _, path := range paths {
		entry, err := marketplacePackage(ctx, path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		key := strings.ToLower(entry.Name)
		if seen[key] {
			return nil, fmt.Errorf("duplicate plugin name %q", entry.Name)
		}
		seen[key] = true
		index.Plugins = append(index.Plugins, entry)
	}
	sort.Slice(index.Plugins, func(i, j int) bool {
		return strings.ToLower(index.Plugins[i].Name) < strings.ToLower(index.Plugins[j].Name)
	})
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(data)+1 > maxRemoteIndexBytes {
		return nil, fmt.Errorf("index exceeds the marketplace limit of %d bytes", maxRemoteIndexBytes)
	}
	return append(data, '\n'), nil
}

func marketplacePackage(ctx context.Context, path string) (MarketplaceEntry, error) {
	var entry MarketplaceEntry
	info, err := os.Stat(path)
	if err != nil {
		return entry, err
	}
	dir := path
	if !info.IsDir() {
		if filepath.Base(path) != "plugin.json" {
			return entry, errors.New("expected a package directory or plugin.json")
		}
		dir = filepath.Dir(path)
	}
	// The installer accepts legacy command/bridge packages as well as V2 packages.
	if _, err := LoadManifest(dir); err != nil {
		return entry, err
	}
	m, err := ParseManifestV2(dir)
	if err != nil {
		return entry, err
	}
	if issues := ValidateManifestIdentity(m.Name, m.Version); len(issues) != 0 {
		return entry, errors.New(strings.Join(issues, ", "))
	}
	if err := validateServiceDeclarations(m); err != nil {
		return entry, err
	}
	if err := validateWebCards(m); err != nil {
		return entry, err
	}
	repo := m.Repository
	if repo == "" {
		// Pin the Git directory so a nested package cannot inherit a parent repo's origin.
		git := exec.CommandContext(ctx, "git", "--git-dir", filepath.Join(dir, ".git"), "config", "--local", "--no-includes", "--get", "remote.origin.url") // #nosec G204 -- explicit local Git directory, fixed config key.
		raw, err := git.Output()
		if err != nil {
			return entry, errors.New("set repository in plugin.json or configure the package root's Git origin")
		}
		repo = strings.TrimSpace(string(raw))
	}
	if !validMarketplaceRepository(repo) {
		// Do not echo a repository URL that may include a credential.
		return entry, errors.New("repository must be a credential-free HTTPS Git URL or owner/repository")
	}
	return MarketplaceEntry{Name: m.Name, Description: m.Description, Version: m.Version, Repo: repo}, nil
}

func validMarketplaceRepository(repo string) bool {
	var path string
	if strings.HasPrefix(repo, "https://") {
		u, err := url.Parse(repo)
		if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(repo, "?#%") {
			return false
		}
		path = strings.TrimPrefix(u.Path, "/")
	} else {
		if strings.Count(repo, "/") != 1 {
			return false
		}
		path = repo
	}
	for _, part := range strings.Split(path, "/") {
		if !marketplaceRepoPart.MatchString(part) || part == "." || part == ".." {
			return false
		}
	}
	return true
}
