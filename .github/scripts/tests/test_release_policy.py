#!/usr/bin/env python3
"""Release policy, release line, installer version floor and app release contract tests.

Uses the installer lane's existing Python/PyYAML; no publication, package installation, registry probes, Ansible
execution or cluster access. The release line checks and forward_merge.sh run git in temporary repositories.
"""
import contextlib
import copy
import importlib.util
import io
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest
from unittest import mock

import yaml


ROOT = Path(__file__).resolve().parents[3]


def load_module(name, relative_path):
    spec = importlib.util.spec_from_file_location(name, ROOT / relative_path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


policy = load_module("release_policy", ".github/scripts/release_policy.py")
jobs = load_module("installer_jobs", "installer/filter_plugins/jobs.py")


def read_yaml(relative_path):
    return yaml.safe_load((ROOT / relative_path).read_text(encoding="utf-8"))


LINE, SHA = "release/v0.14", "a" * 40
BY_HAND = ("/repos/o/r/actions/workflows/test.yml/runs?branch=release%2Fv0.14&event=workflow_dispatch"
           "&status=completed&head_sha=" + SHA + "&per_page=100")


def nightly_run(conclusion="failure", attempt=1, run_id=4711, event="workflow_dispatch",
                created="2026-12-04T19:41:00Z", branch=LINE, sha=SHA):
    return {"id": run_id, "conclusion": conclusion, "run_attempt": attempt, "created_at": created, "event": event,
            "head_branch": branch, "head_sha": sha, "html_url": "https://github.com/o/r/actions/runs/%d" % run_id}


def answers(runs=(), comments=(), total=None):
    """get(path) as the API answers: `runs` for the one query of the gate, the comments on the other paths."""
    def get(path):
        if path == BY_HAND:
            return {"total_count": len(runs) if total is None else total, "workflow_runs": list(runs)}
        assert path.startswith("/repos/o/r/issues/comments?"), path
        return list(comments)
    return get


def judge(runs=(), comments=(), total=None):
    return policy.check_nightly("o/r", answers(runs, comments, total), LINE, SHA)


def comment(body, association="MEMBER", user_type="User"):
    return {"body": body, "author_association": association, "user": {"type": user_type}}


class NightlyGateTests(unittest.TestCase):
    def test_a_green_first_attempt_at_the_tagged_commit_passes_without_reading_comments(self):
        get = mock.Mock(side_effect=answers([nightly_run("success")]))
        self.assertIsNone(policy.check_nightly("o/r", get, LINE, SHA))
        # One query: the runs started by hand on the line of the tag, at the tagged commit, on one page of 100.
        self.assertEqual([call.args[0] for call in get.call_args_list], [BY_HAND])
        self.assertEqual([policy.release_line(tag) for tag in ("v0.14.0", "v0.14.1-rc.1", "v0.14.12", "v1.2.3")],
                         [LINE, LINE, LINE, "release/v1.2"])

    def test_no_run_at_the_tagged_commit_refuses(self):
        why = judge()
        self.assertIn("no nightly run", why)
        self.assertIn("gh workflow run test.yml --ref release/v0.14", why)
        with self.assertRaises(ValueError):  # no commit read from the checkout: nothing is asked, nothing passes
            policy.check_nightly("o/r", answers([nightly_run("success", sha="")]), LINE, "")

    def test_a_run_of_main_of_another_commit_or_of_another_event_never_counts(self):
        # The query asks for the line, the event and the commit; a run the API returns anyway is not read. A green
        # run of main does not clear a tag of a line, whatever started it.
        red = nightly_run("failure")
        for branch, event, sha in (("main", "workflow_dispatch", SHA), ("main", "schedule", SHA),
                                   ("release/v0.13", "workflow_dispatch", SHA), ("v0.14.1", "workflow_dispatch", SHA),
                                   (LINE, "workflow_dispatch", "b" * 40), (LINE, "push", SHA),
                                   (LINE, "schedule", SHA), (LINE, "pull_request", SHA)):
            stray = nightly_run("success", run_id=4800, event=event, branch=branch, sha=sha)
            with self.subTest(branch=branch, event=event, sha=sha[:1]):
                self.assertIn("no nightly run", judge([stray]))
                self.assertIn("runs/4711 is failure", judge([stray, red]))

    def test_another_run_at_the_same_commit_never_clears_a_red_one(self):
        red = nightly_run("failure", run_id=4800, created="2026-12-04T01:02:03Z")
        green_later = nightly_run("success", run_id=4900, created="2026-12-04T06:00:00Z")
        why = judge([green_later, red])
        self.assertIn("runs/4800 is failure", why)
        self.assertIn("triage-verdict: 4800 ", why)
        verdict = comment("triage-verdict: 4800 mirror: the package step failed three times, no test ran")
        self.assertIsNone(judge([green_later, red], [verdict]))

    def test_every_red_run_judged_needs_its_own_verdict(self):
        older = nightly_run("failure", created="2026-12-03T19:41:07Z")
        newer = nightly_run("failure", run_id=4800, created="2026-12-04T01:02:03Z")
        first = comment("triage-verdict: 4711 test defect, fixed in #700")
        get = mock.Mock(side_effect=answers([newer, older], [first]))
        why = policy.check_nightly("o/r", get, LINE, SHA)
        self.assertIn("runs/4800 is failure", why)
        self.assertNotIn("runs/4711", why)
        # The comments are read since the oldest red run.
        self.assertEqual(get.call_args_list[1].args[0],
                         "/repos/o/r/issues/comments?since=2026-12-03T19%3A41%3A07Z&per_page=100&page=1")
        self.assertIsNone(judge([newer, older], [first, comment("triage-verdict: 4800 the same test defect")]))

    def test_more_runs_than_one_page_refuses(self):
        green = nightly_run("success")
        self.assertIn("101 completed runs", judge([green], total=101))
        self.assertIsNone(judge([green], total=1))

    def test_a_red_or_rerun_night_needs_a_verdict_that_names_it(self):
        verdict = "triage-verdict: 4711 mirror: the package step failed three times, no test ran"
        for run in (nightly_run("failure"), nightly_run("cancelled"), nightly_run("timed_out"),
                    nightly_run("success", attempt=2)):  # a rerun that turned green is not a verdict
            with self.subTest(conclusion=run["conclusion"], attempt=run["run_attempt"]):
                self.assertIn("no triage verdict names it", policy.nightly_verdict(run, []))
                self.assertIn("no triage verdict names it", judge([run]))
                self.assertIsNone(policy.nightly_verdict(run, [comment("Looked at it.\n" + verdict)]))
        run = nightly_run()
        for refused in (comment(verdict, association="CONTRIBUTOR"), comment(verdict, association="NONE"),
                        comment(verdict, user_type="Bot"),
                        comment("triage-verdict: 4712 another run"),         # names another run
                        comment("triage-verdict: 4711"),                     # no verdict after the id
                        comment("> " + verdict),                             # a quote of someone's verdict
                        comment("see `triage-verdict: 4711 x` in the issue"),  # not at the start of a line
                        comment("triage-verdict: 47110 a longer id")):
            with self.subTest(body=refused["body"], who=refused["author_association"]):
                self.assertIsNotNone(policy.nightly_verdict(run, [refused]))

    def test_comments_are_read_since_the_run_on_every_page(self):
        pages = {1: [comment("x")] * 100, 2: [comment("triage-verdict: 4711 test defect, fixed in #700")]}
        calls = []

        def get(path):
            calls.append(path)
            if "/actions/" in path:
                return answers([nightly_run()])(path)
            return pages[int(path.rsplit("page=", 1)[1])]

        self.assertIsNone(policy.check_nightly("o/r", get, LINE, SHA))
        self.assertEqual(calls[1:], ["/repos/o/r/issues/comments?since=2026-12-04T19%3A41%3A00Z&per_page=100&page=1",
                                     "/repos/o/r/issues/comments?since=2026-12-04T19%3A41%3A00Z&per_page=100&page=2"])

    def test_main_takes_the_line_from_the_tag_and_the_commit_from_the_checkout_and_fails_closed(self):
        def run(env, **patches):
            with contextlib.ExitStack() as stack:
                for name, value in patches.items():
                    stack.enter_context(mock.patch.object(policy, name, value))
                stack.enter_context(mock.patch.object(policy.sys, "argv", ["release_policy.py", "nightly"]))
                stack.enter_context(mock.patch.dict(policy.os.environ, env, clear=True))
                stack.enter_context(contextlib.redirect_stdout(io.StringIO()))
                err = stack.enter_context(contextlib.redirect_stderr(io.StringIO()))
                return policy.main(), err.getvalue()

        env = {"GITHUB_REPOSITORY": "o/r", "GITHUB_REF_NAME": "v0.14.1-rc.1", "GH_TOKEN": "t"}
        for result, code in ((None, 0), ("red", 1)):
            check = mock.Mock(return_value=result)
            self.assertEqual(run(env, check_nightly=check, head_commit=lambda: SHA)[0], code)
            self.assertEqual(check.call_args.args, ("o/r", policy.github_get, LINE, SHA))
        code, err = run(env, github_get=mock.Mock(side_effect=OSError("network")), head_commit=lambda: SHA)
        self.assertEqual(code, 1)
        self.assertIn("could not run (OSError)", err)
        # No tag, a tag that is no release tag, a branch name: no line to judge, and nothing of the name is echoed.
        for ref in ("", "main", "release/v0.14", "v0.14.1\n::notice::injected"):
            get = mock.Mock()
            code, err = run({**env, "GITHUB_REF_NAME": ref}, github_get=get, head_commit=lambda: SHA)
            self.assertEqual((code, get.called), (1, False), ref)
            self.assertNotIn("::notice::", err)


def git(root, *args):
    return subprocess.run(("git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c",
                           "commit.gpgsign=false") + args, cwd=root, check=True, capture_output=True,
                          text=True).stdout.strip()


class LineRepository(unittest.TestCase):
    """A temporary repository: v0.14.0 on main, release/v0.14 cut at it, then one commit on main (0.15.0-dev).
    `origin/*` are the local branches, as a checkout with the full history has them."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        git(self.root, "init", "--quiet", "-b", "main")
        self.commit("0.14.0")
        git(self.root, "branch", "release/v0.14")
        self.commit("0.15.0-dev")
        self.publish()

    def commit(self, release=None, name="code.txt"):
        """One commit on the current branch: the BOM at `release`, or one more line in the file `name`."""
        if release:
            bom = self.root / policy.BOM
            bom.parent.mkdir(parents=True, exist_ok=True)
            text = (ROOT / policy.BOM).read_text(encoding="utf-8")  # the real BOM with another release line
            bom.write_text(re.sub(r"(?m)^release:\s*\S+", "release: " + release, text, count=1), encoding="utf-8")
            self.portal(release.split("-")[0] + "-dev")  # the next patch with -dev, as the branch carries it
            self.floor()  # a real compiled floor: the line gate refuses the placeholder
        else:
            with open(self.root / name, "a", encoding="utf-8") as handle:
                handle.write("line\n")
        git(self.root, "add", "-A")
        git(self.root, "commit", "--quiet", "-m", release or name)
        return git(self.root, "rev-parse", "HEAD")

    def portal(self, version):
        """templateupdates.PortalVersion in the work tree, uncommitted."""
        path = self.root / policy.PORTAL_VERSION
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text('package templateupdates\n\nconst PortalVersion = "%s"\n' % version, encoding="utf-8")

    def floor(self, serial="20261215000000"):
        """A real catalogSerialFloor in the work tree: the line gate refuses a tag while the release prep left
        the placeholder."""
        path = self.root / policy.CATALOG_FLOOR
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("package templateupdates\n\nconst catalogSerialFloor = \"%s\"\n" % serial, encoding="utf-8")

    def switch(self, branch, start=None):
        git(self.root, "switch", "--quiet", *(("-c", branch, start) if start else (branch,)))

    def publish(self):
        git(self.root, "fetch", "--quiet", ".", "+refs/heads/*:refs/remotes/origin/*")

    def install_scripts(self):
        """The two scripts in the checkout, outside the commits and the branch switches of the test, as a
        checkout's own files are."""
        scripts = self.root / ".github/scripts"
        scripts.mkdir(parents=True)
        for name in ("release_policy.py", "bom_verify.py"):
            shutil.copy(ROOT / ".github/scripts" / name, scripts / name)
        with open(self.root / ".git/info/exclude", "a", encoding="utf-8") as handle:
            handle.write(".github/\n")

    def run_step(self, step, **env):
        """A workflow step as the runner runs it: its script with bash, in this checkout."""
        return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], cwd=self.root,
                              env={"PATH": os.environ["PATH"], **env}, capture_output=True, text=True)


