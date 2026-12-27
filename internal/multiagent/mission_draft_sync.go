package mission

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// A journal rename and the Git branch live on potentially different devices.
// Flush each publication step before starting the next one. The test harness
// reconstructs the durable subset at each of these boundaries.
type draftFlush func(string) error

func syncDraftPath(path string) error {
	// Windows cannot flush a directory through os.File.Sync. Keep the
	// existing file sync in installtxn and use Git's own fsync there.
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}

// New directories need their own parent entries flushed, bottom up.
func (flush draftFlush) directories(dir, root string) error {
	dir, root = filepath.Clean(dir), filepath.Clean(root)
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return errors.New("invalid recovery directory")
	}
	for {
		if err := flush(dir); err != nil {
			return err
		}
		if dir == root {
			return nil
		}
		dir = filepath.Dir(dir)
	}
}

func (flush draftFlush) pending(m *Mission) error {
	// WriteFileAtomically already synced the contents before renaming.
	return flush.directories(m.draftDir(), storage.StateDir())
}

// Git may reuse loose objects previously written by the worker with weaker
// durability settings. Flush the delta, including the staged parent, without
// scanning every object in the project. Packed objects are handled by Git.
func (flush draftFlush) objects(ctx context.Context, dir string, d Draft) error {
	root, err := reviewGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return err
	}
	list, err := os.CreateTemp("", "reflect-object-list-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(list.Name()) }()
	defer func() { _ = list.Close() }()
	g := scratchGit{dir: dir}
	if _, err := g.run(ctx, nil, list, "rev-list", "--objects", "--no-object-names", "--missing=error", d.Commit, "^"+d.Base); err != nil {
		return err
	}
	if _, err := list.Seek(0, 0); err != nil {
		return err
	}
	dirs := make(map[string]bool)
	scan := bufio.NewScanner(list)
	for scan.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := scan.Text()
		if !fullObjectID.MatchString(id) {
			return errors.New("invalid object in recovery history")
		}
		folder := filepath.Join(root, id[:2])
		err := flush(filepath.Join(folder, id[2:]))
		if errors.Is(err, os.ErrNotExist) {
			// The object may already be packed or supplied by an alternate.
			if _, checkErr := reviewGit(ctx, dir, "cat-file", "-e", id); checkErr != nil {
				return checkErr
			}
			continue
		}
		if err != nil {
			return err
		}
		dirs[folder] = true
	}
	if err := scan.Err(); err != nil {
		return err
	}
	for dir := range dirs {
		if err := flush(dir); err != nil {
			return err
		}
	}
	return flush(root)
}

func (flush draftFlush) branch(ctx context.Context, dir string, d Draft) error {
	root, err := reviewGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	path := filepath.Join(root, "refs", "heads", d.Branch)
	if err := flush(path); errors.Is(err, os.ErrNotExist) {
		// Git can pack refs between an interruption and --finish.
		path = filepath.Join(root, "packed-refs")
		if err := flush(path); err != nil {
			return fmt.Errorf("cannot sync recovery reference: %w", err)
		}
	} else if err != nil {
		return err
	}
	if err := flush.directories(filepath.Dir(path), root); err != nil {
		return err
	}
	tip, err := draftRef(ctx, dir, d.Branch)
	if err != nil {
		return err
	}
	if tip != d.Commit {
		return errors.New("recovery branch is missing or has moved. Inspect the branch and retained checkout before retrying")
	}
	return ctx.Err()
}
