# Work in an SSH checkout

The `ssh` profile runs Reflect headlessly on your machine and gives the model tools for one remote checkout. The model connection and Reflect session history stay local. The configured SSH subsystem owns the workspace path. The profile excludes local file tools, project hooks, project memory, Git snapshots and automatic local lint, tests and commits.

## Configure the remote helper

Build the helper for the Linux host. Install it in an operator-owned directory and give the dedicated SSH account access to the intended checkout.

```sh
go build -o reflect-ssh-workspace ./cmd/reflect-ssh-workspace
```

Configure the OpenSSH server's `reflect-workspace` subsystem with the absolute path of the installed executable and checkout. Every account allowed to invoke that subsystem uses the workspace configured here, subject to its Unix permissions.

```text
Subsystem reflect-workspace /opt/reflect/bin/reflect-ssh-workspace --root /srv/checkouts/project
```

This configuration enables `RemoteList` and `RemoteRead`. Add `--write` to enable `RemoteWrite`. Add `--run` to request sandboxed `RemoteRun`. The helper uses Linux `openat2` for file confinement. Command execution additionally requires Linux amd64 or arm64, `/usr/bin/bwrap`, `/usr/bin/prlimit`, user namespaces and seccomp. The helper probes the command sandbox on startup of each Reflect workspace session.

## Start Reflect

Choose an alias from your OpenSSH configuration, configure noninteractive authentication and verify its host key in the account's known-hosts store. Reflect requires strict host-key checking, disables agent and port forwarding, and requests the fixed subsystem without a terminal.

```sh
export REFLECT_SSH_HOST=dev-checkout
reflect --profile ssh --dump-config
reflect --profile ssh -p 'Read README.md and summarize the build instructions.'
```

`REFLECT_SSH_HOST` accepts a letter followed by letters, digits, underscores or dashes. Tool input contains workspace-relative paths. The Linux helper requires a persistent `/etc/machine-id` and a filesystem exposing the checkout directory’s inode and birth time through `statx`. Reflect verifies the checkout identity on every operation. The headless session records the SSH alias, a digest identifying the remote machine and physical directory, and the remote working directory. A cold resume or fork requires the same alias and checkout, including when the model's tool allowlist is empty.

```sh
reflect --profile ssh --session-id audit "Inspect the checkout"
reflect --profile ssh exec --session-id audit "Continue the review"
reflect --profile ssh --resume audit --fork-session --session-id follow-up "Explore a second approach"
```

`--continue` selects the most recent conversation for the configured remote checkout. Changing the alias or replacing or moving the checkout requires a new conversation. Older local sessions can still resume locally. Older transcripts with remote tools in their request headers or tool calls and no recorded pin require a fresh conversation. A historical transcript without workspace metadata can only resume locally when its journal and messages contain no remote tool evidence.

| Tool | Behavior |
| --- | --- |
| `RemoteList` | Lists one directory with up to 256 entries. |
| `RemoteRead` | Reads a regular UTF-8 text file up to 256 KiB and returns its SHA-256 digest. |
| `RemoteWrite` | Atomically replaces text using the expected digest from a previous read. An empty digest requests creation. Helper writers serialize replacements in the same directory. |
| `RemoteRun` | Runs an argument vector in a read-only snapshot of the remote checkout. The active helper advertises this tool only after the isolation probe succeeds. |

File operations reject symlinks, cross-mount traversal and multiply linked regular files. The helper excludes `.git`, `.ssh` and `.gnupg` directories. A command snapshot accepts up to 4,096 entries and 64 MiB. Its system runtime consists of the remote system's executable and library directories. Bubblewrap provides private process, user and network namespaces, a private 32 MiB scratch directory, and a seccomp filter that blocks sockets and io_uring. Commands receive a 10-second CPU budget and return up to 64 KiB of combined output. Each operation has a 20-second remote deadline. Closing the transport cancels active work.

This profile provides independent subsystem requests. Persistent terminals, streamed process control, remote LSP and writable command mounts require separate implementations. [DeepSeek SSH package family](https://github.com/deepseek-ai/deepseek-harness/blob/841f76d3c51966375ebed9b25512ebce4ac02079/packages/ssh/README.md)
