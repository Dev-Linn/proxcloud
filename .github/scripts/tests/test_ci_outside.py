#!/usr/bin/env python3
"""Pull requests from outside the organisation: what the workflow files must keep true.

A pull request from a fork gets GitHub-hosted runners, a read-only token and no secret. Part of that is GitHub's
rule; the rest holds only while our own files do not open a way around it. This test reads every file under
.github/workflows and fails when:

1. a workflow starts on an event outside EVENTS. The events left out (pull_request_target, workflow_run,
   issue_comment, issues, discussion, discussion_comment, repository_dispatch and the like) run with the rights of
   this repository on input that anyone can write;
2. a workflow that runs for a pull request or in the merge queue names a runner that is not one of the hosted
   labels in HOSTED, takes the runner from an expression other than OWN_OR_HOSTED, calls another workflow, or holds a
   label of the self-hosted runners anywhere else;
3. such a workflow declares an environment (ENVIRONMENTS_OFF_PULL_REQUESTS lists the one job that may, and its exact
   expression) or reads a secret other than GITHUB_TOKEN (SECRETS_OFF_PULL_REQUESTS lists
   the exact expressions that may; all of them are false on a pull request and in the queue), or one of its jobs has a
   write token and is not in the two lists below, which say job by job why a pull request from a fork cannot use it.
   Where the workflow also runs in the merge queue, the condition must be false there too;
4. a workflow with a self-hosted runner is not one of the three in SELF_HOSTED, or starts on anything but
   workflow_dispatch, schedule and the one push filter in SELF_HOSTED_PUSH (a push in any form for the two
   workflows that have no filter there);
5. in any workflow, a job whose token may write (a write permission at either level, or no `permissions` at all, so
   the repository's default decides) names an action or a called workflow by a tag or a branch instead of a full
   commit hash. The owner of an action can move its tags, and the moved code would run with that token. A local
   action or workflow (./) is exempt; a job with a read-only token may keep a tag;
6. in any workflow, a secret other than GITHUB_TOKEN is read outside a job that names an environment, or all of them
   are passed on (`secrets: inherit`). No secret may live at repository level, where every branch's workflow can read
   it: each is in an environment that only the right branch or tag may use (docs/ci-release.md, "Permissions and
   secrets");
7. a job that may run on our own runners (its `runs-on` is OWN_OR_HOSTED, letter for letter) has a token that may
   write, names an environment or a secret, runs for a tag only, starts on a push to a branch other than main and
   the release lines, or has no time limit or one over OWN_LIMIT minutes. RunnerChoiceTests evaluates the expression: a
   fork, a tag and an unset variable get GitHub's machines;
8. a job whose token may write takes anything from a job that may run on our own runners, because whoever controls such a
   machine decides what that job hands on: a cache (any job of a run of main can write main's), an artifact, or an
   output outside its own `if` (FROM_OUR_OWN_RUNNERS lists the one job that may, and what). In the `if` an output can
   only skip the job: the conditions of KEPT_OFF read no output, and each of them must hold too.

What this test is not: a pull request runs the workflow files and this test as the pull request has them, so a
pull request from a fork can change its own copy of both. The test protects against OUR mistakes. A change made in
a fork is stopped by the maintainer who reads the diff before approving the run (docs/ci-release.md, "Pull requests
from outside the organisation").

A new exception is added here, with its reason in a comment. Uses the installer lane's Python/PyYAML; no network.
"""
import json
from pathlib import Path
import re
import unittest

import yaml

WORKFLOWS = Path(__file__).resolve().parents[2] / "workflows"

# Every event a workflow may start on. None of them hands this repository's rights to outside input: a pull_request
# run from a fork has a read-only token and no secret, the others are started by a maintainer or by merged code.
EVENTS = {"push", "pull_request", "merge_group", "schedule", "workflow_dispatch", "workflow_call"}
# The hosted labels in use. Another hosted label is added here when a workflow starts to use it.
HOSTED = {"ubuntu-latest", "ubuntu-24.04"}
# The labels that route a job to the self-hosted runners.
RUNNER_LABELS = ("self-hosted", "proxcloud-pve", "proxcloud-vm-artifact-export", "proxcloud-ci")
# The one expression that chooses between our own runners and a hosted label, the same in every job that may move
# (docs/ci-release.md, "Our own runners"). Every part says when they may be used, so anything unknown (another event,
# a pull request without a head repository, a variable that is not set) is GitHub's machine.
OWN_OR_HOSTED = {hosted: (
    "${{ vars.CI_OWN_RUNNERS == 'on' && github.ref_type == 'branch' && "
    """(contains(fromJSON('["push","merge_group","schedule","workflow_dispatch"]'), github.event_name) || """
    "github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name == github.repository) && "
    """fromJSON('["self-hosted","proxcloud-ci"]') || '%s' }}""" % hosted) for hosted in sorted(HOSTED)}
# The most minutes a job on our own runners may take: the machine around it ends a little later.
OWN_LIMIT = 120
# The actions that restore the Actions cache, by themselves or by default.
CACHE_ACTIONS = re.compile(r"actions/(cache|setup-(go|node|python|java))\b")
# The beginning and the end of the one cache-from that a job with a write token may have, which is empty wherever that job runs:
# docker.yml's `build` shares the step with `build-check`.
NO_CACHE_OFF_PULL_REQUESTS = ("${{ (github.event_name == 'pull_request' || github.event_name == 'merge_group') && ", " || '' }}")
# The image builds: the only workflows with a self-hosted runner, and the only push filter that starts one.
# vm-catalog.yml is never added here: portals trust it as the only signer of the VM catalog because every job of it
# runs on a hosted runner (docs/vm-catalog.md).
SELF_HOSTED = {"k8s-node-templates.yml", "vm-artifact-export.yml", "vm-templates.yml"}
SELF_HOSTED_EVENTS = {"workflow_dispatch", "schedule", "push"}
SELF_HOSTED_PUSH = {"vm-templates.yml": {"branches": ["main"], "paths": ["images/packer/**", "images/build.py"]}}
# The end of a `uses:` pinned to a commit: a full hash, which no one can move.
PINNED = re.compile(r"@[0-9a-f]{40}$")

