#!/usr/bin/env python3
"""The required checks and the merge queue: each gate judges every job of its workflow, a merge queue run publishes
nothing and opens no issue, the disarm workflow checks nothing out, and bom-verify.yml runs --release on
a release pull request without becoming a check the queue could wait for. A release line (release/vX.Y) is checked
as main is, and writes no cache; release-base.yml judges the base of a pull request into a line, after a change of
the base too. The daily scan of main starts the scan of the newest line, and a chart version that is published is
never replaced (publish_chart.sh, run here with a fake helm).

Uses the installer lane's Python/PyYAML; no network, no GitHub API.
"""
import importlib.util
from pathlib import Path
import json
import re
import shutil
import subprocess
import tarfile
import tempfile
import unittest

import yaml

ROOT = Path(__file__).resolve().parents[3]
spec = importlib.util.spec_from_file_location("ci_changes", ROOT / ".github/scripts/ci_changes.py")
ci = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ci)


def workflow(name):
    data = yaml.safe_load((ROOT / ".github/workflows" / name).read_text(encoding="utf-8"))
    data["on"] = data.pop(True)  # YAML 1.1 reads the key `on` as True
    return data


def needs_of(job):
    needs = job.get("needs", [])
    return [needs] if isinstance(needs, str) else needs


# workflow -> (its required check, the jobs that come after the gate and judge nothing of a change: they report on
# it, or on the release the tag published).
# The branches whose red nightly run or failed full scan opens an issue: main and the release lines.
ISSUE_BRANCHES = "(github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/heads/release/'))"

GATES = {
    "test.yml": ("test-gate", {"nightly-issue", "forward-notice"}),
    "docker.yml": ("docker-gate", {"release-issues", "publish-update"}),
    "security-scan.yml": ("security-gate", {"full-scan-issue", "render-comment", "comment", "scan-release-line"}),
}