class TagOnItsLineTests(LineRepository):
    def test_a_tag_on_its_line_that_names_the_boms_release_passes(self):
        self.switch("release/v0.14")
        self.assertIsNone(policy.check_line("v0.14.0", self.root))  # the cut: the commit is on main too
        self.commit("0.14.1-rc.1")
        self.publish()
        self.assertIsNone(policy.check_line("v0.14.1-rc.1", self.root))
        self.commit("0.14.1")
        self.publish()
        self.assertIsNone(policy.check_line("v0.14.1", self.root))

    def test_a_tag_on_a_commit_that_is_not_on_its_line_is_refused(self):
        self.commit("0.14.1")  # on main, with the BOM a v0.14.1 would need
        self.publish()
        self.assertIn("is not on origin/release/v0.14", policy.check_line("v0.14.1", self.root))
        # A branch made from the line that was never merged into it, and a commit the line's remote does not hold.
        self.switch("fix/x", "release/v0.14")
        self.commit("0.14.1")
        self.publish()
        self.assertIn("is not on origin/release/v0.14", policy.check_line("v0.14.1", self.root))
        self.switch("release/v0.14")
        self.commit("0.14.1")
        self.assertIn("is not on origin/release/v0.14", policy.check_line("v0.14.1", self.root))  # not pushed
        self.publish()
        self.assertIsNone(policy.check_line("v0.14.1", self.root))
        # The line of another minor: a v0.15.0 on release/v0.14 has no line, and main is not one.
        git(self.root, "switch", "--quiet", "main")
        self.assertIn("is not on origin/release/v0.15", policy.check_line("v0.15.0", self.root))

    def test_a_tag_whose_version_is_not_the_boms_is_refused(self):
        self.switch("release/v0.14")
        self.commit("0.14.1-rc.1")
        self.publish()
        for tag in ("v0.14.1", "v0.14.1-rc.2", "v0.14.0", "v0.14.2"):
            with self.subTest(tag=tag):
                self.assertIn("the BOM of the tagged commit is release 0.14.1-rc.1", policy.check_line(tag, self.root))
        self.commit("0.14.1-dev")
        self.publish()
        self.assertIn("is release 0.14.1-dev", policy.check_line("v0.14.1", self.root))
        with self.assertRaises(ValueError):
            policy.check_line("release/v0.14", self.root)

    def test_a_tag_whose_core_is_not_the_portal_versions_is_refused(self):
        self.switch("release/v0.15", "main")
        self.commit("0.15.2-rc.1")
        for version, ok in (("0.15.3-dev", False), ("0.15.1-dev", False), ("0.15.2-dev", True), ("v0.15.2-rc.2+lab", True),
                            ("0.15.2", True), ("0.15.20-dev", False), ("0.15.2-dev\nconst PortalVersion = \"0.15.2\"", False)):
            with self.subTest(version=version):
                self.portal(version)
                git(self.root, "commit", "--quiet", "--allow-empty", "-am", "portal " + version)
                self.publish()
                why = policy.check_line("v0.15.2-rc.1", self.root)
                if ok:
                    self.assertIsNone(why)
                else:
                    self.assertIn("and the tag v0.15.2-rc.1 needs 0.15.2", why)
        (self.root / policy.PORTAL_VERSION).unlink()
        git(self.root, "commit", "--quiet", "-am", "no portal version")
        self.publish()
        self.assertIn("has the core None", policy.check_line("v0.15.2-rc.1", self.root))
        self.assertEqual(policy.portal_core(ROOT), ROOT.joinpath(policy.PORTAL_VERSION).read_text().split('"')[1].split("-")[0])

    def test_a_tag_whose_catalog_floor_is_the_placeholder_is_refused(self):
        # The floor gate: the release prep must replace catalogSerialFloorPlaceholder with the serial of the
        # current verified v1 catalog before any tag; the fetching catalog modes refuse to start on it.
        self.switch("release/v0.14")
        self.commit("0.14.1-rc.1")
        self.publish()
        self.floor(policy._FLOOR_PLACEHOLDER)
        git(self.root, "commit", "--quiet", "-am", "placeholder floor")
        self.publish()
        why = policy.check_line("v0.14.1-rc.1", self.root)
        self.assertIn("still holds the release placeholder floor", why)
        # Through the constant, and fails closed when the file cannot be read.
        (self.root / policy.CATALOG_FLOOR).write_text(
            "package templateupdates\n\nconst catalogSerialFloorPlaceholder = \"%s\"\n\nconst catalogSerialFloor = catalogSerialFloorPlaceholder\n"
            % policy._FLOOR_PLACEHOLDER, encoding="utf-8")
        git(self.root, "commit", "--quiet", "-am", "constant placeholder")
        self.publish()
        self.assertIn("still holds the release placeholder floor", policy.check_line("v0.14.1-rc.1", self.root))
        (self.root / policy.CATALOG_FLOOR).unlink()
        git(self.root, "commit", "--quiet", "-am", "no floor")
        self.publish()
        self.assertIn("still holds the release placeholder floor", policy.check_line("v0.14.1-rc.1", self.root))
        # A real serial passes.
        self.floor()
        git(self.root, "add", "--all")
        git(self.root, "commit", "--quiet", "-m", "real floor")
        self.publish()
        self.assertIsNone(policy.check_line("v0.14.1-rc.1", self.root))
        # The gate itself is tested only on these fixtures: the real checkout
        # holds the placeholder until release prep fills it in, and asserting
        # that here would turn that one-line commit red.

    def test_main_refuses_and_fails_closed(self):
        for result, error, code in ((None, None, 0), ("not on its line", None, 1), (None, OSError("git"), 1)):
            with mock.patch.object(policy, "check_line", return_value=result, side_effect=error) as check, \
                    mock.patch.object(policy.sys, "argv", ["release_policy.py", "line"]), \
                    mock.patch.dict(policy.os.environ, {"GITHUB_REF_NAME": "v0.14.1"}, clear=True), \
                    contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(policy.main(), code)
                check.assert_called_once_with("v0.14.1")


class BaseCheckTests(LineRepository):
    def check(self, branch, base="release/v0.14"):
        return policy.check_base(base, git(self.root, "rev-parse", base), git(self.root, "rev-parse", branch),
                                 self.root)

    def test_the_five_cases_of_a_pull_request_into_a_line(self):
        self.switch("fix/from-line", "release/v0.14")
        self.commit()
        self.assertIsNone(self.check("fix/from-line"))                       # 1. a branch made from the line
        self.switch("fix/from-main", "main")
        self.commit()
        self.assertIn("commits of main", self.check("fix/from-main"))        # 2. made from main after the cut
        self.switch("fix/merged-main", "fix/from-line")
        git(self.root, "merge", "--quiet", "--no-edit", "main")
        self.assertIn("commits of main", self.check("fix/merged-main"))      # 3. from the line, main merged in
        git(self.root, "switch", "--quiet", "main")
        late = self.commit(name="late.txt")
        self.publish()
        self.switch("pick/late", "release/v0.14")
        git(self.root, "cherry-pick", "-x", late)
        self.assertIsNone(self.check("pick/late"))                           # 4. a pick, on a branch from the line
        git(self.root, "rebase", "--quiet", "--onto", "release/v0.14", "main", "fix/from-main")
        self.assertIsNone(self.check("fix/from-main"))                       # 5. case 2 after git rebase --onto

    def test_after_a_forward_merge_the_line_still_takes_its_own_branches_only(self):
        self.switch("release/v0.14")
        self.commit(name="fix.txt")
        git(self.root, "switch", "--quiet", "main")
        git(self.root, "merge", "--quiet", "--no-ff", "--no-edit", "release/v0.14")
        self.publish()
        self.switch("fix/next", "release/v0.14")
        self.commit(name="fix.txt")
        self.assertIsNone(self.check("fix/next"))
        self.switch("fix/from-main", "main")
        self.commit()
        self.assertIn("commits of main", self.check("fix/from-main"))

    def test_only_a_pull_request_into_a_line_is_judged_and_a_missing_commit_fails_closed(self):
        self.switch("feat/x", "main")
        self.commit()
        self.assertIsNone(self.check("feat/x", base="main"))
        self.assertIsNone(policy.check_base("", "", "", self.root))  # a push, a nightly run, a merge queue run
        for base, head in (("", "a" * 40), ("a" * 40, ""), ("--all", "a" * 40)):
            with self.assertRaises(ValueError):
                policy.check_base("release/v0.14", base, head, self.root)
        line = git(self.root, "rev-parse", "release/v0.14")
        self.assertIn("no merge base", policy.check_base("release/v0.14", line, "a" * 40, self.root))  # unknown head
        env = {"BASE_REF": "release/v0.14", "BASE_SHA": line, "HEAD_SHA": ""}
        for env, code in ((env, 1), ({}, 0), ({"BASE_REF": "main"}, 0)):
            with mock.patch.object(policy.sys, "argv", ["release_policy.py", "base"]), \
                    mock.patch.dict(policy.os.environ, env, clear=True), \
                    contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(policy.main(), code)