# Jobs with a write token in a workflow that also runs for a pull request, and the condition that keeps each one
# away from a pull request (from a fork, for the comment job). The condition must be one of the parts of the
# job's `if` that are joined by && at the top level. A run in the merge queue is not a pull_request event, so a
# condition with != is true there: it is refused in a workflow that starts on merge_group, and the condition named
# for such a workflow must be false in the queue as well.
KEPT_OFF = {
    ("capmox.yml", "publish"): "github.event_name == 'push'",
    ("capmox.yml", "attest"): "github.event_name == 'push'",
    ("charts-mirror.yml", "publish"): "github.event_name == 'push'",
    ("clusterctl.yml", "publish"): "github.event_name == 'push'",
    # On a pull request and in the queue `build-check` builds.
    ("docker.yml", "build"): "(github.event_name == 'push' || github.event_name == 'workflow_dispatch')",
    ("docker.yml", "release"): "github.ref_type == 'tag'",
    # `release` runs for a push of a tag only (the line above), so on a pull request and in the queue it is skipped.
    ("docker.yml", "release-issues"): "needs.release.result == 'success'",
    # The same, and no checkout: it only starts publish-update.yml.
    ("docker.yml", "publish-update"): "needs.release.result == 'success'",
    ("helm.yml", "publish"): "github.event_name == 'push'",
    ("helm.yml", "publish-k8s-chart"): "github.event_name == 'push'",
    ("helm.yml", "publish-db-chart"): "github.event_name == 'push'",
    ("helm.yml", "publish-platform-chart"): "github.event_name == 'push'",
    ("helm.yml", "publish-sandbox-chart"): "github.event_name == 'push'",
    ("helm.yml", "publish-gateway-chart"): "github.event_name == 'push'",
    ("helm.yml", "publish-registry-chart"): "github.event_name == 'push'",
    ("sandbox-templates.yml", "build"): "github.event_name != 'pull_request'",
    # The ref of a pull request is refs/pull/..., that of a queue run refs/heads/gh-readonly-queue/...: neither.
    ("security-scan.yml", "full-scan-issue"):
        "(github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/heads/release/'))",
    # Runs for a pull request of this repository only: on a fork it is skipped, and the summary is on the run's page.
    ("security-scan.yml", "comment"): "github.event.pull_request.head.repo.full_name == github.repository",
    # Runs for the daily schedule of main only (actions: write, no checkout): never for a pull request or in the queue.
    ("security-scan.yml", "scan-release-line"): "github.event_name == 'schedule'",
    ("test.yml", "nightly-issue"): "(github.event_name == 'schedule' || github.event_name == 'workflow_dispatch')",
    ("vm-export-tools.yml", "publish"): "github.event_name != 'pull_request'",
}
# Jobs that declare a write token and do run for a pull request. For a fork GitHub lowers the token to read.
ON_A_PULL_REQUEST = {
    # No checkout and no action: nothing of the pull request runs in it (DisarmTests in test_ci_gates.py).
    ("disarm.yml", "disarm"),
}

# A secret that a workflow which also runs for a pull request reads, and the only expressions that may name it, letter
# for letter: each asks for a tag before it touches the secret, and a pull request or a queue run has no tag. GitHub
# gives a fork no secret in any case. The keys of the update check are derived from this one (docs/update-check.md).
SECRETS_OFF_PULL_REQUESTS = {
    ("docker.yml", "UPDATE_CHECK_MASTER"): {"github.ref_type == 'tag' && secrets.UPDATE_CHECK_MASTER || ''"},
}
# The same for the environment that holds it. On a pull request and in the queue the name is empty, which is no
# environment; on a tag only the leg that reads the secret has one.
ENVIRONMENTS_OFF_PULL_REQUESTS = {
    ("docker.yml", "build"): "${{ github.ref_type == 'tag' && matrix.image == 'proxcloud-api' && 'release' || '' }}",
}

# What a job with a write token reads from a job that may run on our own runners, expression by expression.
FROM_OUR_OWN_RUNNERS = {
    # Text for a comment on a pull request of this repository, made by the pull request's own scripts on any machine, so
    # the job has always treated it as foreign: a length limit, a fixed first line, and a list of known names.
    ("security-scan.yml", "comment"): {"needs.changes.outputs.not_run", "needs.render-comment.outputs.body"},
}


def load(text):
    """(events, workflow) of a workflow file's text."""
    flow = yaml.safe_load(text)
    on = flow.pop(True)  # YAML 1.1 reads the key `on` as True
    return (on if isinstance(on, dict) else dict.fromkeys([on] if isinstance(on, str) else on)), flow


def for_pull_requests(events):
    """True when the workflow runs a pull request's code: for the pull request, or for it in the merge queue."""
    return bool({"pull_request", "merge_group"} & set(events))


def chooses(job):
    """True when the job may run on our own runners, by the one expression for it."""
    return job.get("runs-on") in list(OWN_OR_HOSTED.values())


def hosted(job):
    return isinstance(job.get("runs-on"), str) and (job["runs-on"] in HOSTED or chooses(job))


def writes(job, flow):
    """True when the job's token may write. None: no `permissions` at either level, so the default decides."""
    permissions = job.get("permissions", flow.get("permissions"))
    if permissions is None:
        return None
    return "write" in (permissions if isinstance(permissions, str) else " ".join(map(str, permissions.values())))


def expressions(node, key=None):
    """Every ${{ }} of the workflow and every `if`, which is an expression without the braces."""
    if isinstance(node, dict):
        for name, value in node.items():
            yield from expressions(value, name)
    elif isinstance(node, list):
        for value in node:
            yield from expressions(value, key)
    elif isinstance(node, str):
        yield from re.findall(r"\$\{\{(.*?)\}\}", node, re.S)
        if key == "if":
            yield node