class GateWiringTests(unittest.TestCase):
    def test_every_job_is_judged_by_its_gate(self):
        # ci_changes.gate judges only the jobs in `needs`: a job left out (a new shard, a new test job) would be
        # outside the required check, and nobody would notice. A job may stay out only when it comes after the gate.
        for name, (gate, after) in GATES.items():
            with self.subTest(workflow=name):
                jobs = workflow(name)["jobs"]
                self.assertEqual(jobs[gate]["if"], "always()")
                self.assertEqual(jobs[gate].get("name"), gate)
                self.assertEqual(set(needs_of(jobs[gate])), set(jobs) - {gate} - after,
                                 f"{name}: every job but {sorted(after)} must be in the `needs` of {gate}")
                for job in after:
                    self.assertIn(gate, needs_of(jobs[job]), f"{name}: {job} must come after {gate}")
                runs = [step for step in jobs[gate]["steps"] if "run" in step]
                self.assertEqual([step["run"] for step in runs], ["python3 .github/scripts/ci_changes.py gate"])
                self.assertEqual(runs[0]["env"], {"NEEDS": "${{ toJSON(needs) }}"})

    def test_changes_says_for_every_gated_job_whether_it_had_to_run(self):
        # Each job of `needs` has an output of `changes` under its name (- as _), and that output is what the job
        # runs by: its `if` reads it, or the job has no `if` and the output is the literal 'true' (it always runs).
        for name, (gate, _) in GATES.items():
            jobs = workflow(name)["jobs"]
            outputs = jobs["changes"]["outputs"]
            self.assertIn("reason", outputs, name)
            for job in set(needs_of(jobs[gate])) - {"changes"}:
                with self.subTest(workflow=name, job=job):
                    key = job.replace("-", "_")
                    self.assertIn(key, outputs, f"{name}: `changes` has no output {key} for {job}")
                    condition = jobs[job].get("if")
                    if condition is None:
                        self.assertEqual(outputs[key], "true", f"{name}: {job} always runs, so its output is 'true'")
                    else:
                        self.assertIn(f"needs.changes.outputs.{key}", condition)
                        self.assertIn("changes", needs_of(jobs[job]))

    def test_the_docker_outputs_are_the_conditions_they_replace(self):
        jobs = workflow("docker.yml")["jobs"]
        outputs = jobs["changes"]["outputs"]
        self.assertEqual(outputs["build"], "${{ (github.ref_type == 'tag' || github.event_name == 'workflow_dispatch' || "
                                           "(github.event_name == 'push' && steps.filter.outputs.build == 'true')) && "
                                           "steps.classify.outputs.images != '[]' }}")
        self.assertEqual(outputs["build_check"], "${{ (github.event_name == 'pull_request' || github.event_name == "
                                                 "'merge_group') && steps.classify.outputs.images != '[]' }}")
        self.assertEqual(jobs["build-check"]["if"], "needs.changes.outputs.build_check == 'true'")
        # `changes` may run on our own runners, so the jobs that write name their events themselves.
        self.assertEqual(jobs["build"]["if"], "(github.event_name == 'push' || github.event_name == 'workflow_dispatch') && "
                                              "needs.changes.outputs.build == 'true'")
        self.assertEqual(outputs["release"], "${{ github.event_name == 'push' && github.ref_type == 'tag' }}")
        self.assertEqual(jobs["release"]["if"], "github.event_name == 'push' && github.ref_type == 'tag' && "
                                                "needs.changes.outputs.release == 'true'")
        self.assertNotIn("if", jobs["bom-verify"])  # always runs: `build` needs it

    def test_a_pull_request_builds_and_scans_an_image_as_the_publishing_job_does(self):
        jobs = workflow("docker.yml")["jobs"]
        build, check = jobs["build"], jobs["build-check"]
        for key in ("env", "defaults"):
            self.assertEqual(check[key], build[key], key)
        # `build` never runs on a pull request, so its list is every published image, written out: a list from `changes`
        # could be the word of a machine that is not GitHub's.
        self.assertEqual(build["strategy"], {"fail-fast": False, "matrix": {"include": json.loads(
            ci.classify([".github/workflows/docker.yml"])["images"])}})
        self.assertEqual(len(build["strategy"]["matrix"]["include"]), len([name for *_, name in ci.IMAGES.values() if name]))
        self.assertEqual(check["strategy"], {"fail-fast": False, "matrix": {
            "include": "${{ fromJSON(needs.changes.outputs.images) }}"}})
        self.assertEqual(check["permissions"], {"contents": "read"})
        ours = {"The built image has no update check key"}
        theirs = {"Derive the update check key of this release", "Check the update check key of the built image",
                  "Log in to ghcr.io", "Push the scanned image"}
        self.assertEqual([step for step in check["steps"] if step.get("name") not in ours],
                         [step for step in build["steps"] if step.get("name") not in theirs])
        self.assertEqual(len(build["steps"]) - len(check["steps"]), len(theirs) - len(ours))

    def test_the_gate_judges_docker_and_test_outputs(self):
        # The gate of docker.yml on a docs-only pull request: no image to build, no tag.
        out = ci.classify(["docs/install.md"])
        needs = {"changes": {"result": "success", "outputs": {"reason": out["reason"], "images": out["images"],
                                                              "bom_verify": "true", "build": "false", "build_check": "false",
                                                              "release": "false"}},
                 "bom-verify": {"result": "success"}, "build": {"result": "skipped"},
                 "build-check": {"result": "skipped"}, "release": {"result": "skipped"}}
        self.assertTrue(ci.gate(needs)[0])
        for job, result in (("build", "failure"), ("build-check", "failure"), ("bom-verify", "skipped"), ("release", "cancelled")):
            bad = {**needs, job: {"result": result}}
            self.assertFalse(ci.gate(bad)[0], (job, result))
        for job in ("build", "build_check"):  # an image to build, and the build was skipped
            asked = {**needs["changes"], "outputs": {**needs["changes"]["outputs"], job: "true"}}
            self.assertFalse(ci.gate({**needs, "changes": asked})[0], job)
        # test.yml on a pull request that touches only internal/platform: go-guest runs with go-test, so a skipped
        # go-guest fails the gate.
        out = ci.classify(["internal/platform/project/e2b.go"])
        outputs = {key: out[key] for key in ("go_test", "go_guest", "installer", "spa_smoke", "reason")}
        outputs.update(go_platform=out["go_test"], go_integration=out["go_test"], rebrand_gate="true")
        needs = {"changes": {"result": "success", "outputs": outputs},
                 **{job: {"result": "success"} for job in ("go-test", "go-integration", "go-guest",
                                                           "go-platform", "installer", "rebrand-gate")},
                 "spa-smoke": {"result": "skipped"}}
        self.assertEqual((outputs["go_test"], outputs["go_guest"]), ("true", "true"))
        self.assertTrue(ci.gate(needs)[0])
        self.assertFalse(ci.gate({**needs, "rebrand-gate": {"result": "skipped"}})[0])
        self.assertFalse(ci.gate({**needs, "go-guest": {"result": "skipped"}})[0])
        self.assertFalse(ci.gate({**needs, "go-integration": {"result": "skipped"}})[0])


