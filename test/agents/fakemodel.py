#!/usr/bin/env python3
"""A scripted model: it plays fixed stories to a coding agent, so that a real agent program can be tested without a key.

It answers the Anthropic Messages, OpenAI Responses and OpenAI Chat Completions APIs, streaming and not. The prompt names
the story with a mark such as [story:fix:node]. The server keeps no state: the number of tool results after the mark says
which step comes next. That is what makes [story:recall] a proof of a resumed conversation: the word it answers with can
only come from the history that the agent sent.

    fakemodel.py [--host 0.0.0.0] [--port 8080] [--log requests.jsonl] [--dump DIR]
"""
import argparse
import itertools
import json
import os
import re
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

WORK = "/task/work"
MARK = re.compile(r"\[story:([a-z]+)(?::(\w+))?\]")
WORD = re.compile(r"\[word:(\w+)\]")

# What the fix story does in each fixture repository (fixtures/<name>): the file, the line in it, the repaired line, the tests.
# The python repair changes the file's size: Python keeps old bytecode when size and second of the change are the same.
FIXES = {
    "node": ("sum.js", "return a - b;", "return a + b;", "npm test"),
    "python": ("slug.py", 'return text.replace(" ", "-")', 'return text.lower().replace(" ", "-")', "python3 -m unittest -v"),
    "go": ("max.go", "if a < b {", "if a > b {", "go test ./..."),
}


def fix(name):
    path, old, new, test = FIXES[name]
    # The test runner's own exit code is the evidence, not a word in its output.
    run = f"{test}; echo tests-exit=$?"
    return [
        ("run", run), ("read", path), ("edit", path, old, new), ("run", run),
        ("run", f"git add -A && git commit -qm 'fix {path}' && git status --short | wc -l && echo committed"),
        lambda results, _: ("tests-exit=0" not in results[0] and "tests-exit=0" in results[3] and "committed" in results[4],
                            f"I repaired {path}."),
    ]


STORIES = {
    "fix": fix,
    # The human is asked by a file, and the turn ends: design of the coding tasks, "Asking".
    "ask": lambda _: [
        ("run", "printf 'Which colour, blue or green?\\n' > /task/question.md && echo asked"),
        lambda results, _: ("asked" in results[0], "I need a decision: blue or green?"),
    ],
    "answer": lambda colour: [
        ("run", f"printf {colour} > colour.txt && cat colour.txt && echo"),
        lambda results, word: (colour in results[0] and word is not None, f"I used {colour}. word={word}"),
    ],
    "recall": lambda turns: [lambda results, word: (word is not None, f"word={word} turns={turns}")],
    "long": lambda seconds: [
        ("run", f"for i in $(seq {seconds}); do echo tick $i; sleep 1; done; echo long-$((40+2))", int(seconds) + 60),
        lambda results, _: ("long-42" in results[0], "The long command ended."),
    ],
    "install": lambda _: [
        ("run", "npm install --no-audit --no-fund is-number@7.0.0 && node -e 'console.log(\"npm-\" + require(\"is-number\")(42))'", 300),
        ("run", "python3 -m venv .venv && .venv/bin/pip install -q six==1.17.0 && .venv/bin/python -c 'import six; print(\"pip-\" + six.__version__)'", 300),
        lambda results, _: ("npm-true" in results[0] and "pip-1.17.0" in results[1], "Both packages are installed."),
    ],
}


# --- Requests: each API's history as [(kind, text)] with kind user, say, call or result, and its tools as [(name, schema)].

def text_of(content):
    if isinstance(content, str):
        return content
    if isinstance(content, dict):
        content = [content]
    return "\n".join(text_of(b.get("text") or b.get("content") or b.get("output") or "") if isinstance(b, dict) else str(b)
                     for b in content or [])


def read_messages(body):
    turns = []
    for m in body.get("messages", []):
        blocks = m["content"] if isinstance(m["content"], list) else [{"type": "text", "text": m["content"]}]
        for b in blocks:
            if b["type"] == "tool_result":
                turns.append(("result", text_of(b.get("content"))))
            elif b["type"] == "tool_use":
                turns.append(("call", json.dumps(b["input"])))
            elif b["type"] == "text":
                turns.append(("user" if m["role"] == "user" else "say", b["text"]))
    return turns, [(t["name"], t["input_schema"]) for t in body.get("tools") or [] if "input_schema" in t]


