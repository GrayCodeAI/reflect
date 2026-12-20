import { spawn } from 'node:child_process'
import { EventEmitter } from 'node:events'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import readline from 'node:readline'
import { fileURLToPath } from 'node:url'

// Single source of truth: the extension's package.json, stamped by
// scripts/sync-version.py from VERSION. Never hardcode a release here.
const EXTENSION_VERSION = JSON.parse(
  readFileSync(join(dirname(fileURLToPath(import.meta.url)), '..', 'package.json'), 'utf8'),
).version

/**
 * Lightweight zero-dependency stdio JSON-RPC 2.0 client speaking Reflect's ACP
 * protocol (`reflect acp`, protocolVersion = 1).
 */
export class ReflectACPClient extends EventEmitter {
  constructor(options = {}) {
    super()
    this.binary = options.binary || 'reflect'
    this.args = options.args || ['acp']
    this.cwd = options.cwd || process.cwd()
    this.env = options.env || process.env
    this.proc = null
    this.nextId = 1
    this.pending = new Map()
  }

  start() {
    if (this.proc) return
    this.proc = spawn(this.binary, this.args, {
      cwd: this.cwd,
      env: this.env,
      stdio: ['pipe', 'pipe', 'pipe'],
    })

    const rl = readline.createInterface({ input: this.proc.stdout })
    rl.on('line', (line) => {
      const trimmed = line.trim()
      if (!trimmed) return
      let msg
      try {
        msg = JSON.parse(trimmed)
      } catch (err) {
        this.emit('parseError', err, trimmed)
        return
      }
      if (msg.id !== undefined && this.pending.has(msg.id)) {
        const { resolve, reject } = this.pending.get(msg.id)
        this.pending.delete(msg.id)
        if (msg.error) {
          const err = new Error(msg.error.message || 'ACP error')
          err.code = msg.error.code
          reject(err)
        } else {
          resolve(msg.result)
        }
      } else if (msg.method) {
        this.emit('notification', msg)
      }
    })

    this.proc.stderr.on('data', (chunk) => {
      this.emit('stderr', chunk.toString('utf8'))
    })

    this.proc.on('exit', (code, signal) => {
      for (const [, pending] of this.pending) {
        pending.reject(new Error(`reflect acp exited (code=${code}, signal=${signal})`))
      }
      this.pending.clear()
      this.proc = null
      this.emit('exit', { code, signal })
    })
  }

  request(method, params = {}) {
    if (!this.proc || !this.proc.stdin.writable) {
      return Promise.reject(new Error('Reflect ACP client is not running'))
    }
    const id = this.nextId++
    const payload = JSON.stringify({ jsonrpc: '2.0', id, method, params }) + '\n'
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject })
      this.proc.stdin.write(payload, (err) => {
        if (err) {
          this.pending.delete(id)
          reject(err)
        }
      })
    })
  }

  async initialize(clientInfo = { name: 'reflect-vscode', version: EXTENSION_VERSION }) {
    this.start()
    return this.request('initialize', { protocolVersion: 1, clientInfo })
  }

  async newSession(cwd = this.cwd) {
    return this.request('session/new', { cwd })
  }

  async prompt(sessionId, text) {
    return this.request('session/prompt', {
      sessionId,
      prompt: [{ type: 'text', text }],
    })
  }

  stop() {
    if (!this.proc) return
    try {
      this.proc.stdin.end()
    } catch {
      // ignore
    }
    this.proc.kill('SIGTERM')
    this.proc = null
  }
}