class MergeQueueTests(unittest.TestCase):
    def test_every_workflow_of_a_required_check_runs_in_the_queue(self):
        for name in GATES:
            with self.subTest(workflow=name):
                on = workflow(name)["on"]
                self.assertEqual(on["merge_group"], {"types": ["checks_requested"]})
                # A `paths` filter would leave a required check waiting on a change it does not match.
                for event, config in on.items():
                    self.assertNotIn("paths", config or {}, f"{name}: {event}")
                    self.assertNotIn("paths-ignore", config or {}, f"{name}: {event}")
                changes = workflow(name)["jobs"]["changes"]
                env = next(step["env"] for step in changes["steps"] if step.get("id") == "classify")
                self.assertEqual(env["BASE_SHA"], "${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha }}")
                self.assertEqual(env["HEAD_SHA"], "${{ github.event.pull_request.head.sha || github.event.merge_group.head_sha }}")

    def test_bom_verify_is_never_a_required_check(self):
        # It has a `paths` filter, so on most pull requests it reports nothing: as a required check it would hold
        # them for ever. It has no merge_group trigger, and no gate needs it.
        on = workflow("bom-verify.yml")["on"]
        self.assertIn("paths", on["pull_request"])
        self.assertNotIn("merge_group", on)
        for name, (gate, _) in GATES.items():
            self.assertNotIn("bom-verify.yml", str(workflow(name)["jobs"][gate]))

    def test_a_merge_queue_run_publishes_nothing_and_opens_no_issue(self):
        # docker.yml: the registry login and the push run on `push` and `workflow_dispatch` only; the build cache
        # is written on main only; the Release on a tag push only.
        docker = workflow("docker.yml")["jobs"]
        push_only = "github.event_name == 'push' || github.event_name == 'workflow_dispatch'"
        for step in docker["build"]["steps"]:
            text = str(step)
            if "docker push" in text or "login-action" in text:
                self.assertEqual(step.get("if"), push_only, step.get("name"))
            if "cache-to" in step.get("with", {}):
                self.assertTrue(step["with"]["cache-to"].startswith("${{ github.ref == 'refs/heads/main' && "))
        self.assertEqual(docker["changes"]["outputs"]["release"], "${{ github.event_name == 'push' && github.ref_type == 'tag' }}")
        # security-scan.yml: the issue needs main or a release line (a queue run's ref is
        # refs/heads/gh-readonly-queue/...), the comments a pull_request event.
        scan = workflow("security-scan.yml")["jobs"]
        self.assertEqual(scan["full-scan-issue"]["if"], "always() && github.event_name != 'pull_request' && "
                         + ISSUE_BRANCHES + " && needs.security-gate.result == 'failure'")
        for job in ("render-comment", "comment"):
            self.assertIn("github.event_name == 'pull_request'", scan[job]["if"])
        # The start of the release line's scan: on the schedule of main only.
        self.assertEqual(scan["scan-release-line"]["if"], "${{ !cancelled() && github.event_name == 'schedule' && "
                         "github.ref == 'refs/heads/main' }}")
        # test.yml: the only job with a write token is the nightly issue, on a nightly run of main or of a release
        # line only (schedule, or started by hand); the guest image cache is written on a push to main only.
        test = workflow("test.yml")["jobs"]
        self.assertEqual(test["nightly-issue"]["if"], "always() && (github.event_name == 'schedule' || "
                         "github.event_name == 'workflow_dispatch') && " + ISSUE_BRANCHES + " && "
                         "needs.test-gate.result != 'success'")
        writers = {name for name, job in test.items() if "write" in str(job.get("permissions", {}))}
        self.assertEqual(writers, {"nightly-issue"})
        self.assertEqual(workflow("test.yml")["permissions"], {"contents": "read"})
        for step in test["go-guest"]["steps"]:
            if "cache-to" in step.get("with", {}):
                self.assertTrue(step["with"]["cache-to"].startswith(
                    "${{ github.event_name == 'push' && github.ref == 'refs/heads/main' && "))
        # Any other job with a write permission in the three workflows would need a look here.
        for name in GATES:
            for job_name, job in workflow(name)["jobs"].items():
                if "write" in str(job.get("permissions", {})):
                    self.assertIn(job_name, {"nightly-issue", "build", "release", "release-issues", "publish-update",
                                             "full-scan-issue", "comment", "scan-release-line"},
                                  f"{name}: {job_name} writes; show here that a merge queue run cannot reach it")

    def test_the_nightly_issue_names_the_verdict_the_tag_gate_reads(self):
        step = workflow("test.yml")["jobs"]["nightly-issue"]["steps"][0]
        self.assertNotIn("uses", step)
        self.assertIn("triage-verdict: ${RUN_ID} <", step["run"])  # the line release_policy.py nightly reads
        self.assertIn("A run started by hand never clears a red one", step["run"])
        self.assertIn('gh issue comment "$number"', step["run"])
        self.assertNotIn("${{", step["run"])


class ReleaseIssuesTests(unittest.TestCase):
    def test_the_issues_are_written_after_the_release_and_block_nothing(self):
        jobs = workflow("docker.yml")["jobs"]
        job = jobs["release-issues"]
        # Only when this run published the Release (a tag push: `release` runs on nothing else, so a pull request
        # and a merge queue run never reach it), and after the gate: no job waits for it.
        self.assertEqual(job["if"], "${{ !cancelled() && needs.release.result == 'success' }}")
        self.assertEqual(set(needs_of(job)), {"release", "docker-gate"})
        self.assertEqual(jobs["release"]["if"], "github.event_name == 'push' && github.ref_type == 'tag' && "
                                                "needs.changes.outputs.release == 'true'")
        for name, other in jobs.items():
            self.assertNotIn("release-issues", needs_of(other), name)
        # The one token of the workflow that writes issues, and it writes nothing else.
        self.assertEqual(job["permissions"], {"contents": "read", "issues": "write"})
        for name, other in jobs.items():
            if name != "release-issues":
                self.assertNotIn("issues", [key for key, value in other.get("permissions", {}).items()
                                            if value == "write"], name)
        checkout, comment = job["steps"]
        self.assertEqual(checkout["with"], {"fetch-depth": 0, "persist-credentials": False})  # history and tags
        self.assertEqual(comment["run"], "python3 .github/scripts/release_issue_comments.py")
        self.assertEqual(comment["env"], {"GH_TOKEN": "${{ github.token }}"})
        self.assertNotIn("continue-on-error", str(job))  # a failure is a red run
        # The script's tests run where the other script tests run.
        installer = next(step for step in workflow("test.yml")["jobs"]["installer"]["steps"]
                         if step.get("name") == "Check the installer")
        self.assertIn(".venv/bin/python ../.github/scripts/tests/test_release_issue_comments.py", installer["run"])


