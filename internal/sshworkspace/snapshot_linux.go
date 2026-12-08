//go:build linux

package sshworkspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// A readonly bind of the original directory would also expose nested mounts,
// special files and sockets to ordinary process file access. Materialize just
// the regular, single-link files which this helper can open underneath its fd.
func (h *helper) runSnapshot(ctx context.Context, argv []string) (Result, error) {
	dir, err := os.MkdirTemp("", "reflect-ssh-command-")
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	budget := snapshotBudget{entries: 4096, bytes: 64 << 20}
	if err := h.copyDirectory(ctx, dir, ".", &budget); err != nil {
		return Result{}, err
	}
	root, err := os.Open(dir)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = root.Close() }()
	return h.launch(ctx, root, argv)
}

type snapshotBudget struct {
	entries int
	bytes   int64
}

func (h *helper) copyDirectory(ctx context.Context, to, from string, b *snapshotBudget) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.Count(from, "/") > 48 {
		return errors.New("workspace exceeds snapshot depth")
	}
	d, err := h.open(from, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	entries, err := d.ReadDir(b.entries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(entries) > b.entries {
		return errors.New("workspace exceeds 4096 snapshot entries")
	}
	b.entries -= len(entries)
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if protectedEntry(e.Name()) {
			continue
		}
		p := path.Join(from, e.Name())
		dest := filepath.Join(to, e.Name())
		if e.IsDir() {
			if err := os.Mkdir(dest, 0o700); err != nil {
				return err
			}
			if err := h.copyDirectory(ctx, dest, p, b); err != nil {
				return err
			}
			continue
		}
		if !e.Type().IsRegular() {
			return fmt.Errorf("unsupported workspace entry %q", p)
		}
		if err := h.copyRegular(p, dest, b); err != nil {
			return err
		}
	}
	return nil
}

func (h *helper) openRegular(p string) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	pinned, err := h.open(p, unix.O_PATH)
	if err != nil {
		return nil, st, err
	}
	defer func() { _ = pinned.Close() }()
	if err = unix.Fstat(int(pinned.Fd()), &st); err != nil {
		return nil, st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		return nil, st, errors.New("expected a regular file with one link")
	}
	f, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", pinned.Fd()))
	return f, st, err
}

func (h *helper) copyRegular(source, dest string, b *snapshotBudget) error {
	f, st, err := h.openRegular(source)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if st.Size > b.bytes {
		return errors.New("workspace exceeds 64 MiB snapshot limit")
	}
	mode := os.FileMode(0o600)
	if st.Mode&0o111 != 0 {
		mode = 0o700
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(f, b.bytes+1))
	err = errors.Join(err, out.Close())
	if err != nil {
		return err
	}
	if n > b.bytes {
		return errors.New("workspace exceeds 64 MiB snapshot limit")
	}
	b.bytes -= n
	return nil
}