class ReleaseBaseWorkflowTests(LineRepository):
    """The step of release-base.yml, run as the workflow runs it: its script, in a checkout that holds the two
    scripts, with the base and the head in the environment."""

    def setUp(self):
        super().setUp()
        self.step = read_yaml(".github/workflows/release-base.yml")["jobs"]["release-base-check"]["steps"][1]
        self.assertEqual(sorted(self.step["env"]), ["BASE_REF", "BASE_SHA", "HEAD_SHA"])
        self.install_scripts()

    def judged(self, branch, base="release/v0.14", kept=None):
        """The step for the head `branch`; `kept` is the base commit when it is not the tip of `base`."""
        env = {"PATH": os.environ["PATH"], "BASE_REF": base, "BASE_SHA": kept or git(self.root, "rev-parse", base),
               "HEAD_SHA": git(self.root, "rev-parse", branch)}
        return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", self.step["run"]], cwd=self.root, env=env,
                              capture_output=True, text=True)

    def test_the_three_lineages_of_a_pull_request_into_a_line(self):
        self.switch("fix/from-line", "release/v0.14")
        self.commit()
        clean = self.judged("fix/from-line")                    # 1. a branch made from the line
        self.assertEqual((clean.returncode, clean.stderr), (0, ""))
        self.switch("fix/from-main", "main")
        self.commit()
        moved = self.judged("fix/from-main")                    # 2. made from main after the cut, base then changed
        self.assertEqual(moved.returncode, 1)
        self.assertIn("::error::the head holds commits of main that the release line lacks", moved.stderr)
        git(self.root, "switch", "--quiet", "main")
        late = self.commit(name="late.txt")
        self.publish()
        self.switch("pick/late", "release/v0.14")
        git(self.root, "cherry-pick", "-x", late)
        pick = self.judged("pick/late")                         # 3. a commit of main picked onto a branch of the line
        self.assertEqual((pick.returncode, pick.stderr), (0, ""))

    def test_a_pass_is_for_the_base_of_its_own_pull_request_only(self):
        # KNOWN LIMIT (docs/ci-release.md): the result is named by the head commit, not by the base. The next line,
        # cut from main, rightly passes the branch of main that release/v0.14 refuses.
        git(self.root, "branch", "release/v0.15", "main")
        self.switch("fix/from-main", "main")
        self.commit()
        self.assertEqual(self.judged("fix/from-main", base="release/v0.15").returncode, 0)
        self.assertEqual(self.judged("fix/from-main").returncode, 1)

    def test_the_answer_depends_on_main_and_on_the_base_commit_the_pull_request_keeps(self):
        # KNOWN LIMIT (docs/ci-release.md), written down so that its fix shows here: BASE_SHA is the tip of the
        # line on the day the pull request got its base. A head with newer commits of the line passes until the
        # line is merged into main, and the same base commit and the same head are refused after it.
        kept = git(self.root, "rev-parse", "release/v0.14")
        for branch in ("fix/merged", "fix/rebased"):
            self.switch(branch, "release/v0.14")
            self.commit(name=branch.replace("/", "-"))
        self.switch("release/v0.14")
        self.commit(name="line.txt")                                    # the line goes on
        self.switch("fix/merged")
        git(self.root, "merge", "--quiet", "--no-edit", "release/v0.14")
        git(self.root, "rebase", "--quiet", "release/v0.14", "fix/rebased")
        for branch in ("fix/merged", "fix/rebased"):
            self.assertEqual(self.judged(branch, kept=kept).returncode, 0, branch)
        self.switch("main")
        git(self.root, "merge", "--quiet", "--no-edit", "release/v0.14")  # the line merged into main
        self.publish()
        for branch in ("fix/merged", "fix/rebased"):
            refused = self.judged(branch, kept=kept)                    # a wrong refusal: the lineage is right
            self.assertEqual(refused.returncode, 1, branch)
            self.assertIn("::error::the head holds commits of main that the release line lacks", refused.stderr)
            self.assertEqual(self.judged(branch).returncode, 0, branch)  # the tip of the line would pass it

    def test_a_base_that_is_no_line_or_a_missing_commit_is_refused(self):
        self.switch("fix/from-main", "main")
        self.commit()
        against_main = self.judged("fix/from-main", base="main")  # release_policy.py alone passes this one
        self.assertEqual(against_main.returncode, 1)
        self.assertIn("a release line only", against_main.stdout)
        self.switch("fix/from-line", "release/v0.14")
        self.commit()
        env = {"PATH": os.environ["PATH"], "BASE_REF": "release/v0.14", "BASE_SHA": "", "HEAD_SHA": ""}
        self.assertEqual(subprocess.run(["bash", "-e", "-c", self.step["run"]], cwd=self.root, env=env,
                                        capture_output=True).returncode, 1)


class OlderLinesTests(LineRepository):
    """The rule of every tag and of the cut of a release branch: no release branch of an older minor holds a commit
    the tagged commit lacks. The notice says the same about main and never fails."""

    def fix_on_the_line(self):
        self.switch("release/v0.14")
        fix = self.commit(name="fix.txt")
        self.switch("main")
        return fix

    def cut(self, release="0.15.0-rc.1"):
        self.switch("release/v0.15", "main")
        self.commit(release)
        self.publish()

    def test_a_tag_of_the_next_minor_is_refused_while_an_older_branch_holds_what_it_lacks(self):
        self.fix_on_the_line()
        self.cut()
        why = policy.check_line("v0.15.0-rc.1", self.root)
        self.assertIn("origin/release/v0.14 holds 1 commit that v0.15.0-rc.1 lacks", why)
        self.assertIn("merge it forward first", why)
        self.switch("release/v0.14")
        self.commit(name="fix.txt")
        self.switch("release/v0.15")
        self.assertIn("holds 1 commit that", policy.check_older("v0.15.0", self.root))  # the branch is not published
        self.publish()
        self.assertIn("holds 2 commits that v0.15.0 lacks", policy.check_older("v0.15.0", self.root))
        # The same rule in the push run that creates the branch, under the branch's name.
        self.assertIn("origin/release/v0.14 holds 2 commits that release/v0.15 lacks",
                      policy.check_older("release/v0.15", self.root))

    def test_an_older_branch_that_is_an_ancestor_passes(self):
        self.fix_on_the_line()
        git(self.root, "merge", "--quiet", "--no-ff", "--no-edit", "release/v0.14")  # the forward merge
        self.cut()
        self.assertIsNone(policy.check_line("v0.15.0-rc.1", self.root))
        self.assertIsNone(policy.check_older("release/v0.15", self.root))
        # A pick of the fix is no lineage: the commit of the older branch is still not an ancestor.
        fix = self.fix_on_the_line()
        self.switch("release/v0.15")
        git(self.root, "cherry-pick", fix)
        self.publish()
        self.assertIn("holds 1 commit", policy.check_older("v0.15.0-rc.1", self.root))

    def test_a_tag_on_the_older_branch_itself_passes_whatever_the_newer_branches_hold(self):
        self.cut()
        self.commit(name="feature.txt")
        self.switch("release/v0.14")
        self.commit("0.14.1")
        self.publish()
        self.assertIsNone(policy.check_line("v0.14.1", self.root))  # its own branch, and release/v0.15 is newer
        self.switch("release/v0.13", "release/v0.14~1")
        self.commit(name="old.txt")
        self.switch("release/v0.14")
        self.publish()
        self.assertIn("origin/release/v0.13 holds 1 commit", policy.check_line("v0.14.1", self.root))

    def test_a_tag_is_not_asked_about_what_its_own_branch_got_after_it(self):
        self.switch("release/v0.14")
        tagged = self.commit("0.14.1-rc.1")
        self.commit(name="fix.txt")  # the branch moves on after the candidate
        self.publish()
        git(self.root, "checkout", "--quiet", "--detach", tagged)  # the tag's gate, run again later
        self.assertEqual(policy.lines_ahead(self.root), [("release/v0.14", 1)])
        self.assertIsNone(policy.check_line("v0.14.1-rc.1", self.root))

    def test_no_older_branch_passes_and_only_release_branches_of_origin_count(self):
        self.switch("release/v0.14")
        self.commit("0.14.1")
        self.publish()
        self.assertIsNone(policy.check_line("v0.14.1", self.root))
        self.assertIsNone(policy.check_older("release/v0.14", self.root))
        self.assertEqual(policy.lines_ahead(self.root, (0, 14)), [])
        # Not a release branch by name, and a local branch origin does not have.
        for name in ("release/v0.13.0-rc.1", "release/0.12", "fix/release/v0.11"):
            self.switch(name, "release/v0.14~1")
            self.commit(name="other.txt")
        self.publish()
        git(self.root, "branch", "release/v0.10", "fix/release/v0.11")
        self.switch("release/v0.14")
        self.assertIsNone(policy.check_line("v0.14.1", self.root))

    def test_the_check_fails_closed(self):
        for name in ("", "main", "release/v0.15.0", "v0.15", "release/v0.15\n"):
            with self.subTest(name=name), self.assertRaises(ValueError):
                policy.check_older(name, self.root)
        self.fix_on_the_line()
        shallow = self.root.parent / (self.root.name + "-shallow")
        self.addCleanup(shutil.rmtree, shallow, True)
        git(self.root.parent, "clone", "--quiet", "--depth", "1", self.root.as_uri(), str(shallow))
        with self.assertRaises(ValueError):  # a shallow checkout cannot count
            policy.check_older("v0.15.0", shallow)
        for result, error, code in ((None, None, 0), ("holds 1 commit", None, 1), (None, ValueError("x"), 1)):
            with mock.patch.object(policy, "check_older", return_value=result, side_effect=error) as check, \
                    mock.patch.object(policy.sys, "argv", ["release_policy.py", "older"]), \
                    mock.patch.dict(policy.os.environ, {"GITHUB_REF_NAME": "release/v0.15"}, clear=True), \
                    contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(policy.main(), code)
                check.assert_called_once_with("release/v0.15")

    def test_the_steps_of_test_yml_report_the_cut_red_and_the_notice_green(self):
        jobs = read_yaml(".github/workflows/test.yml")["jobs"]
        cut, say = jobs["base-check"]["steps"][2], jobs["forward-notice"]["steps"][1]
        self.install_scripts()
        self.fix_on_the_line()
        self.cut()  # release/v0.15 cut from a main that lacks the fix of release/v0.14
        red = self.run_step(cut, GITHUB_REF_NAME="release/v0.15")
        self.assertEqual(red.returncode, 1)
        self.assertIn("::error::origin/release/v0.14 holds 1 commit that release/v0.15 lacks: merge it forward first",
                      red.stderr)
        self.switch("main")
        said = self.run_step(say)
        self.assertEqual((said.returncode, said.stderr), (0, ""))
        # Oldest first: the fix of release/v0.14, and the candidate's release change of release/v0.15.
        self.assertEqual([line.split(":")[4] for line in said.stdout.splitlines()],
                         ["release/v0.14 holds 1 commit main does not", "release/v0.15 holds 1 commit main does not"])
        git(self.root, "merge", "--quiet", "--no-ff", "--no-edit", "release/v0.14")
        self.assertEqual(self.run_step(say).stdout.count("::notice::release/v0.14"), 0)
        self.switch("release/v0.15")
        git(self.root, "merge", "--quiet", "--no-edit", "main")
        self.publish()
        green = self.run_step(cut, GITHUB_REF_NAME="release/v0.15")
        self.assertEqual((green.returncode, green.stderr), (0, ""))
        self.assertEqual(self.run_step(cut, GITHUB_REF_NAME="main").returncode, 1)  # no branch to judge: closed
        # The notice exits 0 where the gate fails closed: no history to count in.
        git(self.root, "update-ref", "-d", "HEAD")
        self.assertEqual(self.run_step(say).returncode, 0)

    def notice(self, root=None):
        summary = self.root.parent / (self.root.name + "-summary.md")
        self.addCleanup(summary.unlink, True)
        summary.write_text("", encoding="utf-8")
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            code = policy.notice({"GITHUB_STEP_SUMMARY": str(summary)}, root or self.root)
        self.assertEqual(code, 0)  # a notice, never a failure
        return out.getvalue(), summary.read_text(encoding="utf-8")

    def test_the_notice_counts_what_main_lacks_and_a_squashed_forward_leaves_it(self):
        self.assertEqual(self.notice(), ("no release branch holds a commit main does not\n", ""))
        self.fix_on_the_line()
        self.switch("release/v0.14")
        self.commit(name="fix.txt")
        self.switch("main")
        self.publish()
        line = "release/v0.14 holds 2 commits main does not"
        out, summary = self.notice()
        self.assertTrue(out.startswith("::notice::" + line), out)
        self.assertTrue(summary.startswith("- " + line), summary)
        self.assertEqual(out.count("\n"), 1)
        # A squash carries the content and no lineage: the notice stays, and every tag of the next minor is refused.
        git(self.root, "merge", "--quiet", "--squash", "release/v0.14")
        git(self.root, "commit", "--quiet", "-m", "squashed")
        self.assertEqual(git(self.root, "diff", "release/v0.14", "--", "fix.txt"), "")
        self.assertEqual(policy.lines_ahead(self.root), [("release/v0.14", 2)])
        self.assertIn(line, self.notice()[0])
        # One more forward merge repairs it: equal content, the lineage recorded.
        git(self.root, "merge", "--quiet", "--no-ff", "--no-edit", "release/v0.14")
        self.assertEqual(policy.lines_ahead(self.root), [])
        self.assertEqual(git(self.root, "log", "--oneline", "main..release/v0.14"), "")
        # What cannot be counted is said as a notice too.
        out, summary = self.notice(self.root.parent / "no-such-checkout")
        self.assertEqual((out, summary), ("::notice::the release branches could not be compared with main "
                                          "(FileNotFoundError)\n", ""))
        with mock.patch.object(policy, "notice", return_value=0) as said, \
                mock.patch.object(policy.sys, "argv", ["release_policy.py", "notice"]):
            self.assertEqual(policy.main(), 0)
            said.assert_called_once_with(policy.os.environ)


