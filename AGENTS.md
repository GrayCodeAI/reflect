---
description: Extending reflect — how to write AGENTS.md files, custom agents, skills, hooks, MCP servers, and plugins.
globs: "*.go, *.js, *.md, *.json, *.toml, *.yaml, *.yml"
alwaysApply: false
---

# Extending reflect

Reflect is an independent open-source coding agent from GrayCodeAI. Relay is a
separate open-source model runtime that any application can use. Reflect consumes
Relay through its published public API and does not require sibling repositories
to build or run. This document describes tools, skills, hooks, MCP, and plugins.

## Development workflow

When starting any new work (feature, fix, refactor, chore), always create a feature branch from `main` first. Never commit directly to `main`. Use branch naming conventions like `feat/<description>`, `fix/<description>`, or `chore/<description>`. Open a PR, ensure CI is green, then merge.

## 1. Drop a project `AGENTS.md`

When reflect starts in a directory, it looks for project-level instructions and injects them into the system prompt. The lookup walks from your current working directory **up to the nearest git root** and reads the first matching file at each level — general rules at the repo root, more specific rules in sub-trees. Files are labeled with their directory in the prompt (e.g. `## Project guidelines (services/api/AGENTS.md)`).

Accepted file names, in priority order at each level:

| Path | Notes |
| --- | --- |
| `./AGENTS.md` | The classic spot — committed to your repo, shared with the team. |
| `./ZERO.md` | Brand-specific alias. Same format, lower priority. |
| `./.zero/AGENTS.md` | Project-local, hidden, gitignored. Personal notes that stay out of git. |

Matching is **case-insensitive** on the basename, so `AGENTS.md`, `Agents.md`, and `agents.md` resolve to the same file on Windows and macOS. The git-tracked filename in this repo is `AGENTS.md` — keep that on case-sensitive filesystems (Linux, the WSL filesystem, or a CI runner) to match what the loader looks for.

Both files use the same format. YAML frontmatter is optional; the markdown body is loaded as instructions for the agent. reflect reads the file once at session start, so changes take effect on the next launch — not mid-session.

```markdown
# Project conventions for <your project>

- Build with `make`, not `go build` directly.
- Tests live next to the source file (`foo_test.go` next to `foo.go`).
- Run `make lint` before opening a PR.
- Never edit files under `third_party/` — those are vendored.
```

Tips:

- Keep each file under ~8 KiB. reflect caps the **total** across all matched files at 32 KiB; everything past the cap is dropped.
- Re-state rules in the imperative voice: "Run `make lint`", not "you should consider running the linter".
- Don't put secrets, model IDs, or environment-specific paths in `AGENTS.md`. Use config files for those.
- In a monorepo, drop a narrower `AGENTS.md` in each sub-tree (e.g. `services/api/AGENTS.md`). reflect picks those up automatically when you launch from inside the sub-tree.
- A YAML frontmatter block (`---\n...\n---`) at the top is preserved verbatim in the injected prompt but is not parsed for `globs:` or `alwaysApply:` scoping today — keep the body self-contained.

### Personal guidelines, across every project

For preferences that follow *you*, not a specific repo (tone, tooling habits, workflow), drop a `ZERO.md` in your user config directory: `~/.reflect/ZERO.md` on Linux/macOS, `%AppData%\reflect\ZERO.md` on Windows — the same directory as config files and your personal agents. Same format and 8 KiB cap as the project files above, and the same case-insensitive basename match.

This file is injected as its own `## User guidelines` section, before the project's `AGENTS.md`/`ZERO.md`, and is labeled as personal preference in the prompt: project guidelines are the later, more specific instruction and take precedence over it when the two conflict.

## 2. Custom agents (personas)

Custom agents are Reflect's user-defined sub-agent personas. They live in one
place only — Reflect user state:

```text
~/.reflect/agents/*.md
```

