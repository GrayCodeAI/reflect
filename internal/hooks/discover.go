package hooks

import (
	"log/slog"
	"path/filepath"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// DiscoverHookDirs returns ordered hook directories to scan for a project.
// Those of the project need folder trust.
func DiscoverHookDirs(projectRoot string) []string {
	var dirs []string
	if projectRoot != "" {
		dirs = append(
			dirs,
			filepath.Join(projectRoot, ".reflect", "hooks"),
			filepath.Join(projectRoot, ".agents", "hooks"),
			filepath.Join(projectRoot, ".claude", "hooks"),
		)
	}
	dirs = append(dirs, filepath.Join(storage.StateDir(), "hooks"))
	dirs = append(dirs, filepath.Join(storage.ConfigDir(), "hooks"))
	return dirs
}

// LoadFileHooks returns the hooks that the files of a project and the user
// define. They belong to a session, since a process can serve many projects.
func LoadFileHooks(projectRoot string) []Hook {
	var loaded []Hook
	for _, dir := range DiscoverHookDirs(projectRoot) {
		found, err := loadHooksDir(dir, projectRoot)
		if err != nil {
			slog.Warn("hooks not loaded", "dir", dir, "error", err)
		}
		loaded = append(loaded, found...)
	}
	return loaded
}
