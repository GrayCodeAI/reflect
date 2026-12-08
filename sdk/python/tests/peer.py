"""ACP subprocess fixture for both SDKs. Its reverse requests re-use the caller's request ID."""
import json
import sys

requests = {}
turns = {}
seen = {}
stubborn = set()
watches = {}


def send(**msg):
    print(json.dumps({"jsonrpc": "2.0", **msg}), flush=True)


def chunk(session, text, update="agent_message_chunk"):
    send(method="session/update", params={"sessionId": session, "update": {
        "sessionUpdate": update, "content": {"type": "text", "text": text},
    }})


for line in sys.stdin:
    msg = json.loads(line)
    method, req_id, params = msg.get("method"), msg.get("id"), msg.get("params", {})
    session = params.get("sessionId")
    if method == "initialize":
        send(id=req_id, result={"protocolVersion": 1})
    elif method == "session/status":
        send(id=req_id, result={"sessionId": session, "seen": seen.get(session, []), "watches": watches.get(session, 0)})
    elif method == "session/watchEvents":
        count = watches.get(session, 0) + 1
        watches[session] = count
        after = params["after"]
        if session == "bad-events":
            send(id=req_id, result={"events": [{"seq": after}], "next": after, "more": False})
        elif count == 1:
            send(id=req_id, result={"events": [], "next": after, "more": False})
        elif count == 2:
            send(id=req_id, result={"events": [{"seq": after + 1}], "next": after + 1, "more": False})
        # Further reads stay pending, even during release, to exercise local stop.
    elif method == "session/close":
        send(id=req_id, result={"sessionId": session})
    elif method == "session/prompt":
        block, = params["prompt"]
        assert block["type"] == "text"
        text = block["text"]
        if session in turns:
            send(id=req_id, error={"code": -32001, "message": "overlapping prompts"})
            continue
        seen.setdefault(session, []).append(text)
        if text == "fail":
            send(id=req_id, error={"code": -32002, "message": "fixture rejected prompt"})
            continue
        if text == "exit":
            break
        turns[session] = req_id
        chunk(session, "private thought", "agent_thought_chunk")
        chunk(session, session + ":")
        if text == "stubborn":
            stubborn.add(session)
            continue
        if text == "hold":
            continue
        requests[req_id] = ("permission", session)
        send(id=req_id, method="session/request_permission", params={
            "sessionId": session, "toolCall": {"toolCallId": "1", "title": "Read fixture"},
            "options": [{"optionId": "yes", "kind": "allow_once", "name": "Allow"},
                        {"optionId": "no", "kind": "reject_once", "name": "Reject"}],
        })
    elif method == "session/cancel":
        if session not in stubborn and session in turns:
            chunk(session, "last chunk of cancelled turn")
            send(id=turns.pop(session), result={"stopReason": "cancelled"})
    elif method is None:
        step, session = requests.pop(req_id)
        if step == "permission":
            chunk(session, msg["result"]["outcome"]["optionId"] + ":")
            requests[req_id] = ("question", session)
            send(id=req_id, method="session/askUser", params={"sessionId": session, "question": "Name?"})
        else:
            chunk(session, "unavailable" if "error" in msg else msg["result"]["answer"])
            send(id=turns.pop(session), result={"stopReason": "end_turn"})
    else:
        send(id=req_id, error={"code": -32601, "message": "method not found"})