BOM_FIXTURE = """release: {release}
# The pins.
components:
  api:
    version: {api}
  console:
    version: 1.0.0
pins:
  left: sha256:{left}
  right: sha256:{right}
"""
GOLDEN = "internal/platformlife/testdata/render-secrets.golden.yaml"
# `go test ./internal/platformlife -update` writes the goldens from the BOM; the second run reads them.
GO_STUB = """#!/bin/sh
echo "$*" >> "$STUB_LOG"
case "$*" in *-update*) echo "bom-release: $(awk '/^release:/{print $2; exit}' deploy/platform/platform-bom.yaml)" > %s ;; esac
""" % GOLDEN
GH_STUB = '#!/bin/sh\necho "gh $*" >> "$STUB_LOG"\n'
# The script runs the tests under .github/scripts/tests on the merged tree; the fixture's own.
PASSING_TEST = "import unittest\n\n\nclass Passing(unittest.TestCase):\n    def test_it(self):\n        pass\n"
# A rule of main that a change of the release branch breaks: each side passes alone, the merged tree does not.
WORDS_TEST = """import pathlib
import unittest


class Words(unittest.TestCase):
    def test_no_note_is_unpinned(self):
        root = pathlib.Path(__file__).resolve().parents[3]
        self.assertEqual([p.name for p in root.glob("*.txt")
                          if "unpinned" in p.read_text() and not p.with_suffix(".pin").exists()], [])
"""


