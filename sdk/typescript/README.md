# Reflect TypeScript SDK

This ESM package ships TypeScript declarations and runs on Node.js 20+ with zero runtime
dependencies. From an application, install it with `npm install /path/to/reflect/sdk/typescript`.
Put the Reflect executable on PATH or pass its path as `executable`.

```ts
import { ReflectClient } from "@graycodeai/reflect-sdk";

const client = await ReflectClient.start({ args: ["--profile", "offline", "acp"] });
try {
  const id = await client.newSession(process.cwd());
  const turn = await client.prompt(id, "Describe the model request", {
    onText: (chunk) => process.stdout.write(chunk),
  });
  console.log("\n", turn.stopReason);
} finally {
  await client.close();
}
```

Use `listSessions()` to find saved IDs and `loadSession(id)` to resume in a new process.
`status(id)` reports session state. `setWorkspace(id, absoluteDirectory)` switches the
workspace between turns. `events(id, { after, limit })` returns durable journal events in
sequence. Pass its `next` value as `after` while `more` is true. `cancel(id)` interrupts
an active prompt. Distinct sessions may prompt concurrently, with one active prompt per session.

Use `enqueue` to submit ordered follow-ups. The optional `timeoutMs` starts at
submission and includes the wait for previous turns.

```ts
const controller = new AbortController();
const first = client.enqueue(id, "Read the test output", { onText: console.log });
const second = client.enqueue(id, "Summarize the failure", {
  signal: controller.signal, timeoutMs: 30000,
});
const results = await Promise.all([first, second]);
```

Call `controller.abort()` to withdraw a waiting prompt or interrupt its running
turn. The promise rejects with the signal's reason. An expired deadline rejects
with a `TimeoutError`. The next prompt starts once Reflect acknowledges the preceding
turn. A rejected RPC or streaming callback error affects only its own turn.
Per session, `start({ queueLimit: 64 })` allows 64 waiting prompts in addition to
the active one. A full queue or a release attempt while work is pending rejects.
Closing the connection rejects outstanding work. If a running cancellation receives
no acknowledgment within `cancelTimeoutMs` (default 10000), the SDK closes the
connection so later turns cannot receive stale output.

Pass `onPermission(request)` to `start` to receive the server's session ID, tool call and
offered options. Return `true` to approve once. An absent handler, an exception, or any other
result denies the request. Supply `onQuestion(sessionId, question)` to answer an interactive
question with a string. Both callbacks may return promises. `onText` is synchronous. A
rejected RPC raises `RPCError` with the server's `code`.

`followEvents(id, { after, limit, signal })` replays committed events strictly after
the cursor and then waits for new commits. Checkpoint each event's `seq` after
processing it. After a restart, load the saved session and resume with that checkpoint.

```ts
for await (const event of client.followEvents(id, { after: lastProcessed, signal })) {
  await processAndCheckpoint(event, event.seq);
}
```

Break from the loop or call the iterator's `return()` to stop reading. An aborted signal
rejects the pending read with its reason. Releasing the session ends its followers, and
closing the client ends all its followers. A transport error reaches the consumer so it
can reconnect using its checkpoint.

Run the fixture and real offline smoke tests from the repository root after `make build`.
The shared protocol fixture requires Python 3.

```sh
REFLECT_BIN="$PWD/bin/reflect" node --test sdk/typescript/test.mjs
```
