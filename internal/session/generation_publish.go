//go:build !windows

package session

import (
	"fmt"
	"os"
	"path/filepath"
)

// Link publishes only into an unoccupied generation slot. A concurrent
// publisher leaves this process's staged file and the winner intact.
func publishGeneration(staged, target string, first bool) (bool, error) {
	if err := os.Link(staged, target); err != nil {
		return false, err
	}
	dir := filepath.Dir(target)
	dirs := []string{dir}
	if first {
		store := filepath.Dir(dir)
		dirs = append(dirs, store, filepath.Dir(store))
	}
	for _, dir := range dirs {
		if err := syncGenerationDir(dir); err != nil {
			return true, fmt.Errorf("published %s but could not sync %s: %w", target, dir, err)
		}
	}
	return true, nil
}

func syncGenerationDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}

func sealGenerationChunks(staged, target string) error {
	if err := os.Rename(staged, target); err != nil {
		return err
	}
	return syncGenerationDir(filepath.Dir(target))
}