class PublishUpdateTests(unittest.TestCase):
    def test_a_stable_release_tells_the_update_service_after_the_gate_and_blocks_nothing(self):
        jobs = workflow("docker.yml")["jobs"]
        job = jobs["publish-update"]
        self.assertEqual(job["if"], "${{ !cancelled() && needs.release.result == 'success' && !contains(github.ref_name, '-') }}")
        self.assertEqual(set(needs_of(job)), {"release", "docker-gate"})
        for name, other in jobs.items():
            self.assertNotIn("publish-update", needs_of(other), name)
        self.assertEqual(job["permissions"], {"actions": "write"})
        step, = job["steps"]
        self.assertNotIn("${{", step["run"])
        self.assertIn("gh workflow run publish-update.yml ", step["run"])
        self.assertIn(" --ref main ", step["run"])  # the service takes a version from this file on main only


class ReleaseLineTests(unittest.TestCase):
    def test_every_workflow_that_checks_pull_requests_into_main_checks_them_into_a_release_line(self):
        # A workflow whose pull_request filter names main only reports nothing on a pull request into release/vX.Y:
        # it would merge unchecked, or wait for ever for a required check.
        checked = []
        for path in sorted((ROOT / ".github/workflows").glob("*.yml")):
            on = workflow(path.name)["on"]
            branches = (on.get("pull_request") or {}).get("branches") if isinstance(on, dict) else None
            if branches and path.name != "release-base.yml":  # it judges pull requests into a line only (below)
                self.assertEqual(branches, ["main", "release/**"], path.name)
                checked.append(path.name)
        self.assertEqual(len(checked), 13, checked)
        self.assertLessEqual(set(GATES) | {"bom-verify.yml", "helm.yml"}, set(checked))

    def test_a_merge_into_a_release_line_is_tested_built_and_scanned_and_writes_no_cache(self):
        for name in GATES:
            self.assertEqual(workflow(name)["on"]["push"]["branches"], ["main", "release/**"], name)
        # The template and export images are built from main only; a line pins their digests.
        for name in ("sandbox-templates.yml", "vm-templates.yml", "vm-export-tools.yml"):
            self.assertEqual(workflow(name)["on"]["push"]["branches"], ["main"], name)
        # A cache entry written by a line is read by that line only and counts against the 10 GB of main's.
        seen = 0
        for path in sorted((ROOT / ".github/workflows").glob("*.yml")):
            for line in path.read_text(encoding="utf-8").splitlines():
                if "cache-to:" in line and not line.lstrip().startswith("#"):
                    seen += 1
                    self.assertIn("github.ref == 'refs/heads/main' && ", line, path.name)
        self.assertEqual(seen, 5)

    def test_the_issues_of_a_red_run_name_their_branch(self):
        for name, job, title in (("test.yml", "nightly-issue", "test: the nightly run of ${{ github.ref_name }} fails"),
                                 ("security-scan.yml", "full-scan-issue",
                                  "security-scan: the full scan of ${{ github.ref_name }} fails")):
            step = workflow(name)["jobs"][job]["steps"][0]
            self.assertEqual(step["env"]["TITLE"], title)  # one open issue per branch; main's title is unchanged
            self.assertIn("\\`${GITHUB_REF_NAME}\\` failed", step["run"])
            self.assertNotIn("${{", step["run"])
            self.assertNotIn("main", step["run"].replace("maintainer", ""))

    def test_a_pull_request_into_a_line_is_refused_when_its_head_carries_commits_of_main(self):
        # The job of test-gate's `needs` (GateWiringTests) that runs release_policy.py base on every event, with the
        # full history; the script passes whatever is not a pull request into a line.
        job = workflow("test.yml")["jobs"]["base-check"]
        self.assertNotIn("if", job)
        self.assertEqual(job["steps"][0]["with"], {"fetch-depth": 0, "persist-credentials": False})
        self.assertEqual(job["steps"][1]["run"], "python3 .github/scripts/release_policy.py base")
        self.assertEqual(job["steps"][1]["env"], {"BASE_REF": "${{ github.base_ref }}",
                                                  "BASE_SHA": "${{ github.event.pull_request.base.sha }}",
                                                  "HEAD_SHA": "${{ github.event.pull_request.head.sha }}"})


    def test_a_new_line_is_judged_at_its_cut_and_the_notice_of_main_judges_nothing(self):
        jobs = workflow("test.yml")["jobs"]
        # The cut: one more step of base-check, so of test-gate, on the push that creates a release branch only.
        # A pull request never runs it, so no required check of a pull request can turn red by it.
        cut = jobs["base-check"]["steps"][2]
        self.assertEqual(len(jobs["base-check"]["steps"]), 3)
        self.assertEqual(cut["if"], "github.event_name == 'push' && github.event.created && "
                                    "startsWith(github.ref, 'refs/heads/release/')")
        self.assertEqual(cut["run"], "python3 .github/scripts/release_policy.py older")
        self.assertNotIn("continue-on-error", cut)
        # The notice: after the gate and in no `needs` (GateWiringTests), for main only, with the workflow's read
        # token, and its failure fails nothing. The script exits 0 whatever it finds (test_release_policy.py).
        notice = jobs["forward-notice"]
        self.assertEqual(notice["if"], "${{ !cancelled() && ((github.event_name == 'pull_request' && "
                                       "github.base_ref == 'main') || (github.event_name == 'push' && "
                                       "github.ref == 'refs/heads/main')) }}")
        self.assertIs(notice["continue-on-error"], True)
        self.assertEqual(needs_of(notice), ["test-gate"])
        self.assertNotIn("permissions", notice)
        self.assertEqual(notice["steps"][0]["with"], {"fetch-depth": 0, "persist-credentials": False})
        self.assertEqual([step.get("run") for step in notice["steps"][1:]],
                         ["python3 .github/scripts/release_policy.py notice"])
        for name, job in jobs.items():
            self.assertNotIn("forward-notice", needs_of(job), name)


