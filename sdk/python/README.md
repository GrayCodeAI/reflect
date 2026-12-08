# Reflect Python SDK

The SDK starts a local Reflect executable and drives sessions over ACP stdio.
From the Reflect checkout, install it with `python -m pip install ./sdk/python`.
It requires Python 3.10+ and a Reflect executable on PATH. Pass `executable`
to select a particular build.

```python
import asyncio
from pathlib import Path
from reflect_sdk import ReflectClient

async def main():
    async with await ReflectClient.start(args=["--profile", "offline", "acp"]) as client:
        session = await client.new_session(str(Path.cwd()))
        result = await client.prompt(session, "Describe the model request",
                                     on_text=lambda chunk: print(chunk, end="", flush=True))
        print("\n", result.stop_reason)

asyncio.run(main())
```

Use `list_sessions()` to find saved IDs and `load_session(id)` to resume in a new process.
`status(id)` reports session state. `set_workspace(id, absolute_directory)` switches the workspace
between turns. `events(id, after=0, limit=64)` returns a page of durable events. Pass its
`next` value as `after` while `more` is true. `cancel(id)` interrupts an active prompt.
Distinct sessions can prompt concurrently. Each session accepts one active prompt at a time.

Use `enqueue` to submit ordered follow-ups. It returns an `asyncio.Future` immediately.
The optional `timeout` in seconds starts at submission and includes the wait for previous turns.

```python
first = client.enqueue(session, "Read the test output", on_text=print)
second = client.enqueue(session, "Summarize the failure", timeout=30)
first_result, second_result = await asyncio.gather(first, second)
```

Call `future.cancel()` to withdraw a waiting prompt or interrupt its running turn.
A cancelled future raises `asyncio.CancelledError`. An expired deadline raises
`asyncio.TimeoutError`. The next prompt starts once Reflect acknowledges the preceding
turn. A rejected RPC or streaming callback error affects only its own turn. Per session,
`start(queue_limit=64)` allows 64 waiting prompts in addition to the active one.
A full queue or a release attempt while work is pending raises `RuntimeError`.
Closing the connection fails outstanding work. If a running cancellation receives no
acknowledgment within `cancel_timeout` seconds (default 10), the SDK closes the connection
so later turns cannot receive stale output.

`on_permission=request_handler` receives the server's session ID, tool call, and offered
options as a dict. Return `True` to approve once. An absent handler, an exception, or any
other result denies the request. Supply `on_question(session_id, question)` to answer an
interactive question with a string. Both handlers may be async. `on_text` is synchronous.
A rejected RPC raises `RPCError` with the server's `code`.

`follow_events(session, after=cursor, limit=64)` replays committed events strictly after
the cursor and then waits for further commits. Checkpoint each event's `seq` after
processing it. To resume after a restart, load the saved session and reuse its checkpoint.

```python
from contextlib import aclosing

async with aclosing(client.follow_events(session, after=last_processed)) as events:
    async for event in events:
        await process_and_checkpoint(event, event["seq"])
```

Cancel the consuming task to interrupt an idle read. Releasing the session ends its
followers, and closing the client ends all its followers. A broken transport raises
`ConnectionError` so the application can reconnect using its checkpoint.

Run the fixture and real offline smoke tests from the repository root after `make build`.

```sh
REFLECT_BIN="$PWD/bin/reflect" PYTHONPATH=sdk/python python3 -m unittest discover -s sdk/python/tests -v
```
