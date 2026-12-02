"""Asynchronous stdio client for Reflect's Agent Client Protocol."""
from __future__ import annotations

import asyncio
import inspect
import json
import math
import os
import signal
from collections import deque
from collections.abc import AsyncGenerator, Awaitable, Callable, Mapping, Sequence
from dataclasses import dataclass
from typing import Any

PermissionHandler = Callable[[dict[str, Any]], bool | Awaitable[bool]]
ChoiceHandler = Callable[[str, dict[str, Any]], str | Awaitable[str]]
QuestionHandler = Callable[[str, str], str | Awaitable[str]]


class RPCError(Exception):
    """A request rejected by Reflect."""

    def __init__(self, code: int, message: str):
        super().__init__(message)
        self.code = code


@dataclass(frozen=True)
class PromptResult:
    text: str
    stop_reason: str


@dataclass(eq=False)
class _Turn:
    text: str
    on_text: Callable[[str], None] | None
    result: asyncio.Future[PromptResult]
    chunks: list[str]
    callback_error: Exception | None = None
    deadline: asyncio.TimerHandle | None = None
    cancel_timer: asyncio.TimerHandle | None = None
    sent: bool = False
    withdrawn: bool = False


@dataclass(eq=False)
class _EventFollow:
    stopped: bool = False
    pending: asyncio.Task | None = None


