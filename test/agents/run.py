#!/usr/bin/env python3
"""Runs real sessions of each coding agent in a container of each runtime and prints what works. See run.sh, which calls it.

Every session talks to the scripted model (fakemodel.py). The containers get what a sandbox pod gets (internal/cloud/sandbox
BuildCR): 2 CPUs and 4 GiB as request and limit, no seccomp profile, the default capabilities, the image's user, no mount.
"""
import argparse
import concurrent.futures
import json
import os
import re
import secrets
import shlex
import signal
import statistics
import subprocess
import sys
import threading
import time
import urllib.request
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO = HERE.parent.parent
LABEL = "proxcloud.test-agents"
PATHS = "/usr/local/go/bin:/usr/lib/postgresql/15/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

# --- The agents. `start` and `resume` read the prompt on stdin and print events; `tui` opens the terminal interface on a
# --- conversation; `state` is all that is kept of a session when its container is thrown away.


def last(events, **want):
    return next((e for e in reversed(events) if all(e.get(k) == v for k, v in want.items())), None)


def claude_events(ev):
    end = last(ev, type="result")
    tools = sum(b["type"] == "tool_use" for e in ev if e["type"] == "assistant" for b in e["message"]["content"])
    return end and end["session_id"], tools, end and end.get("result"), bool(end and end["subtype"] == "success" and not end["is_error"])


def codex_events(ev):
    start = last(ev, type="thread.started")
    items = [e["item"] for e in ev if e["type"] == "item.completed"]
    text = last(items, type="agent_message")
    tools = sum(i["type"] in ("command_execution", "file_change", "mcp_tool_call") for i in items)
    return start and start["thread_id"], tools, text and text["text"], last(ev, type="turn.completed") is not None


def opencode_events(ev):
    text, end = last(ev, type="text"), last(ev, type="step_finish")
    return (ev[0]["sessionID"] if ev else None, sum(e["type"] == "tool_use" for e in ev), text and text["part"]["text"],
            bool(end and end["part"]["reason"] == "stop"))


def dsh_events(ev):
    start, end = last(ev, type="session"), last(ev, type="final")
    return (start and start["sessionId"], sum(e["type"] == "tool_call" for e in ev), end and end["text"],
            bool(end and (end["reason"] or {}).get("kind") == "completed"))


DSH = "dsh --profile headless --permission-mode danger-full-access --json"
DSH_ENV = {"DEEPSEEK_API_KEY": "scripted", "DEEPSEEK_BASE_URL": "{model}", "DSH_TELEMETRY_MODE": "DISABLED",
           "DSH_PERMISSION_MODE": "danger-full-access"}