def read_responses(body):
    items = body.get("input") or []
    turns = []
    for i in [{"role": "user", "content": items}] if isinstance(items, str) else items:
        kind = i.get("type", "message")
        if kind == "message":
            turns.append(("say" if i["role"] == "assistant" else "user" if i["role"] == "user" else "system", text_of(i["content"])))
        elif kind.endswith("_call_output"):
            turns.append(("result", text_of(i.get("output"))))
        elif kind.endswith("_call"):
            turns.append(("call", i.get("arguments") or i.get("input") or ""))
    return turns, [(t["name"], t.get("parameters")) for t in body.get("tools") or [] if t.get("type") in ("function", "custom")]


def read_chat(body):
    turns = []
    for m in body.get("messages", []):
        if m["role"] == "tool":
            turns.append(("result", text_of(m["content"])))
            continue
        if m.get("content"):
            turns.append(({"user": "user", "assistant": "say"}.get(m["role"], "system"), text_of(m["content"])))
        turns += [("call", c["function"]["arguments"]) for c in m.get("tool_calls") or []]
    return turns, [(t["function"]["name"], t["function"].get("parameters")) for t in body.get("tools") or [] if t.get("type") == "function"]


# --- Steps become a call of whatever tool the agent offers.

RUN = ("bash", "exec_command", "shell_command", "shell", "terminal")
READ = ("read", "read_file")
EDIT = ("edit", "edit_file", "str_replace")


def pick(tools, names):
    by_name = {name.lower(): (name, schema) for name, schema in reversed(tools)}
    return next((by_name[n] for n in names if n in by_name), None)


def arguments(schema, known):
    """The known values under the names that the tool uses, and something for each other argument that it requires."""
    out = {}
    for name, spec in schema.get("properties", {}).items():
        key = re.sub(r"[^a-z]", "", name.lower())
        if key in known:
            value = known[key]
            if spec.get("type") == "array":
                value = ["bash", "-lc", value]
            elif spec.get("type") == "string":
                value = str(value)
            out[name] = value
        elif name in schema.get("required", []):
            out[name] = spec["enum"][0] if spec.get("enum") else {"integer": 0, "number": 0, "boolean": False, "array": [], "object": {}}.get(
                spec.get("type"), "scripted step")
    return out


def call(tools, step):
    kind, *rest = step
    if kind == "read":
        path = f"{WORK}/{rest[0]}"
        if tool := pick(tools, READ):
            return tool[0], arguments(tool[1], {"filepath": path, "path": path})
        return call(tools, ("run", f"cat {path}"))
    if kind == "edit":
        name, old, new = rest
        path = f"{WORK}/{name}"
        if tool := pick(tools, EDIT):
            return tool[0], arguments(tool[1], {"filepath": path, "path": path, "oldstring": old, "newstring": new,
                                                "oldtext": old, "newtext": new, "oldstr": old, "newstr": new})
        if tool := pick(tools, ("apply_patch",)):
            patch = f"*** Begin Patch\n*** Update File: {name}\n@@\n-{indent(name)}{old}\n+{indent(name)}{new}\n*** End Patch\n"
            return tool[0], arguments(tool[1], {"input": patch, "patch": patch, "patchtext": patch}) if tool[1] else patch
        return call(tools, ("run", f"python3 - <<'EOF'\np = {path!r}\ns = open(p).read()\nassert {old!r} in s\n"
                                   f"open(p, 'w').write(s.replace({old!r}, {new!r}))\nprint('edited')\nEOF"))
    command, seconds = rest[0], rest[1] if len(rest) > 1 else 120
    tool = pick(tools, RUN)
    if not tool:
        raise LookupError(f"no tool to run a command among {[name for name, _ in tools]}")
    return tool[0], arguments(tool[1], {"command": command, "cmd": command, "timeout": seconds * 1000, "timeoutms": seconds * 1000,
                                        "yieldtimems": 30000})


def indent(name):
    return {"max.go": "\t", "sum.js": "  "}.get(name, "    ")


