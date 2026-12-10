# Skills

Skills are reusable prompt packages that extend Reflect with task-specific instructions. They let you capture a repeatable procedure once, instead of re-explaining it each session.

---

## What Are Skills?

A skill is a directory containing a `SKILL.md` file. Its markdown body tells Reflect how to handle a specific type of task: step-by-step instructions, conventions, and tool-usage patterns.

Use a skill for a repeatable procedure that's too specific for AGENTS.md but too long to retype each time. Reflect activates a skill when it applies to your current task.

---

## Skill Locations

Reflect discovers skills from these directories:

| Location | Scope |
|----------|-------|
| `~/.reflect/skills/` | User |
| `.reflect/skills/` | Project (requires folder trust) |
| `.zero/skills/` | Project, legacy alias (requires folder trust) |
| `skills/` | Project, plain directory (requires folder trust) |

Each directory holds one subdirectory per skill, and each of those contains a
`SKILL.md`.

---

## Creating a Skill

### Directory Structure

Each skill lives in its own directory with a `SKILL.md` file:

```
~/.reflect/skills/
  commit/
    SKILL.md
  review-pr/
    SKILL.md
```

### SKILL.md Format

A skill file has YAML frontmatter followed by markdown instructions:

```markdown
---
name: commit
description: Create well-formatted git commits following conventional commit standards. Use when the user wants to commit changes or asks for /commit.
user-invocable: true
---

# Git Commit Skill

Review staged changes and create a commit with a clear, conventional message.

## Steps

1. Run `git diff --staged` to see changes
2. Summarize what changed and why
3. Create commit message following conventional commits format
4. Run `git commit -m "..."` with the message
```

### Core Frontmatter Fields

| Field | Description |
|-------|-------------|
| `name` | Skill identifier (lowercase letters, digits, hyphens) |
| `description` | What the skill does and when to use it |

### Optional Frontmatter Fields

| Field | Description |
|-------|-------------|
| `allowed-tools` | Tools the skill uses |
| `user-invocable` | Whether you can run the skill as a slash command |
| `model-invocable` | Whether Reflect may invoke the skill automatically |
| `invocable` | Shorthand: `user`, `model`, `all`, or `none` |
| `license` | License identifier |
| `version`, `author`, `category`, `tags` | Display and marketplace metadata |
| `auto-invoke` | `true` to let Reflect choose the skill without an explicit mention |
| `paths` | Glob paths where the skill applies |

---

## Using Skills

### Run a Skill

Each skill is a slash command named after the skill:

```
/commit              # Runs the "commit" skill
/review-pr           # Runs the "review-pr" skill
```

Pass arguments after the name:

```
/commit fix the build
```

### Qualified Names

The slash command is the directory name. To avoid a collision, invoke the skill
by its qualified `scope:name` form:

```
/local:commit        # From ./.reflect/skills/
/user:commit         # From ~/.reflect/skills/
```

### Automatic Invocation

Reflect can invoke a skill automatically when it recognizes a relevant task.
Write a specific `description`, or set `auto-invoke: true` and optional `paths`.

---

## CLI Management

Manage skills from the command line:

```bash
reflect skills list                         # list installed skills
reflect skills info <name>                  # show one skill's details
reflect skills install <owner/repo> [name]  # install all or one skill
reflect skills remove <name>                # uninstall
reflect skills audit                        # security-scan installed skills
```

Skill invocations are recorded for the skill curator by default (a small
best-effort usage record, never blocking the invocation) so
`reflect skills curator status/run` can archive cold agent-created skills
with accurate usage data. To disable recording, set
`REFLECT_SKILL_CURATOR=0` (`false`, `no`, and `off` also disable).

---

## Installing Skills

Reflect ships **no bundled skills** by default. Install them directly from any
public GitHub repository:

```bash
reflect skills install <owner/repo> [skill]    # install after user approval
reflect skills audit                           # security-scan installed skills
```

`reflect skills search` and `reflect skills trending` read the public skills
index, built from
[GrayCodeAI/graycode-skills](https://github.com/GrayCodeAI/graycode-skills) and
republished whenever that repository changes:

```bash
reflect skills search review
reflect skills install GrayCodeAI/graycode-skills code-review
```

If the index cannot be fetched, Reflect falls back to its cached copy, and
without one it fails with a message suggesting a direct install. To search your
own index instead, set `REFLECT_SKILLS_INDEX` to an `https://` URL or a local file path
of a JSON file shaped like:

```json
{"version": 1, "skills": [{"name": "go-review", "description": "Reviews Go code",
  "category": "engineering", "tags": ["go"], "repo": "your-org/your-skills"}]}
```

Once installed, skills are discovered from the locations listed above.

### Install-time security and the lockfile

Every install runs two scans on skill content before it is written:

1. **Unicode audit** — dangerous homoglyph/injection characters are
   stripped (reported as `sanitized`).
2. **Threat scan** — pattern scan for command injection, data
   exfiltration, encoded payloads, and network calls, scored 0-100.
   Content scoring below 30 is **refused**; scores in the warning band
   install with a printed report.

Each install is recorded in a `skills-lock.json` next to the installed
skills (user or project scope), pinning the source repo, the cloned
commit, and the SHA-256 of the installed content. Removing a skill drops
its lock entry.

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Plugins](09-plugins.md) | Multi-component plugins and marketplace |
| [Hooks](10-hooks.md) | Event-driven automation |

---

© 2026 GrayCode AI. All rights reserved.