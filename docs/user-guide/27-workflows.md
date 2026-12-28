# Workflows

## Interactive Input

- `/command` invokes a Reflect slash command.
- `!command` runs in your local shell. A failed explicit command never starts an agent turn. Recent commands and terminal output can still appear in the next prompt's terminal context.
- `/run command` uses Reflect's Bash tool and permission checks. Successful output goes into the conversation.
- `/test` runs `go test ./...` and `/lint` runs `golangci-lint run ./...`. Supply a complete replacement command, such as `/test npm test`. Reflect adds failures to the conversation for the next turn.
- `@path` adds file or directory context.
- While a command runs, answer permission prompts or type your next message. Press `Esc` or `Ctrl+C` to stop the command and keep your draft. Press Enter after the command ends to send the draft. A cancelled or denied check never requests a repair.
- Use session, checkpoint, branch, rewind, and compact commands for long work.

### Stop background work

With the chat prompt active, press Esc or Ctrl+C to stop background work
started by `/loop`, `/spec run` or `/parallel`. A foreground command or model
response takes priority. Stop it first, then press Esc again to stop the
background jobs. Your draft and conversation stay on screen.

`/parallel 2 Update the guide | Add parser tests` runs the two tasks in
separate Git worktrees based on the current commit. Uncommitted changes
in your original checkout stay there. The completion message lists each
available branch and checkout. Use `git worktree list` to find them later.
Inspect and save any changes you want to keep. Temporary worktree folders
may be removed by system cleanup. A worktree alone does not sandbox shell
commands or reverse remote operations.

## Verify and recover a mission

Use a trusted Git repository with a committed starting point. A dry run calls
your configured planner and shows the features. Planning and requirements
generation have no file or shell tools. A later invocation plans again.

```sh
reflect mission --dry-run "Add parser edge cases"
reflect mission --verify --verify-command 'go test ./...' --fix-rounds 1 "Add parser edge cases"
```

Choose a check appropriate to your project. The command runs in a temporary
checkout of each worker commit with your local permissions. It has a five-minute
limit and also observes the worker and mission deadlines. A nonzero exit,
a recognized test failure or a recognized empty suite fails the check. An
unrecognized command relies on its exit code. A fix starts from the previous
commit on a new branch and runs the check again. Set `--fix-rounds 0` to
stop at the first failed check for each feature.

With `--verify` alone a read-only model reviews the files. It must successfully
use Read or Grep before reporting its verdict. A reviewer can still miss a bug.
Use a test command for repeatable evidence.

To use tasks saved in a chat, run
`reflect mission --from-tasks --task-session SESSION_ID --dry-run`.
Use a session from the same local directory. The mission reads a snapshot
and leaves the conversation untouched. Remove `--dry-run` and add `--verify`
to check the work as it runs. A dependent wave starts from the previous
wave's verified commit. Tasks already marked complete are skipped. Their
changes need to be present in the starting revision.

### Check changes together

With `--verify`, Reflect first checks each feature separately. When two or
more workers in the same wave pass, Reflect combines their commits in plan
order using Git's `merge-tree --write-tree` and runs the same check on the
combined commit. Use Git 2.38 or newer. Choose a repeatable check because
it runs for each feature, each repair, and the combined result.

Reflect saves a combined candidate on `reflect-review/MISSION_ID/wave-N`
before checking it. A failed check or interruption keeps the candidate for
inspection. A merge conflict stops the mission before a combined branch is
created. In either case, later waves stay blocked and the individual feature
branches remain available. The mission never merges the result into your
working branch. Without `--verify`, features start from the original commit
and you combine and check them yourself.

Workers use the saved autonomy mode when explicitly configured, or the
command's default semi-auto mode. Use `--auto manual` to withhold unattended
approval. A worker that needs an interactive decision stops. Trusted project
setup scripts and the verification command can still run. Git worktrees
isolate files but do not sandbox commands.

Press Ctrl+C to stop a mission. Review the printed paths, then inspect the
saved report, the diff from the reported base, and any retained worktrees.
Replace the uppercase placeholders with values from your run.

