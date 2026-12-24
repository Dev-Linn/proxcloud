"""The scripted model against a toy agent, over each API: a story goes to its end, and only with the right results."""
import json
import re
import threading
import unittest
import urllib.request
from pathlib import Path

import fakemodel

SCHEMA = {"type": "object", "properties": {"command": {"type": "string"}, "timeout": {"type": "integer"}}, "required": ["command"]}
FILES = {"type": "object", "properties": {"file_path": {"type": "string"}, "old_string": {"type": "string"}, "new_string": {"type": "string"}}}
RESULTS = ["tests-exit=1", "the file", "edited", "tests-exit=0", "0\ncommitted"]


class ToyAgent:
    """Speaks one API with a stream and keeps the history as that API wants it."""

    def __init__(self, url, api):
        self.url, self.api, self.history = url, api, []

    def user(self, text):
        self.history.append({"role": "user", "content": text})

    def ask(self):
        tools = [("Bash", SCHEMA), ("Read", FILES), ("Edit", FILES)]
        if self.api == "/v1/messages":
            body = {"messages": self.history, "tools": [{"name": n, "input_schema": s} for n, s in tools]}
        elif self.api == "/v1/responses":
            body = {"input": self.history, "tools": [{"type": "function", "name": n, "parameters": s} for n, s in tools]}
        else:
            body = {"messages": self.history, "tools": [{"type": "function", "function": {"name": n, "parameters": s}} for n, s in tools]}
        request = urllib.request.Request(self.url + self.api, json.dumps({"model": "m", "stream": True, **body}).encode())
        with urllib.request.urlopen(request) as r:
            return [json.loads(line[6:]) for line in r.read().decode().splitlines() if line.startswith("data: {")]

    def step(self, result):
        """One request. Returns the text, or None after a call that got `result`."""
        ev = self.ask()
        if self.api == "/v1/messages":
            kind = next(e["content_block"] for e in ev if e["type"] == "content_block_start")
            deltas = [e["delta"] for e in ev if e["type"] == "content_block_delta"]
            assert ev[-1]["type"] == "message_stop"
            if kind["type"] == "text":
                return "".join(d["text"] for d in deltas)
            call = {**kind, "input": json.loads("".join(d["partial_json"] for d in deltas))}
            self.history += [{"role": "assistant", "content": [call]},
                             {"role": "user", "content": [{"type": "tool_result", "tool_use_id": call["id"], "content": result}]}]
        elif self.api == "/v1/responses":
            item = next(e["item"] for e in ev if e["type"] == "response.output_item.done")
            assert ev[-1]["type"] == "response.completed"
            if item["type"] == "message":
                return item["content"][0]["text"]
            json.loads(item["arguments"])
            self.history += [item, {"type": "function_call_output", "call_id": item["call_id"], "output": result}]
        else:
            deltas = [c["delta"] for e in ev for c in e["choices"]]
            if not any(d.get("tool_calls") for d in deltas):
                return "".join(d.get("content") or "" for d in deltas)
            calls = [d["tool_calls"][0] for d in deltas if d.get("tool_calls")]
            arguments = "".join(c["function"].get("arguments", "") for c in calls)
            json.loads(arguments)
            call = {**calls[0], "function": {"name": calls[0]["function"]["name"], "arguments": arguments}}
            self.history += [{"role": "assistant", "content": None, "tool_calls": [call]},
                             {"role": "tool", "tool_call_id": call["id"], "content": result}]

    def turn(self, prompt, results):
        self.user(prompt)
        for result in [*results, "no more"]:
            if text := self.step(result):
                return text


class FakeModel(unittest.TestCase):
    def setUp(self):
        self.server = fakemodel.serve("127.0.0.1", 0)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}"
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)

    def test_stories(self):
        for api in ("/v1/messages", "/v1/responses", "/v1/chat/completions"):
            with self.subTest(api):
                agent = ToyAgent(self.url, api)
                self.assertIn("STORY-OK fix", agent.turn("[word:plum] [story:fix:node]", RESULTS))
                self.assertIn("STORY-OK recall. word=plum turns=1", agent.turn("[story:recall]", []))
                agent = ToyAgent(self.url, api)
                self.assertIn("STORY-FAILED fix", agent.turn("[story:fix:go]", RESULTS[:3] + ["tests-exit=1", "0\ncommitted"]))
                self.assertIn("STORY-FAILED recall", agent.turn("[story:recall]", []))
                self.assertIn("STORY-FAILED long", ToyAgent(self.url, api).turn("[story:long:5]", ["tick 1"]))

    def test_a_command_that_still_runs_is_asked_again(self):
        still, tools = "Process running with session ID 7\ntick 1", [("exec_command", SCHEMA)]
        turns = [("user", "[story:long:5]"), ("result", still)]
        self.assertEqual(fakemodel.decide(turns, tools)[0][1:], ("write_stdin", {"session_id": 7, "chars": "", "yield_time_ms": 30000}))
        self.assertIn("STORY-OK long", fakemodel.decide([*turns, ("result", "long-42")], tools)[0][1])

    def test_fixtures_have_the_line_that_the_story_repairs(self):
        for name, (path, old, _, _) in fakemodel.FIXES.items():
            text = (Path(__file__).parent / "fixtures" / name / path).read_text()
            self.assertEqual(len(re.findall(re.escape(old), text)), 1, name)


if __name__ == "__main__":
    unittest.main()
