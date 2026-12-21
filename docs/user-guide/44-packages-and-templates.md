# Packages, Prompt Templates, and Custom Themes

A package bundles extensions, skills, prompt templates, and themes into
one installable unit. Prompt templates and custom themes are also
discovered directly from the config and project directories.

---

## Packages

Install with the slash command (or the package API):

```text
/extensions install ./local-pkg
/extensions install https://github.com/example/my-pkg
/extensions install https://github.com/example/my-pkg.git
/extensions install my-pkg@1.0.0
/extensions remove my-pkg
```

- **Local path**: copied; the source directory is never modified.
- **Git URL**: cloned at depth 1 into a temp directory.
- **npm specifier**: `npm pack` then extracted.

Installs land in `~/.reflect/packages/<name>/` atomically via a staging
directory. On install, declared contents are symlinked into the standard
discovery directories:

| `package.json` field | Linked to |
|---------------------|-----------|
| `extensions` | `~/.reflect/extensions/<name>` |
| `skills` | `~/.reflect/skills/<name>` |
| `prompts` | `~/.reflect/prompts/<file>` |
| `themes` | `~/.reflect/themes/<file>` |

```json
{
  "name": "my-pkg",
  "version": "1.0.0",
  "extensions": ["ext"],
  "skills": ["skills/review"],
  "prompts": ["prompts/review.md"],
  "themes": ["themes/ocean.json"]
}
```

Uninstalling removes the package directory; the symlinks in discovery
directories are stale until the next restart or `/extensions load`.

---

## Prompt templates

Templates are Markdown files discovered from:

| Location | Scope |
|----------|-------|
| `~/.reflect/prompts/` | User — always |
| `./.reflect/prompts/` | Project — trust-gated |
| `./prompts/` | Project — trust-gated |

Invoke one by name:

```text
/review src/main.go security
```

Expands to the template body with positional substitution:

- `$1`, `$2`, … — the nth argument (empty when missing)
- `$@` or `$*` — all arguments, space-joined

Frontmatter is optional:

```markdown
---
name: review
description: Review a file
---

Review $1 for correctness and security. Context: $@
```

Built-in slash commands win over templates of the same name. Expansion
happens in the TUI and in RPC `prompt` commands (not in headless
`reflect -p`).

---

## Custom themes

JSON themes in:

| Location | Scope |
|----------|-------|
| `~/.reflect/themes/` | User |
| `./.reflect/themes/` | Project (loaded at startup, after user themes) |

```json
{
  "name": "ocean",
  "label": "Ocean",
  "is_dark": true,
  "palette": {
    "accent": "#ff8800",
    "green": "#00ff88",
    "panel": "#0b1d26"
  }
}
```

Any palette field may be omitted — missing fields fall back to the
built-in dark palette. Select with `/theme ocean` or from the picker;
custom themes appear there marked `(dark|light, custom)`.