```sh
reflect mission list
reflect mission lineage MISSION_ID
reflect mission diff MISSION_ID --stat
reflect mission diff MISSION_ID
reflect mission diff MISSION_ID --feature feat-1
reflect mission diff MISSION_ID --feature feat-1 --attempt 2
git diff BASE_COMMIT WORKER_COMMIT
git worktree list
git -C WORKTREE_PATH status --short
```

Run `mission diff` from the original directory. The default comparison
shows the saved candidate against the mission base, even if the branch
has since moved. Select a feature to see only its changes, or an attempt
to see the repair relative to its input. The display masks recognizable
secrets and limits output to 1 MiB. For larger changes start with `--stat`,
then use Git to inspect specific paths. Uncommitted edits are visible in
the retained worktree.

Review branches under `reflect-mission/` remain in Git. Failed workers and
uncommitted edits can leave checkouts under `mission-worktrees` in Reflect's
state directory. Save wanted files before removing any worktree. If archiving
fails, pass the displayed temporary directory to `reflect mission lineage`
and copy it somewhere durable before system cleanup.

### Recover after losing a terminal

Return to the directory where you started the mission. Run
`reflect mission list` to find its ID and last recorded worktrees, newest
first. Scripts can use `reflect mission list --json`. The list omits prompts
and tool output. Use `reflect mission lineage MISSION_ID` for details.

Reflect records each worker's checkout before its setup script or tools run.
An interrupted host can leave uncommitted files, a temporary verification
checkout or commands still running. Check `git worktree list` and inspect
the recorded paths. Save any drafts you need. An interrupted check has an
unknown outcome. Inspect possible side effects before running it again.

To test an existing commit from the same trusted directory, supply a fresh,
repeatable command. For example, in a Go project run one of these checks.

```sh
reflect mission recheck MISSION_ID --verify-command 'go test ./...'
reflect mission recheck MISSION_ID --feature feat-1 --attempt 2 --verify-command 'go test ./...'
```

Rechecks use a temporary checkout of the recorded commit and run with your
local permissions. They do not include uncommitted work, restart workers
or change the original verdict. Each result appears separately in the
lineage report. A recheck whose final outcome was never saved remains
marked `unknown`. The command requires the original mission host to have
stopped. Use a feature ID if there is no combined commit.

### Save an unfinished worker's draft

After the mission stops, check that no child process is still editing the
files. From the original trusted directory, find the feature and preview
its retained checkout. Git may run configured clean filters during preview.

```sh
reflect mission lineage MISSION_ID
reflect mission recover MISSION_ID --feature feat-1
```

Add `--attempt 2` to select a specific attempt. For large drafts start with
`--stat` and inspect the files in the checkout. The preview separates staged
edits from later working changes. It uses a temporary index and object store,
so neither checkout needs to change.

**Check for secrets before saving.** The preview masks recognizable secrets
and can omit binary contents. The local Git history stores the actual Git
content, including non-ignored untracked files and earlier staged versions.
Ignored untracked files stay in the checkout. Recover changes inside nested
repositories separately. Reflect stops if Git index flags could hide files.
In the retained checkout, run `git ls-files -v` and check paths marked with
a lowercase letter or `S` for edits you need to copy separately.

Use the preview key printed by Reflect to save this version. Keep the same
feature and attempt, and omit `--stat`. If the draft changes, preview it again.

```sh
reflect mission recover MISSION_ID --feature feat-1 --save PREVIEW_KEY
reflect mission diff MISSION_ID --recovery COMMIT
reflect mission recheck MISSION_ID --recovery COMMIT --verify-command 'go test ./...'
```

Use the full commit ID printed by the save command or listed in
`mission lineage`. Reflect creates a new local branch under `reflect-recovery/`.
If both steps contain changes, the parent commit holds the staged version and
the tip holds the working copy. The diff shows both steps. The recheck
tests the saved tip, even if the branch has moved. Choose a command for your
project. The original mission verdict stays intact.

### Finish an interrupted recovery report

If Reflect stops while saving, wait for the save process to exit. From the
original trusted project, run `reflect mission lineage MISSION_ID`. Look for
**Unconfirmed draft saves**. A pending entry means Reflect started a save.
Git may already have created the branch.

Copy the command shown in the entry. Use its full commit ID.

```sh
reflect mission recover MISSION_ID --finish COMMIT
reflect mission diff MISSION_ID --recovery COMMIT
```