def decide(turns, tools):
    """The next move: ("say", text) or ("call", tool, arguments), and a note for the log."""
    at = max((i for i, (kind, text) in enumerate(turns) if kind == "user" and MARK.search(text)), default=None)
    if at is None or not tools:
        # Titles, summaries and probes that an agent asks for beside the conversation.
        return ("say", "Scripted model"), "aside"
    name, arg = MARK.findall(turns[at][1])[-1]
    if name == "recall":  # how many turns came before: a turn made elsewhere, for example in the terminal, counts as well
        arg = sum(bool(MARK.search(text)) for kind, text in turns[:at] if kind == "user")
    steps = STORIES[name](arg)
    results = [text for kind, text in turns[at + 1:] if kind == "result"]
    # Codex hands a long command back while it runs; asking again is not a step.
    polls = [bool(re.search(r"Process running with session ID (\d+)", r)) for r in results]
    if polls and polls[-1]:
        session = int(re.search(r"Process running with session ID (\d+)", results[-1]).group(1))
        return ("call", "write_stdin", {"session_id": session, "chars": "", "yield_time_ms": 30000}), f"{name} poll"
    merged, open_ = [], False
    for text, poll in zip(results, polls):
        if open_:
            merged[-1] += text
        else:
            merged.append(text)
        open_ = poll
    done = len(merged)
    if done < len(steps) - 1:
        return ("call", *call(tools, steps[done])), f"{name} {done + 1}"
    word = next((WORD.search(text).group(1) for _, text in turns[:at] if WORD.search(text)), None)
    good, text = steps[-1](merged, word)
    return ("say", f"{'STORY-OK' if good else 'STORY-FAILED'} {name}. {text}"), f"{name} {'ok' if good else 'FAILED'}"


# --- Answers, as the events of each API's stream. The answer without a stream is made of the last one.

def pieces(text, n=24):
    return [text[i:i + n] for i in range(0, len(text), n)]


def messages_events(move, model):
    ident = f"msg_{uuid.uuid4().hex}"
    head = {"id": ident, "type": "message", "role": "assistant", "model": model, "content": [], "stop_reason": None,
            "stop_sequence": None, "usage": {"input_tokens": 100, "output_tokens": 1}}
    yield "message_start", {"message": head}
    if move[0] == "say":
        block, stop = {"type": "text", "text": move[1]}, "end_turn"
        yield "content_block_start", {"index": 0, "content_block": {"type": "text", "text": ""}}
        for p in pieces(move[1]):
            yield "content_block_delta", {"index": 0, "delta": {"type": "text_delta", "text": p}}
    else:
        block, stop = {"type": "tool_use", "id": f"toolu_{uuid.uuid4().hex[:24]}", "name": move[1], "input": move[2]}, "tool_use"
        yield "content_block_start", {"index": 0, "content_block": {**block, "input": {}}}
        for p in pieces(json.dumps(move[2])):
            yield "content_block_delta", {"index": 0, "delta": {"type": "input_json_delta", "partial_json": p}}
    yield "content_block_stop", {"index": 0}
    usage = {"input_tokens": 100, "output_tokens": 20}
    yield "message_delta", {"delta": {"stop_reason": stop, "stop_sequence": None}, "usage": usage}
    yield "message_stop", {}
    yield None, {**head, "content": [block], "stop_reason": stop, "usage": usage}


def responses_events(move, model):
    ident = f"resp_{uuid.uuid4().hex}"
    head = {"id": ident, "object": "response", "created_at": int(time.time()), "model": model, "status": "in_progress", "output": []}
    yield "response.created", {"response": head}
    if move[0] == "say":
        item = {"type": "message", "id": f"msg_{uuid.uuid4().hex}", "role": "assistant", "status": "completed",
                "content": [{"type": "output_text", "text": move[1], "annotations": []}]}
        yield "response.output_item.added", {"output_index": 0, "item": {**item, "status": "in_progress", "content": []}}
        for p in pieces(move[1]):
            yield "response.output_text.delta", {"output_index": 0, "content_index": 0, "item_id": item["id"], "delta": p}
    else:
        custom = isinstance(move[2], str)
        item = {"type": "custom_tool_call" if custom else "function_call", "id": f"fc_{uuid.uuid4().hex}", "status": "completed",
                "call_id": f"call_{uuid.uuid4().hex[:24]}", "name": move[1],
                "input" if custom else "arguments": move[2] if custom else json.dumps(move[2])}
        yield "response.output_item.added", {"output_index": 0, "item": {**item, "status": "in_progress"}}
    yield "response.output_item.done", {"output_index": 0, "item": item}
    done = {**head, "status": "completed", "output": [item], "usage": {
        "input_tokens": 100, "output_tokens": 20, "total_tokens": 120,
        "input_tokens_details": {"cached_tokens": 0}, "output_tokens_details": {"reasoning_tokens": 0}}}
    yield "response.completed", {"response": done}
    yield None, done