class ReleaseBaseTests(unittest.TestCase):
    """release-base.yml: the base check under a check name of its own, started by a change of the base too."""

    def setUp(self):
        self.flow = workflow("release-base.yml")
        self.job = self.flow["jobs"]["release-base-check"]

    def test_it_starts_on_a_change_of_the_base_and_only_for_a_pull_request_into_a_line(self):
        # `edited` is the event of a base change. A run against main gives no result under this name, so the
        # required check holds a pull request moved to a line until a run against a line reports. pull_request
        # only: a read token, no secret, and no pull_request_target.
        self.assertEqual(self.flow["on"], {"pull_request": {"branches": ["release/**"],
                                                            "types": ["opened", "synchronize", "reopened", "edited"]}})
        self.assertEqual(self.flow["permissions"], {"contents": "read"})
        self.assertEqual(self.flow["concurrency"], {"group": "release-base-${{ github.event.pull_request.number }}",
                                                    "cancel-in-progress": True})

    def test_its_one_job_has_the_required_name_and_is_never_skipped(self):
        # The ruleset of the release lines names the check `release-base-check`: a renamed job would leave every
        # pull request into a line waiting. A skipped job passes a required check, so nothing may skip this one.
        self.assertEqual(list(self.flow["jobs"]), ["release-base-check"])
        self.assertEqual(self.job["name"], "release-base-check")
        for key in ("if", "needs", "permissions", "continue-on-error", "strategy"):
            self.assertNotIn(key, self.job)
        for step in self.job["steps"]:
            self.assertNotIn("if", step)
            self.assertNotIn("continue-on-error", step)

    def test_it_runs_the_check_of_test_yml_and_refuses_a_base_that_is_no_line(self):
        ours, theirs = self.job["steps"], workflow("test.yml")["jobs"]["base-check"]["steps"]
        self.assertEqual(len(ours), 2)
        self.assertEqual(ours[0], theirs[0])  # the same checkout: full history, no credentials kept
        self.assertEqual(ours[1]["env"], theirs[1]["env"])
        self.assertNotIn("${{", ours[1]["run"], "event values go through env, never into the script")
        lines = [line.strip() for line in ours[1]["run"].strip().splitlines()]
        self.assertEqual(lines[-1], theirs[1]["run"])
        # release_policy.py passes a base that is no release line; under this name that would read as judged.
        self.assertEqual(lines[:2], ['case "$BASE_REF" in', "release/*) ;;"])
        self.assertRegex(lines[2], r"^\*\) echo \"::error::.*\"; exit 1 ;;$")
        self.assertEqual(lines[3], "esac")

    def test_no_gate_workflow_starts_on_edited(self):
        # With `edited` there, a title edit would start the whole run again, or put skipped jobs over a red gate.
        for name in GATES:
            self.assertNotIn("types", workflow(name)["on"]["pull_request"], name)


class DisarmTests(unittest.TestCase):
    def setUp(self):
        self.flow = workflow("disarm.yml")
        self.steps = self.flow["jobs"]["disarm"]["steps"]

    def test_runs_on_every_new_head_with_a_minimal_token_and_no_checkout(self):
        # pull_request, not pull_request_target: GitHub restricts pull_request_target on public repositories.
        self.assertEqual(self.flow["on"], {"pull_request": {"types": ["synchronize"]}})
        self.assertEqual(self.flow["permissions"], {"pull-requests": "write"})
        self.assertEqual(list(self.flow["jobs"]), ["disarm"])
        self.assertNotIn("permissions", self.flow["jobs"]["disarm"])
        self.assertNotIn("if", self.flow["jobs"]["disarm"])  # Dependabot and forks included
        for step in self.steps:
            self.assertNotIn("uses", step, "no action, no checkout: nothing of the pull request runs here")
            self.assertNotRegex(step.get("run", ""), r"\bgit\b", "no clone or checkout in the script either")
            self.assertNotIn("${{", step.get("run", ""), "event values go through env, never into the script")

    def test_disables_auto_merge_leaves_the_queue_and_comments_once(self):
        run = self.steps[0]["run"]
        self.assertIn('gh pr merge "$NUMBER" --disable-auto', run)
        self.assertIn("dequeuePullRequest", run)
        self.assertEqual(run.count("gh pr comment"), 1)
        self.assertLess(run.index("--disable-auto"), run.index("gh pr comment"))
        self.assertIn("nothing to do", run)  # a pull request that is not armed gets no comment
        self.assertEqual(self.steps[0]["env"]["NUMBER"], "${{ github.event.pull_request.number }}")