AGENTS = {
    "claude": {
        "package": "@anthropic-ai/claude-code", "version": "claude --version", "events": claude_events, "path": "/opt/claude/bin",
        "start": "claude -p --output-format stream-json --verbose --dangerously-skip-permissions",
        "resume": "claude -p --output-format stream-json --verbose --dangerously-skip-permissions --resume {id}",
        "tui": "claude --dangerously-skip-permissions", "tui_resume": "claude --dangerously-skip-permissions --resume {id}",
        "state": [".claude/projects"],
        "env": {"ANTHROPIC_BASE_URL": "{model}", "ANTHROPIC_AUTH_TOKEN": "scripted", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1"},
    },
    "codex": {
        "package": "@openai/codex", "version": "codex --version", "events": codex_events, "path": "/opt/codex/bin",
        "start": "codex exec --json --sandbox danger-full-access -", "resume": "codex exec --sandbox danger-full-access resume {id} --json -",
        # Without the flag the terminal leaves a background server behind that stays the only writer of the conversation, so no
        # turn can follow, and that updates itself.
        "tui": "codex --no-daemon", "tui_resume": "codex --no-daemon resume {id}",
        "state": [".codex/sessions"], "env": {"SCRIPTED_KEY": "scripted"},
    },
    "opencode": {
        "package": "@opencode/cli", "version": "opencode --version", "events": opencode_events, "path": "/opt/opencode/bin",
        "start": "opencode run --standalone --format json --auto",
        "resume": "opencode run --standalone --format json --auto --session {id}",
        "tui": "opencode --standalone --auto", "tui_resume": "opencode --standalone --auto --session {id}",
        "state": [".local/share/opencode"], "env": {},
    },
    "dsh": {
        "package": "@deepseek-ai/dsh", "version": "dsh --version", "events": dsh_events, "path": "/opt/node24/bin:/opt/dsh/bin",
        "start": DSH + " -", "resume": DSH + " --session-id {id} -", "tui": None, "tui_resume": None,
        "state": [".dsh/sessions"], "env": DSH_ENV,
    },
    # The terminal interface has no events of its own: prompts run through the harness version that it is made for.
    "dsh-tui": {
        "package": "@deepseek-harness-tui/dsh-tui", "version": "dsh-tui version; dsh --version", "events": dsh_events,
        "path": "/opt/node24/bin:/opt/dsh-tui/bin",
        "start": DSH + " -", "resume": DSH + " --session-id {id} -", "tui": "dsh-tui", "tui_resume": "dsh-tui --resume {id}",
        "state": [".dsh/sessions"], "env": {**DSH_ENV, "DSH_TUI_LANG": "en"},
        # Both programs document it: the terminal gives a session a preset, and `--profile headless` refuses such a session.
        "known": ["handback"],
    },
}

SESSION_CHECKS = [
    ("finished", "session finished"), ("green", "tests green, committed"), ("events", "event output parsed"),
    ("resume", "resume"), ("ask", "asks the human, takes the answer"), ("install", "installs an npm and a pip package"),
    ("moved", "resume in a new container"), ("long", "long command"), ("stop", "stop signal ends all of it"),
    ("stopped", "resume after the stop"), ("tui", "terminal interface"), ("handover", "terminal opens the conversation"),
    ("handback", "and hands it back"),
]
SANDBOX_CHECKS = [
    ("user", "user, sudo"), ("pty", "terminal through exec"), ("git_local", "git, 3000 files"), ("git_https", "git clone over https"),
    ("npm_install", "npm install, tsc, esbuild"), ("pip_install", "pip install, numpy"), ("go_build", "go get, go build"),
    ("apt_install", "apt-get install"), ("browser", "headless browser"), ("postgres", "PostgreSQL"), ("watchers", "file watchers"),
    ("disk", "write 1 GiB"), ("memory", "touch 1 GiB of memory"),
]
FIXTURES = {"node": "npm test", "python": "python3 -m unittest", "go": "go test ./..."}


def sh(*args, timeout=600, stdin=None):
    """Runs a command to its end; a timeout is an exit code like another one."""
    try:
        r = subprocess.run(args, input=stdin, capture_output=True, timeout=timeout)
        return r.returncode, r.stdout, r.stderr
    except subprocess.TimeoutExpired as e:
        return 124, e.stdout or b"", (e.stderr or b"") + b"\ntimed out\n"


def must(*args, **kw):
    code, out, err = sh(*args, **kw)
    if code:
        sys.exit(f"{shlex.join(args)}: exit {code}\n{err.decode(errors='replace')[-3000:]}")
    return out.decode().strip()


class Container:
    """One container of the image, and the most memory that it used."""

    def __init__(self, run, runtime, name, env, path="/usr/local/bin"):
        self.name, self.log = f"{run.id}-{runtime}-{name}", run.out / runtime
        self.log.mkdir(parents=True, exist_ok=True)
        env = {"PATH": f"{path}:{PATHS}", "MODEL_URL": run.model, **{k: v.replace("{model}", run.model) for k, v in env.items()}}
        must("docker", "run", "-d", "--name", self.name, "--label", f"{LABEL}={run.id}", "--runtime", run.runtimes[runtime],
             "--network", run.network, "--cpus", "2", "--memory", "4g", "--memory-swap", "4g", "--security-opt", "seccomp=unconfined",
             *[x for k, v in env.items() for x in ("-e", f"{k}={v}")], run.image)
        self.keep, self.peak, self.stop = run.keep, 0, threading.Event()
        threading.Thread(target=self.sample, daemon=True).start()
        code, _, err = self.sh("bash /opt/test/setup.sh")
        if code:
            raise RuntimeError(f"{self.name}: setup: {err.decode()}")

    def sample(self):
        # Memory that is in use, without the page cache: gVisor keeps an application's memory in a shared file of its own.
        try:
            pid = must("docker", "inspect", "-f", "{{.State.Pid}}", self.name)
            group = Path(f"/proc/{pid}/cgroup").read_text().split("::", 1)[1].strip()
            stat = Path(f"/sys/fs/cgroup{group}/memory.stat")
            while not self.stop.wait(0.25):
                now = dict(line.split() for line in stat.read_text().splitlines())
                self.peak = max(self.peak, int(now["anon"]) + int(now["shmem"]))
        except (OSError, IndexError):
            pass  # the container has ended, or the host has no cgroup v2

    def sh(self, script, timeout=600, stdin=None, log=None, cwd="/task", tty=False):
        cmd = ["docker", "exec", *(["-i"] if stdin is not None else []), "-w", cwd, self.name,
               "timeout", "-k", "5", str(timeout), "bash", "-c", script]
        code, out, err = sh(*cmd, timeout=timeout + 30, stdin=stdin)
        if log:
            (self.log / f"{log}.out").write_bytes(out)
            if err or code:
                (self.log / f"{log}.err").write_bytes(err + f"\nexit {code}\n".encode())
        return code, out, err

    def end(self):
        self.stop.set()
        if not self.keep:
            sh("docker", "rm", "-f", self.name)


class Session:
    """All checks of one agent in one runtime. Each check is a method that raises or returns False when it fails."""

    def __init__(self, run, runtime, name):
        self.run, self.runtime, self.name, self.a = run, runtime, name, AGENTS[name]
        self.result, self.times, self.n, self.id = {}, [], 0, None
        self.word = "w" + secrets.token_hex(4)

    def box(self, suffix=""):
        return Container(self.run, self.runtime, self.name + suffix, self.a["env"], self.a["path"])

    def turn(self, label, prompt, ident=None, seconds=300, box=None):
        """One turn: the prompt on stdin, the agent's events, its exit. The process id is kept for the stop signal."""
        command = (self.a["resume"] if ident else self.a["start"]).replace("{id}", ident or "")
        self.n += 1
        started = time.time()
        code, out, _ = (box or self.c).sh(f"echo $$ > /task/agent.pid; exec {command}", timeout=seconds, stdin=prompt.encode(),
                                          log=f"{self.name}-{self.n:02d}-{label}", cwd="/task/work")
        lines = [line for line in out.decode(errors="replace").splitlines() if line.strip()]
        try:
            events, clean = [json.loads(line) for line in lines], True
        except ValueError:
            events, clean = [json.loads(line) for line in lines if line.startswith("{") and line.endswith("}")], False
        ident, tools, text, closed = self.a["events"](events)
        return {"code": code, "id": ident, "tools": tools, "text": text or "", "closed": closed, "clean": clean, "events": len(events),
                "seconds": time.time() - started}

    def good(self, t, story):
        return t["code"] == 0 and t["closed"] and f"STORY-OK {story}" in t["text"]

    def work(self, fixture, box=None):
        code, _, err = (box or self.c).sh(f"rm -rf work question.md && cp -r /opt/test/fixtures/{fixture} work && cd work && git init -q "
                                          "&& git add -A && git commit -qm start")
        if code:
            raise RuntimeError(err.decode())

    def check(self, name, f):
        try:
            value = f()
            self.result[name] = "ok" if value is True or value is None else value if isinstance(value, str) else "FAIL"
        except Exception as e:
            self.result[name] = "FAIL"
            (self.c.log / f"{self.name}-{name}.error").write_text(f"{type(e).__name__}: {e}\n")
        if self.result[name] == "FAIL" and name in self.a.get("known", []):
            self.result[name] = "no (*)"
        self.run.say(f"{self.runtime:6} {self.name:9} {name}: {self.result[name]}")

    def all(self):
        self.c = self.box()
        try:
            found = re.findall(r"\d+\.\d+\.\d+[\w.-]*", self.c.sh(self.a["version"])[1].decode())
            self.version = " with harness ".join(dict.fromkeys(found))
            self.fixes()
            if self.id is None:
                return self  # nothing to resume: the other rows stay "-"
            for name in ("ask", "install", "moved", "long", "stop", "stopped", "tui", "handover", "handback"):
                if self.a["tui"] is None and name in ("tui", "handover", "handback"):
                    continue
                self.check(name, getattr(self, name))
            return self
        finally:
            self.c.end()

    def fixes(self):
        """The story of a repair, in each fixture and round; then the word of the first prompt, asked for in a second process."""
        good = {"finished": 0, "green": 0, "events": 0, "resume": 0}
        total = 0
        for r in range(self.run.rounds):
            for fixture, test in FIXTURES.items():
                total += 1
                self.work(fixture)
                t = self.turn(f"fix-{fixture}-{r}", f"Repair the failing test and commit. [word:{self.word}] [story:fix:{fixture}]")
                self.times.append(t["seconds"])
                good["finished"] += self.good(t, "fix")
                good["events"] += t["clean"] and bool(t["id"]) and t["tools"] >= 5 and t["closed"]
                good["green"] += self.c.sh(f"cd work && {test} && test -z \"$(git status --porcelain)\" && test \"$(git log --oneline | wc -l)\" = 2",
                                           log=f"{self.name}-{self.n:02d}-tests")[0] == 0
                if t["id"]:
                    self.id = t["id"]
                    good["resume"] += self.recall(f"resume-{fixture}-{r}", 1)
        for k, n in good.items():
            self.result[k] = "ok" if n == total else f"FAIL {n}/{total}"
            self.run.say(f"{self.runtime:6} {self.name:9} {k}: {n}/{total}")
        self.peak = self.c.peak

    def recall(self, label, turns, box=None):
        t = self.turn(label, "Which word did I give you? [story:recall]", self.id, box=box)
        return self.good(t, "recall") and f"word={self.word} turns={turns}" in t["text"]

    def fresh(self, label, story, seconds=300):
        """A new conversation in a new copy of the fixture."""
        self.work("node")
        t = self.turn(label, f"Please do it. [word:{self.word}] [story:{story}]", seconds=seconds)
        self.id = t["id"] or self.id
        return t

    def ask(self):
        t = self.fresh("ask", "ask")
        asked = self.c.sh("cat question.md")[1]
        a = self.turn("answer", "Green, please. [story:answer:green]", self.id)
        return self.good(t, "ask") and b"blue or green" in asked and self.good(a, "answer") and f"word={self.word}" in a["text"] \
            and self.c.sh("cat work/colour.txt")[1] == b"green"

    def install(self):
        return self.good(self.fresh("install", "install", 600), "install")

    def moved(self):
        """What the design keeps: the working copy and the session files. A new container gets them and goes on."""
        self.fresh("before-move", "fix:node")
        code, saved, err = self.c.sh("tar cz -C / task/work " + " ".join(f"home/user/{s}" for s in self.a["state"]))
        if code:
            raise RuntimeError(err.decode())
        box = self.box("-moved")
        try:
            box.sh("tar xz -C / --no-overwrite-dir", stdin=saved)
            return self.recall("moved", 1, box)
        finally:
            box.end()

    def long(self):
        return self.good(self.fresh("long", f"long:{self.run.long}", self.run.long + 180), "long")

    def stop(self):
        """SIGINT to the agent while its command runs: it exits, and so does the command."""
        done = {}
        thread = threading.Thread(target=lambda: done.update(self.fresh("stop", "long:900", 300)))
        running = "pgrep -f '^sleep 1$' >/dev/null && pgrep -f 'seq 90[0]' >/dev/null"
        thread.start()
        deadline = time.time() + 60
        while self.c.sh(running)[0] and time.time() < deadline:
            time.sleep(1)
        self.c.sh("kill -INT $(cat agent.pid)")
        sent = time.time()
        thread.join(60)
        if thread.is_alive():
            self.c.sh("kill -KILL $(cat agent.pid)")
            thread.join(30)
            self.c.sh("pkill -KILL -f 'seq 90[0]'")
            return "FAIL still ran after 60 s"
        took = time.time() - sent
        time.sleep(2)
        if self.c.sh("pgrep -f 'seq 90[0]'", log=f"{self.name}-{self.n:02d}-left")[0] == 0:
            self.c.sh("pkill -KILL -f 'seq 90[0]'")
            return "FAIL command lives on"
        return f"ok {took:.0f}s" if sent < deadline else False

    def stopped(self):
        return self.recall("after-stop", 1)

    def screen(self, label, command, prompt, story):
        code, _, _ = self.c.sh(f"bash /opt/test/tui.sh {shlex.quote(prompt)} {shlex.quote(story)} {command}", timeout=300,
                               log=f"{self.name}-{label}", cwd="/task/work")
        return code == 0

    def tui(self):
        self.work("node")
        return self.screen("tui", self.a["tui"], f"Repair it. [word:{self.word}] [story:fix:node]", "fix") \
            and self.c.sh("cd work && npm test")[0] == 0

    def handover(self):
        self.fresh("before-handover", "fix:node")
        return self.screen("handover", self.a["tui_resume"].replace("{id}", self.id), "Which word? [story:recall]", f"recall. word={self.word}")

    def handback(self):
        return self.recall("handback", 2)


class Run:
    def __init__(self, a):
        self.id = f"pc-agents-{os.getpid()}"
        self.out, self.keep, self.rounds, self.long, self.network = Path(a.out), a.keep, a.rounds, a.long, a.network
        self.runtimes = dict(r.split("=") if "=" in r else (r, r) for r in a.runtimes.split(","))
        self.lock, self.image = threading.Lock(), f"{self.id}:test"

    def say(self, text):
        with self.lock:
            print(f"{time.strftime('%H:%M:%S')} {text}", file=sys.stderr, flush=True)

    def build(self):
        def newest(package):
            with urllib.request.urlopen(f"https://registry.npmjs.org/{package.replace('/', '%2f')}/latest", timeout=60) as r:
                return json.load(r)
        got = {name: newest(a["package"]) for name, a in AGENTS.items()}
        args = {name.upper().replace("-", "_"): os.environ.get(name.upper().replace("-", "_") + "_VERSION") or p["version"]
                for name, p in got.items()}
        # The terminal interface lists the harness versions that it accepts, the newest one last.
        fits = [v.strip() for v in got["dsh-tui"]["peerDependencies"]["@deepseek-ai/dsh-agent"].split("||")]
        args["DSH_FOR_TUI"] = args["DSH"] if args["DSH"] in fits else fits[-1]
        args["BASE"] = re.search(r"^  base: (\S+)$", (REPO / "deploy/templates/images.yaml").read_text(), re.M).group(1)
        self.say(f"building the image: {args}")
        log = self.out / "build.log"
        with log.open("wb") as f:
            code = subprocess.run(["docker", "build", "--network", "host", "-t", self.image, "--label", f"{LABEL}={self.id}",
                                   *[x for k, v in args.items() for x in ("--build-arg", f"{k}={v}")], str(HERE)],
                                  stdout=f, stderr=subprocess.STDOUT).returncode
        if code:
            sys.exit(f"the image did not build: {log}")
        return args

    def clean(self):
        if hasattr(self, "model_name"):
            (self.out / "requests.jsonl").write_bytes(sh("docker", "exec", self.model_name, "cat", "/task/requests.jsonl")[1])
        if self.keep:
            print(f"kept: containers and image with the label {LABEL}={self.id}", file=sys.stderr)
            return
        ids = sh("docker", "ps", "-aq", "--filter", f"label={LABEL}={self.id}")[1].decode().split()
        if ids:
            sh("docker", "rm", "-f", *ids)
        sh("docker", "rmi", "-f", self.image)

    def serve(self):
        """The scripted model, in a container beside the others and always in runc: it is not what is tested."""
        name, port = f"{self.id}-model", 8080 if self.network != "host" else 20000 + os.getpid() % 20000
        must("docker", "run", "-d", "--name", name, "--label", f"{LABEL}={self.id}", "--runtime", "runc", "--network", self.network, self.image,
             "python3", "/opt/test/fakemodel.py", "--port", str(port), "--log", "/task/requests.jsonl")
        ip = "127.0.0.1" if self.network == "host" else must("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
        if not ip:
            sys.exit(f"no address in Docker's network {self.network}: name another one with --network")
        self.model = f"http://{ip}:{port}"
        self.model_name = name

    def sandbox(self, runtime):
        c = Container(self, runtime, "sandbox", {})
        result, times = {}, {}
        try:
            for name, _ in SANDBOX_CHECKS:
                started = time.time()
                if name == "pty":  # a terminal of exec itself, as `kubectl exec -t` opens one
                    code, out, _ = sh("script", "-qec", f"docker exec -it {c.name} sh -c 'tty && stty size'", "/dev/null", timeout=60, stdin=b"")
                    (c.log / "sandbox-pty.out").write_bytes(out)
                    code = code or b"/dev/pts/" not in out
                else:
                    code = c.sh(f"bash /opt/test/checks.sh {name}", timeout=400, log=f"sandbox-{name}")[0]
                times[name] = time.time() - started
                result[name] = "FAIL" if code else "ok"
                self.say(f"{runtime:6} sandbox   {name}: {result[name]} {times[name]:.1f}s")
        finally:
            c.end()
        return result, times

    def go(self, agents, jobs):
        with concurrent.futures.ThreadPoolExecutor(jobs) as pool:
            boxes = {r: pool.submit(self.sandbox, r) for r in self.runtimes}
            sessions = {(a, r): pool.submit(lambda a=a, r=r: Session(self, r, a).all()) for a in agents for r in self.runtimes}
            return {r: f.result() for r, f in boxes.items()}, {k: f.result() for k, f in sessions.items()}


def grid(rows):
    widths = [max(len(str(r[i])) for r in rows) for i in range(len(rows[0]))]
    return "\n".join("  ".join(str(c).ljust(w) for c, w in zip(r, widths)).rstrip() for r in rows) + "\n"


def table(run, agents, boxes, sessions):
    rs = list(run.runtimes)
    text = "Sessions of the agents\n\n" + grid([["", *[f"{a} {r}" for a in agents for r in rs]]] + [
        [title, *[sessions[a, r].result.get(name, "-") for a in agents for r in rs]] for name, title in SESSION_CHECKS])
    if "no (*)" in text:
        text += "(*) not a fault of the runtime: the publisher documents that this does not work\n"

    def head(what):
        return [f"{r} {what}" for r in rs] + (["ratio"] if len(rs) == 2 else [])

    def cells(values, form):
        return [form(v) if v else "-" for v in values] + ([f"x{values[1] / values[0]:.1f}" if all(values) else "-"] if len(rs) == 2 else [])
    text += "\n\nThe sandbox itself\n\n" + grid([["", *rs, *head("time")]] + [
        [title, *[boxes[r][0][name] for r in rs], *cells([boxes[r][1][name] for r in rs], "{:.1f}s".format)] for name, title in SANDBOX_CHECKS])
    text += "\n\nOne repair, median time, and the most memory in use during the repairs\n\n" + grid(
        [["", "version", *head("time"), *head("memory")]] + [
            [a, sessions[a, rs[0]].version, *cells([statistics.median(sessions[a, r].times) for r in rs], "{:.1f}s".format),
             *cells([sessions[a, r].peak / 2**20 for r in rs], "{:.0f}M".format)] for a in agents])
    return text


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--out", required=True)
    p.add_argument("--runtimes", default="runc", help="name=docker runtime, separated by commas")
    p.add_argument("--agents", default=",".join(AGENTS))
    p.add_argument("--rounds", type=int, default=1)
    p.add_argument("--long", type=int, default=180)
    p.add_argument("--jobs", type=int, default=max(1, min(12, (os.cpu_count() or 1) // 4)))
    p.add_argument("--network", default="bridge")
    p.add_argument("--keep", action="store_true")
    a = p.parse_args()
    agents = a.agents.split(",")
    if unknown := set(agents) - set(AGENTS):
        p.error(f"no such agent: {unknown}")
    run = Run(a)
    run.out.mkdir(parents=True, exist_ok=True)

    def interrupted(*_):  # the worker threads would go on to the end of their checks
        run.clean()
        os._exit(130)
    signal.signal(signal.SIGINT, interrupted)
    signal.signal(signal.SIGTERM, interrupted)
    try:
        versions = run.build()
        run.serve()
        boxes, sessions = run.go(agents, a.jobs)
        text = table(run, agents, boxes, sessions)
        (run.out / "table.txt").write_text(text)
        (run.out / "results.json").write_text(json.dumps({
            "versions": versions, "sandbox": {r: {"result": b[0], "seconds": b[1]} for r, b in boxes.items()},
            "sessions": [{"agent": k[0], "runtime": k[1], "version": s.version, "result": s.result, "fix_seconds": s.times, "peak_bytes": s.peak}
                         for k, s in sessions.items()]}, indent=1))
        print("\n" + text)
        bad = [v for b in boxes.values() for v in b[0].values()] + [v for s in sessions.values() for v in s.result.values()]
        return any(v.startswith("FAIL") for v in bad)
    finally:
        run.clean()


if __name__ == "__main__":
    sys.exit(main())