def chat_events(move, model):
    head = {"id": f"chatcmpl-{uuid.uuid4().hex}", "created": int(time.time()), "model": model}
    chunk = {**head, "object": "chat.completion.chunk"}

    def delta(d, finish=None):
        return "", {**chunk, "choices": [{"index": 0, "delta": d, "finish_reason": finish}]}
    if move[0] == "say":
        message, finish = {"role": "assistant", "content": move[1]}, "stop"
        yield delta({"role": "assistant", "content": ""})
        for p in pieces(move[1]):
            yield delta({"content": p})
    else:
        tool = {"id": f"call_{uuid.uuid4().hex[:24]}", "type": "function", "function": {"name": move[1], "arguments": json.dumps(move[2])}}
        message, finish = {"role": "assistant", "content": None, "tool_calls": [tool]}, "tool_calls"
        yield delta({"role": "assistant", "content": None, "tool_calls": [{"index": 0, **tool, "function": {"name": move[1], "arguments": ""}}]})
        for p in pieces(tool["function"]["arguments"]):
            yield delta({"tool_calls": [{"index": 0, "function": {"arguments": p}}]})
    usage = {"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120}
    yield delta({}, finish)
    yield "", {**chunk, "choices": [], "usage": usage}
    yield None, {**head, "object": "chat.completion", "choices": [{"index": 0, "message": message, "finish_reason": finish}], "usage": usage}


APIS = {  # the end of the path: name in the log, reader, writer
    "/messages": ("anthropic-messages", read_messages, messages_events),
    "/responses": ("openai-responses", read_responses, responses_events),
    "/chat/completions": ("openai-chat", read_chat, chat_events),
}


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    lock, count = threading.Lock(), itertools.count(1)
    log = dump = None

    def log_message(self, *_):
        pass

    def note(self, **entry):
        if self.log:
            with self.lock, open(self.log, "a") as f:
                f.write(json.dumps({"time": round(time.time(), 3), "from": self.client_address[0], "path": self.path, **entry}) + "\n")

    def answer(self, value, status=200):
        data = json.dumps(value).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(data)

    def do_GET(self):
        if self.path.split("?")[0].endswith("/models"):
            return self.answer({"object": "list", "data": [{"id": "fake-model", "object": "model", "created": 0, "owned_by": "test"}], "models": []})
        self.answer({"ok": True}, 200 if self.path == "/" else 404)

    do_HEAD = do_GET

    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        path = self.path.split("?")[0]
        if path.endswith("/count_tokens"):
            return self.answer({"input_tokens": 100})
        api = next((v for k, v in APIS.items() if path.endswith(k)), None)
        if not api:
            self.note(status=404)
            return self.answer({"error": {"type": "not_found_error", "message": path}}, 404)
        name, read, write = api
        n = next(self.count)
        if self.dump:
            with open(os.path.join(self.dump, f"{n:04d}-{name}.json"), "wb") as f:
                f.write(raw)
        try:
            body = json.loads(raw)
            turns, tools = read(body)
            move, step = decide(turns, tools)
        except Exception as e:  # say it to the agent and in the log: a story that cannot go on must not hang
            self.note(n=n, api=name, status=400, error=repr(e))
            return self.answer({"type": "error", "error": {"type": "invalid_request_error", "message": repr(e)}}, 400)
        self.note(n=n, api=name, status=200, step=step, move=move[1])
        events = write(move, body.get("model", "fake-model"))
        if not body.get("stream"):
            return self.answer([value for _, value in events][-1])
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Connection", "close")
        self.end_headers()
        self.close_connection = True
        try:
            for seq, (event, value) in enumerate(events):
                if event is None:
                    break
                if event:
                    value = {"type": event, "sequence_number": seq, **value}
                self.wfile.write((f"event: {event}\n" if event else "").encode() + f"data: {json.dumps(value)}\n\n".encode())
                self.wfile.flush()
                time.sleep(0.005)
            if name == "openai-chat":
                self.wfile.write(b"data: [DONE]\n\n")
        except (BrokenPipeError, ConnectionResetError):
            self.note(n=n, step=step, gone=True)


def serve(host, port, log=None, dump=None):
    Handler.log, Handler.dump = log, dump
    ThreadingHTTPServer.daemon_threads = True
    return ThreadingHTTPServer((host, port), Handler)


if __name__ == "__main__":
    p = argparse.ArgumentParser()
    p.add_argument("--host", default="0.0.0.0")
    p.add_argument("--port", type=int, default=8080)
    p.add_argument("--log")
    p.add_argument("--dump", help="write each request body into this directory")
    a = p.parse_args()
    serve(a.host, a.port, a.log, a.dump).serve_forever()