class BomVerifyReleaseTests(unittest.TestCase):
    def test_a_release_bom_is_verified_with_release_before_the_tag(self):
        step = next(s for s in workflow("bom-verify.yml")["jobs"]["bom-verify"]["steps"]
                    if "bom_verify.py --release\n" in s.get("run", ""))
        pattern = re.search(r"grep -qE '([^']+)' deploy/platform/platform-bom\.yaml", step["run"]).group(1)
        with tempfile.TemporaryDirectory() as tmp:
            bom = Path(tmp, "bom.yaml")
            for line, dev in (("release: 0.13.0-dev", True), ('release: "0.14.0-dev"   # main', True),
                              ("release: 0.13.0-rc.2", False), ("release: 0.13.0", False),
                              ("release: 0.13.0-devx", False), ("release: 0.13.0-rc.1-dev", False),
                              ("  release: 0.13.0-dev", False)):
                bom.write_text("schemaVersion: 1\n" + line + "\n", encoding="utf-8")
                matched = subprocess.run(["grep", "-qE", pattern, str(bom)]).returncode == 0
                self.assertEqual(matched, dev, line)  # only a plain -dev release skips --release
        self.assertEqual((ROOT / "deploy/platform/platform-bom.yaml").read_text(encoding="utf-8").count("\nrelease: "), 1)
        self.assertNotIn("if", step)


def run_with_fakes(script, fakes, env, *args):
    """Run a bash script with fake commands (name -> Python source) first on PATH."""
    with tempfile.TemporaryDirectory() as bindir:
        for name, source in fakes.items():
            path = Path(bindir, name)
            path.write_text("#!/usr/bin/env python3\n" + source, encoding="utf-8")
            path.chmod(0o755)
        return subprocess.run(["bash", "-c", script, "script", *args], capture_output=True, text=True,
                              env={"PATH": bindir + ":/usr/bin:/bin", **env})


# Prints the branch names the job's `gh api` query asks for, and logs a `gh workflow run`.
FAKE_GH = """import os, sys
if sys.argv[1] == "api":
    print(os.environ["FAKE_BRANCHES"])
elif sys.argv[1:3] == ["workflow", "run"]:
    open(os.environ["FAKE_LOG"], "a").write(" ".join(sys.argv[1:]) + "\\n")
else:
    sys.exit("unexpected gh " + " ".join(sys.argv[1:]))
"""


class ReleaseLineScanTests(unittest.TestCase):
    """The daily scan of main starts the full scan of the newest release line (GitHub schedules main only)."""

    def setUp(self):
        self.flow = workflow("security-scan.yml")
        self.job = self.flow["jobs"]["scan-release-line"]

    def test_it_runs_after_the_scan_of_main_with_a_token_that_starts_runs_and_no_checkout(self):
        self.assertEqual(needs_of(self.job), ["security-gate"])
        self.assertEqual(self.job["permissions"], {"contents": "read", "actions": "write"})
        self.assertNotIn("continue-on-error", self.job)
        (step,) = self.job["steps"]
        self.assertNotIn("uses", step)
        self.assertNotIn("${{", step["run"], "event values go through env, never into the script")
        self.assertEqual(step["env"], {"GH_TOKEN": "${{ github.token }}", "GH_REPO": "${{ github.repository }}"})
        # The started run is a manual run of the line: it scans everything there, and a failure opens the issue
        # that names the line (full-scan-issue, MergeQueueTests and test_the_issues_of_a_red_run_name_their_branch).
        self.assertIn("workflow_dispatch", self.flow["on"])

    def start(self, branches):
        with tempfile.TemporaryDirectory() as tmp:
            log, summary = Path(tmp, "log"), Path(tmp, "summary")
            log.write_text("")
            result = run_with_fakes(self.job["steps"][0]["run"], {"gh": FAKE_GH},
                                    {"FAKE_BRANCHES": "\n".join(branches), "FAKE_LOG": str(log),
                                     "GH_REPO": "o/r", "GITHUB_STEP_SUMMARY": str(summary)})
            self.assertEqual(result.returncode, 0, result.stderr)
            return log.read_text().splitlines()

    def test_it_starts_the_scan_of_the_newest_line_by_version(self):
        self.assertEqual(self.start(["release/v0.9", "release/v0.14", "release/v0.15", "release/v0.15-try",
                                     "release/next"]),
                         ["workflow run security-scan.yml --ref release/v0.15"])
        self.assertEqual(self.start(["release/v0.15", "release/v1.0"]),
                         ["workflow run security-scan.yml --ref release/v1.0"])

    def test_without_a_line_it_starts_nothing(self):
        self.assertEqual(self.start([]), [])
        self.assertEqual(self.start(["release/next"]), [])


# helm: `show chart` of a .tgz or of a published version, `pull --untar`, `push` (logged). The registry is a folder
# of .tgz files named <name>-<version>.tgz; FAKE_ANSWER, when set, is the answer of every read of the registry.
# Helm's answer for a version that is not published, measured with Helm 3.21.4 and 4.3.2 (CI) against GHCR.
ABSENT = 'Error: failed to perform "FetchReference" on source: %s:%s: not found'
FAKE_HELM = """import os, sys, tarfile
args, registry = sys.argv[1:], os.environ["FAKE_REGISTRY"]
def published(ref):
    return os.path.join(registry, ref.rsplit("/", 1)[1] + "-" + args[args.index("--version") + 1] + ".tgz")
if args[:2] == ["show", "chart"]:
    path = args[2] if args[2].endswith(".tgz") else published(args[2])
    if not args[2].endswith(".tgz") and os.environ.get("FAKE_ANSWER"):
        sys.exit("Pulling ...\\n" + os.environ["FAKE_ANSWER"])
    if not os.path.exists(path):
        sys.exit(""" + repr(ABSENT) + """ % (args[2].removeprefix("oci://"), args[args.index("--version") + 1]))
    with tarfile.open(path) as tgz:
        print(next(tgz.extractfile(m).read().decode() for m in tgz if m.name.endswith("/Chart.yaml")), end="")
elif args[0] == "pull":
    with tarfile.open(published(args[1])) as tgz:
        tgz.extractall(args[args.index("--untardir") + 1])
elif args[0] == "push":
    failures = os.path.join(registry, "failures")
    if os.path.exists(failures) and (left := open(failures).read().splitlines()):
        open(failures, "w").write("\\n".join(left[1:]))
        sys.exit(left[0])
    open(os.path.join(registry, "pushed"), "a").write(" ".join(args[1:]) + "\\n")
else:
    sys.exit("unexpected helm " + " ".join(args))
"""


