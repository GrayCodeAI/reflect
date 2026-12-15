import { ReflectACPClient } from './acpClient.mjs'

/**
 * Registers all Reflect ACP commands on a VS Code ExtensionContext.
 * Accepts an injectable `vscodeApi` + `clientFactory` for deterministic unit testing.
 */
export function activateWithApi(context, vscodeApi, clientFactory = (opts) => new ReflectACPClient(opts)) {
  const output = vscodeApi.window.createOutputChannel('Reflect')
  let client = null
  let activeSessionId = null

  const getConfig = () => vscodeApi.workspace.getConfiguration('reflect')

  const ensureSession = async () => {
    if (client && activeSessionId) return activeSessionId
    const cfg = getConfig()
    const cwd = vscodeApi.workspace.workspaceFolders?.[0]?.uri?.fsPath || process.cwd()
    const env = { ...process.env }
    if (cfg.get('adaptiveRouting')) {
      env.REFLECT_ADAPTIVE_ROUTING = '1'
    }
    client = clientFactory({
      binary: cfg.get('binaryPath') || 'reflect',
      args: ['acp'],
      cwd,
      env,
    })
    client.on('notification', (msg) => {
      output.appendLine(`[event] ${msg.method}: ${JSON.stringify(msg.params ?? {})}`)
    })
    await client.initialize()
    const created = await client.newSession(cwd)
    activeSessionId = created.sessionId
    output.appendLine(`Started Reflect ACP session ${activeSessionId}`)
    return activeSessionId
  }

  const sendCommandPrompt = async (promptText) => {
    const sid = await ensureSession()
    output.show(true)
    output.appendLine(`> ${promptText}`)
    const result = await client.prompt(sid, promptText)
    output.appendLine(JSON.stringify(result))
    return result
  }

  const disposables = [
    vscodeApi.commands.registerCommand('reflect.startSession', async () => {
      const sid = await ensureSession()
      vscodeApi.window.showInformationMessage(`Reflect ACP session ready: ${sid}`)
      return sid
    }),
    vscodeApi.commands.registerCommand('reflect.specInterview', async () => {
      const topic = await vscodeApi.window.showInputBox({
        prompt: 'What would you like to design with /spec?',
      })
      if (!topic) return null
      return sendCommandPrompt(`/spec ${topic}`)
    }),
    vscodeApi.commands.registerCommand('reflect.previewMockups', async () => {
      return sendCommandPrompt('/spec mockup preview')
    }),
    vscodeApi.commands.registerCommand('reflect.spawnChildWorktree', async () => {
      const task = await vscodeApi.window.showInputBox({
        prompt: 'Describe the independent slice for a sandboxed child worktree:',
      })
      if (!task) return null
      const sandbox = getConfig().get('sandboxMode') || 'auto'
      return sendCommandPrompt(
        `Spawn an isolated child worktree session (sandbox=${sandbox}) to implement: ${task}`,
      )
    }),
    vscodeApi.commands.registerCommand('reflect.verifySkills', async () => {
      return sendCommandPrompt('Run reflect skills verify and report any lockfile drift.')
    }),
    vscodeApi.commands.registerCommand('reflect.stopSession', () => {
      if (client) {
        client.stop()
        client = null
        activeSessionId = null
        output.appendLine('Stopped Reflect ACP session.')
      }
    }),
  ]

  for (const d of disposables) {
    context.subscriptions.push(d)
  }
  return { output, getActiveSessionId: () => activeSessionId }
}

export async function activate(context) {
  const vscode = await import('vscode')
  return activateWithApi(context, vscode)
}

export function deactivate() {}