class ForwardMergeTests(unittest.TestCase):
    """forward_merge.sh in a clone of a temporary origin: main at 0.15.0-dev, release/v0.14 at 0.14.1-dev with one
    fix and one moved pin. `go` and `gh` are stubs on PATH."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name)
        seed, self.root, bin_dir = self.tmp / "seed", self.tmp / "clone", self.tmp / "bin"
        bin_dir.mkdir()
        for name, text in (("go", GO_STUB), ("gh", GH_STUB)):
            (bin_dir / name).write_text(text, encoding="utf-8")
            (bin_dir / name).chmod(0o755)
        self.log = self.tmp / "stub.log"
        self.env = {**os.environ, "PATH": "%s%s%s" % (bin_dir, os.pathsep, os.environ["PATH"]),
                    "STUB_LOG": str(self.log), "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
                    "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid",
                    "GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "commit.gpgsign", "GIT_CONFIG_VALUE_0": "false"}
        git(self.tmp, "init", "--quiet", "-b", "main", str(seed))
        for name in ("assemble_changelog.py", "ci_changes.py"):  # the script checks the merged fragments
            self.write(seed, ".github/scripts/" + name, (ROOT / ".github/scripts" / name).read_text(encoding="utf-8"))
        self.write(seed, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.14.0] - 2026-12-04\n\n- old\n")
        self.write(seed, ".github/scripts/tests/test_passing.py", PASSING_TEST)
        self.write(seed, ".gitignore", "__pycache__/\n")  # as in this repository: the tests leave it behind
        self.bom(seed, "0.14.0")
        git(seed, "branch", "release/v0.14")
        self.bom(seed, "0.15.0-dev")
        git(seed, "switch", "--quiet", "release/v0.14")
        self.bom(seed, "0.14.1-dev", api="1.0.1")
        self.write(seed, "fix.txt", "fixed\n")
        git(self.tmp, "clone", "--quiet", "--bare", str(seed), str(self.tmp / "origin.git"))
        git(self.tmp, "clone", "--quiet", "--branch", "main", str(self.tmp / "origin.git"), str(self.root))
        self.seed = seed

    def write(self, root, path, text, message=None):
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        (root / path).write_text(text, encoding="utf-8")
        git(root, "add", "-A")
        git(root, "commit", "--quiet", "-m", message or path)

    def bom(self, root, release, api="1.0.0", left="1", right="1"):
        (root / GOLDEN).parent.mkdir(parents=True, exist_ok=True)
        (root / GOLDEN).write_text("bom-release: %s\n" % release, encoding="utf-8")
        self.write(root, policy.BOM, BOM_FIXTURE.format(release=release, api=api, left=left, right=right), release)

    def push(self, branch, release, **pins):
        git(self.seed, "switch", "--quiet", branch)
        self.bom(self.seed, release, **pins)
        git(self.seed, "push", "--quiet", str(self.tmp / "origin.git"), branch)

    def forward(self, *flags, number="3"):
        return subprocess.run(["bash", str(ROOT / ".github/scripts/forward_merge.sh"), "release/v0.14", number, *flags],
                              cwd=self.root, env=self.env, capture_output=True, text=True)

    def check(self, commit):
        return subprocess.run(["bash", str(ROOT / ".github/scripts/forward_merge.sh"), "release/v0.14", "--check",
                               commit], cwd=self.root, env=self.env, capture_output=True, text=True)

    def read(self, path):
        return (self.root / path).read_text(encoding="utf-8")

    def origin(self, ref):
        return git(self.tmp / "origin.git", "rev-parse", ref)

    def test_it_keeps_mains_release_value_takes_the_branch_and_records_the_lineage(self):
        main, line = self.origin("main"), self.origin("release/v0.14")
        done = self.forward()
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(git(self.root, "branch", "--show-current"), "forward/v0.14-3")
        self.assertEqual(git(self.root, "log", "-1", "--format=%P %s"),
                         "%s %s chore(release): merge release/v0.14 into main" % (main, line))
        # main's release, the pin the branch moved, the fix; the golden made again from the merged BOM.
        self.assertEqual(self.read(policy.BOM), BOM_FIXTURE.format(release="0.15.0-dev", api="1.0.1", left="1", right="1"))
        self.assertEqual(self.read(GOLDEN), "bom-release: 0.15.0-dev\n")
        self.assertEqual(self.read("fix.txt"), "fixed\n")
        self.assertEqual(self.log.read_text(encoding="utf-8").splitlines(),
                         ["test ./internal/platformlife -update", "test ./internal/platformlife"])
        self.assertEqual(git(self.root, "status", "--porcelain", "--untracked-files=no"), "")
        # Nothing left the checkout: main is where it was, no branch was pushed, no pull request opened.
        self.assertEqual((self.origin("main"), git(self.tmp / "origin.git", "branch", "--list", "forward/*")), (main, ""))
        self.assertIn("git push origin %s:refs/heads/main" % git(self.root, "rev-parse", "HEAD"), done.stdout)
        # After the landing (a fast-forward of main to the merge commit) the branch holds nothing main lacks.
        git(self.root, "push", "--quiet", "origin", "HEAD:refs/heads/main")
        git(self.root, "fetch", "--quiet", "origin")
        self.assertEqual(git(self.root, "log", "--oneline", "origin/main..origin/release/v0.14"), "")
        self.assertEqual(policy.lines_ahead(self.root), [])
        again = self.forward()  # nothing to merge: no branch, no commit
        self.assertEqual((again.returncode, again.stderr), (0, ""))
        self.assertIn("nothing to merge", again.stdout)

    def test_it_stops_on_a_pin_both_sides_moved_and_goes_on_after_a_resolution_by_hand(self):
        self.push("release/v0.14", "0.14.1-dev", api="1.0.1", left="2")
        self.push("main", "0.15.0-dev", right="2")
        main, line = self.origin("main"), self.origin("release/v0.14")
        stopped = self.forward()
        self.assertEqual(stopped.returncode, 1)
        self.assertIn("real conflict in deploy/platform/platform-bom.yaml (a pin both branches moved)", stopped.stderr)
        self.assertEqual(git(self.root, "rev-parse", "HEAD"), main)  # no commit was made
        text = self.read(policy.BOM)
        self.assertIn("<<<<<<<", text)
        self.assertEqual(text.count("release: 0.15.0-dev"), 1)  # the release line is no part of the conflict
        self.assertFalse(self.log.exists(), "no golden is made from a conflicted BOM")
        unresolved = self.forward("--continue")
        self.assertEqual(unresolved.returncode, 1)
        self.assertIn("is still unmerged", unresolved.stderr)
        merged = BOM_FIXTURE.format(release="0.14.1-dev", api="1.0.1", left="2", right="2")  # a wrong release, too
        (self.root / policy.BOM).write_text(merged, encoding="utf-8")
        git(self.root, "add", policy.BOM)
        done = self.forward("--continue")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(git(self.root, "log", "-1", "--format=%P"), "%s %s" % (main, line))
        self.assertEqual(self.read(policy.BOM), merged.replace("0.14.1-dev", "0.15.0-dev"))
        self.assertEqual(self.read(GOLDEN), "bom-release: 0.15.0-dev\n")

    def test_it_stops_on_any_other_conflict_and_on_an_entry_a_release_already_listed(self):
        git(self.seed, "switch", "--quiet", "main")
        self.write(self.seed, "fix.txt", "another fix\n")
        git(self.seed, "push", "--quiet", str(self.tmp / "origin.git"), "main")
        stopped = self.forward()
        self.assertEqual(stopped.returncode, 1)
        self.assertIn("real conflicts: resolve them by hand", stopped.stderr)
        self.assertTrue(stopped.stderr.rstrip().endswith("\nfix.txt"), stopped.stderr)
        (self.root / "fix.txt").write_text("fixed\n", encoding="utf-8")
        git(self.root, "add", "fix.txt")
        # A fix of main picked into the branch and joined there, with no forward merge in between: the branch
        # brings the released section, main still holds the fragment.
        entry = "- **A fix.** One sentence.\n"
        git(self.seed, "switch", "--quiet", "release/v0.14")
        self.write(self.seed, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.14.1] - 2026-12-06\n\n"
                   "### Fixed\n\n" + entry + "\n## [0.14.0] - 2026-12-04\n\n- old\n")
        git(self.seed, "push", "--quiet", str(self.tmp / "origin.git"), "release/v0.14")
        git(self.seed, "switch", "--quiet", "main")
        self.write(self.seed, "docs/changelog.d/fix-picked.md", "### Fixed\n\n" + entry)
        git(self.seed, "push", "--quiet", str(self.tmp / "origin.git"), "main")
        git(self.root, "merge", "--abort")
        git(self.root, "switch", "--quiet", "--detach", "origin/main")
        git(self.root, "branch", "--quiet", "-D", "forward/v0.14-3")
        (self.root / "fix.txt").write_text("another fix\n", encoding="utf-8")  # the first conflict again
        stopped = self.forward()
        (self.root / "fix.txt").write_text("fixed\n", encoding="utf-8")
        git(self.root, "add", "fix.txt")
        listed_twice = self.forward("--continue")
        self.assertEqual(listed_twice.returncode, 1)
        self.assertIn("a released section of CHANGELOG.md already holds its entry", listed_twice.stdout)
        self.assertIn("'git rm' a fragment", listed_twice.stderr)
        self.assertEqual(git(self.root, "rev-list", "--count", "HEAD"), git(self.root, "rev-list", "--count", "origin/main"))
        git(self.root, "rm", "--quiet", "docs/changelog.d/fix-picked.md")
        done = self.forward("--continue")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(len(git(self.root, "log", "-1", "--format=%P").split()), 2)

    def test_only_the_flag_pushes_the_branch_and_opens_the_draft_and_main_is_never_pushed(self):
        main = self.origin("main")
        done = self.forward("--pr")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(self.origin("forward/v0.14-3"), git(self.root, "rev-parse", "HEAD"))
        self.assertEqual(self.origin("main"), main)
        opened = [line for line in self.log.read_text(encoding="utf-8").splitlines() if line.startswith("gh ")]
        self.assertEqual(len(opened), 1, opened)
        self.assertTrue(opened[0].startswith("gh pr create --draft --base main --head forward/v0.14-3 "), opened)
        script = (ROOT / ".github/scripts/forward_merge.sh").read_text(encoding="utf-8")
        code = "\n".join(line for line in script.splitlines() if not line.lstrip().startswith("#"))
        self.assertNotRegex(code, r"--force|\s-f\b|\+refs|push[^\n]*\bmain\b(?!\")", "no force flag, no push of main")
        self.assertEqual(code.count("git push"), 2)  # the forward branch, and the landing command it only prints
        for bad in (["release/v0.14"], ["main", "3"], ["release/v0.14", "x"], ["release/v0.14", "3", "--force"],
                    ["release/v0.14", "3", "--body=notes.md"], ["release/v0.14", "3", "--pr", "--body="],
                    ["release/v0.14", "--check"], ["release/v0.14", "--check", "HEAD", "--pr"]):
            self.assertEqual(subprocess.run(["bash", str(ROOT / ".github/scripts/forward_merge.sh"), *bad],
                                            cwd=self.root, env=self.env, capture_output=True).returncode, 2, bad)

    def break_a_test_of_main(self):
        """main gets WORDS_TEST, the release branch an unpinned note: returns origin's main and release branch."""
        git(self.seed, "switch", "--quiet", "main")
        self.write(self.seed, ".github/scripts/tests/test_words.py", WORDS_TEST)
        git(self.seed, "push", "--quiet", str(self.tmp / "origin.git"), "main")
        git(self.seed, "switch", "--quiet", "release/v0.14")
        self.write(self.seed, "note.txt", "unpinned\n")
        git(self.seed, "push", "--quiet", str(self.tmp / "origin.git"), "release/v0.14")
        return self.origin("main"), self.origin("release/v0.14")

    def test_a_test_of_one_branch_that_the_other_breaks_stops_before_the_commit(self):
        main, line = self.break_a_test_of_main()
        for attempt in (self.forward, lambda: self.forward("--continue")):  # nothing resolved: the same stop
            stopped = attempt()
            self.assertEqual(stopped.returncode, 1, stopped.stderr)
            self.assertIn("test_no_note_is_unpinned", stopped.stderr)
            self.assertTrue(stopped.stderr.rstrip().endswith(
                "the tests under .github/scripts/tests fail on the merged tree: resolve it by hand, 'git add' it, "
                "then run: forward_merge.sh release/v0.14 3 --continue"), stopped.stderr)
            self.assertEqual((git(self.root, "rev-parse", "HEAD"), git(self.root, "rev-parse", "MERGE_HEAD")),
                             (main, line))  # no commit; the merge goes on
        # The tests read the work tree: a fix that is not staged would be tested and not committed.
        (self.root / "note.txt").write_text("pinned\n", encoding="utf-8")
        unstaged = self.forward("--continue")
        self.assertEqual(unstaged.returncode, 1)
        self.assertIn("changes that are not staged", unstaged.stderr)
        git(self.root, "add", "note.txt")
        done = self.forward("--continue")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(git(self.root, "log", "-1", "--format=%P"), "%s %s" % (main, line))
        self.assertEqual(git(self.root, "show", "HEAD:note.txt"), "pinned")

    def test_an_untracked_file_stops_at_the_start_and_before_the_commit(self):
        main, line = self.break_a_test_of_main()
        (self.root / "stray.txt").write_text("stray\n", encoding="utf-8")
        dirty = self.forward()
        self.assertEqual(dirty.returncode, 1)
        self.assertIn("this checkout has changes or untracked files", dirty.stderr)
        (self.root / "stray.txt").unlink()
        self.assertEqual(self.forward().returncode, 1)  # the test of main fails on the merged tree
        # The fix in a new file that is not added: the tests would pass on the work tree, the commit would lack it.
        (self.root / "note.pin").write_text("pinned\n", encoding="utf-8")
        untracked = self.forward("--continue")
        self.assertEqual(untracked.returncode, 1, untracked.stderr)
        self.assertTrue(untracked.stderr.rstrip().endswith(
            "changes that are not staged or untracked files: 'git add' them or remove them, "
            "then run: forward_merge.sh release/v0.14 3 --continue\nnote.pin"), untracked.stderr)
        self.assertEqual(git(self.root, "rev-parse", "HEAD"), main)
        git(self.root, "add", "note.pin")
        done = self.forward("--continue")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(git(self.root, "log", "-1", "--format=%P"), "%s %s" % (main, line))
        self.assertEqual(git(self.root, "show", "HEAD:note.pin"), "pinned")

    def test_the_flag_stops_before_the_commit_with_the_merged_tree_staged(self):
        main, line = self.origin("main"), self.origin("release/v0.14")
        held = self.forward("--no-commit")
        self.assertEqual(held.returncode, 0, held.stderr)
        self.assertTrue(held.stdout.rstrip().endswith(
            "stopped before the commit, the merged tree staged: change what needs a hand, 'git add' it, "
            "then run: forward_merge.sh release/v0.14 3 --continue"), held.stdout)
        self.assertEqual((git(self.root, "rev-parse", "HEAD"), git(self.root, "rev-parse", "MERGE_HEAD")), (main, line))
        # Staged as the commit would take it: main's release value, the golden made again, nothing left unstaged.
        self.assertEqual(git(self.root, "show", ":" + policy.BOM),
                         BOM_FIXTURE.format(release="0.15.0-dev", api="1.0.1", left="1", right="1").strip())
        self.assertEqual(git(self.root, "show", ":" + GOLDEN), "bom-release: 0.15.0-dev")
        self.assertEqual(git(self.root, "diff", "--name-only"), "")
        # A change by hand in a file Git merged in silence goes into the merge commit, not into a second commit.
        (self.root / "fix.txt").write_text("fixed by hand\n", encoding="utf-8")
        git(self.root, "add", "fix.txt")
        done = self.forward("--continue")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(git(self.root, "log", "-1", "--format=%P"), "%s %s" % (main, line))
        self.assertIn("+fixed by hand", git(self.root, "show", "--remerge-diff", "--format=", "HEAD"))

    def test_the_check_mode_judges_an_existing_merge_commit_and_changes_nothing(self):
        main = self.origin("main")
        done = self.forward()
        merge = git(self.root, "rev-parse", "HEAD")
        self.assertIn("forward_merge.sh release/v0.14 --check %s" % merge, done.stdout)
        passed = self.check(merge)
        self.assertEqual(passed.returncode, 0, passed.stderr)
        self.assertIn("the checks of %s pass against origin/main at %s and origin/release/v0.14 at %s"
                      % (merge, main, self.origin("release/v0.14")), passed.stdout)
        self.assertEqual((git(self.root, "rev-parse", "HEAD"), git(self.root, "status", "--porcelain", "-uno")),
                         (merge, ""))
        # A change by hand after the commit (an amend of the local merge commit) that moved main's release value.
        (self.root / policy.BOM).write_text(BOM_FIXTURE.format(release="0.14.1-dev", api="1.0.1", left="1", right="1"),
                                            encoding="utf-8")
        git(self.root, "commit", "--quiet", "--amend", "--no-edit", "--all")
        moved = self.check("HEAD")
        self.assertEqual(moved.returncode, 1)
        self.assertIn("the merge moved main's release value", moved.stderr)
        not_merge = self.check(main)
        self.assertEqual(not_merge.returncode, 1)
        self.assertIn("%s is not a merge commit" % main, not_merge.stderr)
        # The release branch moved on after the merge: the reviewer is told what the merge lacks.
        self.push("release/v0.14", "0.14.1-dev", api="1.0.2")
        late = self.check(merge)
        self.assertEqual(late.returncode, 1)
        added = git(self.root, "log", "--oneline", "-1", "origin/release/v0.14")
        self.assertIn("the merge commit lacks commits of release/v0.14:\n%s" % added, late.stderr)

    def test_the_check_mode_refuses_a_merge_whose_first_parent_is_not_on_main(self):
        # main merged into the release branch, the branch's BOM kept: landing it would move main's release value.
        into_line = git(self.root, "commit-tree", "-p", "origin/release/v0.14", "-p", "origin/main", "-m", "merge main",
                        "origin/release/v0.14^{tree}")
        # origin/main merged into the forward branch after main moved on: <m>^1..<m> would be main's new commits.
        self.assertEqual(self.forward().returncode, 0)
        git(self.seed, "switch", "--quiet", "main")
        self.write(self.seed, "later.txt", "later\n")
        git(self.seed, "push", "--quiet", str(self.tmp / "origin.git"), "main")
        git(self.root, "fetch", "--quiet", "origin")
        git(self.root, "merge", "--quiet", "--no-edit", "origin/main")
        for merge in (into_line, git(self.root, "rev-parse", "HEAD")):
            refused = self.check(merge)
            self.assertEqual(refused.returncode, 1, refused.stdout)
            self.assertIn("the first parent of %s is not on origin/main" % merge, refused.stderr)

    def wrong_way(self, line, main):
        """A merge of `main` into the release branch: first parent `line`, second `main`, the branch's tree kept."""
        return git(self.root, "commit-tree", "-p", line, "-p", main, "-m", "merge main", line + "^{tree}")

    def test_the_check_mode_requires_main_first_and_the_release_branch_second_after_a_landing(self):
        before = self.wrong_way(self.origin("release/v0.14"), self.origin("main"))  # while the branch has commits
        # The script's forward merge lands: the tip of the release branch is on main from now on.
        self.assertEqual(self.forward().returncode, 0)
        git(self.root, "push", "--quiet", "origin", "HEAD:refs/heads/main")
        git(self.root, "fetch", "--quiet", "origin")
        line, main = self.origin("release/v0.14"), self.origin("main")
        self.assertEqual(git(self.root, "merge-base", "--is-ancestor", line, main), "")
        after = self.wrong_way(line, main)  # it would land as a fast-forward of main, with the branch's release value
        self.assertEqual(git(self.root, "merge-base", "--is-ancestor", main, after), "")
        for merge in (before, after):
            refused = self.check(merge)
            self.assertEqual(refused.returncode, 1, refused.stdout)
            self.assertIn("the first parent of %s is on origin/release/v0.14: the merge goes the wrong way" % merge,
                          refused.stderr)
        # main first, but the second parent a commit of main only, not of the release branch.
        git(self.seed, "fetch", "--quiet", str(self.tmp / "origin.git"), "main")
        git(self.seed, "switch", "--quiet", "--detach", "FETCH_HEAD")
        self.write(self.seed, "main-only.txt", "main\n")
        side = git(self.seed, "rev-parse", "HEAD")
        git(self.seed, "push", "--quiet", str(self.tmp / "origin.git"), "HEAD:refs/heads/side")
        git(self.root, "fetch", "--quiet", "origin")
        second = git(self.root, "commit-tree", "-p", main, "-p", side, "-m", "merge side", main + "^{tree}")
        refused = self.check(second)
        self.assertEqual(refused.returncode, 1, refused.stdout)
        self.assertIn("the second parent of %s is not on origin/release/v0.14" % second, refused.stderr)
        # Three parents are refused, whatever their order.
        octopus = git(self.root, "commit-tree", "-p", main, "-p", line, "-p", side, "-m", "octopus", main + "^{tree}")
        self.assertIn("%s has more than two parents" % octopus, self.check(octopus).stderr)
        # The intended order still passes on the next forward merge, made after the landing.
        self.push("release/v0.14", "0.14.1-dev", api="1.0.2")
        git(self.root, "switch", "--quiet", "--detach", "origin/main")
        done = self.forward(number="4")
        self.assertEqual(done.returncode, 0, done.stderr)
        merge = git(self.root, "rev-parse", "HEAD")
        self.assertEqual(git(self.root, "log", "-1", "--format=%P", merge),
                         "%s %s" % (self.origin("main"), self.origin("release/v0.14")))
        passed = self.check(merge)
        self.assertEqual(passed.returncode, 0, passed.stderr)
        self.assertIn("against origin/main at %s and origin/release/v0.14 at %s"
                      % (self.origin("main"), self.origin("release/v0.14")), passed.stdout)
        # The same two parents the other way round are refused (the new tip of the branch is not on main yet).
        reversed_ = git(self.root, "commit-tree", "-p", self.origin("release/v0.14"), "-p", self.origin("main"),
                        "-m", "reversed", merge + "^{tree}")
        refused = self.check(reversed_)
        self.assertEqual(refused.returncode, 1, refused.stdout)
        self.assertIn("the first parent of %s is not on origin/main" % reversed_, refused.stderr)

    def test_the_check_mode_reads_the_remote_branches_not_names_that_shadow_them(self):
        line, main = self.origin("release/v0.14"), self.origin("main")
        merge = self.wrong_way(line, main)
        # A tag and a local branch whose names make the wrong way look right if `origin/...` were resolved loosely:
        # Git reads refs/tags/<name> and refs/heads/<name> before refs/remotes/<name>.
        git(self.root, "tag", "origin/main", line)
        git(self.root, "branch", "origin/release/v0.14", main)
        refused = self.check(merge)
        self.assertEqual(refused.returncode, 1, refused.stdout)
        self.assertIn("the first parent of %s is not on origin/main" % merge, refused.stderr)
        # The script's own merge still passes, judged against the remote branches.
        git(self.root, "tag", "-d", "origin/main")
        git(self.root, "branch", "-D", "origin/release/v0.14")
        self.assertEqual(self.forward().returncode, 0)
        git(self.root, "tag", "origin/main", line)
        git(self.root, "branch", "origin/release/v0.14", main)
        passed = self.check("HEAD")
        self.assertEqual(passed.returncode, 0, passed.stderr)
        self.assertIn("against origin/main at %s and origin/release/v0.14 at %s" % (main, line), passed.stdout)

    def test_it_stops_before_the_merge_while_main_has_no_commit_of_its_own_since_the_cut(self):
        cut = git(self.root, "merge-base", "origin/main", "origin/release/v0.14")
        git(self.tmp / "origin.git", "update-ref", "refs/heads/main", cut)  # main as on the day of the cut
        git(self.root, "fetch", "--quiet", "origin")
        git(self.root, "switch", "--quiet", "--detach", "origin/main")
        stopped = self.forward()
        self.assertEqual(stopped.returncode, 1)
        self.assertIn("origin/main is on origin/release/v0.14: main has no commit of its own since the cut",
                      stopped.stderr)
        self.assertEqual((git(self.root, "rev-parse", "HEAD"), git(self.root, "branch", "--list", "forward/*")),
                         (cut, ""))

    def test_a_closing_word_before_an_issue_number_in_a_message_main_would_take_stops(self):
        git(self.seed, "switch", "--quiet", "release/v0.14")
        messages = ("fix(api): one fix\n\nRefs #12", "fix: another\n\nFixes #13", "docs: the prefix #14 stays",
                    "chore: one more\n\nCloses: mutex-solutions/proxcloud#15",
                    "chore: two\n\nresolved https://github.com/o/r/issues/16", "test: what was fixed in #17")
        for number, message in enumerate(messages):
            self.write(self.seed, "note-%d.md" % number, message, message)
        git(self.seed, "push", "--quiet", str(self.tmp / "origin.git"), "release/v0.14")
        closes = ("a message main would take closes an issue when it reaches main (a closing word before the number):\n"
                  "resolved https://github.com/o/r/issues/16\nCloses: mutex-solutions/proxcloud#15\nFixes #13")
        stopped = self.forward()
        self.assertEqual(stopped.returncode, 1)
        self.assertTrue(stopped.stderr.rstrip().endswith(closes), stopped.stderr)
        self.assertNotIn("gh ", self.log.read_text(encoding="utf-8"))
        checked = self.check("HEAD")
        self.assertEqual(checked.returncode, 1)
        self.assertTrue(checked.stderr.rstrip().endswith(closes), checked.stderr)

    def test_the_pull_request_body_holds_the_notes_the_remerge_diff_and_the_files_changed_by_hand(self):
        notes = self.tmp / "notes.md"
        notes.write_text("Resolved by hand: `fix.txt`, because the fix needed a second word.\n", encoding="utf-8")
        self.forward("--no-commit")
        (self.root / "fix.txt").write_text("fixed by hand\n", encoding="utf-8")
        git(self.root, "add", "fix.txt")
        done = self.forward("--continue", "--pr", "--body=%s" % notes)
        self.assertEqual(done.returncode, 0, done.stderr)
        body = self.log.read_text(encoding="utf-8").split("gh pr create ", 1)[1]
        self.assertIn("--body Resolved by hand: `fix.txt`, because the fix needed a second word.\n\nOne merge commit",
                      body)
        self.assertIn("(the BOM's `release:` line and the goldens by rule, the rest by hand): %s, fix.txt, %s\n"
                      % (policy.BOM, GOLDEN), body)
        self.assertIn("~~~diff\ndiff --git a/%s" % policy.BOM, body)
        self.assertIn("\n+fixed by hand\n", body)
        unreadable = self.forward("--pr", "--body=%s" % (self.tmp / "missing.md"))
        self.assertEqual(unreadable.returncode, 1)
        self.assertIn("missing.md cannot be read", unreadable.stderr)

    def test_a_new_attempt_takes_the_next_free_number(self):
        self.forward()
        git(self.root, "push", "--quiet", "origin", "HEAD:refs/heads/forward/v0.14-4")  # an attempt pushed before
        git(self.root, "switch", "--quiet", "--detach", "origin/main")
        main = git(self.root, "rev-parse", "HEAD")
        taken = self.forward()
        self.assertEqual(taken.returncode, 1)
        self.assertIn("forward/v0.14-3 exists here or on origin: a new attempt takes the next free number: "
                      "forward_merge.sh release/v0.14 5", taken.stderr)
        self.assertEqual(git(self.root, "rev-parse", "HEAD"), main)
        self.assertEqual(subprocess.run(["git", "rev-parse", "--verify", "--quiet", "MERGE_HEAD"], cwd=self.root,
                                        capture_output=True).returncode, 1)
        done = self.forward(number="5")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(git(self.root, "branch", "--show-current"), "forward/v0.14-5")


