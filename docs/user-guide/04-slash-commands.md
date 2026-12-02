# Slash Commands

Type `/` in the prompt to access commands. Each command runs an action immediately and autocompletes as you type.

---

## Session Management

### `/new`

Start a new session, clearing the current conversation.

```
/new
```

### `/resume`

Open the session picker to load a previous session.

```
/resume
```

### `/compact [context]`

Compress conversation history to save context window space. Optionally specify what to preserve.

```
/compact
/compact keep the auth implementation details
```

### `/context`

Show context window usage and session stats.

```
/context
```

### `/status`

Show session details including session ID, model, mode, enabled tools, and cost.

```
/status
```

`/session` prints a shorter summary (ID, provider, model, message count).

### `/fork`

Branch the current session into a new agent, preserving history up to this point.

```
/fork
```

### `/home`

Return to the welcome screen.

```
/home
```

---

## Model and Mode

### `/model <name>`

Switch to a different model. Accepts model IDs or display names.

```
/model grok-build
/model gpt-4o
/model claude-3-5-sonnet
```

### `/effort <level>`

Set reasoning effort on the current model. Levels: `low`, `medium`, `high`, `xhigh`.

```
/effort high
```

Only works when the active model supports reasoning effort.

### `/permission`

Show active permissions, folder trust, and the current autonomy tier.

```
/permission
```

### `/permission tier <tier>`

Set the autonomy tier without opening the picker. Tiers: `scout`, `builder`,
`operator`, `autonomous`, or `always-ask`.

```
/permission tier scout
/permission tier builder
/permission tier operator
/permission tier autonomous
```

The `supervised`, `basic`, `semi`, `full`, and `yolo` names are accepted as
aliases. Press `Ctrl+L` to cycle tiers in the TUI.

### `/permission dry-run <on|off>`

Enable or disable dry-run mode (denies all tools unconditionally).

```
/permission dry-run on
/permission dry-run off
```

### `/vim`

Toggle Vim-style input for the current session. `Shift+Enter` inserts a newline
in both modes.

```
/vim
```

---

## Memory

### `/memory`

Print the project's `AGENTS.md` instructions currently loaded into context.

```
/memory
```

Memory capture itself is automatic; there is no `/remember` or `/forget`
command. Say "remember ..." in a prompt to make a note explicit. See
[Memory](13-memory.md).

### `/learn`

Run the LLM-powered skill advisor, which inspects the project and suggests
skills to install. Accepts `deep` or `update`.

```
/learn
/learn deep
/learn update
```

---

## Hooks and Plugins

### `/hooks`

Show the hooks Reflect loaded for the current session.

```
/hooks
```

### `/plugins`

List installed plugins. `/plugin` is an alias.

```
/plugins
```

### `/skills`

Browse installed skills.

```
/skills
```

### `/skills search <query>`

Search the community registry. The registry index is not published yet, so this
currently returns no results; install directly with `/skills install`.

```
/skills search go
/skills search review
```

### `/skills install <owner/repo> [name]`

Install all skills, or one named skill, from a public GitHub repository.

```
/skills install GrayCodeAI/skills go-review
reflect skills install GrayCodeAI/skills go-review
```

### `/skills audit`

Security scan installed skills.

```
/skills audit
reflect skills audit
```

---

## Planning and Tasks

### `/spec [description]`

Enter spec mode. Walks through Specify → Plan → Tasks workflow.

```
/spec Add authentication to the API
```

### `/spec status`

Show current spec workflow status.

```
/spec status
```

### `/spec reset`

Reset the spec workflow.

```
/spec reset
```

### `/plan`

Enter plan mode (alias for `/spec`).

```
/plan Refactor the auth module
```

### `/tasks`

Show the current task list, including status and task IDs.

```
/tasks
```

---

## Asking Questions

### `/explain <topic>`

Ask the model to explain a file, error, or concept in the context of the
current project.

```
/explain how the permission service resolves a tool call
```

To ask a clarifying question, just write it in the prompt. The model can call
its question tool when it needs a decision from you.

---

## Permissions

### `/trust`

Manage folder trust for project automation.

```
/trust
```

---

## Scheduling

### `/loop [interval] <prompt>`

Run a prompt on a recurring interval.

```
/loop 30m check deploy status
/loop 1 hour review latest changes
```

Interval formats: `30s`, `30m`, `1h`, `1d`. Minimum 60 seconds.

### `/cron`

Open the cron/scheduler management.

```
/cron
```

---

## Diagnostics

### `/path`

Check developer path readiness (setup + security).

```
/path
```

### `/doctor`

Run diagnostics: build, tests, and lint.

```
/doctor
```

### `/ecosystem`

Show ecosystem component status (Relay and the token pipeline).

```
/ecosystem
```

---

## Configuration

### `/config`

Open settings/configuration modal.

```
/config
```

Aliases: `/con`, `/conf`

### `/theme`

Switch TUI color theme.

```
/theme
```

### `/scroll-speed <n>`

Set scroll speed (1-100).

```
/scroll-speed 75
```

### `/scroll-mode <mode>`

Set scroll mode (auto, wheel, trackpad).

```
/scroll-mode auto
/scroll-mode wheel
/scroll-mode trackpad
```

### `/scroll-invert`

Toggle natural scrolling (invert direction).

```
/scroll-invert
```

### `/compact-mode`

Toggle compact mode (reduces outer padding).

```
/compact-mode
```

### `/pager-config <option> <value>`

Configure scrollback pager settings.

```
/pager-config lines 5000
/pager-config linenumbers true
```

### `/prompt-queue <subcommand>`

Manage queued prompts.

```
/prompt-queue add refactor this codebase
/prompt-queue list
/prompt-queue clear
/prompt-queue remove 1
```

### `/vim`

Toggle vim-style keybindings.

```
/vim
```

---

## Other Commands

### `/refresh-model-catalog`

Fetch the latest deployment-aware model catalog from Relay.

```
/refresh-model-catalog
```

### `/terminal-setup`

Show terminal capability detection and setup info.

```
/terminal-setup
```

### `/help`

Show help information.

```
/help
```

### `/btw <note>`

Send an aside to the agent without interrupting the current task.

```
/btw also check the error handling
```

---

## Skills as Slash Commands

Any enabled skill with `user-invocable: true` in its SKILL.md frontmatter appears as a slash command. Skills from plugins also appear. When multiple skills share the same name, use qualified form:

```
/local:my-skill      # Project-scoped skill
/user:my-skill       # User-scoped skill
```

---

© 2026 GrayCode AI. All rights reserved.