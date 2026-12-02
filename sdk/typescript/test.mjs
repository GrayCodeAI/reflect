import assert from "node:assert/strict";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { ReflectClient, RPCError } from "./index.mjs";

const peer = {
  executable: process.env.PYTHON ?? "python3",
  args: [fileURLToPath(new URL("../python/tests/peer.py", import.meta.url))],
};

test("independent streamed prompts and asynchronous permission/question replies", { timeout: 5000 }, async () => {
  const client = await ReflectClient.start({
    ...peer,
    onPermission: async ({ sessionId }) => (await client.status(sessionId)).sessionId === "A",
    onQuestion: (sessionId, question) => {
      assert.equal(question, "Name?");
      return sessionId.toLowerCase();
    },
  });
  try {
    const chunks = [];
    const [a, b] = await Promise.all([
      client.prompt("A", "go", { onText: (chunk) => chunks.push(chunk) }),
      client.prompt("B", "go"),
    ]);
    assert.equal(a.text, "A:yes:a");
    assert.equal(a.text, chunks.join(""));
    assert.deepEqual(b, { text: "B:no:b", stopReason: "end_turn" });
  } finally {
    await client.close();
  }
});

test("default denial, cancellation, overlap and transport closure", { timeout: 5000 }, async () => {
  const client = await ReflectClient.start(peer);
  function hold() {
    let start;
    const ready = new Promise((resolve) => { start = resolve; });
    return { ready, done: client.prompt("A", "hold", { onText: start }) };
  }
  try {
    assert.equal((await client.prompt("A", "go")).text, "A:no:unavailable");
    const turn = hold();
    await turn.ready;
    await assert.rejects(client.prompt("A", "overlap"), /already active/);
    await client.cancel("A");
    assert.equal((await turn.done).stopReason, "cancelled");
    const pending = hold();
    await pending.ready;
    const rejected = Promise.all([pending.done, client.enqueue("A", "waiting at close")].map((result) => assert.rejects(result, /closed/)));
    await client.close();
    await rejected;
  } finally {
    await client.close();
  }
});

test("offline Reflect persists each session, workspace and event cursor", { skip: !process.env.REFLECT_BIN, timeout: 30000 }, async () => {
  const root = await mkdtemp(join(tmpdir(), "reflect-sdk-"));
  const aDir = join(root, "first");
  const bDir = join(root, "second");
  const options = {
    executable: resolve(process.env.REFLECT_BIN), cwd: root, args: ["--profile", "offline", "acp"],
    env: Object.fromEntries(["CONFIG", "STATE", "CACHE", "SESSIONS"].map((kind) =>
      [`REFLECT_${kind}_DIR`, join(root, kind.toLowerCase())])),
  };
  let client;
  try {
    await Promise.all([mkdir(aDir), mkdir(bDir)]);
    client = await ReflectClient.start(options);
    const [a, b] = await Promise.all([client.newSession(aDir), client.newSession(bDir)]);
    assert.notEqual(a, b);
    assert.equal((await client.status(a)).snapshot.workspace, aDir);
    assert.equal((await client.status(b)).snapshot.workspace, bDir);
    assert.equal((await client.setWorkspace(a, bDir)).cwd, bDir);
    const chunks = [];
    const [x, next, y] = await Promise.all([
      client.enqueue(a, "one", { onText: (chunk) => chunks.push(chunk) }), client.enqueue(a, "follow-up"), client.enqueue(b, "two"),
    ]);
    assert.equal(next.stopReason, "end_turn");
    assert.match(x.text, /offline diagnostic/);
    assert.match(y.text, /offline diagnostic/);
    assert.equal(x.text, chunks.join(""));
    assert.equal(x.stopReason, "end_turn");
    await assert.rejects(client.status("unknown-session"), RPCError);
    const stream = client.followEvents(a, { limit: 4 });
    const initial = [(await stream.next()).value.seq, (await stream.next()).value.seq];
    await stream.return();
    await client.close();
    client = await ReflectClient.start(options);
    assert.ok((await client.listSessions()).some((s) => s.id === a));
    assert.equal((await client.loadSession(a)).messageCount, 4);
    assert.equal((await client.status(a)).snapshot.workspace, bDir);
    const page = await client.events(a, { limit: 1 });
    assert.equal(page.events.length, 1);
    assert.ok(page.more);
    const rest = await client.events(a, { after: page.next });
    assert.ok(rest.events[0].seq > page.next);
    await client.prompt(a, "missed while disconnected");
    const expected = (await client.events(a, { limit: 256 })).events.map((e) => e.seq);
    const resumed = [...initial];
    const follower = client.followEvents(a, { after: initial.at(-1), limit: 2 });
    while (resumed.length < expected.length) resumed.push((await follower.next()).value.seq);
    assert.deepEqual(resumed, expected);
    const pending = follower.next();
    await client.releaseSession(a);
    assert.equal((await pending).done, true);
  } finally {
    await client?.close();
    await rm(root, { recursive: true, force: true });
  }
});