There is no project scope and no built-in/user/project override chain. A persona
is a markdown file with frontmatter and a system prompt:

```markdown
---
name: api-reviewer
description: Reviews API changes for breaking-change risk and missing tests.
model: inherit
---

You review API changes. For every changed hunk in `internal/api/` or any file
that ends in `_api.go`:

1. Confirm the public signature is backward-compatible, or note the breaking
   change explicitly with the migration path.
2. Confirm a corresponding test exists in `internal/api/*_test.go` and that
   the new behaviour is exercised.
3. Flag any new exported symbol without a doc comment.

Reply with one JSON object per finding: `{"file", "line", "severity", "message", "fix"}`.
```

Frontmatter supports `name`, `description`, and `model` (`inherit` uses the
session model). There is no `tools` field. Use the persona with
`reflect exec --agent api-reviewer` or the agent picker in the TUI.

CLI management:

```bash
reflect agent list
reflect agent show api-reviewer
reflect agent create api-reviewer --description "Reviews API changes"
reflect agent remove api-reviewer
```

## 3. Skills

reflect ships **no bundled skills** by default. Skills are markdown instruction
files that extend agent capabilities, installed from any public GitHub
repository on demand:

```bash
reflect skills install <owner/repo> [skill-name]   # install all or one skill
reflect skills list                    # list installed skills
reflect skills remove <name>
reflect skills info <name>             # details for an installed skill
```

Installed skills live in user or project scope:
- User-scoped: `~/.reflect/skills/`
- Project-scoped: Reflect's project state directory under `skills/`

`reflect skills search` and `reflect skills trending` read the published index
from [GrayCodeAI/graycode-skills](https://github.com/GrayCodeAI/graycode-skills)
(`registry-latest` release). You can also install skills directly from any
public GitHub repository you trust.

A `SKILL.md` manifest:

```markdown
---
name: go-security-review
description: Reviews Go code for SQL injection, unsafe error handling, hardcoded secrets, and input-validation gaps.
---

When reviewing Go code for security:

1. Check for SQL injection patterns
2. Verify error handling doesn't expose sensitive data
3. Confirm secrets are not hardcoded
4. Validate input sanitization
```

## 4. Hooks

Hooks run a command when a Reflect lifecycle event fires. They are file-based
only — there is no `reflect hook` CLI. Create one Markdown file per hook under
`.reflect/hooks/`:

```markdown
---
name: format-go
event: PostToolUse
pattern: "*.go"
command: ./scripts/gofmt-changed.sh
timeout: 30
async: true
---

Optional notes; Reflect reads the YAML frontmatter.
```

Frontmatter fields: `name` (defaults to the file name), `event` (required),
`command` (required), `pattern` (glob matched against a payload `path`),
`timeout` (seconds, default 30), and `async`. The command is executed directly,
not through a shell, so use a script for pipes or `&&`.

Canonical events include `session_start`, `user_prompt_submit`, `pre_tool`,
`post_tool`, `post_tool_failure`, `pre_compact`/`post_compact`, `file_changed`,
`permission_ask`/`permission_result`, `subagent_start`/`subagent_stop`,
`task_started`, `session_heartbeat`, `stop`/`stop_failure`, `failure`,
`interrupt`, `notification`, and `test_result`. Vendor spellings such as
`PreToolUse` are normalized to the same events.

Hooks load from `.reflect/hooks/`, `.agents/hooks/`, and `.claude/hooks/`
(project, trust required), plus Reflect's user state and config `hooks/`
directories. Show what loaded with `/hooks` in the TUI. See
[docs/user-guide/10-hooks.md](docs/user-guide/10-hooks.md).

## 5. MCP integration

MCP servers are configured as an array in the global `~/.reflect/settings.json`
only. A project `.reflect/settings.json` cannot register MCP servers:
`projectSafeSettings` strips `mcp_servers` unconditionally, so folder trust
never enables settings-file servers (projects ship MCP through plugins
instead):

```json
{
  "mcp_servers": [
    {
      "name": "filesystem",
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem", "/path/to/dir"],
      "type": "stdio"
    },
    {
      "name": "linear",
      "type": "http",
      "url": "https://mcp.linear.app/mcp",
      "headers": { "Authorization": "Bearer <token>" }
    }
  ]
}
```

Fields are `name`, `command`, `args`, `type` (`stdio`, `sse`, `http`,
`websocket`), `url`, `headers`, `client_id`, `env`, `include_tools`,
`exclude_tools`, `timeout_seconds`, and `approval_category`. There is no
`enabled` field. A stdio server does not inherit Reflect's full environment:
the child receives allowlisted parent variables plus its `env` entries
(`{env:VAR}` references expand only for trusted global settings), so
exported credentials alone do not reach it. Tools are exposed as
`mcp__<server>__<tool>`.

The `reflect mcp` command only covers Reflect acting as an MCP server for
another client:

```bash
reflect mcp serve    # run Reflect as an MCP server over stdio
reflect mcp config   # print the client configuration block
```

See [docs/mcp-servers.md](docs/mcp-servers.md).

## 6. Plugins

Plugins bundle tools, hooks, skills, and MCP servers into one installable unit.
The command is `reflect plugin` (singular):

```bash
reflect plugin list
reflect plugin install owner/repo
reflect plugin install /path/to/local/plugin
reflect plugin inspect my-plugin
reflect plugin activate my-plugin
reflect plugin deactivate my-plugin
reflect plugin reload my-plugin
reflect plugin status
reflect plugin logs my-plugin
reflect plugin uninstall my-plugin
reflect plugin create my-plugin
reflect plugin marketplace list
```

A plugin is a directory with a `plugin.json` manifest plus optional `skills/`,
`hooks/`, and `mcp.json` components. User plugins live in `~/.reflect/plugins/`;
project plugins live in `.reflect/plugins/` and require folder trust. See
[docs/user-guide/09-plugins.md](docs/user-guide/09-plugins.md).

## 7. Verification

reflect includes local self-verification that runs without a model:

```bash
reflect verify
```

It checks the tamper-evident security event log hash chain, validates the
managed governance policy when one is installed, and runs any project
test/verify commands discovered in the workspace. It exits non-zero on the
first failure. There is no `--fix` flag.

## Development

```bash
make lint
reflect verify
```

### Architecture note: cross-repo contracts

Cross-repo severity and finding contracts now live in reflect's `internal/contracts` (vendored from the removed `github.com/GrayCodeAI/eagle` module) — extensions and support repos must vendor the needed DTOs instead of Reflect internals until a published contracts module exists.

### Architecture note: provider ownership

Implement provider protocols, adapters, catalog metadata, credential mappings, and
provider contract tests in Relay's repository first. Reflect consumes providers only
through Relay's stable engine facade; Reflect changes should be limited to host UX
and facade integration. Concentrate AI is a pay-as-you-go gateway implemented
with its native Responses API (`/v1/responses`) under the
`concentrate-payg` deployment.

### Independent repositories and optional local development

Reflect and Relay have separate repositories, builds, versions, and releases.
Reflect's `go.mod` pins the published Relay dependency. Relay must remain usable
without Reflect; do not move agent, UI, or project-permission semantics into it.

For coordinated local changes, use a gitignored `go.local.mod` in Reflect with
an explicit Relay replacement. Run `go test -modfile=go.local.mod` to exercise
that checkout. Do not create a parent `go.work` or require deleted sibling repos.
Verify the normal `go.mod` build separately before release. Publish Relay changes
through its own release process, then update Reflect's dependency in its own PR.

## Cloudflare

This repo has no Cloudflare deployment. If one is added it must follow the Vaultly-only policy (vault `cf-graycodeai`, account f4b522a3ebdf147fa6d51fa475331b1c) used by graycode-platform.