class ChartPublishTests(unittest.TestCase):
    """A chart version that exists is never replaced: the same content is skipped, other content fails."""

    JOBS = ("publish", "publish-k8s-chart", "publish-db-chart", "publish-platform-chart", "publish-sandbox-chart",
            "publish-gateway-chart", "publish-registry-chart")

    def test_every_publish_job_pushes_through_the_script_only(self):
        jobs = workflow("helm.yml")["jobs"]
        self.assertEqual({name for name in jobs if name.startswith("publish")}, set(self.JOBS))
        for name in self.JOBS:
            with self.subTest(job=name):
                runs = [step["run"] for step in jobs[name]["steps"] if "run" in step]
                last = runs[-1].strip().splitlines()[-1]
                self.assertRegex(last, r'^bash \.github/scripts/publish_chart\.sh "\$OCI_REPO" "/tmp/pkg/\$\w+-\$version\.tgz"$')
                for run in runs:
                    self.assertNotIn("helm push", run)
                    self.assertNotIn("exit 0", run)  # the old skip of any published version, whatever its content

    def test_the_sandbox_chart_is_not_published_without_the_digest_of_its_images(self):
        steps = workflow("helm.yml")["jobs"]["publish-sandbox-chart"]["steps"]
        for pin, code in {"pending": 1, "sha256:" + "0a" * 32: 0}.items():
            with self.subTest(pin=pin), tempfile.TemporaryDirectory() as tmp:
                Path(tmp, "chart").mkdir()
                Path(tmp, "chart/values.yaml").write_text(f"images:\n  proxy: ghcr.io/o/p:dev-0a1b2c3@{pin}\n", encoding="utf-8")
                Path(tmp, ".github/scripts").mkdir(parents=True)
                Path(tmp, ".github/scripts/publish_chart.sh").write_text("echo published\n", encoding="utf-8")
                result = run_with_fakes(f"cd '{tmp}'\n" + steps[-1]["run"], {"helm": "print('version: 0.2.7')\n"}, {
                    "GITHUB_REF_NAME": "proxcloud-sandbox-v0.2.7", "SANDBOX_CHART_NAME": "proxcloud-sandbox",
                    "SANDBOX_CHART_DIR": "chart", "OCI_REPO": "oci://ghcr.io/o/charts"})
                self.assertEqual((result.returncode, "published" in result.stdout), (code, not code), result.stderr)

    @staticmethod
    def package(folder, name, template):
        chart = Path(folder, "src", name)
        (chart / "templates").mkdir(parents=True, exist_ok=True)
        (chart / "Chart.yaml").write_text(f"apiVersion: v2\nname: {name}\nversion: 1.2.3\n", encoding="utf-8")
        (chart / "templates" / "a.yaml").write_text(template, encoding="utf-8")
        path = Path(folder, f"{name}-1.2.3.tgz")
        with tarfile.open(path, "w:gz") as tgz:
            tgz.add(chart, arcname=name)
        return path

    def publish(self, published_template, answer="", failures=()):
        with tempfile.TemporaryDirectory() as tmp:
            registry = Path(tmp, "registry")
            registry.mkdir()
            Path(registry, "failures").write_text("\n".join(failures), encoding="utf-8")
            if published_template is not None:
                self.package(registry, "demo", published_template)
            built = self.package(Path(tmp, "built"), "demo", "kind: A\n")
            result = run_with_fakes((ROOT / ".github/scripts/publish_chart.sh").read_text(encoding="utf-8"),
                                    {"helm": FAKE_HELM, "sleep": "import sys; print('slept', sys.argv[1])\n"},
                                    {"FAKE_REGISTRY": str(registry), "FAKE_ANSWER": answer},
                                    "oci://ghcr.io/o/charts", str(built))
            pushed = Path(registry, "pushed")
            return result, (pushed.read_text().split() if pushed.exists() else [])

    def test_a_new_version_is_pushed(self):
        result, pushed = self.publish(None)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(pushed[1:], ["oci://ghcr.io/o/charts"])
        # GHCR answers "denied" for a package that does not exist yet: the first version of a new chart.
        result, pushed = self.publish(None, "Error: ... response status code 403: denied: requested access to the "
                                            "resource is denied")
        self.assertEqual((result.returncode, pushed[1:]), (0, ["oci://ghcr.io/o/charts"]), result.stderr)

    def test_a_push_ghcr_does_not_tag_yet_is_tried_again(self):
        lag = 'Error: failed to perform "Tag" on destination: sha256:' + "0a" * 32 + ": not found"
        result, pushed = self.publish(None, failures=[lag, lag])
        self.assertEqual((result.returncode, pushed[1:]), (0, ["oci://ghcr.io/o/charts"]), result.stderr)
        self.assertEqual(re.findall(r"slept (\d+)", result.stdout), ["10", "20"])
        result, pushed = self.publish(None, failures=[lag] * 5)  # and not for ever
        self.assertEqual((result.returncode, pushed), (1, []))
        self.assertEqual(re.findall(r"slept (\d+)", result.stdout), ["10", "20", "40", "80"])
        for other in ("Error: ... response status code 403: denied", lag.replace("Tag", "Push")):
            with self.subTest(failure=other):
                result, pushed = self.publish(None, failures=[other])
                self.assertEqual((result.returncode, pushed), (1, []))
                self.assertNotIn("slept", result.stdout)

    def test_a_read_that_cannot_tell_pushes_nothing(self):
        # A push over a published version replaces it; so does a push after a read that failed for another reason.
        for answer in ("Error: ... response status code 502: Bad Gateway",
                       "Error: failed to perform \"FetchReference\" on source: ghcr.io/o/charts/demo:1.2.4: not found",
                       "Error: ... dial tcp: i/o timeout"):
            with self.subTest(answer=answer):
                result, pushed = self.publish(None, answer)
                self.assertEqual(result.returncode, 1)
                self.assertIn("::error::cannot tell whether chart demo 1.2.3 is published", result.stderr)
                self.assertEqual(pushed, [])

    def test_the_same_content_is_skipped(self):
        # A new archive of the same files: helm package writes the time into it, so only the files are compared.
        result, pushed = self.publish("kind: A\n")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("already published with the same content", result.stdout)
        self.assertEqual(pushed, [])

    def test_other_content_fails_and_pushes_nothing(self):
        result, pushed = self.publish("kind: B\n")
        self.assertEqual(result.returncode, 1)
        self.assertIn("::error::chart demo 1.2.3 is already published with other content", result.stderr)
        self.assertIn("< kind: B", result.stdout)  # the diff, published first
        self.assertEqual(pushed, [])