test("FIFO withdrawals, queue bounds, deadlines and per-turn callbacks", { timeout: 5000 }, async () => {
  const client = await ReflectClient.start({
    ...peer, queueLimit: 2,
    onPermission: async ({ sessionId }) => (await client.status(sessionId)).sessionId === "A",
    onQuestion: () => "ok",
  });
  try {
    let started;
    const ready = new Promise((resolve) => { started = resolve; });
    const controller = new AbortController();
    const active = client.enqueue("A", "hold", { signal: controller.signal, onText: started });
    await ready;
    const withdrawal = new AbortController();
    const withdrawn = client.enqueue("A", "withdrawn", { signal: withdrawal.signal });
    const expired = assert.rejects(client.enqueue("A", "expired", { timeoutMs: 25 }), { name: "TimeoutError" });
    await assert.rejects(client.enqueue("A", "overflow"), /full/);
    await assert.rejects(client.releaseSession("A"), /pending work/);
    withdrawal.abort();
    await assert.rejects(withdrawn, { name: "AbortError" });
    const chunks = [];
    const next = client.enqueue("A", "next", { onText: (chunk) => chunks.push(chunk) });
    await expired;
    const final = client.enqueue("A", "final");
    assert.equal((await client.enqueue("B", "independent")).text, "B:no:ok");
    assert.deepEqual((await client.status("A")).seen, ["hold"]);
    controller.abort();
    await assert.rejects(active, { name: "AbortError" });
    assert.equal((await next).text, "A:yes:ok");
    assert.deepEqual(chunks, ["A:", "yes:", "ok"]);
    assert.equal((await final).text, "A:yes:ok");
    assert.deepEqual((await client.status("A")).seen, ["hold", "next", "final"]);
    await client.releaseSession("A");
  } finally {
    await client.close();
  }
});

test("a failed turn releases the queue and a disconnect settles pending work", { timeout: 5000 }, async () => {
  const client = await ReflectClient.start(peer);
  try {
    const failed = assert.rejects(client.enqueue("A", "fail"), RPCError);
    const next = client.enqueue("A", "go");
    await failed;
    assert.equal((await next).text, "A:no:unavailable");
    await Promise.all(["exit", "never sent"].map((text) => assert.rejects(client.enqueue("A", text), /closed/)));
  } finally {
    await client.close();
  }
});

test("a timed-out active turn disconnects an unresponsive peer", { timeout: 5000 }, async () => {
  const client = await ReflectClient.start({ ...peer, cancelTimeoutMs: 50 });
  try {
    await Promise.all([
      assert.rejects(client.enqueue("A", "stubborn", { timeoutMs: 50 }), { name: "TimeoutError" }),
      assert.rejects(client.enqueue("A", "never sent"), /cancellation/),
    ]);
  } finally {
    await client.close();
  }
});

test("event followers handle empty wakeups and stop individually on signal, return, release or close", { timeout: 5000 }, async () => {
  const client = await ReflectClient.start(peer);
  const controller = new AbortController();
  try {
    const streams = new Map(["abort", "return", "release", "close"].map((id) =>
      [id, client.followEvents(id, { after: 41, signal: id === "abort" ? controller.signal : undefined })]));
    for (const stream of streams.values()) assert.equal((await stream.next()).value.seq, 42);
    const waits = new Map([...streams].map(([id, stream]) => [id, stream.next()]));
    for (const id of streams.keys()) assert.equal((await client.status(id)).watches, 3);
    controller.abort();
    await assert.rejects(waits.get("abort"), { name: "AbortError" });
    await streams.get("return").return();
    assert.ok((await waits.get("return")).done);
    await client.releaseSession("release");
    assert.ok((await waits.get("release")).done);
    await assert.rejects(client.followEvents("bad-events", { after: 1 }).next(), /cursor/);
    await client.close();
    assert.ok((await waits.get("close")).done);
  } finally {
    await client.close();
  }
});