def conjuncts(condition):
    """The parts of an `if` joined by && at the top level. An || at the top level leaves it in one part."""
    text = re.sub(r"^\$\{\{(.*)\}\}$", r"\1", str(condition).strip(), flags=re.S).strip()
    parts, depth, last = [], 0, 0
    for at, char in enumerate(text):
        depth += (char == "(") - (char == ")")
        if depth == 0 and text.startswith("||", at):
            return [text]
        if depth == 0 and text.startswith("&&", at):
            parts.append(text[last:at].strip())
            last = at + 2
    return parts + [text[last:].strip()]


def secrets_of(node):
    """(name, expression) of every secret but the job's own token that the expressions of `node` read; the name is
    empty for the whole context."""
    for expression in expressions(node):
        for secret in re.findall(r"\bsecrets\b\s*(?:\.\s*(\w+))?", expression, re.I):
            if secret.upper() != "GITHUB_TOKEN":
                yield secret, expression.strip()


def problems(name, text):
    """What the workflow file `name` with this text breaks: a list of sentences, empty when it keeps the rules."""
    events, flow = load(text)
    jobs = flow["jobs"]
    found = [f"{name}: the trigger {event} is not allowed" for event in sorted(set(events) - EVENTS)]
    if for_pull_requests(events):
        for job_name, job in jobs.items():
            where = f"{name}, job {job_name}"
            if "runs-on" not in job:
                found.append(f"{where}: calls another workflow, whose runner this test does not see")
            elif not hosted(job):
                found.append(f"{where}: runs-on {job['runs-on']!r} is not a hosted label of {sorted(HOSTED)}")
            if "environment" in job and job["environment"] != ENVIRONMENTS_OFF_PULL_REQUESTS.get((name, job_name)):
                found.append(f"{where}: declares an environment in a workflow that runs for a pull request")
            write = writes(job, flow)
            if write is None:
                found.append(f"{where}: declares no permissions")
            elif write and (name, job_name) in KEPT_OFF:
                if KEPT_OFF[name, job_name] not in conjuncts(job.get("if", "")):
                    found.append(f"{where}: has a write token and lost its condition {KEPT_OFF[name, job_name]}")
                if "merge_group" in events and "!=" in KEPT_OFF[name, job_name]:
                    found.append(f"{where}: has a write token and its condition {KEPT_OFF[name, job_name]} is true "
                                 "in the merge queue")
            elif write and (name, job_name) not in ON_A_PULL_REQUEST:
                found.append(f"{where}: has a write token; say in this test why a pull request cannot use it")
        whole = json.dumps({**flow, "jobs": {job_name: {key: value for key, value in job.items()
                                                        if key != "runs-on" or not chooses(job)}
                                             for job_name, job in jobs.items()}}, default=str)
        found += [f"{name}: names the self-hosted runner label {label}" for label in RUNNER_LABELS if label in whole]
        found += [f"{name}: reads the secret {secret or '(all of them)'} in a workflow that runs for a pull request"
                  for secret, expression in secrets_of(flow)
                  if expression not in SECRETS_OFF_PULL_REQUESTS.get((name, secret), ())]
    elif not all(hosted(job) for job in jobs.values() if "runs-on" in job):
        if name not in SELF_HOSTED:
            found.append(f"{name}: has a self-hosted runner and is not one of {sorted(SELF_HOSTED)}")
        found += [f"{name}: has a self-hosted runner and the trigger {event}"
                  for event in sorted(set(events) & EVENTS - SELF_HOSTED_EVENTS)]
        if "push" in events and (name not in SELF_HOSTED_PUSH or events["push"] != SELF_HOSTED_PUSH[name]):
            found.append(f"{name}: has a self-hosted runner and a push filter other than {SELF_HOSTED_PUSH.get(name)}")
    outside = {"the workflow itself": {key: value for key, value in flow.items() if key != "jobs"}}
    outside |= {f"job {job_name}": job for job_name, job in jobs.items() if not job.get("environment")}
    found += [f"{name}, {where}: takes the secret {secret or '(all of them)'} from the repository, not from an environment"
              for where, node in outside.items() for secret, _ in secrets_of(node)]
    found += [f"{name}, job {job_name}: passes every secret on" for job_name, job in jobs.items()
              if job.get("secrets") == "inherit"]
    push = events.get("push") or {}
    for job_name, job in jobs.items():
        if chooses(job):
            where = f"{name}, job {job_name}: may run on our own runners and"
            if writes(job, flow) is not False:
                found.append(f"{where} its token may write")
            if "environment" in job or any(re.search(r"\bsecrets\b", text, re.I)
                                           for text in expressions({**flow, "jobs": job})):
                found.append(f"{where} names an environment or a secret")
            if re.search(r"tag|ref_name|\brelease\b", str(job.get("if", ""))):
                found.append(f"{where} its condition asks for a tag")
            if "push" in events and (not set(push) & {"branches", "tags"}
                                     or not set(push.get("branches", [])) <= {"main", "release/**"}):
                found.append(f"{where} starts on a push to any branch")
            limits = [int(minutes) for minutes in re.findall(r"\d+", str(job.get("timeout-minutes", "")))]
            if not limits or max(limits) > OWN_LIMIT:
                found.append(f"{where} has no time limit of {OWN_LIMIT} minutes or less")
        elif writes(job, flow) is not False:
            where = f"{name}, job {job_name}: its token may write and it"
            for step in job.get("steps", []):
                restores, (start, end) = str(step.get("with", {}).get("cache-from", "")), NO_CACHE_OFF_PULL_REQUESTS
                if CACHE_ACTIONS.match(str(step.get("uses"))) or restores and not (
                        restores.startswith(start) and restores.endswith(end)):
                    found.append(f"{where} restores a cache")
                if "download-artifact" in str(step) and any(map(chooses, jobs.values())):
                    found.append(f"{where} downloads an artifact of a run with jobs on our own runners")
            for expression in expressions({key: value for key, value in job.items() if key != "if"}):
                for read in re.finditer(r"\bneeds\b(?:\.([\w-]+)(?:\.result\b|(\.outputs\.[\w-]+))?)?", expression):
                    other, output = read.groups()
                    if read[0].endswith(".result") or other and not chooses(jobs.get(other, {})) \
                            or output and read[0] in FROM_OUR_OWN_RUNNERS.get((name, job_name), ()):
                        continue
                    found.append(f"{where} reads {read[0]}, which our own runners may have made")
    for job_name, job in jobs.items():
        if writes(job, flow) is not False:
            # The actions of its steps, or the workflow the job calls.
            uses = [str(step["uses"]) for step in job.get("steps", []) if "uses" in step]
            uses += [str(job["uses"])] if "uses" in job else []
            found += [f"{name}, job {job_name}: its token may write and it names {action} by a tag or a branch, not by "
                      "a commit" for action in uses if not action.startswith("./") and not PINNED.search(action)]
    return found


