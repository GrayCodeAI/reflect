import asyncio
import os
from pathlib import Path
import sys
import tempfile
import unittest

from reflect_sdk import ReflectClient, RPCError

PEER = str(Path(__file__).with_name("peer.py"))


class ClientTests(unittest.IsolatedAsyncioTestCase):
    async def test_reverse_calls_and_isolated_streams(self):
        async def approve(request):
            session = request["sessionId"]
            status = await client.status(session)
            return status["sessionId"] == "A"

        async def answer(session, question):
            self.assertEqual(question, "Name?")
            return session.lower()

        async with await ReflectClient.start(sys.executable, [PEER], on_permission=approve, on_question=answer) as client:
            chunks = []
            a, b = await asyncio.wait_for(asyncio.gather(client.prompt("A", "go", on_text=chunks.append),
                                                         client.prompt("B", "go")), 3)
            self.assertEqual((a.text, b.text), ("A:yes:a", "B:no:b"))
            self.assertEqual(a.text, "".join(chunks))
            self.assertEqual(b.stop_reason, "end_turn")

    async def test_default_denial_cancel_and_disconnect(self):
        async with await ReflectClient.start(sys.executable, [PEER]) as client:
            self.assertEqual((await client.prompt("A", "go")).text, "A:no:unavailable")
            ready = asyncio.Event()
            turn = asyncio.create_task(client.prompt("A", "hold", on_text=lambda _: ready.set()))
            await asyncio.wait_for(ready.wait(), 3)
            with self.assertRaisesRegex(RuntimeError, "already active"):
                await client.prompt("A", "overlap")
            await client.cancel("A")
            self.assertEqual((await turn).stop_reason, "cancelled")
            ready.clear()
            pending = asyncio.create_task(client.prompt("A", "hold", on_text=lambda _: ready.set()))
            await asyncio.wait_for(ready.wait(), 3)
            queued = client.enqueue("A", "waiting at close")
            await client.close()
            for future in (pending, queued):
                with self.assertRaises(ConnectionError):
                    await future

    async def test_fifo_withdrawal_deadlines_and_callbacks(self):
        async def approve(req):
            return (await client.status(req["sessionId"]))["sessionId"] == "A"

        async with await ReflectClient.start(sys.executable, [PEER], queue_limit=2,
                                             on_permission=approve, on_question=lambda *_: "ok") as client:
            ready = asyncio.Event()
            active = client.enqueue("A", "hold", on_text=lambda _: ready.set())
            await asyncio.wait_for(ready.wait(), 3)
            withdrawn = client.enqueue("A", "withdrawn")
            expired = client.enqueue("A", "expired", timeout=0.025)
            with self.assertRaisesRegex(RuntimeError, "full"):
                client.enqueue("A", "overflow")
            with self.assertRaisesRegex(RuntimeError, "pending work"):
                await client.release_session("A")
            withdrawn.cancel()
            with self.assertRaises(asyncio.CancelledError):
                await withdrawn
            chunks = []
            next_turn = client.enqueue("A", "next", on_text=chunks.append)
            with self.assertRaises(asyncio.TimeoutError):
                await expired
            final = client.enqueue("A", "final")
            self.assertEqual((await client.enqueue("B", "independent")).text, "B:no:ok")
            self.assertEqual((await client.status("A"))["seen"], ["hold"])
            active.cancel()
            with self.assertRaises(asyncio.CancelledError):
                await active
            self.assertEqual((await next_turn).text, "A:yes:ok")
            self.assertEqual(chunks, ["A:", "yes:", "ok"])
            self.assertEqual((await final).text, "A:yes:ok")
            self.assertEqual((await client.status("A"))["seen"], ["hold", "next", "final"])
            await client.release_session("A")

    async def test_queue_recovers_after_turn_error_and_settles_on_disconnect(self):
        async with await ReflectClient.start(sys.executable, [PEER]) as client:
            failed = client.enqueue("A", "fail")
            next_turn = client.enqueue("A", "go")
            with self.assertRaises(RPCError):
                await failed
            self.assertEqual((await next_turn).text, "A:no:unavailable")
            closed = [client.enqueue("A", text) for text in ("exit", "never sent")]
            for future in closed:
                with self.assertRaises(ConnectionError):
                    await asyncio.wait_for(future, 3)

    async def test_timeout_of_unresponsive_active_turn_closes_transport(self):
        async with await ReflectClient.start(sys.executable, [PEER], cancel_timeout=0.05) as client:
            active = client.enqueue("A", "stubborn", timeout=0.05)
            waiting = client.enqueue("A", "never sent")
            with self.assertRaises(asyncio.TimeoutError):
                await active
            with self.assertRaises(ConnectionError):
                await asyncio.wait_for(waiting, 2)

    async def test_event_follow_empty_page_cancel_release_and_close(self):
        async with await ReflectClient.start(sys.executable, [PEER]) as client:
            streams = {s: client.follow_events(s, after=41) for s in ("cancel", "release", "close")}
            for stream in streams.values():
                self.assertEqual((await asyncio.wait_for(anext(stream), 2))["seq"], 42)
            waits = {s: asyncio.create_task(anext(stream)) for s, stream in streams.items()}
            for session in streams:
                while (await client.status(session))["watches"] < 3:
                    await asyncio.sleep(0)
            waits["cancel"].cancel()
            with self.assertRaises(asyncio.CancelledError):
                await waits["cancel"]
            await client.release_session("release")
            with self.assertRaises(StopAsyncIteration):
                await asyncio.wait_for(waits["release"], 2)
            self.assertFalse(waits["close"].done())
            broken = client.follow_events("bad-events", after=1)
            with self.assertRaisesRegex(ValueError, "cursor"):
                await anext(broken)
            await client.close()
            with self.assertRaises(StopAsyncIteration):
                await asyncio.wait_for(waits["close"], 2)

    @unittest.skipUnless(os.environ.get("REFLECT_BIN"), "set REFLECT_BIN to run against a built Reflect")
    async def test_offline_reflect_cold_resume(self):
        with tempfile.TemporaryDirectory() as root:
            first, second = (Path(root, name) for name in ("first", "second"))
            first.mkdir()
            second.mkdir()
            env = {f"REFLECT_{name}_DIR": str(Path(root, name.lower()))
                   for name in ("CONFIG", "STATE", "CACHE", "SESSIONS")}
            options = {"executable": os.environ["REFLECT_BIN"], "args": ["--profile", "offline", "acp"],
                       "cwd": root, "env": env}
            async with await ReflectClient.start(**options) as client:
                a, b = await asyncio.gather(client.new_session(str(first)), client.new_session(str(second)))
                self.assertNotEqual(a, b)
                self.assertEqual((await client.status(a))["snapshot"]["workspace"], str(first))
                self.assertEqual((await client.status(b))["snapshot"]["workspace"], str(second))
                self.assertEqual((await client.set_workspace(a, str(second)))["cwd"], str(second))
                chunks = []
                x, second_x, y = await asyncio.gather(client.enqueue(a, "one", on_text=chunks.append),
                                                      client.enqueue(a, "follow-up"), client.enqueue(b, "two"))
                self.assertEqual(second_x.stop_reason, "end_turn")
                self.assertIn("offline diagnostic", x.text)
                self.assertIn("offline diagnostic", y.text)
                self.assertEqual(x.text, "".join(chunks))
                self.assertEqual(x.stop_reason, "end_turn")
                stream = client.follow_events(a, limit=4)
                initial = [(await anext(stream))["seq"] for _ in range(2)]
                await stream.aclose()
                with self.assertRaises(RPCError):
                    await client.status("unknown-session")
            async with await ReflectClient.start(**options) as client:
                self.assertIn(a, {entry["id"] for entry in await client.list_sessions()})
                loaded = await client.load_session(a)
                self.assertEqual(loaded["messageCount"], 4)
                self.assertEqual((await client.status(a))["snapshot"]["workspace"], str(second))
                page = await client.events(a, limit=1)
                self.assertEqual(len(page["events"]), 1)
                self.assertTrue(page["more"])
                rest = await client.events(a, after=page["next"])
                self.assertGreater(rest["events"][0]["seq"], page["next"])
                await client.prompt(a, "missed while disconnected")
                expected = [e["seq"] for e in (await client.events(a, limit=256))["events"]]
                self.assertGreater(len(expected), len(initial))
                stream = client.follow_events(a, after=initial[-1], limit=2)
                resumed = [(await anext(stream))["seq"] for _ in expected[len(initial):]]
                self.assertEqual(initial + resumed, expected)
                pending = asyncio.create_task(anext(stream))
                await client.release_session(a)
                with self.assertRaises(StopAsyncIteration):
                    await asyncio.wait_for(pending, 2)
