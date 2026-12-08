import { spawn } from "node:child_process";
import { createInterface } from "node:readline";

const followStopped = Symbol("event follower stopped");

export class RPCError extends Error {
  constructor(code, message) {
    super(message);
    this.name = "RPCError";
    this.code = code;
  }
}

export class ReflectClient {
  #process;
  #permission;
  #question;
  #nextId = 0;
  #pending = new Map();
  #turns = new Map();
  #waiting = new Map();
  #releasing = new Set();
  #followers = new Map();
  #queueLimit;
  #cancelTimeoutMs;
  #stopped;
  #closing;
  #failure;

  constructor(child, onPermission, onQuestion, queueLimit, cancelTimeoutMs) {
    this.#process = child;
    this.#queueLimit = queueLimit;
    this.#cancelTimeoutMs = cancelTimeoutMs;
    this.#permission = onPermission;
    this.#question = onQuestion;
    this.#stopped = new Promise((resolve) => child.once("close", resolve));
    child.on("error", (error) => this.#disconnect(error));
    child.stdin.on("error", (error) => this.#disconnect(error));
    void this.#read();
  }

  static async start({
    executable = "reflect", args = ["acp"], env = {}, cwd, onPermission, onQuestion, handshakeTimeoutMs = 10000,
    queueLimit = 64, cancelTimeoutMs = 10000,
  } = {}) {
    if (!Number.isSafeInteger(queueLimit) || queueLimit < 0) throw new RangeError("queueLimit must be a nonnegative integer");
    if (!Number.isSafeInteger(cancelTimeoutMs) || cancelTimeoutMs < 1 || cancelTimeoutMs > 2147483647) {
      throw new RangeError("cancelTimeoutMs must be between 1 and 2147483647");
    }
    const child = spawn(executable, args, {
      cwd, env: { ...process.env, ...env }, stdio: ["pipe", "pipe", "inherit"],
      detached: process.platform !== "win32",
    });
    const client = new ReflectClient(child, onPermission, onQuestion, queueLimit, cancelTimeoutMs);
    const timer = setTimeout(() => client.#disconnect(new Error("Reflect handshake timed out")), handshakeTimeoutMs);
    try {
      const result = await client.#call("initialize", {
        protocolVersion: 1, clientCapabilities: { tools: { approval: true } },
      });
      if (result.protocolVersion !== 1) throw new Error("unsupported Reflect ACP protocol version");
      return client;
    } catch (error) {
      await client.close();
      throw error;
    } finally {
      clearTimeout(timer);
    }
  }

  #send(message) {
    if (this.#failure) return Promise.reject(this.#failure);
    return new Promise((resolve, reject) => {
      this.#process.stdin.write(JSON.stringify({ jsonrpc: "2.0", ...message }) + "\n", (error) => {
        if (error) reject(error);
        else resolve();
      });
    });
  }

  #call(method, params, signal) {
    if (this.#failure) return Promise.reject(this.#failure);
    if (signal?.aborted) return Promise.reject(signal.reason);
    const id = ++this.#nextId;
    const abort = () => {
      this.#pending.get(id)?.reject(signal.reason);
      this.#pending.delete(id);
    };
    return new Promise((resolve, reject) => {
      this.#pending.set(id, { resolve, reject });
      signal?.addEventListener("abort", abort, { once: true });
      this.#send({ method, params, id }).catch((error) => {
        this.#pending.delete(id);
        reject(error);
      });
    }).finally(() => signal?.removeEventListener("abort", abort));
  }

  async #read() {
    const lines = createInterface({ input: this.#process.stdout, crlfDelay: Infinity });
    try {
      for await (const line of lines) {
        const msg = JSON.parse(line);
        if (msg.jsonrpc !== "2.0") throw new Error("expected JSON-RPC 2.0");
        this.#dispatch(msg);
      }
      this.#disconnect(new Error("Reflect closed stdout"));
    } catch (error) {
      this.#disconnect(error);
    } finally {
      lines.close();
    }
  }

  #dispatch(msg) {
    if (msg.method === undefined) {
      const request = this.#pending.get(msg.id);
      if (request) {
        this.#pending.delete(msg.id);
        if (msg.error) request.reject(new RPCError(msg.error.code, msg.error.message));
        else request.resolve(msg.result);
      }
      return;
    }
    if ("id" in msg) {
      this.#respond(msg).catch((error) => this.#disconnect(error));
      return;
    }
    if (msg.method !== "session/update") return;
    const { sessionId, update } = msg.params;
    const turn = this.#turns.get(sessionId);
    if (turn && !turn.withdrawn && update.sessionUpdate === "agent_message_chunk" && update.content.type === "text") {
      turn.chunks.push(update.content.text);
      if (turn.onText && !turn.callbackFailed) {
        try {
          turn.onText(update.content.text);
        } catch (error) {
          turn.callbackFailed = true;
          turn.error = error;
        }
      }
    }
  }

  async #respond({ method, id, params }) {
    if (method === "session/request_permission") return this.#handlePermission(id, params);
    if (method === "session/askUser") {
      const turn = this.#turns.get(params.sessionId);
      if (this.#question && turn && !turn.withdrawn) {
        try {
          const answer = await this.#question(params.sessionId, params.question, params.input ?? {question: params.question});
          if (typeof answer === "string" && !turn.withdrawn && this.#turns.get(params.sessionId) === turn) {
            return this.#send({ id, result: { answer } });
          }
        } catch {
          // The server can report that no answer was available.
        }
      }
      return this.#send({ id, error: { code: -32000, message: "no answer available" } });
    }
    return this.#send({ id, error: { code: -32601, message: "method not found" } });
  }

  async #handlePermission(id, params) {
    let allowed = false;
    const turn = this.#turns.get(params.sessionId);
    if (turn && !turn.withdrawn && this.#permission) {
      try {
        allowed = (await this.#permission(params)) === true && !turn.withdrawn && this.#turns.get(params.sessionId) === turn;
      } catch {
        // A failing approval handler denies the request.
      }
    }
    const kind = allowed ? "allow_once" : "reject_once";
    const option = params.options?.find((o) => o.kind === kind);
    const outcome = option?.optionId ? { outcome: "selected", optionId: option.optionId } : { outcome: "cancelled" };
    await this.#send({ id, result: { outcome } });
  }

  async newSession(cwd) {
    const result = await this.#call("session/new", { cwd });
    return result.sessionId;
  }

  loadSession(sessionId) {
    return this.#call("session/load", { sessionId });
  }

  async listSessions() {
    return (await this.#call("session/list", {})).sessions ?? [];
  }

  status(sessionId) {
    return this.#call("session/status", { sessionId });
  }

  async events(sessionId, { after = 0, limit = 64 } = {}) {
    const page = await this.#call("session/events", { sessionId, after, limit });
    return { ...page, events: page.events ?? [] };
  }

  watchEvents(sessionId, { after = 0, limit = 64, waitMillis = 30000, signal } = {}) {
    return this.#call("session/watchEvents", { sessionId, after, limit, waitMillis }, signal);
  }

  followEvents(sessionId, { after = 0, limit = 64, signal } = {}) {
    const controller = new AbortController();
    const stream = this.#follow(sessionId, after, limit, signal, controller);
    return {
      [Symbol.asyncIterator]() { return this; },
      next: () => stream.next(),
      return: () => {
        controller.abort(followStopped);
        return stream.return();
      },
    };
  }

  async *#follow(sessionId, after, limit, signal, controller) {
    if (!sessionId || !Number.isSafeInteger(after) || after < 0 || !Number.isInteger(limit) || limit < 0 || limit > 256) {
      throw new RangeError("expected a session ID, a nonnegative safe cursor and a page size between 0 and 256");
    }
    signal?.throwIfAborted();
    if (this.#releasing.has(sessionId)) return;
    const group = this.#followers.get(sessionId) ?? new Set();
    group.add(controller);
    this.#followers.set(sessionId, group);
    const abort = () => controller.abort(signal.reason);
    signal?.addEventListener("abort", abort, { once: true });
    try {
      while (!controller.signal.aborted) {
        const page = await this.watchEvents(sessionId, { after, limit, waitMillis: 1000, signal: controller.signal });
        const events = page.events ?? [];
        let cursor = after;
        for (const event of events) {
          if (!Number.isSafeInteger(event.seq) || event.seq <= cursor) throw new Error(`journal event sequence does not follow cursor ${cursor}`);
          cursor = event.seq;
        }
        if (cursor !== page.next || (!events.length && page.more)) throw new Error(`inconsistent journal page at cursor ${after}`);
        for (const event of events) {
          controller.signal.throwIfAborted();
          if (this.#failure) throw this.#failure;
          after = event.seq;
          yield event;
        }
      }
      controller.signal.throwIfAborted();
    } catch (error) {
      if (error !== followStopped) throw error;
    } finally {
      signal?.removeEventListener("abort", abort);
      group.delete(controller);
      if (!group.size && this.#followers.get(sessionId) === group) this.#followers.delete(sessionId);
    }
  }

  #stopFollowers(sessionId) {
    for (const controller of this.#followers.get(sessionId) ?? []) controller.abort(followStopped);
    this.#followers.delete(sessionId);
  }

  async releaseSession(sessionId) {
    if (this.#turns.has(sessionId) || this.#releasing.has(sessionId)) throw new Error(`session ${sessionId} has pending work or is being released`);
    this.#releasing.add(sessionId);
    this.#stopFollowers(sessionId);
    try {
      return await this.#call("session/close", { sessionId });
    } finally {
      this.#releasing.delete(sessionId);
    }
  }

  setMode(sessionId, mode) {
    return this.#call("session/setMode", { sessionId, mode });
  }

  setWorkspace(sessionId, cwd) {
    return this.#call("session/setWorkspace", { sessionId, cwd });
  }

  cancel(sessionId) {
    return this.#send({ method: "session/cancel", params: { sessionId } });
  }

  async prompt(sessionId, text, options = {}) {
    if (this.#turns.has(sessionId)) throw new Error(`prompt already active for ${sessionId}`);
    return this.enqueue(sessionId, text, options);
  }

  async enqueue(sessionId, text, { onText, signal, timeoutMs } = {}) {
    if (this.#failure) throw this.#failure;
    if (!sessionId) throw new TypeError("a session ID is required");
    if (this.#releasing.has(sessionId)) throw new Error(`session ${sessionId} is being released`);
    if (timeoutMs !== undefined && (!Number.isSafeInteger(timeoutMs) || timeoutMs < 1 || timeoutMs > 2147483647)) {
      throw new RangeError("timeoutMs must be between 1 and 2147483647");
    }
    signal?.throwIfAborted();
    const queue = this.#waiting.get(sessionId) ?? [];
    if (this.#turns.has(sessionId) && queue.length >= this.#queueLimit) throw new Error(`prompt queue full for ${sessionId}`);
    return new Promise((resolve, reject) => {
      const turn = { text, chunks: [], onText, signal, resolve, reject };
      turn.onAbort = () => this.#withdraw(sessionId, turn, signal.reason);
      signal?.addEventListener("abort", turn.onAbort, { once: true });
      if (timeoutMs !== undefined) {
        turn.deadline = setTimeout(() => this.#withdraw(sessionId, turn, new DOMException("prompt deadline exceeded", "TimeoutError")), timeoutMs);
      }
      queue.push(turn);
      this.#waiting.set(sessionId, queue);
      this.#advance(sessionId);
    });
  }

  #cleanup(turn) {
    clearTimeout(turn.deadline);
    turn.signal?.removeEventListener("abort", turn.onAbort);
  }

  #advance(sessionId) {
    const queue = this.#waiting.get(sessionId);
    if (this.#failure || !queue || this.#turns.has(sessionId)) return;
    const turn = queue.shift();
    if (!queue.length) this.#waiting.delete(sessionId);
    this.#turns.set(sessionId, turn);
    void this.#run(sessionId, turn);
  }

  async #run(sessionId, turn) {
    try {
      const result = await this.#call("session/prompt", { sessionId, prompt: [{ type: "text", text: turn.text }] });
      if (turn.callbackFailed) throw turn.error;
      turn.resolve({ text: turn.chunks.join(""), stopReason: result.stopReason });
    } catch (error) {
      turn.reject(error);
    } finally {
      this.#cleanup(turn);
      clearTimeout(turn.cancelTimer);
      this.#turns.delete(sessionId);
      this.#advance(sessionId);
    }
  }

  #withdraw(sessionId, turn, reason) {
    if (this.#failure || turn.withdrawn) return;
    turn.withdrawn = true;
    this.#cleanup(turn);
    turn.reject(reason);
    if (this.#turns.get(sessionId) === turn) {
      // Keep the session reserved until the server acknowledges this prompt.
      turn.cancelTimer = setTimeout(() => this.#disconnect(new Error("Reflect did not acknowledge cancellation")), this.#cancelTimeoutMs);
      this.cancel(sessionId).catch((error) => this.#disconnect(error));
    } else {
      const queue = this.#waiting.get(sessionId);
      if (!queue) return;
      const i = queue.indexOf(turn);
      if (i !== -1) queue.splice(i, 1);
      if (!queue.length) this.#waiting.delete(sessionId);
    }
  }

  #disconnect(error) {
    if (this.#failure) return;
    this.#failure = error;
    for (const queue of this.#waiting.values()) {
      for (const turn of queue) {
        this.#cleanup(turn);
        turn.reject(error);
      }
    }
    this.#waiting.clear();
    for (const request of this.#pending.values()) request.reject(error);
    this.#pending.clear();
    this.#closing = this.#shutdown();
  }

  async #shutdown() {
    this.#process.stdin.end();
    const timer = setTimeout(() => {
      if (!this.#process.pid) return;
      try {
        if (process.platform === "win32") this.#process.kill("SIGKILL");
        else process.kill(-this.#process.pid, "SIGKILL");
      } catch (error) {
        if (error.code !== "ESRCH") this.#process.kill("SIGKILL");
      }
    }, 1000);
    try {
      await this.#stopped;
    } finally {
      clearTimeout(timer);
    }
  }

  close() {
    for (const id of this.#followers.keys()) this.#stopFollowers(id);
    this.#disconnect(new Error("Reflect client closed"));
    return this.#closing;
  }
}
