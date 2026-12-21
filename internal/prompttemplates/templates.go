// Package prompttemplates implements user prompt templates (Pi-style):
// reusable named prompt snippets discovered from
//
//	~/.reflect/prompts/*.md          (global)
//	./.reflect/prompts/*.md         (project, trust-gated)
//	./prompts/*.md                   (project, trust-gated)
//
// A template file is markdown; frontmatter (optional) declares name and
// description. `$1`, `$2`, ... in the body are positional arguments; `$@`
// expands to all arguments joined by a space; `{{arg}}` is also supported
// for named arguments. Expansion happens before a prompt is sent, so the
// model sees the final text.
package prompttemplates

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/trust"
)

// Template is one discovered prompt template.
type Template struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Body        string `json:"body"`
	Path        string `json:"path"`
}

// Dirs returns template discovery roots: user first, then project (trust-gated).
func Dirs(cwd string) []string {
	dirs := []string{filepath.Join(storage.ConfigDir(), "prompts")}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if cwd != "" {
		for _, root := range []string{
			filepath.Join(cwd, ".reflect", "prompts"),
			filepath.Join(cwd, "prompts"),
		} {
			if err := trust.AllowLoadPath(root); err == nil {
				dirs = append(dirs, root)
			}
		}
	}
	return dirs
}

// Discover scans all template roots and returns templates sorted by name.
// A name collision keeps the first (user/global) definition; project
// templates shadow nothing — global wins, matching skill shadowing.
func Discover(cwd string) []Template {
	seen := map[string]bool{}
	var out []Template
	for _, dir := range Dirs(cwd) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name())) // #nosec G304 -- dir is a fixed discovery root
			if err != nil {
				continue
			}
			t := parse(filepath.Join(dir, e.Name()), string(data))
			if t.Name == "" || seen[t.Name] {
				continue
			}
			seen[t.Name] = true
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func parse(path, content string) Template {
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	t := Template{Name: name, Path: path, Body: strings.TrimSpace(content)}
	if strings.HasPrefix(strings.TrimSpace(content), "---") {
		rest := strings.TrimSpace(content)[3:]
		if idx := strings.Index(rest, "---"); idx >= 0 {
			for _, line := range strings.Split(rest[:idx], "\n") {
				k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
				if !ok {
					continue
				}
				switch strings.ToLower(strings.TrimSpace(k)) {
				case "name":
					if v = strings.TrimSpace(v); v != "" {
						t.Name = v
					}
				case "description":
					t.Description = strings.TrimSpace(v)
				}
			}
			t.Body = strings.TrimSpace(rest[idx+3:])
		}
	}
	return t
}

// Get returns the template with the given name, or false.
func Get(cwd, name string) (Template, bool) {
	for _, t := range Discover(cwd) {
		if t.Name == name {
			return t, true
		}
	}
	return Template{}, false
}

// ExpandInvocation resolves a leading /name invocation (Pi-style) to an
// expanded prompt. It returns ok=false when text is not a template
// invocation or no template with that name exists, so callers fall back
// to their normal command handling. Reserved names (built-in slash
// commands) are the caller's responsibility: pass them via isReserved.
func ExpandInvocation(cwd, text string, isReserved func(name string) bool) (string, bool) {
	if !strings.HasPrefix(text, "/") {
		return "", false
	}
	rest := strings.TrimSpace(text[1:])
	if rest == "" {
		return "", false
	}
	name, args, _ := strings.Cut(rest, " ")
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	if isReserved != nil && isReserved(name) {
		return "", false
	}
	t, ok := Get(cwd, name)
	if !ok {
		return "", false
	}
	var argList []string
	if strings.TrimSpace(args) != "" {
		argList = strings.Fields(args)
	}
	return Expand(t, argList), true
}

var positionalRe = regexp.MustCompile(`\$(\d+|@|\*)`)

// Expand substitutes positional ($1, $2, $@) and named ({{arg}}) arguments
// into the template body. Missing positional arguments expand to "".
func Expand(t Template, args []string) string {
	body := t.Body
	body = positionalRe.ReplaceAllStringFunc(body, func(m string) string {
		switch {
		case m == "$*":
			return strings.Join(args, " ")
		case strings.HasPrefix(m, "$@"):
			return strings.Join(args, " ")
		default:
			n, err := strconv.Atoi(m[1:])
			if err == nil && n >= 1 && n <= len(args) {
				return args[n-1]
			}
			return ""
		}
	})
	// Named {{arg}} placeholders use the first positional arg set keyed by
	// position: {{1}}, {{2}}, ... — keeps expansion unambiguous.
	for i, arg := range args {
		body = strings.ReplaceAll(body, fmt.Sprintf("{{%d}}", i+1), arg)
	}
	return body
}
