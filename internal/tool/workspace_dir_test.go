package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// twoRepositories starts the test in one repository and returns another one, the
// folder of the session, with a context for its tool calls. One process can
// have many sessions, so a tool must not use the folder of the process.
func twoRepositories(t *testing.T) (process, session string, ctx context.Context) {
	t.Helper()
	repo := func(name string) string {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		guardedGit(t, dir, "init", "-q", "-b", "main")
		guardedGit(t, dir, "config", "user.email", "test@example.com")
		guardedGit(t, dir, "config", "user.name", "Test")
		writeToolHierarchyFile(t, filepath.Join(dir, "go.mod"), "module example.com/"+name+"\n")
		writeToolHierarchyFile(t, filepath.Join(dir, "a.go"), "package a\n\nimport (\n\t\"os\"\n\t\"fmt\"\n)\n\n// "+name+"\nfunc Old() { fmt.Println(os.Args) }\n")
		writeToolHierarchyFile(t, filepath.Join(dir, "book.ipynb"), `{"cells": [{"cell_type": "code", "source": ["`+name+`"]}]}`)
		writeToolHierarchyFile(t, filepath.Join(dir, "conflict.txt"), "<<<<<<< ours\n"+name+"\n=======\ntheirs\n>>>>>>> theirs\n")
		guardedGit(t, dir, "add", ".")
		guardedGit(t, dir, "commit", "-q", "-m", "commit of the "+name)
		return dir
	}
	process, session = repo("process"), repo("session")
	t.Chdir(process)
	slug := "a-spec"
	return process, session, WithToolContext(context.Background(), &ToolContext{
		WorkingDir:  session,
		SpecSlugGet: func() string { return slug },
		SpecSlugSet: func(s string) { slug = s },
	})
}