def real(name):
    return (WORKFLOWS / name).read_text(encoding="utf-8")


class WorkflowFilesTests(unittest.TestCase):
    def test_every_workflow_file_keeps_the_rules(self):
        files = sorted(WORKFLOWS.glob("*.y*ml"))
        self.assertEqual(len(files), len(list(WORKFLOWS.iterdir())), "a file that is not a workflow")
        self.assertEqual([found for path in files for found in problems(path.name, real(path.name))], [])

    def test_the_lists_of_this_test_name_what_is_there(self):
        # An entry for a job that is gone, or that no longer writes, would let a later job of that name pass unseen.
        self_hosted, writers, labels, choosing = set(), set(), set(), []
        for path in sorted(WORKFLOWS.glob("*.y*ml")):
            events, flow = load(real(path.name))
            runners = [job for job in flow["jobs"].values() if "runs-on" in job]
            labels |= {job["runs-on"] for job in runners if hosted(job)}
            choosing += [(path.name, name) for name, job in flow["jobs"].items() if chooses(job)]
            if not all(hosted(job) for job in runners):
                self_hosted.add(path.name)
            if for_pull_requests(events):
                writers |= {(path.name, job) for job, body in flow["jobs"].items() if writes(body, flow)}
        self.assertEqual(self_hosted, SELF_HOSTED)
        self.assertEqual(writers, set(KEPT_OFF) | ON_A_PULL_REQUEST)
        self.assertEqual(labels, HOSTED | set(OWN_OR_HOSTED.values()))
        # A condition that reads an output of a job on our own runners would keep nobody off.
        self.assertEqual([where for where, condition in KEPT_OFF.items() if ".outputs" in condition], [])
        for (name, job), reads in FROM_OUR_OWN_RUNNERS.items():
            self.assertEqual({read for read in reads if read not in str(load(real(name))[1]["jobs"][job])}, set())
        # Every job that a pull request or the queue waits for may move, so none of them waits for a free hosted machine,
        # but for the scan of the bases, which few pull requests run and which needs GitHub's addresses (Docker Hub).
        for name, gate in (("test.yml", "test-gate"), ("docker.yml", "docker-gate"), ("security-scan.yml", "security-gate")):
            jobs = load(real(name))[1]["jobs"]
            self.assertEqual({job for job in [gate, *jobs[gate]["needs"]] if (name, job) not in choosing},
                             {"docker.yml": {"build", "release"}, "security-scan.yml": {"base-images"}}.get(name, set()), name)
        self.assertLessEqual(set(SELF_HOSTED_PUSH), SELF_HOSTED)


def runner_of(expression, github, variables):
    """What GitHub makes of a `runs-on` expression: && and || give an operand back, a missing field is null."""
    def field(path):
        value = {"github": github, "vars": variables}
        for key in path.split("."):
            value = value.get(key) if isinstance(value, dict) else None
        return value
    text = re.fullmatch(r"\$\{\{(.*)\}\}", expression)[1].strip().replace("&&", "and").replace("||", "or")
    text = re.sub(r"\b(?:github|vars)(?:\.\w+)+", lambda found: f"field({found[0]!r})", text)
    return eval(text, {"__builtins__": {}}, {  # the text is OWN_OR_HOSTED above, no input
        "field": field, "fromJSON": json.loads, "contains": lambda values, value: value in values})


class RunnerChoiceTests(unittest.TestCase):
    REPO, OWN = "mutex-solutions/proxcloud", ["self-hosted", "proxcloud-ci"]

    def run_on(self, event, ref_type="branch", head=None, switch="on"):
        github = {"event_name": event, "ref_type": ref_type, "repository": self.REPO, "event": {}}
        if head is not None:
            github["event"]["pull_request"] = {"head": head}
        found = {hosted: runner_of(expression, github, {} if switch is None else {"CI_OWN_RUNNERS": switch})
                 for hosted, expression in OWN_OR_HOSTED.items()}
        if all(runner == self.OWN for runner in found.values()):
            return "own"
        self.assertEqual(found, {hosted: hosted for hosted in found})  # what stood there before
        return "hosted"

    def test_only_our_own_code_gets_our_own_runners(self):
        ours, fork = {"repo": {"full_name": self.REPO}}, {"repo": {"full_name": "someone/proxcloud"}}
        for event in ("push", "merge_group", "schedule", "workflow_dispatch"):
            self.assertEqual(self.run_on(event), "own", event)
            self.assertEqual(self.run_on(event, ref_type="tag"), "hosted", event)
            for switch in (None, "", "off", "true", "1"):
                self.assertEqual(self.run_on(event, switch=switch), "hosted", (event, switch))
        self.assertEqual(self.run_on("pull_request", head=ours), "own")
        self.assertEqual(self.run_on("pull_request", head=ours, switch=None), "hosted")
        # A fork, a fork that was deleted, an event without the fields.
        for head in (fork, {"repo": None}, {}, None):
            self.assertEqual(self.run_on("pull_request", head=head), "hosted", head)
        for event in ("pull_request_target", "workflow_run", "issue_comment", "workflow_call", "release", "", None):
            self.assertEqual(self.run_on(event, head=ours), "hosted", event)
        self.assertEqual(self.run_on("push", ref_type=None), "hosted")