`--finish` checks the recorded attempt, commit parents, trees and exact
branch tip before completing the local report. It leaves the Git refs and
working files alone. It does not need the worker checkout or run your test
command. After confirmation, you can recheck the saved commit independently.

If the branch is missing, has moved or points through a symbolic reference,
Reflect leaves the report unconfirmed. Inspect the checkout and run
`git branch --list 'reflect-recovery/MISSION_ID/*'`. Use `git log -p BRANCH`
to inspect an existing branch. If Git never created the branch, preview
the retained files again before saving. A branch created by an older build
without a pending record can still be reviewed with Git.

On Linux, Reflect waits for the pending report, Git objects, branch and final
report to sync in that order. This can take longer for a large draft. Git's
stronger sync settings apply only to the save. If the final sync fails, keep
the worker checkout and check lineage again before retrying. The branch may
already exist. Keep a separate backup for disk loss.

## Review a change before continuing

Run `reflect tour` for a temporary offline exercise. In a local project,
save a baseline with `/checkpoint before refactoring`. Ask for one small
change. The terminal shows a bounded preview of the lines that supported
file tools actually changed. Multi-file patches can show several previews.
Binary files and files over 1 MiB have no inline text preview.

Before starting the next turn, use `/diff checkpoint` for the current turn's
patch or `/hunks` to review it. The picker uses the recorded before and after
images. It excludes later edits made by hand.

| Key | Action |
| --- | --- |
| ↑ or ↓ | Choose a hunk |
| PgUp or PgDn | Read more of the selected patch |
| a or A | Keep this change or all changes in the working tree |
| r | Reverse the selected hunk |
| R | Request rollback of all captured edits, then confirm or cancel |
| Esc | Cancel a pending rollback or leave review |

Keeping a change doesn't stage or commit it. If the file has changed since
the recorded write, inspect it before trying another rollback. The picker
skips incomplete checkpoints and reports them. Shell commands can change
files outside the tracked set, and neither form of recovery reverses remote
effects. Inspect `git status` and staged changes before committing.

## Finding a waiting terminal

In a Rove terminal, Reflect reports when it is working or waiting for approval,
a sign-in or an answer. From another pane in the same window, run
`rove inspect --waiting` for a list or `rove events --waiting` for live JSON.
These commands require a Rove build with the `--waiting` option. Open the
original pane to review the details and respond. Reflect sends only a generic
status label through the terminal's OSC 7501 protocol.

## Headless Review

Pin the commit before running a review. Read the latest attempt for the same
commit as JSON, even if the branch moves during the review.

```bash
commit=$(git rev-parse HEAD)
reflect review run "$commit" --timeout 3m
reflect review show "$commit" --format json
```

In CI, check the command exit status and the JSON `Status` field. An `open`
review has findings. A `passed` review finished with no findings or had an
empty diff. A `failed` review may still include findings from checks that
finished. Run the same command again to retry a failed review. A second
invocation skips a review that is still running.

Reflect reviews the entire initial commit and compares merge commits with
their first parent. Use `reflect review list` to see earlier attempts.
You can pass a review ID or a unique commit prefix of at least four hex
digits to `show`. A numeric ID takes precedence. Use the full commit ID
when two commits share a prefix.

To select checks, pass a comma-separated list such as
`--concerns bugs,correctness`. Reflect rejects unrecognized names before
starting the review. A completed review is reused for that commit, so
choose the checks before the first run.

### Fixing open findings

Inspect the findings before starting a fix. Both commands below can edit
files and create commits automatically. Replace `17` with the review ID.

| Command | What it does |
| --- | --- |
| `reflect review fix 17 --worktree` | Creates fixes on a separate branch. Omitting `--worktree` runs the fix in your current checkout. |
| `reflect review refine 17 --max-iterations 3` | Uses a separate branch and reviews every fix commit for up to three rounds. |

Both commands print the branch name when using a separate checkout.
Inspect that branch before merging it. If unfinished edits remain, Reflect
prints the path to the retained worktree. A fix that makes no committed
changes leaves the review open. A failed review can contain partial
findings. Retry it with `reflect review run` before fixing them.

## Test and repair with a single request

In a local project you trust, run the agent with an explicit test requirement.