class ReleasePolicyTests(unittest.TestCase):
    def test_stable_is_explicitly_latest_not_prerelease(self):
        for tag in ("v0.4.0", "v1.2.3", "v10.20.30"):
            with self.subTest(tag=tag):
                self.assertEqual(policy.release_policy(tag), {
                    "tag": tag, "version": tag[1:], "flags": ["--latest"],
                })

    def test_rc_is_explicitly_prerelease_and_never_latest(self):
        for tag in ("v0.4.0-rc.1", "v1.2.3-rc.0", "v1.2.3-rc.10"):
            with self.subTest(tag=tag):
                self.assertEqual(policy.release_policy(tag), {
                    "tag": tag, "version": tag[1:],
                    "flags": ["--prerelease", "--latest=false"],
                })

    def test_malformed_or_non_app_release_tags_fail_closed(self):
        for tag in (None, "", "0.4.0", "v0.4", "v0.4.0.1", "v01.4.0", "v0.04.0", "v0.4.00",
                    "v0.4.0-rc", "v0.4.0-rc.01", "v0.4.0-rc.-1", "v0.4.0-RC.1",
                    "v0.4.0-alpha.1", "v0.4.0+build.1", "v0.4.0-rc.1+build.1",
                    "v0.4.0\n", "v0.4.0-rc.1\r\n", "v0.4.0\nflags=--latest",
                    " v0.4.0", "v0.4.0 ", "v0.4.0;echo bad", "v0.4.0-rc.$(id)",
                    "v０.4.0", "database-cluster-v0.5.1"):
            with self.subTest(tag=tag):
                with self.assertRaises(ValueError):
                    policy.release_policy(tag)

    def test_main_reads_environment_and_emits_only_validated_outputs(self):
        output = io.StringIO()
        with mock.patch.dict(policy.os.environ, {"GITHUB_REF_NAME": "v0.4.0-rc.1"}, clear=True):
            with contextlib.redirect_stdout(output):
                self.assertEqual(policy.main(), 0)
        self.assertEqual(output.getvalue(),
                         "tag=v0.4.0-rc.1\nversion=0.4.0-rc.1\nflags=--prerelease --latest=false\n")

    def test_invalid_environment_emits_no_step_outputs_or_untrusted_tag(self):
        for tag in ("", "v0.4.0\n::notice::injected", "v0.4.0-rc.01"):
            with self.subTest(tag=tag):
                output, errors = io.StringIO(), io.StringIO()
                with mock.patch.dict(policy.os.environ, {"GITHUB_REF_NAME": tag}, clear=True):
                    with contextlib.redirect_stdout(output), contextlib.redirect_stderr(errors):
                        self.assertEqual(policy.main(), 1)
                self.assertEqual(output.getvalue(), "")
                self.assertIn("::error::app release tag must be", errors.getvalue())
                self.assertNotIn("::notice::", errors.getvalue())


class InstallerReleaseFloorTests(unittest.TestCase):
    def setUp(self):
        self.config = read_yaml("installer/playbooks/group_vars/all/defaults.yml")["pc_defaults"]
        self.config["images"]["build"] = False

    def test_valid_semver_uses_broker_free_base_floor_not_stable_precedence(self):
        # Any valid prerelease of the broker-free base is eligible, not only RCs.
        # This syntax check is deliberately not proof the named artifact exists.
        for release in ("v0.4.0-rc.1", "0.4.0-rc.10", "v0.4.0", "0.4.1", "v1.0.0",
                        "v0.4.0-alpha", "v0.4.0-alpha.0", "v0.4.0-0", "v0.4.0-01a",
                        "v0.4.0+build.01", "v0.4.0-rc.1+build.001"):
            with self.subTest(release=release):
                self.assertEqual(jobs.jobs_config_problem(self.config, release), "")

    def test_old_broker_releases_and_malformed_semver_are_refused(self):
        for release in ("v0.3.29", "v0.3.999-rc.1+build.1", "", "dev-abcdef0", "v0.4", "v0.4.0.1",
                        "v00.4.0", "v0.04.0", "v0.4.00", "v0.4.0-rc.01", "v0.4.0-00",
                        "v0.4.0-alpha.01", "v0.4.0-rc..1", "v0.4.0-", "v0.4.0+",
                        "v0.4.0+build..1", "v0.4.0+build_1", "v0.4.0++build", "v0.4.0-rc.1+build/1",
                        "v0.4.0\n", "v0.4.0-rc.1\r\n", "v0.4.0\nother=value", " v0.4.0", "v0.4.0 ", "v０.4.0"):
            with self.subTest(release=release):
                self.assertIn("published broker-free release", jobs.jobs_config_problem(self.config, release))

    def test_source_builds_remain_possible_before_publication(self):
        self.config["images"]["build"] = True
        self.assertEqual(jobs.jobs_config_problem(self.config, "unpublished-checkout"), "")

    def test_rc_does_not_bypass_existing_worker_duration_and_database_guards(self):
        cases = [
            ("jobs", "worker_concurrency", 0), ("jobs", "worker_concurrency", 17),
            ("jobs", "worker_concurrency", True), ("jobs", "poll_interval", "99ms"),
            ("jobs", "poll_interval", "61s"), ("jobs", "lease_duration", "9s"),
            ("jobs", "lease_duration", "11m"), ("jobs", "scheduler_enabled", "false"),
            ("jobs", "maintenance_enabled", "false"), ("jobs", "debug_triggers", "true"), ("database", "instances", 0),
            ("database", "status_read_replica", True), ("images", "build", "false"),
        ]
        for section, key, value in cases:
            with self.subTest(section=section, key=key, value=value):
                config = copy.deepcopy(self.config)
                config[section][key] = value
                self.assertIn(section + "." + key, jobs.jobs_config_problem(config, "v0.4.0-rc.1"))


