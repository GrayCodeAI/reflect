# Workflows

## Interactive Input

- `/command` invokes a Reflect slash command.
- `!command` runs a direct shell command when the current permission mode allows it.
- `@path` adds file or directory context.
- `Esc` interrupts the current operation.
- Use session, checkpoint, branch, rewind, and compact commands for long work.

## Headless Review

Use a bounded, machine-readable review in CI:

```bash
reflect review run HEAD --output-format json --max-turns 8
```

Review findings remain structured and severity-based. Provider retries,
permissions, and tool timeouts are still enforced in headless mode.

## MCP-Backed Analysis

1. Establish project trust.
2. Merlin configured MCP servers with `reflect mcp`.
3. Run the review or scan command.
4. Check the persisted findings and event output.

Do not bypass trust or permission controls to make an MCP tool convenient.

## Session Recovery

Use `/session`, `/resume`, `/continue`, `/checkpoint`, and `/rewind` to recover
from interruptions. Reflect trims incomplete tool turns before a cancelled session
is reused, preserving provider transcript invariants.

## Recording and Replay

Use `--record` when diagnosing a terminal or provider interaction, then replay
the resulting artifact without making another live provider request. Keep
recordings free of credentials and sensitive tool output.

## Skills and Preferences

Install skills through the registry, audit them before activation, and keep
large references in `references/` rather than bloating `SKILL.md`. Use learned
preferences for style alignment only; never use them to override security or
explicit project policy.

## Browser workflow history

In `reflect web` or its desktop window, open a saved conversation, expand **Session activity**, and choose **Refresh**. **Workflow runs** lists tool batches from the current session, newest first. Expand a turn to see each tool's status. Refresh during an active turn to read its current journal. After a restart the same view reads saved events. An incomplete entry means the recorded invocation has no terminal result.

The native `Workflow` tool loads an ordered definition. Its returned steps appear as **Defined**. Tool calls that actually execute have their own recorded outcomes. Historical rows are read-only. Approval prompts and the **Stop** button operate on the live chat turn.

The paired browser requests `GET /web/sessions/{id}/activity`. Each item in `workflows` contains the journal sequence of its first step, its status and an ordered list of steps. Turn numbers and start times are included when the session recorded them. Step summaries omit invocation arguments, prompts and raw output.

## Browser terminal output

Open a saved conversation in `reflect web`, expand **Terminal output**, and choose a terminal. **Refresh terminals** reloads the list and the selected transcript. The panel shows up to the last 64 KiB as plain text. The agent's next `TerminalRead` still receives its pending output.

Only terminals created for that conversation in the current browser daemon are available. A finished process remains inspectable until its terminal is removed or the daemon stops. The panel supports a read-only view. Creating a terminal and sending input use Reflect's normal tool approval path. SSH-only, sandboxed, and custom shell backends have no local PTY panel.

The paired browser uses `GET /web/sessions/{id}/terminals` for metadata, then `GET /web/sessions/{id}/terminals/{terminal}` for a snapshot. Closing the daemon, cancelling the active turn, or deleting the conversation releases its PTYs.

The browser uses the active profile and CLI tool selection for reminder controls. For example, `reflect web --tools "remind"` allows creating or editing reminders, and `reflect web --disallowed-tools schedule-delete` disables removal. Argument-scoped denies disable that manual operation. Direct requests to reminder endpoints enforce the same controls.