```bash
reflect exec --verify --auto semi --json "Fix the parser and cover missing quotes"
```

Reflect runs the project's test command after the agent answers, even if it
made no edits. A failure goes back to the same agent for repair. The next
answer triggers the same checks. The default limit is three rounds, five
minutes from the first check and approximately 8,000 tokens of feedback.
Use `--timeout` to limit the entire task, including the initial answer.

The JSON result includes a `verification` array. Each round records its
outcome, checks, exit codes, durations and any counts the runner reported.
The final exit status is nonzero if no test command was found, a runner
reported an empty suite, the command failed or the task was interrupted.
If a wrapper exits zero and a recognized test summary reports failures,
the check still fails. The report keeps the original exit code.
For runners without a recognized summary, Reflect uses the command's exit
status. Check the diff and test coverage before merging.

Reflect discovers Go, package manager scripts, pytest and Cargo. For a custom
runner set `test_command` to an argument list such as `["make", "test"]` in
your user settings. Set `auto_test` or `auto_lint` to enable checks after
successful edits in other local sessions. These options run project code.
Review the workspace and its scripts before granting trust. Failure excerpts
may reach your selected model, so keep credentials out of test logs.

For local checks without a model, run `reflect verify`. It checks the security
log and managed policy first. It requires workspace trust before it runs
project scripts. If it finds no runner, it reports skipped project checks.
An integrity pass alone gives no evidence about the project's tests.

## Recover isolated attempts

For a spec with a task list, start from a clean Git checkout. The following
command asks two agents to try the next task in separate Git worktrees.
It runs the supplied test command in each checkout and can merge a passing
candidate into the original branch. Review project scripts first.

```bash
reflect spec run --slug parser --max 1 --best-of 2 --verify "go test ./..."
```

If verification fails for all candidates, Reflect leaves the task unchecked
and prints the worktree locations. Interrupting the run also keeps the
available attempts. If the original branch changes, the working tree becomes
dirty or Git rejects the merge, inspect the retained winner. Reflect stops
instead of retrying the task in your main checkout.

```bash
git worktree list
git -C "<reported path>" status --short
git -C "<reported path>" diff
git -C "<reported path>" diff --cached
git diff HEAD...<reported-branch>
```

The first two diffs show uncommitted changes. The last diff shows committed
changes on the candidate branch. An interruption during a merge can leave
Git work in progress, so also run `git status` in the original checkout.
Keep the worktree until you have saved any changes you need.

## MCP-Backed Analysis

1. Establish project trust.
2. Review configured MCP servers with `reflect mcp`.
3. Run the review or scan command.
4. Check the persisted findings and event output.

Do not bypass trust or permission controls to make an MCP tool convenient.

## Session Recovery

Press Esc or Ctrl+C to stop a running turn. Check the working tree before
continuing. Stopping the agent leaves completed edits in place.

After a crash, inspect the files first. In the same project, run
`reflect exec --continue "Summarize the last completed change without editing"`
to continue the latest saved session. Use `--resume <id>` to select a
different session. Reflect records calls before execution. If it finishes a
write and then stops during a command in the same batch, recovery keeps the
write result and flags the command's outcome as unknown. A command may
have changed files or external systems before the interruption. Check its
effects before retrying it. Loading a session never reruns a recorded tool.

| What you want to recover | Command |
| --- | --- |
| An interrupted conversation | `reflect recover` or `/recover`, then select the session ID |
| A saved conversation | `reflect --resume <id>` or `/resume <id>` |
| An earlier conversation checkpoint | `reflect checkpoint restore <name>` creates a new session ID |
| A progress summary from the model | `/checkpoint progress` |
| A local file checkpoint | `/checkpoint [label]` or `reflect snapshot create [label]` |
| Files from an earlier checkpoint | `reflect snapshot list`, then `reflect snapshot diff <hash>` and `reflect snapshot restore <hash>` |

File checkpoints live in a private Git history under user state. They cover
the workspace tree, including non-ignored new files. Review the diff before
restoring, since new files may disappear from the working tree. A restore
first saves the current tree and reports the exact ID to recover it. If a
restore is interrupted, use `reflect snapshot list` to find that backup.
Keep separate backups of ignored files. Conversation rewind affects the
transcript only.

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
