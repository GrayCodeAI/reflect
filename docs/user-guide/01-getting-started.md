# Getting Started

Reflect is an AI-powered coding agent for your terminal, built for developers by GrayCode AI. It understands your codebase, executes shell commands, edits files, searches the web, and manages tasks — all through natural language.

You can use Reflect interactively as a full-screen TUI, run it headlessly for scripting and CI/CD, or integrate it into editors via the Agent Client Protocol (ACP).

---

## Installation

Reflect is currently in active development. Contributor source builds are the primary path while we harden the product in the open.

### From Source (Recommended for Contributors)

```bash
git clone https://github.com/GrayCodeAI/reflect && cd reflect
GOWORK=off go build -o reflect ./cmd/reflect
./reflect
```

For coordinated Relay development, use
`make workspace RELAY_DIR=/path/to/relay`, then
`GOWORK=off go test -modfile=go.local.mod ./...`. This optional gitignored overlay
keeps normal builds on the published dependency; no parent workspace is created.

### Try a change offline

With Git installed, run the guided tour before setting up a provider.

```bash
./reflect tour
```

Reflect edits a greeting in a temporary project, shows the actual diff, rejects
the edit and checks that the file matches its original contents byte for byte.
It removes the sample and its backups automatically. You can run the tour
without an account, an API key, a network connection or an existing repository.

When you start a real session with `reflect`, use `/config` to choose a provider.
Press `Ctrl+C` to stop a running turn. Edits already made may remain on disk.
Before your next turn, open `/hunks` to review tracked edits, then press `a` to
keep the selected change or `r` to reject it. This cannot reverse shell side
effects. Use `reflect verify` in a trusted project to run its discovered checks.

### Verification

Run the developer path check to verify your setup:

```bash
./reflect path
```

This checks setup and security readiness.

---

## First Launch

Start Reflect by running:

```bash
reflect
```

On first launch, Reflect opens a TUI where you can configure credentials. Press `/config` to open the configuration picker. Your API keys are stored in your OS keychain (macOS Keychain or Linux keyring), never in plain text.

Reflect supports multiple providers:

- **xAI Grok** — `XAI_API_KEY`
- **Anthropic Claude** — `ANTHROPIC_API_KEY`
- **OpenAI** — `OPENAI_API_KEY`
- **Google Gemini** — `GEMINI_API_KEY`
- **OpenRouter** — `OPENROUTER_API_KEY`

See [Authentication](02-authentication.md) for the full set of auth options including OIDC and device code flow.

---

## Basic Interaction

Once authenticated, Reflect presents a full-screen TUI powered by Bubble Tea with two main areas:

- **Scrollback** — the conversation history showing your prompts, Reflect's responses, tool calls, file edits, and more
- **Prompt** — the input area at the bottom where you type messages

Type a message and press `Enter` to send it. Reflect reads files, runs commands, and edits code as needed. Each tool run streams into the scrollback in real time.

Press `Tab` to move focus between the prompt and the scrollback. While a turn is running, `Ctrl+C` cancels it. In Vim mode, use `j`/`k` to navigate and `h`/`l` to collapse/expand entries.

### File References

Use `@` in your prompt to attach files:

```
@src/main.go              # Attach a file
@src/main.go:10-50        # Attach lines 10-50
@src/                     # Browse a directory
```

The `@` operator opens a fuzzy file picker. By default it respects `.gitignore` and hides dotfiles.

### Permissions

Reflect exposes two independent control surfaces:

- **`/permission`** — Controls the trust tier (Always Ask, Scout, Builder, Operator, Autonomous)
- **`/spec`** — A workflow gate that blocks Write/Edit/Bash until you approve implementation

Example:

```
/permission tier builder
/permission allow Bash(git:*)
/permission deny Bash(rm -rf *)
/permission save project
```

---

## Key Concepts

### Sessions

Every conversation is a **session**. Sessions are automatically saved and can be resumed later. Each session tracks the full conversation history, tool calls, file edits, and task state.

- Start a new session: `/new`
- Resume a previous session: `/resume` in the TUI, or `--resume <ID>` from the CLI
- Continue the most recent session: `reflect -c`

### Scrollback

The scrollback shows:

- **User prompts** — your messages, rendered as sticky headers
- **Agent messages** — Reflect's responses with markdown rendering
- **Thinking blocks** — Reflect's reasoning process (collapsible)
- **Tool calls** — file edits, command executions, search results
- **Task lists** — TODO items tracking progress

### Tools

Reflect has built-in tools for:

| Tool | Description |
|------|-------------|
| `Read` / `Write` / `Edit` | Read and edit files |
| `Grep` | Regex search across your codebase |
| `LS` / `Glob` | List and find files |
| `Bash` | Execute shell commands |
| `WebFetch` / `WebSearch` | Search the web and fetch URLs |
| `TodoWrite` | Create and manage task lists |
| `Agent` | Spawn parallel subagent sessions |

### Slash Commands

Type `/` in the prompt to access commands. These provide quick actions without writing a full prompt:

```
/permission            # Open the permission center
/spec                  # Start spec workflow
/compact               # Compress conversation history
/model grok-build      # Switch model
/new                   # Start a new session
/resume                # Resume a session
```

See [Slash Commands](04-slash-commands.md) for the complete reference.

---

## Common Launch Options

```bash
# Start the interactive TUI
reflect

# Run a one-shot prompt and exit
reflect "fix the failing auth test and run it"

# Start in a specific project directory
reflect --cwd ~/projects/my-app

# Resume a previous session
reflect -r abc123

# Continue the most recent session
reflect -c

# Use a specific provider/model
reflect --provider openai --model gpt-4o

# Isolated worktree for changes (exec subcommand)
reflect exec --worktree "refactor module X"

# Non-interactive (headless) mode
reflect -p "Explain this codebase"

# Full auto mode
reflect exec --auto full "add error handling"

# Dry-run mode (denies all tools)
reflect --dry-run "What would this do?"
```

After `reflect exec --worktree`, Reflect removes a clean checkout and keeps
the branch. If Git refuses to remove the checkout, for example because it
has uncommitted edits, Reflect prints its path and branch on stderr.
Use `git worktree list` to find it again, then review and commit your changes
in that directory.

---

## Headless Mode

Run Reflect non-interactively for scripting, CI/CD, and automation:

```bash
reflect -p "Your prompt here"
```

Output formats:

| Format | Flag | Description |
|--------|------|-------------|
| `plain` | (default) | Human-readable text |
| `json` | `--output-format json` | Single JSON object with response |
| `stream-json` | `--output-format stream-json` | NDJSON event stream |

---

## Project Rules (AGENTS.md)

Add per-project instructions by creating an `AGENTS.md` file in your repository. Reflect reads these files and injects their contents as a project-instructions message at the start of the conversation:

```
~/.reflect/AGENTS.md           # Global rules (apply to all projects)
<repo-root>/AGENTS.md       # Repository-level rules
<cwd>/AGENTS.md             # Directory-level rules (highest priority)
```

Deeper files take precedence. Reflect also reads `CLAUDE.md` files for compatibility.

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Authentication](02-authentication.md) | Browser login, API keys, OIDC, external auth |
| [Keyboard Shortcuts](03-keyboard-shortcuts.md) | Complete reference for all key bindings |
| [Slash Commands](04-slash-commands.md) | All available `/` commands |
| [Configuration](05-configuration.md) | Settings and environment variables |

---

© 2026 GrayCode AI. All rights reserved.
