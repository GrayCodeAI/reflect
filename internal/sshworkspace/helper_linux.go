//go:build linux

package sshworkspace

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

type helper struct {
	id, directory string
	root          *os.File
	write, run    bool
	launch        func(context.Context, *os.File, []string) (Result, error)
}

// OpenHelper pins the operator's workspace directory. Every client request
// resolves from that fd, even if another process renames the directory.
func OpenHelper(root string, write, run bool) (Handler, io.Closer, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) == "/" {
		return nil, nil, errors.New("an absolute, dedicated workspace directory is required")
	}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	f := os.NewFile(uintptr(fd), "workspace")
	const requiredStats = unix.STATX_INO | unix.STATX_BTIME
	var st unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, requiredStats, &st); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if st.Mask&requiredStats != requiredStats {
		_ = f.Close()
		return nil, nil, errors.New("remote filesystem must expose the checkout directory inode and birth time")
	}
	// Bind the pin to this machine, physical directory and configured checkout.
	// Directory replacement or relocation requires an explicit fresh session.
	directory, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	machine, err := os.ReadFile("/etc/machine-id")
	mid, decodeErr := hex.DecodeString(strings.TrimSpace(string(machine)))
	if err != nil || decodeErr != nil || len(mid) != 16 || [16]byte(mid) == ([16]byte{}) {
		_ = f.Close()
		return nil, nil, errors.New("remote workspace requires a stable Linux machine ID")
	}
	pin := sha256.Sum256(fmt.Appendf(nil, "reflect-ssh-workspace-v2\x00%x\x00%s\x00%d:%d:%d:%d:%d", mid, directory, st.Dev_major, st.Dev_minor, st.Ino, st.Btime.Sec, st.Btime.Nsec))
	h := &helper{root: f, directory: directory, id: hex.EncodeToString(pin[:]), write: write, run: run, launch: runSandbox}
	return h.handle, f, nil
}

func protectedEntry(name string) bool { return name == ".git" || name == ".ssh" || name == ".gnupg" }

func safePath(p string) error {
	for _, part := range strings.Split(p, "/") {
		if protectedEntry(part) {
			return errors.New("workspace metadata directory is private")
		}
	}
	if !fs.ValidPath(p) || len(p) > 4096 || strings.ContainsAny(p, "\\\x00\r\n") {
		return errors.New("use a workspace-relative POSIX path")
	}
	return nil
}

// openat2 prohibits traversal through symlinks, proc magic links and nested
// mounts, and fails closed on kernels which cannot enforce these restrictions.
func (h *helper) open(p string, flags int) (*os.File, error) {
	if err := safePath(p); err != nil {
		return nil, err
	}
	if flags&unix.O_PATH == 0 {
		flags |= unix.O_NONBLOCK
	}
	fd, err := unix.Openat2(int(h.root.Fd()), p, &unix.OpenHow{
		Flags:   uint64(flags | unix.O_CLOEXEC),
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), p), nil
}

func (h *helper) handle(ctx context.Context, op string, in Input) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if op != "hello" && (in.workspace == "" || in.workspace != h.id) {
		return Result{}, errors.New("remote workspace identity changed; reopen the session")
	}
	switch op {
	case "hello":
		f, err := h.open(".", unix.O_RDONLY|unix.O_DIRECTORY)
		if err != nil {
			return Result{}, fmt.Errorf("workspace isolation unavailable: %w", err)
		}
		_ = f.Close()
		out := Result{CanWrite: h.write, Workspace: h.id, Directory: h.directory}
		if h.run {
			probe, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			res, err := h.launch(probe, h.root, []string{"/usr/bin/true"})
			out.CanRun = err == nil && res.ExitCode != nil && *res.ExitCode == 0
		}
		return out, nil
	case "list":
		p := in.Path
		if p == "" {
			p = "."
		}
		d, err := h.open(p, unix.O_RDONLY|unix.O_DIRECTORY)
		if err != nil {
			return Result{}, err
		}
		defer func() { _ = d.Close() }()
		es, err := d.ReadDir(257)
		if err != nil && !errors.Is(err, io.EOF) {
			return Result{}, err
		}
		if len(es) > 256 {
			return Result{}, errors.New("directory exceeds 256 entries")
		}
		out := Result{Entries: make([]Entry, 0, len(es))}
		for _, e := range es {
			if protectedEntry(e.Name()) {
				continue
			}
			kind := "other"
			if e.IsDir() {
				kind = "directory"
			} else if e.Type().IsRegular() {
				kind = "file"
			}
			out.Entries = append(out.Entries, Entry{Name: e.Name(), Kind: kind})
		}
		slices.SortFunc(out.Entries, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
		return out, nil
	case "read":
		return h.read(in.Path)
	case "write":
		if !h.write {
			return Result{}, errors.New("remote writes are disabled")
		}
		return h.replace(ctx, in)
	case "run":
		if !h.run {
			return Result{}, errors.New("remote processes are disabled")
		}
		if err := validateArgv(in.Argv); err != nil {
			return Result{}, err
		}
		return h.runSnapshot(ctx, in.Argv)
	default:
		return Result{}, errors.New("unknown SSH workspace operation")
	}
}

func (h *helper) read(p string) (Result, error) {
	f, _, err := h.openRegular(p)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxText+1))
	if err != nil {
		return Result{}, err
	}
	if len(data) > maxText || !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return Result{}, errors.New("expected a UTF-8 text file within 256 KiB")
	}
	return Result{Text: string(data), Digest: fmt.Sprintf("%x", sha256.Sum256(data))}, nil
}

func (h *helper) replace(ctx context.Context, in Input) (Result, error) {
	if in.Text == nil || in.Expected == nil || len(*in.Text) > maxText || !utf8.ValidString(*in.Text) || strings.ContainsRune(*in.Text, 0) {
		return Result{}, errors.New("write requires UTF-8 text within 256 KiB and expected_sha256 (empty for a new file)")
	}
	if err := safePath(in.Path); err != nil {
		return Result{}, err
	}
	if in.Path == "." {
		return Result{}, errors.New("expected a file path")
	}
	parent, err := h.open(path.Dir(in.Path), unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = parent.Close() }()
	d := int(parent.Fd())
	name := path.Base(in.Path)
	// Other helper writers use the same directory lock. Create uses a
	// no-replace rename to protect against an uncooperative concurrent creator.
	for {
		err = unix.Flock(d, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return Result{}, err
		}
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
	prior, err := (&helper{root: parent}).read(name)
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return Result{}, err
	}
	if prior.Digest != *in.Expected {
		return Result{}, errors.New("file changed; read its latest digest before writing")
	}
	tmp := ".reflect-write-" + rand.Text()
	fd, err := unix.Openat(d, tmp, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = unix.Unlinkat(d, tmp, 0) }()
	f := os.NewFile(uintptr(fd), tmp)
	defer func() { _ = f.Close() }()
	if prior.Digest != "" {
		var st unix.Stat_t
		if err = unix.Fstatat(d, name, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil {
			err = f.Chmod(os.FileMode(st.Mode & 0o777))
		}
	}
	if err == nil {
		_, err = f.WriteString(*in.Text)
	}
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if prior.Digest == "" {
		err = unix.Renameat2(d, tmp, d, name, unix.RENAME_NOREPLACE)
	} else {
		err = unix.Renameat(d, tmp, d, name)
	}
	if err != nil {
		return Result{}, err
	}
	if err = parent.Sync(); err != nil {
		return Result{}, err
	}
	return Result{Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(*in.Text)))}, nil
}