func gitText(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitIn(context.Background(), dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

func TestToolsWorkInTheFolderOfTheSession(t *testing.T) {
	process, session, ctx := twoRepositories(t)
	for _, tc := range []struct {
		tool Tool
		args map[string]any
		says string // in the answer
		file string // that changed
	}{
		{tool: GitTool{}, args: map[string]any{"subcommand": "log"}, says: "commit of the session"},
		{tool: GitHistoryTool{}, args: map[string]any{"action": "history", "file": "a.go"}, says: "commit of the session"},
		{tool: &SmartReaderTool{}, args: map[string]any{"path": "a.go"}, says: "// session"},
		{tool: DiagnosticsTool{}, args: map[string]any{"path": "a.go"}, says: "No issues found."},
		{tool: LSPTool{}, args: map[string]any{"action": "diagnostics", "path": "a.go"}, says: "No diagnostics found."},
		{tool: NotebookEditTool{}, args: map[string]any{"path": "book.ipynb", "cell_number": 0, "new_source": "changed"}, file: "book.ipynb"},
		{tool: ImportOrganizerTool{}, args: map[string]any{"path": "a.go"}, file: "a.go"},
		{tool: ConflictResolverTool{}, args: map[string]any{"path": "conflict.txt", "strategy": "ours"}, file: "conflict.txt"},
		{tool: PatchTool{}, args: map[string]any{"patch": "*** Begin Patch\n*** Create File: p.txt\n+ text\n*** End Patch"}, file: "p.txt"},
		{tool: TransactionTool{}, args: map[string]any{"operations": []any{map[string]any{"type": "create", "path": "t.txt", "content": "text"}}}, file: "t.txt"},
		{tool: ProposalTool{}, args: map[string]any{"proposal": "Why and what", "title": "A plan"}, file: ".reflect/specs/"},
	} {
		t.Run(tc.tool.Name(), func(t *testing.T) {
			input, err := json.Marshal(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			answer, err := tc.tool.Execute(ctx, input)
			if err != nil || !strings.Contains(answer, tc.says) {
				t.Errorf("answers %q, %v; want %q", answer, err, tc.says)
			}
			if changed := gitText(t, session, "status", "--porcelain", "-uall"); !strings.Contains(changed, tc.file) {
				t.Errorf("%s did not change in the folder of the session, only\n%s", tc.file, changed)
			}
			if changed := gitText(t, process, "status", "--porcelain", "-uall"); changed != "" {
				t.Errorf("changed in the folder of the process:\n%s", changed)
			}
		})
	}

	input := json.RawMessage(`{"subcommand": "commit", "args": ["-a", "-m", "by the agent"]}`)
	if _, err := (GitTool{}).Execute(ctx, input); err != nil {
		t.Fatal(err)
	}
	if got := gitText(t, session, "log", "-1", "--format=%s"); got != "by the agent" {
		t.Errorf("the last commit in the folder of the session is %q", got)
	}
	if got := gitText(t, process, "log", "-1", "--format=%s"); got != "commit of the process" {
		t.Errorf("the last commit in the folder of the process is %q", got)
	}
}

func TestWorktreeToolsMoveOnlyTheSession(t *testing.T) {
	process, session, ctx := twoRepositories(t)
	tc := GetToolContext(ctx)
	folder := session
	tc.SetWorkingDir = func(dir string) { folder = dir; tc.WorkingDir = dir }
	call := func(tool Tool, input string) (string, error) { return tool.Execute(ctx, json.RawMessage(input)) }

	worktree := filepath.Join(t.TempDir(), "work")
	if out, err := call(EnterWorktreeTool{}, `{"path": "`+worktree+`", "branch": "topic"}`); err != nil || folder != worktree || !strings.Contains(out, "branch: topic") {
		t.Fatalf("entering a new worktree: %q, %v; the session is in %s", out, err, folder)
	}
	if out, err := call(GitTool{}, `{"subcommand": "commit", "args": ["--allow-empty", "-m", "in the worktree"]}`); err != nil {
		t.Fatalf("%s, %v", out, err)
	}
	if got := gitText(t, session, "log", "-1", "--format=%s", "topic"); got != "in the worktree" {
		t.Errorf("the last commit of the worktree's branch is %q", got)
	}
	if got := gitText(t, session, "log", "-1", "--format=%s", "main"); got != "commit of the session" {
		t.Errorf("the last commit of the main branch is %q", got)
	}
	if out, err := call(ExitWorktreeTool{}, `{"cleanup": true}`); err != nil || folder != session || !strings.Contains(out, "Worktree removed") {
		t.Errorf("leaving the worktree: %q, %v; the session is in %s", out, err, folder)
	}
	if _, err := os.Stat(worktree); !os.IsNotExist(err) {
		t.Errorf("the worktree is still there: %v", err)
	}

	// The session may change files in its folder, so that can't be just any.
	other := filepath.Join(t.TempDir(), "other")
	gitText(t, process, "worktree", "add", other)
	for path, want := range map[string]string{
		other:       "another repository",
		session:     "main repository",
		t.TempDir(): "not a valid git repository",
	} {
		if _, err := call(EnterWorktreeTool{}, `{"path": "`+path+`"}`); err == nil || !strings.Contains(err.Error(), want) || folder != session {
			t.Errorf("entering %s: %v, want %q; the session is in %s", path, err, want, folder)
		}
	}
	if dir, err := os.Getwd(); err != nil || dir != process {
		t.Errorf("the process moved to %s (%v)", dir, err)
	}
}

type readOnly string

func (r readOnly) IsProtected(path string) bool { return path == string(r) }

// Every tool that changes files leaves those with secrets alone, also through a
// link, and what the user marked as read-only.
func TestEditorsRefuseSensitiveAndProtectedFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	secret := filepath.Join(home, ".ssh", "id_test")
	writeToolHierarchyFile(t, secret, "secret\n")
	dir := t.TempDir()
	link := filepath.Join(dir, "link.go")
	if err := os.Symlink(secret, link); err != nil {
		t.Skip("no symlinks:", err)
	}
	protected := filepath.Join(dir, "protected.go")
	writeToolHierarchyFile(t, protected, "secret\n")
	ctx := WithToolContext(context.Background(), &ToolContext{WorkingDir: dir, AllowedDirectories: []string{home}, Protected: readOnly(protected)})

	for _, tc := range []struct {
		tool Tool
		args func(path string) map[string]any
	}{
		{FileWriteTool{}, func(p string) map[string]any { return map[string]any{"path": p, "content": "x"} }},
		{FileEditTool{}, func(p string) map[string]any {
			return map[string]any{"path": p, "old_str": "secret", "new_str": "x"}
		}},
		{StructuredEditTool{}, func(p string) map[string]any {
			return map[string]any{"path": p, "blocks": []any{map[string]any{"search": "secret", "replace": "x"}}}
		}},
		{MultiEditTool{}, func(p string) map[string]any {
			return map[string]any{"file_path": p, "edits": []any{map[string]any{"old_string": "secret", "new_string": "x"}}}
		}},
		{StrReplaceEditorTool{}, func(p string) map[string]any {
			return map[string]any{"command": "str_replace", "path": p, "old_str": "secret", "new_str": "x"}
		}},
		{NewRefactorTool(), func(p string) map[string]any {
			return map[string]any{"action": "rename_symbol", "file": p, "old_name": "secret", "new_name": "x"}
		}},
		{ImportOrganizerTool{}, func(p string) map[string]any { return map[string]any{"path": p} }},
		{ConflictResolverTool{}, func(p string) map[string]any { return map[string]any{"path": p} }},
		{NotebookEditTool{}, func(p string) map[string]any {
			return map[string]any{"path": p, "cell_number": 0, "new_source": "x"}
		}},
		{PatchTool{}, func(p string) map[string]any {
			return map[string]any{"patch": "*** Begin Patch\n*** Delete File: " + p + "\n*** End Patch"}
		}},
		{TransactionTool{}, func(p string) map[string]any {
			return map[string]any{"operations": []any{map[string]any{"type": "rename", "old_path": p, "path": filepath.Join(dir, "new.go")}}}
		}},
	} {
		for path, want := range map[string]string{secret: "blocked", link: "blocked", protected: "protected"} {
			input, err := json.Marshal(tc.args(path))
			if err != nil {
				t.Fatal(err)
			}
			if out, err := tc.tool.Execute(ctx, input); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s with %s: %q, %v; want %q", tc.tool.Name(), filepath.Base(path), out, err, want)
			}
		}
	}
	for _, path := range []string{secret, link, protected} {
		if text, err := os.ReadFile(path); err != nil || string(text) != "secret\n" {
			t.Errorf("%s is now %q (%v)", path, text, err)
		}
	}
}

// Writing used to replace a link by a file.
func TestWriteKeepsALink(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target.txt"), filepath.Join(dir, "link.txt")
	writeToolHierarchyFile(t, target, "old\n")
	if err := os.Symlink("target.txt", link); err != nil {
		t.Skip("no symlinks:", err)
	}
	ctx := WithToolContext(context.Background(), &ToolContext{WorkingDir: dir})
	if _, err := (FileWriteTool{}).Execute(ctx, json.RawMessage(`{"path": "link.txt", "content": "new\n"}`)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is now %v (%v)", info.Mode(), err)
	}
	if text, err := os.ReadFile(target); err != nil || string(text) != "new\n" {
		t.Errorf("the file behind the link is %q (%v)", text, err)
	}
}
