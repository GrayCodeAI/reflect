# Reflect IDE Extensions (VS Code, Zed, JetBrains)

All three IDE integrations communicate with Reflect over the standard **Agent Client Protocol** (`reflect acp`, JSON-RPC 2.0 over stdio, `protocolVersion = 1`).

## VS Code (`editors/vscode/`)

- Commands: `Reflect: Start ACP Session`, `Reflect: Start /spec Interview`, `Reflect: Preview Spec HTML Mockups`, `Reflect: Spawn Sandboxed Child Worktree`, `Reflect: Verify Locked Skills`, `Reflect: Stop ACP Session`.
- Run tests:

```bash
node --test editors/vscode/test/extension.test.mjs
```

- Package a `.vsix` locally with `@vscode/vsce`:

```bash
cd editors/vscode && npx @vscode/vsce package
```

> Publishing to the Visual Studio Marketplace requires a `VSCE_PAT` publisher token for `graycodeai`.

## Zed (`editors/zed/extension.toml`)

Install locally in Zed via **Extensions → Install Dev Extension** pointing to `editors/zed/`.

## JetBrains (`editors/jetbrains/acp-server.json`)

Configure JetBrains ACP External Agent using `editors/jetbrains/acp-server.json` (command `reflect acp`).
