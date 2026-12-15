import assert from 'node:assert/strict'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'
import { ReflectACPClient } from '../src/acpClient.mjs'
import { activateWithApi } from '../src/extension.mjs'

const here = dirname(fileURLToPath(import.meta.url))

test('ReflectACPClient speaks JSON-RPC 2.0 over stdio', async () => {
  const mockServerScript = `
    const readline = require('node:readline');
    const rl = readline.createInterface({ input: process.stdin });
    rl.on('line', (line) => {
      const req = JSON.parse(line);
      if (req.method === 'initialize') {
        process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: req.id, result: { protocolVersion: 1, serverInfo: { name: 'reflect-mock' } } }) + '\\n');
      } else if (req.method === 'session/new') {
        process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: req.id, result: { sessionId: 'sess-mock-1' } }) + '\\n');
      } else if (req.method === 'session/prompt') {
        process.stdout.write(JSON.stringify({ jsonrpc: '2.0', method: 'session/update', params: { kind: 'text', text: 'working' } }) + '\\n');
        process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: req.id, result: { stopReason: 'end_turn' } }) + '\\n');
      }
    });
  `
  const client = new ReflectACPClient({
    binary: process.execPath,
    args: ['-e', mockServerScript],
    cwd: here,
  })
  const notifications = []
  client.on('notification', (n) => notifications.push(n))

  try {
    const init = await client.initialize()
    assert.equal(init.protocolVersion, 1)
    const sess = await client.newSession(here)
    assert.equal(sess.sessionId, 'sess-mock-1')
    const res = await client.prompt(sess.sessionId, '/spec auth')
    assert.equal(res.stopReason, 'end_turn')
    assert.equal(notifications.length, 1)
    assert.equal(notifications[0].method, 'session/update')
  } finally {
    client.stop()
  }
})

test('VS Code extension registers and executes all Reflect ACP commands', async () => {
  const registered = new Map()
  const promptsSent = []
  const outputLines = []

  const fakeVscode = {
    window: {
      createOutputChannel: () => ({
        appendLine: (line) => outputLines.push(line),
        show: () => {},
      }),
      showInformationMessage: () => {},
      showInputBox: async () => 'checkout-flow',
    },
    workspace: {
      workspaceFolders: [{ uri: { fsPath: here } }],
      getConfiguration: () => ({
        get: (key) => ({ binaryPath: 'reflect', sandboxMode: 'docker', adaptiveRouting: true })[key],
      }),
    },
    commands: {
      registerCommand: (name, fn) => {
        registered.set(name, fn)
        return { dispose: () => {} }
      },
    },
  }

  let stopped = false
  const fakeClientFactory = () => ({
    on: () => {},
    initialize: async () => ({ protocolVersion: 1 }),
    newSession: async () => ({ sessionId: 'sess-vscode-1' }),
    prompt: async (sid, text) => {
      promptsSent.push({ sid, text })
      return { stopReason: 'end_turn' }
    },
    stop: () => {
      stopped = true
    },
  })

  const context = { subscriptions: [] }
  activateWithApi(context, fakeVscode, fakeClientFactory)
  assert.equal(context.subscriptions.length, 6)

  const sid = await registered.get('reflect.startSession')()
  assert.equal(sid, 'sess-vscode-1')

  await registered.get('reflect.specInterview')()
  await registered.get('reflect.spawnChildWorktree')()
  await registered.get('reflect.previewMockups')()
  await registered.get('reflect.verifySkills')()
  registered.get('reflect.stopSession')()

  assert.equal(stopped, true)
  assert.equal(promptsSent.length, 4)
  assert.match(promptsSent[0].text, /\/spec checkout-flow/)
  assert.match(promptsSent[1].text, /sandbox=docker/)
  assert.ok(outputLines.some((l) => l.includes('sess-vscode-1')))
})