# A workflow as an outside contributor's pull request runs it: each test below changes one thing in it, or in the
# text of a real file, and the rule must name the change. Nothing here is written to .github/workflows.
FIXTURE = """\
name: fixture
on:
  pull_request:
    branches: [main]
permissions:
  contents: read
jobs:
  check:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - run: make test
        env:
          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
"""


class RuleTests(unittest.TestCase):
    def refused(self, name, text, old, new, said):
        self.assertIn(old, text, "the text this test changes is gone")
        found = problems(name, text.replace(old, new, 1))
        self.assertTrue(any(said in sentence for sentence in found), f"{new!r} was not refused with {said!r}: {found}")

    def test_the_fixture_itself_passes(self):
        self.assertEqual(problems("fixture.yml", FIXTURE), [])
        # Python's `secrets` module in a script is not the secrets context.
        self.assertEqual(problems("fixture.yml", FIXTURE.replace("make test", "python3 -c 'secrets.token_hex(8)'")), [])

    def test_a_trigger_that_runs_with_our_rights_on_outside_input_is_refused(self):
        for event in ("pull_request_target", "workflow_run", "issue_comment", "issues", "discussion",
                      "discussion_comment", "repository_dispatch", "pull_request_review", "release"):
            with self.subTest(event=event):
                self.refused("fixture.yml", FIXTURE, "  pull_request:\n", f"  {event}:\n  pull_request:\n",
                             f"the trigger {event} is not allowed")
        whole = "on:\n  pull_request:\n    branches: [main]\n"
        self.refused("fixture.yml", FIXTURE, whole, "on: [push, issue_comment]\n", "the trigger issue_comment")
        self.refused("fixture.yml", FIXTURE, whole, "on: workflow_run\n", "the trigger workflow_run")
        # Also in a workflow that has a self-hosted runner.
        self.refused("vm-templates.yml", real("vm-templates.yml"), "  workflow_dispatch:\n",
                     "  workflow_run:\n    workflows: [test]\n  workflow_dispatch:\n", "the trigger workflow_run")

    def test_a_pull_request_job_on_anything_but_a_hosted_runner_is_refused(self):
        runner = "    runs-on: ubuntu-latest\n"
        for new in ("    runs-on: self-hosted\n", "    runs-on: [self-hosted, proxcloud-pve]\n",
                    "    runs-on: [ubuntu-latest]\n", "    runs-on: ubuntu-22.04\n", "    runs-on: proxcloud-pve\n",
                    "    runs-on:\n      group: builders\n", "    runs-on: ${{ matrix.runner }}\n",
                    "    runs-on: ${{ github.event_name == 'push' && 'self-hosted' || 'ubuntu-latest' }}\n"):
            with self.subTest(runner=new):
                self.refused("fixture.yml", FIXTURE, runner, new, "is not a hosted label")
        # The merge queue runs a pull request's code too.
        queued = FIXTURE.replace("  pull_request:\n    branches: [main]\n", "  merge_group:\n")
        self.refused("fixture.yml", queued, runner, "    runs-on: self-hosted\n", "is not a hosted label")
        # A label that reaches no runs-on yet: in a matrix, in an environment variable, in a script.
        for new in (runner + "    strategy:\n      matrix:\n        runner: [ubuntu-latest, proxcloud-pve]\n",
                    runner + "    env:\n      RUNNER: proxcloud-vm-artifact-export\n",
                    runner + "    name: ${{ 'self-hosted' }}\n"):
            with self.subTest(text=new):
                self.refused("fixture.yml", FIXTURE, runner, new, "names the self-hosted runner label")
        # A called workflow brings its own runner.
        self.refused("fixture.yml", FIXTURE, FIXTURE[FIXTURE.index(runner):],
                     "    uses: ./.github/workflows/vm-artifacts.yml\n", "calls another workflow")
        # The image builds never start on a pull request.
        for name in sorted(SELF_HOSTED):
            with self.subTest(workflow=name):
                self.refused(name, real(name), "  workflow_dispatch:\n", "  pull_request:\n  workflow_dispatch:\n",
                             "is not a hosted label")

    def test_a_job_with_rights_never_runs_on_our_own_runners(self):
        choice, hosted_runner = OWN_OR_HOSTED["ubuntu-latest"], "    runs-on: ubuntu-latest\n"
        runner = f"    runs-on: {choice}\n    timeout-minutes: 20\n"
        text = FIXTURE.replace(hosted_runner, runner).replace("secrets.GITHUB_TOKEN", "github.token")
        self.assertEqual(problems("fixture.yml", text), [])
        push = text.replace("on:\n", "on:\n  push:\n    branches: [main, 'release/**']\n    tags: ['v*']\n")
        self.assertEqual(problems("fixture.yml", push), [])
        for old, new, said in (
                ("    timeout-minutes: 20\n", "", "has no time limit"),
                ("-minutes: 20\n", "-minutes: 121\n", "has no time limit"),
                (runner, runner + "    permissions:\n      contents: write\n", "its token may write"),
                (runner, runner + "    permissions:\n      id-token: write\n", "its token may write"),
                ("permissions:\n  contents: read\n", "", "its token may write"),
                (runner, runner + "    environment: release\n", "names an environment or a secret"),
                ("github.token", "secrets.GITHUB_TOKEN", "names an environment or a secret"),
                ("jobs:\n", "env:\n  A: ${{ secrets.GITHUB_TOKEN }}\njobs:\n", "names an environment or a secret"),
                (runner, "    if: github.ref_type == 'tag'\n" + runner, "its condition asks for a tag"),
                (runner, "    if: startsWith(github.ref, 'refs/tags/v')\n" + runner, "its condition asks for a tag"),
                (runner, "    if: needs.changes.outputs.release == 'true'\n" + runner, "its condition asks for a tag")):
            with self.subTest(text=new):
                self.refused("fixture.yml", text, old, new, said)
        self.refused("fixture.yml", push, "[main, 'release/**']", "['**']", "a push to any branch")
        self.refused("fixture.yml", text, "on:\n", "on:\n  push:\n", "a push to any branch")
        # Any other text of the expression, however small the change, is no hosted label.
        for old, new in (("vars.CI_OWN_RUNNERS == 'on' && ", ""), ("github.ref_type == 'branch' && ", ""),
                         (" && github.event.pull_request.head.repo.full_name == github.repository", ""),
                         ('"schedule",', '"schedule","pull_request_target",'), ("proxcloud-ci", "proxcloud-pve"),
                         ("|| 'ubuntu-latest'", "|| 'self-hosted'")):
            with self.subTest(expression=new):
                self.refused("fixture.yml", text, old, new, "is not a hosted label")
        # A label of our own runners anywhere else, the choice beside it or not.
        self.refused("fixture.yml", text, runner, runner + "    env:\n      RUNNER: proxcloud-ci\n",
                     "names the self-hosted runner label proxcloud-ci")
        # The jobs that publish, sign or write, moved by mistake.
        for name, job in (("docker.yml", "build"), ("docker.yml", "release"), ("helm.yml", "publish"),
                          ("vm-catalog.yml", "catalog"), ("publish-update.yml", "publish"), ("disarm.yml", "disarm")):
            with self.subTest(workflow=name, job=job):
                before, after = real(name).split(f"\n  {job}:\n", 1)
                (line,) = re.findall(r"^    runs-on: ubuntu-\S+\n", after, re.M)[:1]
                self.refused(name, before + f"\n  {job}:\n" + after, f"\n  {job}:\n" + after,
                             f"\n  {job}:\n" + after.replace(line, runner, 1), "may run on our own runners and")

    def test_a_job_that_publishes_takes_nothing_from_our_own_runners(self):
        docker, said = real("docker.yml"), "job build: its token may write and it "
        reads = "cache-from: " + NO_CACHE_OFF_PULL_REQUESTS[0]
        for new in ("cache-from: ${{ ", "cache-from: ${{ github.ref_type != 'tag' && "):
            self.refused("docker.yml", docker, reads, new, said + "restores a cache")
        step, pin = "      - name: Push the scanned image\n", "@" + "a" * 40 + "\n"
        self.refused("docker.yml", docker, step, "      - uses: actions/setup-go" + pin + step, said + "restores a cache")
        self.refused("docker.yml", docker, step, "      - uses: actions/download-artifact" + pin + step,
                     said + "downloads an artifact")
        # The matrix as it was: the image name and the build context came from `changes`.
        listed = re.search(r"        include:\n(?:          - \{image: .*\n){5}", docker)[0]
        self.refused("docker.yml", docker, listed, "        include: ${{ fromJSON(needs.changes.outputs.images) }}\n",
                     said + "reads needs.changes.outputs.images")
        for expression in ("toJSON(needs)", "needs['changes'].outputs.images", "needs.changes['outputs'].images",
                           "needs.changes.outputs['images']", "needs.changes.outputs.resulting"):
            with self.subTest(expression=expression):
                self.refused("docker.yml", docker, "docker push \"$LOCAL_IMAGE\"", "echo ${{ %s }}" % expression, said + "reads needs")
        # A result is no text of the machine, and an output of a job that stays on GitHub's machines is not ours to doubt.
        for expression in ("needs.changes.result", "needs.build.outputs.digest"):
            text = docker.replace("docker push \"$LOCAL_IMAGE\"", "echo ${{ %s }}" % expression)
            self.assertEqual(problems("docker.yml", text), [], expression)
        # The one exception holds for its two outputs only.
        self.refused("security-scan.yml", real("security-scan.yml"), "REPORT_BODY: ${{ needs.render-comment.outputs.body }}",
                     "REPORT_BODY: ${{ needs.render-comment.outputs.other }}", "reads needs.render-comment.outputs.other")

    def test_an_environment_or_a_secret_in_a_pull_request_workflow_is_refused(self):
        runner = "    runs-on: ubuntu-latest\n"
        for new in (runner + "    environment: pve-build-2\n", runner + "    environment: ${{ inputs.environment }}\n",
                    runner + "    environment:\n      name: vm-artifact-export\n"):
            with self.subTest(text=new):
                self.refused("fixture.yml", FIXTURE, runner, new, "declares an environment")
        token = "${{ secrets.GITHUB_TOKEN }}"
        for new, said in (("${{ secrets.PVE_TOKEN_SECRET }}", "reads the secret PVE_TOKEN_SECRET"),
                          ("${{ secrets.GITHUB_TOKEN || secrets.BUILD_IP }}", "reads the secret BUILD_IP"),
                          ("${{ secrets['PVE_URL'] }}", "reads the secret (all of them)"),
                          ("${{ toJSON(secrets) }}", "reads the secret (all of them)"),
                          ("${{ SECRETS.pve_url }}", "reads the secret pve_url")):
            with self.subTest(text=new):
                self.refused("fixture.yml", FIXTURE, token, new, said)
        self.refused("fixture.yml", FIXTURE, "      - run: make test\n",
                     "      - run: make test\n        if: secrets.PVE_URL != ''\n", "reads the secret PVE_URL")
        self.assertEqual(problems("fixture.yml", FIXTURE.replace(token, "${{ secrets.github_token }}")), [])

    def test_the_master_key_of_the_update_check_is_read_on_a_tag_only(self):
        docker, said = real("docker.yml"), "reads the secret UPDATE_CHECK_MASTER"
        (expression,) = SECRETS_OFF_PULL_REQUESTS["docker.yml", "UPDATE_CHECK_MASTER"]
        # The environment of the two steps that run update_check_key.py, and nothing else: no input of the build.
        self.assertEqual(docker.count("          UPDATE_CHECK_MASTER: ${{ %s }}\n        run: python3 "
                                      ".github/scripts/update_check_key.py " % expression), 2)
        self.assertEqual(docker.count("secrets.UPDATE_CHECK"), 2)
        for old, new in (("github.ref_type == 'tag' && secrets", "secrets"), ("|| ''", "|| 'x'")):
            self.refused("docker.yml", docker, expression, expression.replace(old, new), said)
        # The same expression in another workflow, and another secret in this one.
        self.refused("fixture.yml", FIXTURE, "secrets.GITHUB_TOKEN", expression, said)
        self.refused("docker.yml", docker, expression, expression.replace("UPDATE_CHECK_MASTER", "PVE_TOKEN_SECRET"),
                     "reads the secret PVE_TOKEN_SECRET")
        self.refused("docker.yml", docker, "${{ secrets.GITHUB_TOKEN }}", "${{ secrets.UPDATE_CHECK_MASTER }}", said)

    def test_the_master_key_is_in_an_environment_of_the_tag_and_of_one_leg(self):
        docker = real("docker.yml")
        line = "    environment: %s\n" % ENVIRONMENTS_OFF_PULL_REQUESTS["docker.yml", "build"]
        self.assertEqual(docker.count(line), 1)
        self.refused("docker.yml", docker, line, "", "job build: takes the secret UPDATE_CHECK_MASTER from the repository")
        for old, new in (("github.ref_type == 'tag' && ", ""), ("|| ''", "|| 'release'"), (" && matrix.image == 'proxcloud-api'", "")):
            self.refused("docker.yml", docker, line, line.replace(old, new), "declares an environment")
        # The leg of the condition is the one of the two steps that read it.
        self.assertEqual(docker.count("        if: matrix.image == 'proxcloud-api' && github.ref_type == 'tag'\n"
                                      "        env:\n          UPDATE_CHECK_MASTER: "), 1)
        self.assertEqual(docker.count("        if: matrix.image == 'proxcloud-api'\n        env:\n"
                                      "          UPDATE_CHECK_MASTER: "), 1)

    def test_a_secret_is_read_only_in_a_job_with_an_environment(self):
        said, manual = "from the repository, not from an environment", FIXTURE.replace(
            "  pull_request:\n    branches: [main]\n", "  workflow_dispatch:\n")
        self.assertEqual(problems("fixture.yml", manual), [])
        secret, runner = "${{ secrets.PVE_URL }}", "    runs-on: ubuntu-latest\n"
        read = manual.replace("${{ secrets.GITHUB_TOKEN }}", secret)
        self.assertEqual(problems("fixture.yml", read.replace(runner, runner + "    environment: pve-build-1\n")), [])
        self.refused("fixture.yml", read, runner, runner, "job check: takes the secret PVE_URL " + said)
        self.refused("fixture.yml", read, runner, runner + "    environment: ''\n", said)
        # A value at the top of the file reaches every job, whatever its environment.
        self.refused("fixture.yml", manual, "jobs:\n", f"env:\n  URL: {secret}\njobs:\n", "the workflow itself: takes")
        self.refused("fixture.yml", manual, "jobs:\n", "jobs:\n  call:\n    uses: ./.github/workflows/x.yml\n"
                     "    secrets: inherit\n", "passes every secret on")
        for name in sorted(SELF_HOSTED):
            with self.subTest(workflow=name):
                (line,) = re.findall(r"(?m)^    environment: .*\n", real(name))
                self.refused(name, real(name), line, "", said)

    def test_only_a_person_or_a_release_publishes_a_version_and_no_input_enters_the_script(self):
        flow = real("publish-update.yml")
        self.assertEqual(re.findall(r"^  (\w+):$", flow.split("\npermissions:", 1)[0], re.M), ["workflow_dispatch"])
        self.assertEqual(re.findall(r"\w[\w-]*: write", flow), ["id-token: write"])
        self.assertNotIn("${{", flow.split("        run: |\n", 1)[1])
        self.assertNotIn("uses:", flow)

    def test_a_write_token_in_a_pull_request_workflow_needs_its_condition(self):
        read = "permissions:\n  contents: read\n"
        self.refused("fixture.yml", FIXTURE, read, "permissions:\n  contents: write\n", "has a write token")
        self.refused("fixture.yml", FIXTURE, read, "permissions: write-all\n", "has a write token")
        self.refused("fixture.yml", FIXTURE, read, "", "declares no permissions")
        self.refused("fixture.yml", FIXTURE, "    runs-on: ubuntu-latest\n",
                     "    runs-on: ubuntu-latest\n    permissions:\n      id-token: write\n", "has a write token")
        # A job of KEPT_OFF whose condition is gone, widened by an ||, or moved inside a parenthesis.
        scan, fork = real("security-scan.yml"), " && github.event.pull_request.head.repo.full_name == github.repository\n"
        self.refused("security-scan.yml", scan, fork, "\n", "lost its condition")
        self.refused("security-scan.yml", scan, fork, fork[:-1] + " || true\n", "lost its condition")
        templates, event = real("sandbox-templates.yml"), "    if: github.event_name != 'pull_request'\n"
        self.refused("sandbox-templates.yml", templates, event, "", "lost its condition")
        self.refused("sandbox-templates.yml", templates, event,
                     "    if: (github.event_name != 'pull_request' || github.actor == 'x')\n", "lost its condition")
        # The merge queue: a condition that only says "not a pull request" is true there.
        for name in ("sandbox-templates.yml", "vm-export-tools.yml"):
            with self.subTest(workflow=name):
                self.refused(name, real(name), "  pull_request:\n", "  merge_group:\n  pull_request:\n",
                             "is true in the merge queue")
        # security-scan.yml runs in the queue today: the branch part of the condition keeps its issue job out.
        self.refused("security-scan.yml", scan, " && " + KEPT_OFF["security-scan.yml", "full-scan-issue"], "",
                     "lost its condition")
        self.assertEqual(conjuncts("${{ a && (b || c) && d == 'x' }}"), ["a", "(b || c)", "d == 'x'"])
        self.assertEqual(conjuncts("a && b || c"), ["a && b || c"])

    def test_a_self_hosted_workflow_keeps_its_triggers(self):
        build = real("vm-templates.yml")
        self.refused("vm-templates.yml", build, "    branches: [main]\n", '    branches: [main, "release/**"]\n',
                     "a push filter other than")
        self.refused("vm-templates.yml", build, '      - "images/build.py"\n', '      - "images/**"\n',
                     "a push filter other than")
        self.refused("vm-templates.yml", build, "  push:\n    branches: [main]\n", "  push:\n    tags: ['v*']\n",
                     "a push filter other than")
        self.refused("vm-templates.yml", build, "  workflow_dispatch:\n", "  workflow_call:\n  workflow_dispatch:\n",
                     "a self-hosted runner and the trigger workflow_call")
        # Only vm-templates.yml starts on a push, and no fourth workflow gets a self-hosted runner.
        self.refused("k8s-node-templates.yml", real("k8s-node-templates.yml"), "  workflow_dispatch:\n",
                     "  push:\n    branches: [main]\n  workflow_dispatch:\n", "a push filter other than")
        # A push with no filter at all, in each form YAML has for it.
        for name in sorted(SELF_HOSTED - set(SELF_HOSTED_PUSH)):
            text = real(name)
            block = re.search(r"^on:\n.*?(?=^\S)", text, re.M | re.S).group()
            for new in (block + "  push:\n", "on: push\n", "on: [push, workflow_dispatch]\n"):
                with self.subTest(workflow=name, trigger=new[-30:]):
                    self.refused(name, text, block, new, "a push filter other than")
        other = FIXTURE.replace("  pull_request:\n    branches: [main]\n", "  workflow_dispatch:\n")
        self.assertEqual(problems("fixture.yml", other), [])
        self.refused("fixture.yml", other, "    runs-on: ubuntu-latest\n",
                     "    runs-on: [self-hosted, proxcloud-pve]\n", "is not one of")

    def test_the_catalog_signer_never_gets_a_self_hosted_runner_or_a_trigger_with_data(self):
        self.assertNotIn("vm-catalog.yml", SELF_HOSTED | set(SELF_HOSTED_PUSH))
        catalog = real("vm-catalog.yml")
        self.assertEqual(problems("vm-catalog.yml", catalog), [])
        self.refused("vm-catalog.yml", catalog, "    runs-on: ubuntu-24.04\n",
                     "    runs-on: [self-hosted, linux, x64, proxcloud-vm-artifact-export]\n", "is not one of")
        self.refused("vm-catalog.yml", catalog, "  workflow_dispatch: {}\n",
                     "  workflow_dispatch: {}\n  workflow_run:\n    workflows: [vm-artifact-export]\n",
                     "the trigger workflow_run")

    def test_a_job_whose_token_may_write_names_its_actions_by_commit(self):
        tag, pin = "actions/checkout@v7", "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1"
        # #717's rule: a job with a read-only token may keep a tag, for a pull request or not.
        manual = FIXTURE.replace("  pull_request:\n    branches: [main]\n", "  workflow_dispatch:\n")
        for text in (FIXTURE, manual):
            self.assertIn(tag, text)
            self.assertEqual(problems("fixture.yml", text), [])
        # A token that may write: a write permission at either level, or no permissions, so the default decides.
        read = "permissions:\n  contents: read\n"
        for old, new in ((read, "permissions:\n  contents: write\n"), (read, "permissions: write-all\n"), (read, ""),
                         ("    runs-on: ubuntu-latest\n",
                          "    runs-on: ubuntu-latest\n    permissions:\n      id-token: write\n")):
            with self.subTest(permissions=new):
                self.refused("fixture.yml", manual, old, new, f"may write and it names {tag} by a tag")
                self.assertEqual(problems("fixture.yml", manual.replace(old, new, 1).replace(tag, pin)), [])
        # A short hash and a branch are refused too; a local action is not.
        writer = manual.replace(read, "permissions:\n  contents: write\n")
        for new in ("actions/checkout@3d3c42e", "actions/checkout@main"):
            with self.subTest(uses=new):
                self.refused("fixture.yml", writer, tag, new, f"names {new} by a tag")
        self.assertEqual(problems("fixture.yml", writer.replace(tag, "./.github/actions/checkout")), [])
        # A job that calls a workflow of another repository by a tag; a workflow of this one passes.
        job = writer[writer.index("    runs-on: ubuntu-latest\n"):]
        called = "octo/flows/.github/workflows/build.yml@v1"
        self.refused("fixture.yml", writer, job, f"    uses: {called}\n", f"names {called} by a tag")
        self.assertEqual(problems("fixture.yml", writer.replace(job, "    uses: ./.github/workflows/build.yml\n")), [])
        # Forward 3's case: a merge brought the issue job of a release back with a tag, and once the job was
        # listed in KEPT_OFF the tag passed, as no test checked the pin.
        docker = real("docker.yml")
        issues = docker[docker.index("  release-issues:\n"):]
        self.assertIn(pin, issues)
        self.refused("docker.yml", docker, issues, issues.replace(pin, tag, 1),
                     f"job release-issues: its token may write and it names {tag} by a tag")


if __name__ == "__main__":
    unittest.main(verbosity=2)