class ReleaseContractTests(unittest.TestCase):
    def test_chart_images_and_installer_pin_exact_same_stable_release(self):
        chart = read_yaml("deploy/charts/proxcloud/Chart.yaml")
        versions = read_yaml("installer/playbooks/group_vars/all/versions.yml")["pc_versions"]
        self.assertEqual(chart["version"], "0.17.1")
        self.assertEqual(chart["appVersion"], "v0.17.1")
        self.assertEqual(versions["proxcloud"], chart["appVersion"])
        pinned = policy.release_policy(versions["proxcloud"])
        self.assertEqual(pinned["version"], chart["version"])
        # The pinned app release is stable: published as latest, never a prerelease.
        self.assertEqual(pinned["flags"], ["--latest"])
        # The Docker Compose install (deploy/compose) defaults to the same release, in one place.
        compose_script = (ROOT / "deploy/compose/proxcloud-up.sh").read_text(encoding="utf-8")
        self.assertEqual(re.findall(r'(?m)^DEFAULT_VERSION="([^"]*)"$', compose_script), [chart["appVersion"]])
        compose_file = (ROOT / "deploy/compose/compose.yaml").read_text(encoding="utf-8")
        self.assertEqual(set(re.findall(r"proxcloud-(?:api|web|admin):(\S+)", compose_file)),
                         {"${PROXCLOUD_VERSION:?run", "${PROXCLOUD_VERSION}"})
        defaults = read_yaml("installer/playbooks/group_vars/all/defaults.yml")["pc_defaults"]
        self.assertIs(defaults["images"]["build"], True)
        self.assertIs(defaults["jobs"]["scheduler_enabled"], False)
        self.assertIs(defaults["jobs"]["debug_triggers"], False)

    def test_managed_chart_versions_stay_independent(self):
        self.assertEqual(read_yaml("deploy/charts/database-cluster/Chart.yaml")["version"], "0.6.4")
        self.assertEqual(read_yaml("deploy/charts/proxmox-kamaji-cluster/Chart.yaml")["version"], "0.3.1")
        self.assertEqual(read_yaml("deploy/charts/proxcloud-sandbox/Chart.yaml")["version"], "0.2.7")
        self.assertEqual(read_yaml("deploy/charts/proxcloud-services-gateway/Chart.yaml")["version"], "0.3.3")
        self.assertEqual(read_yaml("deploy/charts/proxcloud-registry/Chart.yaml")["version"], "0.1.0")

    def test_charts_readme_names_the_source_versions(self):
        # deploy/charts/README.md's "current source versions" sentence is the operator's reading of Chart.yaml.
        readme = re.sub(r"\s+", " ", (ROOT / "deploy/charts/README.md").read_text(encoding="utf-8"))
        sentence = readme[readme.index("The current source versions are"):][:200]
        for name, chart in [("database", "database-cluster"), ("Kubernetes", "proxmox-kamaji-cluster"),
                            ("platform", "proxcloud-platform"), ("sandbox", "proxcloud-sandbox"),
                            ("services gateway", "proxcloud-services-gateway"), ("registry", "proxcloud-registry")]:
            version = read_yaml(f"deploy/charts/{chart}/Chart.yaml")["version"]
            self.assertIn(f"{name} `{version}`", sentence)

    def test_chart_goldens_render_with_the_helm_that_made_them(self):
        # The goldens compare helm template output byte for byte; an unpinned setup-helm takes the latest Helm.
        golden_test = (ROOT / "internal/cloud/kamaji/chart_golden_test.go").read_text(encoding="utf-8")
        made_with = re.findall(r'(?m)^const goldenHelm = "(v[0-9.]+)"', golden_test)
        steps = read_yaml(".github/workflows/test.yml")["jobs"]["go-test"]["steps"]
        helm = next(step for step in steps if step.get("uses", "").startswith("azure/setup-helm@"))
        self.assertEqual(made_with, [helm.get("with", {}).get("version")])

    def test_image_and_app_chart_publication_validate_before_effects(self):
        build = read_yaml(".github/workflows/docker.yml")["jobs"]["build"]["steps"]
        compute = next(step for step in build if step.get("id") == "meta")
        push = next(step for step in build if step.get("name") == "Build")
        self.assertLess(build.index(compute), build.index(push))
        self.assertIn('if [ "$GITHUB_REF_TYPE" = "tag" ]; then', compute["run"])
        self.assertIn('python3 .github/scripts/release_policy.py >> "$GITHUB_OUTPUT"', compute["run"])
        self.assertNotIn("${{ github.ref_name }}", compute["run"])
        publish = read_yaml(".github/workflows/helm.yml")["jobs"]["publish"]["steps"]
        validate = next(step for step in publish if step.get("id") == "policy")
        login = next(step for step in publish if step.get("name") == "ghcr login")
        package = next(step for step in publish if step.get("name") == "Package + publish chart at the tag version")
        self.assertLess(publish.index(validate), publish.index(login))
        self.assertLess(publish.index(validate), publish.index(package))
        self.assertEqual(validate["env"]["GITHUB_REF_NAME"], "${{ github.ref_name }}")
        self.assertEqual(validate["run"], 'python3 .github/scripts/release_policy.py >> "$GITHUB_OUTPUT"')
        self.assertEqual(package["env"]["RELEASE_TAG"], "${{ steps.policy.outputs.tag }}")
        self.assertEqual(package["env"]["RELEASE_VERSION"], "${{ steps.policy.outputs.version }}")
        self.assertIn('--app-version "$RELEASE_TAG"', package["run"])
        self.assertNotIn("${{", package["run"])

    def test_images_are_fresh_and_scanned_before_the_push(self):
        # A cached `RUN apk upgrade` layer shipped fixed OpenSSL CVEs in v0.13.0-rc.1 that security-scan.yml, built
        # without the cache, never saw: the final stage is never cached, and what is pushed passed the same gate.
        ci_changes = load_module("ci_changes", ".github/scripts/ci_changes.py")
        build = read_yaml(".github/workflows/docker.yml")["jobs"]["build"]
        steps, names = build["steps"], [step.get("name") for step in build["steps"]]
        image = steps[names.index("Build")]["with"]
        self.assertEqual((image["pull"], image["no-cache-filters"], image["load"]), (True, "runtime", True))
        self.assertNotIn("push", image)
        published = {dockerfile for dockerfile, _, _, name in ci_changes.IMAGES.values() if name}
        self.assertEqual(len(published), 4)  # web/Dockerfile builds both consoles
        for dockerfile in published:
            froms = re.findall(r"^FROM (.+)$", (ROOT / dockerfile).read_text(encoding="utf-8"), re.MULTILINE)
            self.assertTrue(froms[-1].endswith(" AS runtime"), dockerfile)
        # The Trivy release and the commands of security-scan.yml, the scanned image ID, then login and push.
        scan_workflow = read_yaml(".github/workflows/security-scan.yml")
        trivy = lambda env: {k: v for k, v in env.items() if k.startswith("TRIVY_")}
        self.assertEqual(len(trivy(build["env"])), 4)
        self.assertEqual(trivy(build["env"]), trivy(scan_workflow["env"]))
        reference = {step.get("name"): step.get("run") for step in scan_workflow["jobs"]["scan"]["steps"]}
        for name in ("Download and verify official Trivy release before extracting binary",
                     "Download fresh vulnerability database"):
            self.assertEqual(steps[names.index(name)]["run"], reference[name])
        scan = "Scan actual local image including unfixed vulnerabilities"
        self.assertEqual(steps[names.index(scan)]["run"].replace('"$LOCAL_IMAGE"', '"security-scan:${SOURCE_SHA}"'),
                         reference[scan])
        gate = "Fail closed on malformed reports, stale DB, EOL, or fixable HIGH/CRITICAL"
        self.assertIn('--expected-image-id "$(<result/image-id.txt)" result/scan.json', steps[names.index(gate)]["run"])
        self.assertNotIn("if", steps[names.index(gate)])
        login, push = names.index("Log in to ghcr.io"), names.index("Push the scanned image")
        self.assertLess(names.index("Build"), names.index(scan))
        self.assertLess(names.index(scan), names.index(gate))
        self.assertLess(names.index(gate), login)
        self.assertLess(login, push)
        self.assertEqual(steps[push]["run"], 'docker push "$LOCAL_IMAGE"')

    def test_only_the_api_image_is_stamped_and_checked_before_the_push(self):
        steps = read_yaml(".github/workflows/docker.yml")["jobs"]["build"]["steps"]
        names = [step.get("name") for step in steps]
        # The consoles' bundles are public files: a version in them would reach people who are not signed in.
        self.assertEqual(steps[names.index("Build")]["with"]["build-args"],
                         "${{ matrix.image == 'proxcloud-api' && format('REVISION={0}', github.ref_type == 'tag' && "
                         "github.ref_name || github.sha) || matrix.build-args }}")
        self.assertNotIn("REVISION", (ROOT / "web/Dockerfile").read_text(encoding="utf-8"))
        check = names.index("The API knows the version it was built as")
        self.assertEqual(steps[check]["if"], "matrix.image == 'proxcloud-api'")
        self.assertLess(names.index("Record the built image"), check)  # it sets LOCAL_IMAGE
        self.assertLess(check, names.index("Push the scanned image"))
        # The check itself, with a docker that answers `got`.
        for ref_type, ref, got, ok in (("tag", "v0.17.0", "0.17.0", True), ("tag", "v0.17.0-rc.1", "0.17.0-rc.1", True),
                                       ("tag", "v0.17.0", "0.17.0-dev", False), ("tag", "v0.17.0", "", False),
                                       ("branch", "main", "0.17.0-dev+abcdef0", True),
                                       ("branch", "main", "0.17.0-dev", False), ("branch", "main", "0.17.0", False)):
            with self.subTest(ref=ref, got=got):
                run = subprocess.run(["bash", "-c", "docker() { echo '%s'; }\n%s" % (got, steps[check]["run"])],
                                     capture_output=True, text=True,
                                     env={"PATH": os.environ["PATH"], "LOCAL_IMAGE": "x", "GITHUB_REF_TYPE": ref_type,
                                          "GITHUB_REF_NAME": ref, "GITHUB_SHA": "abcdef0123456789"})
                self.assertEqual(run.returncode == 0, ok, run.stdout + run.stderr)

    def test_only_a_release_of_the_api_carries_the_update_check_key(self):
        # What the two steps do: test_update_check_key.py.
        steps = read_yaml(".github/workflows/docker.yml")["jobs"]["build"]["steps"]
        names = [step.get("name") for step in steps]
        derive, build = names.index("Derive the update check key of this release"), names.index("Build")
        check = names.index("Check the update check key of the built image")
        self.assertEqual((steps[derive]["id"], steps[derive]["if"]),
                         ("update-check-key", "matrix.image == 'proxcloud-api' && github.ref_type == 'tag'"))
        self.assertEqual(steps[build]["with"]["secret-files"], "${{ steps.update-check-key.outputs.secret }}")
        self.assertNotIn("secrets", steps[build]["with"])
        self.assertEqual(steps[check]["if"], "matrix.image == 'proxcloud-api'")
        self.assertLess(derive, build)
        self.assertLess(names.index("Record the built image"), check)  # it sets LOCAL_IMAGE
        self.assertLess(check, names.index("Push the scanned image"))

    def test_our_own_runs_never_count_as_installations(self):
        """The API image of a tag has the key of the update check, and its first start asks (docs/update-check.md): whatever
        a workflow starts has no network or has the check off, on the command line itself. A variable of the job or the
        step does not reach the API: Docker and Helm do not hand it on, and proxcloud-up.sh drops UPDATE_CHECK. The one
        exception starts other images."""
        shell = r"\bDO_NOT_TRACK=1 (\w+=\S+ |bash )*"  # the one variable that passes through Compose and the script
        starts = {  # a command that starts something: what must be on its line
            r"\bdocker (container )?(run|create)\b":
                r" --network[ =]none\b| (-e|--env)[ =]\"?(PROXCLOUD_UPDATE_CHECK=off|DO_NOT_TRACK=1)\b",
            r"\bhelm (install|upgrade)\b": r" --set(-string)?[ =]\"?(\S+,)?api\.updateCheck=off\b",
            r"\bdocker[ -]compose\b.*\b(up|run|create)\b": shell + r"docker[ -]compose\b",
            r"\bproxcloud-up\.sh( install\b| upgrade\b| -|\s*$)": shell + r"\S*proxcloud-up\.sh\b",
        }
        others = {'docker run --rm "$image" cat /etc/proxcloud-lb-test-image'}

        def counted(workflow):
            found = []
            for job in workflow["jobs"].values():
                images = [service["image"] for service in job.get("services", {}).values()] + [str(job.get("container", ""))]
                found += [image for image in images if "proxcloud-api" in image]
                for step in job.get("steps", []):
                    script = re.sub(r"\\\n\s*", " ", step.get("run", ""))
                    for command in re.split(r"\n|&&|\|\||;", re.sub(r"(?m)(^|\s)#.*$", "", script)):
                        if any(re.search(start, command) and not re.search(off, command) for start, off in starts.items()):
                            found.append(command.strip())
            return [command for command in found if command not in others]

        def scan(directory):
            files = sorted(path for path in directory.iterdir() if path.suffix in (".yml", ".yaml"))
            return {path.name: found for path in files if (found := counted(yaml.safe_load(path.read_text())))}
        self.assertEqual(scan(ROOT / ".github/workflows"), {})

        def step(run, **env):
            return {"jobs": {"a": {"env": env, "steps": [{"run": run, "env": env}]}}}
        for run, off in (
                ('docker run --rm "$LOCAL_IMAGE"', 'docker run --rm --network none "$LOCAL_IMAGE"'),
                ("docker run -d \\\n  -p 8080:8080 \\\n  ghcr.io/mutex-solutions/proxcloud-api:v1.2.3",
                 "docker run -d \\\n  -e PROXCLOUD_UPDATE_CHECK=off \\\n  ghcr.io/mutex-solutions/proxcloud-api:v1.2.3"),
                ("docker create x", "docker create --env=DO_NOT_TRACK=1 x"),
                ("docker compose -p x up -d", "DO_NOT_TRACK=1 docker compose -p x up -d"),
                ("helm upgrade --install proxcloud deploy/charts/proxcloud",
                 "helm upgrade --install proxcloud deploy/charts/proxcloud --set-string api.updateCheck=off"),
                ("cd deploy/compose && ./proxcloud-up.sh", "cd deploy/compose && DO_NOT_TRACK=1 ./proxcloud-up.sh"),
                ("./proxcloud-up.sh install --tls internal", "DO_NOT_TRACK=1 bash proxcloud-up.sh install --tls internal"),
                # What the command does not hand on to the API.
                ("PROXCLOUD_UPDATE_CHECK=off docker run x", "docker run --network=none x"),
                ("UPDATE_CHECK=off ./proxcloud-up.sh install", "DO_NOT_TRACK=1 UPDATE_CHECK=on ./proxcloud-up.sh install"),
                ("docker run --network none x; docker run x # --network none", "docker run --network none x # docker run x")):
            self.assertEqual(len(counted(step(run))), 1, run)
            self.assertEqual(len(counted(step(run, PROXCLOUD_UPDATE_CHECK="off", UPDATE_CHECK="off", DO_NOT_TRACK="1"))), 1, run)
            self.assertEqual(counted(step(off)), [], off)
        self.assertEqual(counted({"jobs": {"a": {"services": {"api": {"image": "ghcr.io/mutex-solutions/proxcloud-api:v1.2.3"}}}}}),
                         ["ghcr.io/mutex-solutions/proxcloud-api:v1.2.3"])
        with tempfile.TemporaryDirectory() as directory:
            (Path(directory) / "a.yaml").write_text(yaml.safe_dump(step("docker run x")))
            self.assertEqual(scan(Path(directory)), {"a.yaml": ["docker run x"]})
        # The one script that starts the API: DRILL_API_BIN may name the binary of a release, and Compose turns the check on.
        api = read_yaml("test/sso-drill/compose.yaml")["services"]["api"]
        self.assertEqual(api["environment"]["PROXCLOUD_UPDATE_CHECK"], "off")

    def test_images_and_release_wait_for_the_bom_gate(self):
        jobs = read_yaml(".github/workflows/docker.yml")["jobs"]
        gate = jobs["bom-verify"]
        self.assertNotIn("if", gate)  # a skipped job would skip the build that needs it
        # Read-only: the reads beyond contents are the nightly gate's (runs, issue and pull request comments).
        self.assertEqual(gate["permissions"], {"contents": "read", "actions": "read", "issues": "read",
                                               "pull-requests": "read"})
        step = next(s for s in gate["steps"] if s.get("run") == "python3 .github/scripts/bom_verify.py --release")
        self.assertEqual(step["if"], "github.ref_type == 'tag'")
        # The BOMs of earlier releases, which the images embed for the platforms those releases installed.
        previous = next(s for s in gate["steps"] if "deploy/platform/previous/*.yaml" in s.get("run", ""))
        self.assertEqual(previous["if"], "github.ref_type == 'tag'")
        self.assertIn('bom_verify.py --release --bom "$bom"', previous["run"])
        self.assertIn("bom-verify", jobs["build"]["needs"])
        self.assertEqual(jobs["release"]["needs"], ["changes", "build"])
        self.assertNotIn("secrets.", str(gate))
        # helm.yml is a separate workflow: its app chart publication runs the same gate before it logs in or pushes.
        publish = read_yaml(".github/workflows/helm.yml")["jobs"]["publish"]["steps"]
        chart_gate = next(s for s in publish if s.get("run") == "python3 .github/scripts/bom_verify.py --release")
        self.assertNotIn("if", chart_gate)
        for name in ("ghcr login", "Package + publish chart at the tag version"):
            later = next(s for s in publish if s.get("name") == name)
            self.assertLess(publish.index(chart_gate), publish.index(later))
        self.assertIn("bash .github/scripts/publish_chart.sh", later["run"])  # the push (test_ci_gates.py)

    def test_a_tag_waits_for_a_green_or_triaged_nightly(self):
        # docker.yml's bom-verify job (which every image build and the Release wait for) and helm.yml's chart
        # publication refuse a tag while the newest nightly run is red without a triage verdict.
        nightly = "python3 .github/scripts/release_policy.py nightly"
        gate = read_yaml(".github/workflows/docker.yml")["jobs"]["bom-verify"]["steps"]
        step = next(s for s in gate if s.get("run") == nightly)
        self.assertEqual(step["if"], "github.ref_type == 'tag'")
        self.assertEqual(step["env"], {"GH_TOKEN": "${{ github.token }}"})
        publish = read_yaml(".github/workflows/helm.yml")["jobs"]
        steps = publish["publish"]["steps"]
        chart_step = next(s for s in steps if s.get("run") == nightly)
        self.assertNotIn("if", chart_step)
        self.assertLess(steps.index(chart_step), steps.index(next(s for s in steps if s.get("name") == "ghcr login")))
        for name in ("actions", "issues", "pull-requests"):
            self.assertEqual(publish["publish"]["permissions"][name], "read")

    def test_a_tag_is_judged_on_its_release_line_before_any_build(self):
        # The same two jobs first ask whether the tagged commit is on release/vX.Y and the BOM names the tag's
        # version: with the full history (origin's branches), before a registry is asked and before any login.
        line = "python3 .github/scripts/release_policy.py line"
        gate = read_yaml(".github/workflows/docker.yml")["jobs"]["bom-verify"]["steps"]
        step = next(s for s in gate if s.get("run") == line)
        self.assertEqual(step["if"], "github.ref_type == 'tag'")
        publish = read_yaml(".github/workflows/helm.yml")["jobs"]["publish"]["steps"]
        chart_step = next(s for s in publish if s.get("run") == line)
        self.assertNotIn("if", chart_step)
        for steps, mine in ((gate, step), (publish, chart_step)):
            self.assertEqual(steps[0]["uses"].split("@")[0], "actions/checkout")
            self.assertEqual(steps[0]["with"]["fetch-depth"], 0)
            for later in steps:
                if "bom_verify.py --release" in later.get("run", "") or "login" in str(later):
                    self.assertLess(steps.index(mine), steps.index(later))

    def test_release_job_uses_validated_environment_and_array_flags(self):
        workflow = read_yaml(".github/workflows/docker.yml")
        steps = workflow["jobs"]["release"]["steps"]
        validate = next(step for step in steps if step.get("id") == "policy")
        self.assertEqual(validate["env"]["GITHUB_REF_NAME"], "${{ github.ref_name }}")
        self.assertEqual(validate["run"], 'python3 .github/scripts/release_policy.py >> "$GITHUB_OUTPUT"')
        notes = next(step for step in steps if step.get("name") == "Assemble release notes")
        create = next(step for step in steps if step.get("name") == "Create GitHub Release")
        # docs/releases/v<version>.md is the body when the tag has it (refused when empty
        # or too long); the CHANGELOG.md section is the fallback.
        self.assertIn('notes="docs/releases/v${version}.md"', notes["run"])
        self.assertIn('-gt 120000', notes["run"])
        self.assertLess(notes["run"].index('cp "$notes" /tmp/notes.md'), notes["run"].index("CHANGELOG.md > /tmp/notes.md"))
        self.assertIn("--notes-file /tmp/notes.md", create["run"])
        self.assertIn("--generate-notes", create["run"])
        self.assertLess(steps.index(validate), steps.index(notes))
        self.assertLess(steps.index(validate), steps.index(create))
        self.assertEqual(notes["env"]["RELEASE_VERSION"], "${{ steps.policy.outputs.version }}")
        self.assertEqual(create["env"]["RELEASE_TAG"], "${{ steps.policy.outputs.tag }}")
        self.assertEqual(create["env"]["RELEASE_FLAGS"], "${{ steps.policy.outputs.flags }}")
        for step in (validate, notes, create):
            self.assertNotIn("${{", step["run"])
        self.assertIn('read -r -a release_flags <<< "$RELEASE_FLAGS"', create["run"])
        self.assertIn('"${release_flags[@]}"', create["run"])
        self.assertIn('--verify-tag', create["run"])
        self.assertNotIn("eval ", create["run"])
        test_steps = read_yaml(".github/workflows/test.yml")["jobs"]["installer"]["steps"]
        installer = next(step for step in test_steps if step.get("name") == "Check the installer")
        self.assertIn(".venv/bin/python ../.github/scripts/tests/test_release_policy.py", installer["run"])
        self.assertIn(".venv/bin/python ../.github/scripts/tests/test_release_notes.py", installer["run"])


if __name__ == "__main__":
    unittest.main(verbosity=2)