class ReflectClient:
    def __init__(self, process: asyncio.subprocess.Process, permission: PermissionHandler | None,
                 question: QuestionHandler | None, choices: ChoiceHandler | None = None,
                 queue_limit: int = 64, cancel_timeout: float = 10):
        self._process = process
        self._permission = permission
        self._question = question
        self._choices = choices
        self._next_id = 0
        self._pending: dict[int, asyncio.Future] = {}
        self._turns: dict[str, _Turn] = {}
        self._followers: dict[str, set[_EventFollow]] = {}
        self._waiting: dict[str, deque[_Turn]] = {}
        self._releasing: set[str] = set()
        self._queue_limit = queue_limit
        self._cancel_timeout = cancel_timeout
        self._handlers: set[asyncio.Task] = set()
        self._closed = False
        self._closing: asyncio.Task | None = None
        self._reader = asyncio.create_task(self._read())

    @classmethod
    async def start(
        cls, executable: str = "reflect", args: Sequence[str] = ("acp",), *,
        env: Mapping[str, str] | None = None, cwd: str | None = None,
        on_permission: PermissionHandler | None = None, on_question: QuestionHandler | None = None,
        on_choices: ChoiceHandler | None = None, handshake_timeout: float = 10,
        queue_limit: int = 64, cancel_timeout: float = 10,
    ) -> ReflectClient:
        """Start the server and negotiate ACP v1. env overrides inherited variables."""
        if type(queue_limit) is not int or queue_limit < 0:
            raise ValueError("queue_limit must be a nonnegative integer")
        if not math.isfinite(cancel_timeout) or cancel_timeout <= 0:
            raise ValueError("cancel_timeout must be finite and positive")
        process = await asyncio.create_subprocess_exec(
            executable, *args, stdin=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.PIPE,
            cwd=cwd, env={**os.environ, **(env or {})}, limit=8 * 1024 * 1024,
            start_new_session=os.name == "posix",
        )
        client = cls(process, on_permission, on_question, on_choices, queue_limit, cancel_timeout)
        try:
            init = await asyncio.wait_for(client._call("initialize", {
                "protocolVersion": 1, "clientCapabilities": {"tools": {"approval": True}},
            }), handshake_timeout)
            if init.get("protocolVersion") != 1:
                raise ValueError("unsupported Reflect ACP protocol version")
            return client
        except BaseException:
            await client.close()
            raise

    async def __aenter__(self) -> ReflectClient:
        return self

    async def __aexit__(self, *_exc) -> None:
        await self.close()

    async def _send(self, message: dict) -> None:
        if self._closed:
            raise ConnectionError("Reflect connection closed")
        writer = self._process.stdin
        assert writer is not None
        writer.write((json.dumps({"jsonrpc": "2.0", **message}, separators=(",", ":")) + "\n").encode())
        await writer.drain()

    async def _call(self, method: str, params: dict) -> dict:
        self._next_id += 1
        req_id = self._next_id
        future = asyncio.get_running_loop().create_future()
        self._pending[req_id] = future
        try:
            await self._send({"id": req_id, "method": method, "params": params})
            return await future
        finally:
            self._pending.pop(req_id, None)
            if future.done() and not future.cancelled():
                future.exception()  # Also consume transport failure during drain().

    async def _handle_permission(self, req_id: int | str, params: dict, turn: _Turn | None) -> None:
        allowed = False
        if self._permission is not None and turn is not None and not turn.result.done():
            try:
                decision = self._permission(params)
                if inspect.isawaitable(decision):
                    decision = await decision
                allowed = decision is True and not turn.result.done() and self._turns.get(params["sessionId"]) is turn
            except Exception:
                pass
        kind = "allow_once" if allowed else "reject_once"
        option = next((o.get("optionId") for o in params.get("options", [])
                       if isinstance(o, dict) and o.get("kind") == kind), None)
        outcome = {"outcome": "selected", "optionId": option} if option else {"outcome": "cancelled"}
        await self._send({"id": req_id, "result": {"outcome": outcome}})

    async def _handle_question(self, req_id: int | str, params: dict, turn: _Turn | None) -> None:
        session = params.get("sessionId")
        if (self._choices or self._question) and turn is not None and not turn.result.done():
            try:
                if self._choices:
                    answer = self._choices(session, params.get("input", {"question": params["question"]}))
                else:
                    assert self._question is not None
                    answer = self._question(session, params["question"])
                if inspect.isawaitable(answer):
                    answer = await answer
                if isinstance(answer, str) and not turn.result.done() and self._turns.get(session) is turn:
                    await self._send({"id": req_id, "result": {"answer": answer}})
                    return
            except Exception:
                pass
        await self._send({"id": req_id, "error": {"code": -32000, "message": "no answer available"}})

    def _handler_finished(self, task: asyncio.Task) -> None:
        self._handlers.discard(task)
        if not task.cancelled():
            task.exception()

    async def _read(self) -> None:
        stream = self._process.stdout
        assert stream is not None
        failure = "Reflect closed stdout"
        try:
            while line := await stream.readline():
                msg = json.loads(line)
                if msg.get("jsonrpc") != "2.0":
                    raise ValueError("expected JSON-RPC 2.0")
                method = msg.get("method")
                if method is None:
                    future = self._pending.get(msg.get("id"))
                    if future and not future.done():
                        if "error" in msg:
                            future.set_exception(RPCError(msg["error"]["code"], msg["error"]["message"]))
                        else:
                            future.set_result(msg["result"])
                    continue
                params = msg.get("params", {})
                if "id" in msg:
                    if method in ("session/request_permission", "session/askUser"):
                        handler = self._handle_question if method == "session/askUser" else self._handle_permission
                        turn = self._turns.get(params.get("sessionId"))
                        task = asyncio.create_task(handler(msg["id"], params, turn))
                        self._handlers.add(task)
                        task.add_done_callback(self._handler_finished)
                    else:
                        await self._send({"id": msg["id"], "error": {"code": -32601, "message": "method not found"}})
                elif method == "session/update":
                    turn = self._turns.get(params["sessionId"])
                    update = params["update"]
                    if turn and not turn.result.done() and update.get("sessionUpdate") == "agent_message_chunk":
                        content = update["content"]
                        if content.get("type") == "text":
                            chunk = content["text"]
                            turn.chunks.append(chunk)
                            if turn.on_text and turn.callback_error is None:
                                try:
                                    turn.on_text(chunk)
                                except Exception as exc:
                                    turn.callback_error = exc
        except Exception as exc:
            failure = f"Reflect transport failed: {exc}"
        finally:
            self._disconnect(failure)
            if self._closing is None:
                self._closing = asyncio.create_task(self._shutdown())

    def _disconnect(self, reason: str) -> None:
        self._closed = True
        for queue in self._waiting.values():
            for turn in queue:
                if not turn.result.done():
                    turn.result.set_exception(ConnectionError(reason))
        self._waiting.clear()
        for turn in self._turns.values():
            if not turn.result.done():
                turn.result.set_exception(ConnectionError(reason))
        for future in self._pending.values():
            if not future.done():
                future.set_exception(ConnectionError(reason))

    async def new_session(self, cwd: str) -> str:
        return (await self._call("session/new", {"cwd": cwd}))["sessionId"]

    async def load_session(self, session_id: str) -> dict:
        return await self._call("session/load", {"sessionId": session_id})

    async def list_sessions(self) -> list[dict]:
        return (await self._call("session/list", {}))["sessions"] or []

    async def status(self, session_id: str) -> dict:
        return await self._call("session/status", {"sessionId": session_id})

    async def events(self, session_id: str, *, after: int = 0, limit: int = 64) -> dict:
        page = await self._call("session/events", {"sessionId": session_id, "after": after, "limit": limit})
        page["events"] = page["events"] or []
        return page

    async def watch_events(self, session_id: str, *, after: int = 0, limit: int = 64,
                           wait_millis: int = 30000) -> dict:
        return await self._call("session/watchEvents", {"sessionId": session_id, "after": after,
                                                         "limit": limit, "waitMillis": wait_millis})

    async def follow_events(self, session_id: str, *, after: int = 0, limit: int = 64) -> AsyncGenerator[dict, None]:
        """Replay events after a saved sequence, then wait for further committed events."""
        if not session_id or type(after) is not int or after < 0 or type(limit) is not int or not 0 <= limit <= 256:
            raise ValueError("expected a session ID, a nonnegative cursor and a page size between 0 and 256")
        if session_id in self._releasing:
            return
        follower = _EventFollow()
        followers = self._followers.setdefault(session_id, set())
        followers.add(follower)
        try:
            while not follower.stopped:
                follower.pending = asyncio.create_task(self.watch_events(session_id, after=after, limit=limit, wait_millis=1000))
                try:
                    page = await follower.pending
                except asyncio.CancelledError:
                    if follower.stopped:
                        return
                    raise
                finally:
                    follower.pending = None
                events = page["events"] or []
                cursor = after
                for event in events:
                    seq = event.get("seq")
                    if type(seq) is not int or seq <= cursor:
                        raise ValueError(f"journal event sequence does not follow cursor {cursor}")
                    cursor = seq
                if page["next"] != cursor or (not events and page["more"]):
                    raise ValueError(f"inconsistent journal page at cursor {after}")
                for event in events:
                    if follower.stopped:
                        return
                    if self._closed:
                        raise ConnectionError("Reflect connection closed")
                    after = event["seq"]
                    yield event
        finally:
            followers.discard(follower)
            if not followers and self._followers.get(session_id) is followers:
                self._followers.pop(session_id)

    def _stop_followers(self, session_id: str) -> None:
        for follower in self._followers.pop(session_id, ()):
            follower.stopped = True
            if follower.pending is not None:
                follower.pending.cancel()

    async def release_session(self, session_id: str) -> dict:
        if session_id in self._turns or session_id in self._releasing:
            raise RuntimeError(f"session {session_id} has pending work or is being released")
        self._releasing.add(session_id)
        self._stop_followers(session_id)
        try:
            return await self._call("session/close", {"sessionId": session_id})
        finally:
            self._releasing.discard(session_id)

    async def set_mode(self, session_id: str, mode: str) -> dict:
        return await self._call("session/setMode", {"sessionId": session_id, "mode": mode})

    async def set_workspace(self, session_id: str, cwd: str) -> dict:
        return await self._call("session/setWorkspace", {"sessionId": session_id, "cwd": cwd})

    async def cancel(self, session_id: str) -> None:
        await self._send({"method": "session/cancel", "params": {"sessionId": session_id}})

    async def prompt(self, session_id: str, text: str, *,
                     on_text: Callable[[str], None] | None = None, timeout: float | None = None) -> PromptResult:
        """Run immediately on an idle session and stream its assistant text."""
        if session_id in self._turns:
            raise RuntimeError(f"prompt already active for {session_id}")
        return await self.enqueue(session_id, text, on_text=on_text, timeout=timeout)

    def enqueue(self, session_id: str, text: str, *, on_text: Callable[[str], None] | None = None,
                timeout: float | None = None) -> asyncio.Future[PromptResult]:
        """Submit in FIFO order. Cancel the returned future to withdraw this turn."""
        if self._closed:
            raise ConnectionError("Reflect connection closed")
        if not session_id:
            raise ValueError("a session ID is required")
        if session_id in self._releasing:
            raise RuntimeError(f"session {session_id} is being released")
        if timeout is not None and (not math.isfinite(timeout) or timeout <= 0):
            raise ValueError("timeout must be finite and positive")
        queue = self._waiting.get(session_id)
        if session_id in self._turns and len(queue or ()) >= self._queue_limit:
            # Future.cancel() takes effect immediately, before its callbacks run.
            queue = deque(t for t in queue or () if not t.result.done())
            if len(queue) >= self._queue_limit:
                raise RuntimeError(f"prompt queue full for {session_id}")
            self._waiting[session_id] = queue
        loop = asyncio.get_running_loop()
        turn = _Turn(text, on_text, loop.create_future(), [])
        if timeout is not None:
            def expire() -> None:
                if not turn.result.done():
                    turn.result.set_exception(asyncio.TimeoutError("prompt deadline exceeded"))
                    self._withdraw(session_id, turn)
            turn.deadline = loop.call_later(timeout, expire)
        def completed(future: asyncio.Future) -> None:
            if turn.deadline:
                turn.deadline.cancel()
            if future.cancelled():
                self._withdraw(session_id, turn)
        turn.result.add_done_callback(completed)
        self._waiting.setdefault(session_id, deque()).append(turn)
        self._advance(session_id)
        return turn.result

    def _advance(self, session_id: str) -> None:
        if self._closed or session_id in self._turns:
            return
        queue = self._waiting.get(session_id)
        while queue:
            turn = queue.popleft()
            if not turn.result.done():
                self._turns[session_id] = turn
                task = asyncio.create_task(self._run(session_id, turn))
                task.add_done_callback(self._handler_finished)
                break
        if not queue:
            self._waiting.pop(session_id, None)

    async def _run(self, session_id: str, turn: _Turn) -> None:
        try:
            if turn.result.done():
                return
            turn.sent = True
            result = await self._call("session/prompt", {
                "sessionId": session_id, "prompt": [{"type": "text", "text": turn.text}],
            })
            if turn.callback_error:
                raise turn.callback_error
            if not turn.result.done():
                turn.result.set_result(PromptResult("".join(turn.chunks), result["stopReason"]))
        except Exception as exc:
            if not turn.result.done():
                turn.result.set_exception(exc)
        finally:
            if turn.cancel_timer:
                turn.cancel_timer.cancel()
            self._turns.pop(session_id)
            self._advance(session_id)

    def _withdraw(self, session_id: str, turn: _Turn) -> None:
        if self._closed or turn.withdrawn:
            return
        turn.withdrawn = True
        if self._turns.get(session_id) is not turn:
            queue = self._waiting.get(session_id)
            if queue and turn in queue:
                queue.remove(turn)
                if not queue:
                    self._waiting.pop(session_id)
            return
        if turn.sent:
            async def cancel_running() -> None:
                if self._turns.get(session_id) is turn and not self._closed:
                    try:
                        await self.cancel(session_id)
                    except (ConnectionError, OSError):
                        await self.close()
            async def close_if_stalled() -> None:
                if self._turns.get(session_id) is turn:
                    await self.close()
            turn.cancel_timer = asyncio.get_running_loop().call_later(
                self._cancel_timeout, lambda: asyncio.create_task(close_if_stalled()))
            task = asyncio.create_task(cancel_running())
            task.add_done_callback(self._handler_finished)

    async def close(self) -> None:
        if self._closing is None:
            for session_id in tuple(self._followers):
                self._stop_followers(session_id)
            self._disconnect("Reflect client closed")
            self._closing = asyncio.create_task(self._shutdown())
        await asyncio.shield(self._closing)

    async def _shutdown(self) -> None:
        for task in self._handlers:
            task.cancel()
        if self._process.stdin:
            self._process.stdin.close()

        async def drain_stdout() -> None:
            # A malformed frame may end the reader with bytes still in the pipe.
            # Drain until EOF so waiting for the process cannot stall on output.
            await self._reader
            stream = self._process.stdout
            assert stream is not None
            while await stream.read(65536):
                pass

        drained = asyncio.create_task(drain_stdout())
        try:
            await asyncio.wait_for(self._process.wait(), 1)
        except asyncio.TimeoutError:
            try:
                if os.name == "posix":
                    os.killpg(self._process.pid, signal.SIGKILL)
                else:
                    self._process.kill()
            except ProcessLookupError:
                pass
            await self._process.wait()
        await drained