@unittest.skipUnless(shutil.which("node"), "Node.js required")
class SecuritySummaryArtifactTests(unittest.TestCase):
    """The security summary picks one report artifact per name: after "Re-run failed jobs" the run lists the failed
    attempt's artifact next to the rerun's, of the same name, and the newer one is the report."""
    SHA = "a" * 40

    def select(self, artifacts):
        steps = workflow("security-scan.yml")["jobs"]["render-comment"]["steps"]
        script = next(s for s in steps if s.get("id") == "artifacts")["with"]["script"]
        harness = (
            "const out = {}; const core = {setOutput: (k, v) => { out[k] = v; }};"
            f"const context = {{payload: {{pull_request: {{head: {{sha: '{self.SHA}'}}}}}}, repo: {{}}, runId: 1}};"
            f"const github = {{paginate: async () => {json.dumps(artifacts)}, rest: {{actions: {{}}}}}};"
            "(async () => {" + script + "})().then(() => console.log(JSON.stringify(out)),"
            " e => { console.error(e.message); process.exit(1); });")
        done = subprocess.run(["node", "-e", harness], capture_output=True, text=True, check=True)
        return json.loads(done.stdout)

    def test_a_rerun_leg_replaces_the_report_of_its_failed_attempt(self):
        name = f"security-sandbox-runtime-{self.SHA}"
        out = self.select([
            {"id": 7, "name": name, "created_at": "2026-12-10T09:03:34Z", "size_in_bytes": 1, "expired": False},
            {"id": 9, "name": name, "created_at": "2026-12-10T08:50:02Z", "size_in_bytes": 1, "expired": False},
            {"id": 5, "name": f"security-api-{self.SHA}", "created_at": "2026-12-10T08:35:13Z", "size_in_bytes": 1,
             "expired": False},
            {"id": 6, "name": "unrelated", "created_at": "2026-12-10T09:00:00Z", "size_in_bytes": 1, "expired": False},
        ])
        self.assertEqual(sorted(out["ids"].split(",")), ["5", "7"])
        self.assertEqual(out["count"], "2")


class AutoscalerImageTests(unittest.TestCase):
    """A Kubernetes minor the product has node images for, or whose release the BOM names, has a pinned autoscaler image
    in the cluster chart. The chart itself renders a guess for a missing one, because a failed render would stop ArgoCD
    in the middle of a customer's upgrade: this is the place that says no."""

    def test_every_offered_minor_has_an_autoscaler_image(self):
        images = yaml.safe_load((ROOT / "deploy/charts/proxmox-kamaji-cluster/values.yaml").read_text())["autoscaler"]["images"]
        offered = re.search(r"^K8S_VERSIONS = \((.+)\)$", (ROOT / "images/vm_publish_stage.py").read_text(), flags=re.M).group(1)
        versions = re.findall(r'"([0-9.]+)"', offered)
        versions.append(yaml.safe_load((ROOT / "deploy/platform/platform-bom.yaml").read_text())["kubernetes"]["version"])
        self.assertGreater(len(versions), 1)
        missing = {v.rsplit(".", 1)[0] for v in versions} - {k for k, ref in images.items() if "@sha256:" in ref}
        self.assertEqual(missing, set(), "autoscaler.images of the cluster chart has no image for these minors: add it with "
                                         "its node image in test/autoscaler and its job in autoscaler.yml")


if __name__ == "__main__":
    unittest.main(verbosity=2)
