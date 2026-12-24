#!/usr/bin/env python3
"""The Go jobs of test.yml: the shards of go-guest cover every real-guest test once, and go_test_report.py
fails where a shard would otherwise turn green with nothing tested.

Uses the installer lane's Python/PyYAML; no network, no Go, no Docker.
"""
import importlib.util
import io
import json
from pathlib import Path
import re
import unittest

import yaml

ROOT = Path(__file__).resolve().parents[3]
spec = importlib.util.spec_from_file_location("go_test_report", ROOT / ".github/scripts/go_test_report.py")
report = importlib.util.module_from_spec(spec)
spec.loader.exec_module(report)

WORKFLOW = yaml.safe_load((ROOT / ".github/workflows/test.yml").read_text(encoding="utf-8"))
SHARDS = WORKFLOW["jobs"]["go-guest"]["strategy"]["matrix"]["include"]


def guest_files():
    """Every Go file whose build constraint names the tag `guest`."""
    found = []
    for path in sorted(ROOT.glob("**/*.go")):
        if "node_modules" in path.relative_to(ROOT).parts:
            continue
        build = re.search(r"(?m)^//go:build (.+)$", path.read_text(encoding="utf-8", errors="replace"))
        if build and re.search(r"\bguest\b", build.group(1)):
            found.append(path)
    return found


def tests_in(path):
    # Fuzz tests and examples too: go test runs them by the same -run pattern, so one not named TestLB runs nowhere.
    return re.findall(r"(?m)^func ((?:Test|Fuzz|Example)\w*)\(", path.read_text(encoding="utf-8"))


def shards_of(name):
    """The shards whose -run matches name and whose -skip does not (go test matches both unanchored)."""
    return [s["shard"] for s in SHARDS
            if re.search(s["run"], name) and not (s["skip"] and re.search(s["skip"], name))]


class GuestShardTests(unittest.TestCase):
    def test_guest_files_hold_only_TestLB_tests_in_test_integration(self):
        # A guest test runs only in go-guest, whose patterns all start with ^TestLB: any other name would run nowhere.
        files = guest_files()
        self.assertGreaterEqual(len(files), 8, "no guest file found: this test reads nothing")
        for path in files:
            rel = path.relative_to(ROOT).as_posix()
            self.assertEqual(path.parent, ROOT / "test/integration", f"{rel}: go-guest runs ./test/integration only")
            self.assertRegex(path.read_text(encoding="utf-8"), r"(?m)^//go:build integration && guest$", rel)
            for name in tests_in(path):
                self.assertTrue(name.startswith("TestLB"), f"{rel}: {name} has the guest tag and no shard runs it")

    def test_every_guest_test_is_in_exactly_one_shard_and_on_its_list(self):
        guests = {name for path in guest_files() for name in tests_in(path)}
        self.assertGreaterEqual(len(guests), 9)
        for name in sorted(guests):
            self.assertEqual(len(shards_of(name)), 1, f"{name} matches the shards {shards_of(name)}")
        for shard in SHARDS:
            runs = {name for name in guests if shards_of(name) == [shard["shard"]]}
            self.assertEqual(set(shard["expect"].split()), runs,
                             f"shard {shard['shard']}: its expect list must be the guest tests it runs")

    def test_the_patterns_partition_TestLB_by_construction(self):
        # Names that do not exist yet: whatever a new guest test is called, one shard and only one runs it.
        for name in ("TestLB", "TestLBNew", "TestLBNewUDP", "TestLBUDPStopStart", "TestLBUDPStopStartTwice",
                     "TestLBApplianceUDPStopStartUDP", "TestLBApplianceTLSUDPX", "TestLBApplianceUDPX",
                     "TestLBXApplianceUDP", "TestLBApplianceServesWhatIsRecordedTwice",
                     "TestLBApplianceServesWhatIsRecordedUDP", "TestLBXApplianceServesWhatIsRecorded"):
            self.assertEqual(len(shards_of(name)), 1, f"{name} matches the shards {shards_of(name)}")
        self.assertEqual(shards_of("TestPVEUDP"), [])
        # A shard of one test names it anchored at both ends, so that a longer name falls to the shard of the rest.
        self.assertEqual(shards_of("TestLBApplianceUDP"), ["udp-a"])
        self.assertEqual(shards_of("TestLBApplianceUDPX"), ["udp-b"])
        self.assertEqual(shards_of("TestLBApplianceServesWhatIsRecorded"), ["other-a"])
        self.assertEqual(shards_of("TestLBApplianceServesWhatIsRecordedTwice"), ["other-b"])
        for shard in SHARDS:
            # go test splits a pattern at every unbracketed slash into one pattern per subtest level: none here.
            self.assertNotIn("/", shard["run"] + shard["skip"], shard["shard"])
            self.assertTrue(shard["run"].startswith("^TestLB"), shard["shard"])
            if len(shard["expect"].split()) == 1 and shard["run"].endswith("$"):
                self.assertEqual(shard["run"], "^%s$" % shard["expect"], shard["shard"])

    def test_go_guest_requires_ipvs_and_counts_its_passes(self):
        job = WORKFLOW["jobs"]["go-guest"]
        self.assertEqual(job["env"]["LB_UDP_REQUIRE_IPVS"], "1")
        self.assertFalse(job["strategy"]["fail-fast"])
        steps = {step.get("name"): step for step in job["steps"]}
        self.assertEqual(steps["Kernel IPVS for the UDP load balancer tests"]["run"], "sudo modprobe ip_vs")
        run = steps["Real-guest load balancer tests (${{ matrix.shard }})"]["run"]
        for part in ('-count="$COUNT"', '-timeout "$GO_TIMEOUT"', "-tags=integration,guest", '-run "$RUN" -skip "$SKIP"',
                     '| python3 .github/scripts/go_test_report.py --expect "$EXPECT"'):
            self.assertIn(part, run)

    def test_the_nightly_loops_every_guest_test_20_times_inside_6_hours(self):
        # A pull request, the merge queue and main run each guest test once, from no test cache, on one replica; the
        # nightly run (schedule, or the same run started by hand: workflow_dispatch, no inputs) runs every shard on 4
        # replicas of -count=5: 20 runs of every guest test, each replica a job that test-gate needs green, with its
        # own limits under GitHub's 6 hours for a job.
        self.assertEqual(WORKFLOW[True]["schedule"], [{"cron": "41 19 * * *"}])
        self.assertIsNone(WORKFLOW[True]["workflow_dispatch"])
        nightly = "(github.event_name == 'schedule' || github.event_name == 'workflow_dispatch')"
        job = WORKFLOW["jobs"]["go-guest"]
        matrix = job["strategy"]["matrix"]
        self.assertEqual(matrix["rep"], "${{ fromJSON(%s && '[1, 2, 3, 4]' || '[1]') }}" % nightly)
        self.assertEqual(job["env"]["COUNT"], "${{ %s && 5 || 1 }}" % nightly)
        # Replicas x COUNT: the 20 runs of every guest test a tag's nightly evidence stands for.
        reps = json.loads(re.search(r"&& '(\[.*?\])'", matrix["rep"]).group(1))
        count = int(re.search(r"&& (\d+) \|\|", job["env"]["COUNT"]).group(1))
        self.assertEqual((len(reps), len(set(reps)), len(reps) * count), (4, 4, 20))
        self.assertEqual(job["env"]["GO_TIMEOUT"], "${{ %s && '90m' || '17m' }}" % nightly)
        self.assertEqual(job["timeout-minutes"], "${{ %s && 100 || 20 }}" % nightly)  # < 360
        self.assertEqual(job["strategy"]["max-parallel"], "${{ %s && 10 || 20 }}" % nightly)
        # A replica's name tells it apart from the others of its shard; by day the name is the shard's alone.
        self.assertEqual(job["name"], "go-guest (${{ matrix.shard }}${{ %s && format(' {0}/4', matrix.rep) || '' }})"
                         % nightly)
        # Every shard is a value of the matrix, so its include entry adds run/skip/expect to each of its replicas
        # and never makes a combination of its own.
        self.assertEqual(matrix["shard"], [s["shard"] for s in SHARDS])
        for shard in SHARDS:
            self.assertNotIn("rep", shard)
        # No other condition of the file names one of the two events without the other.
        text = (ROOT / ".github/workflows/test.yml").read_text(encoding="utf-8")
        self.assertEqual(text.count("github.event_name == 'schedule'"), text.count(nightly))
        self.assertEqual(text.count("github.event_name == 'workflow_dispatch'"), text.count(nightly))
        self.assertIn("needs.changes.outputs.go_guest == 'true'", job["if"])
        # test-gate judges go-guest as one result: every replica of every shard must be green.
        self.assertIn("go-guest", WORKFLOW["jobs"]["test-gate"]["needs"])

    def test_the_integration_tests_run_once_and_the_gate_waits_for_them(self):
        runs = [name for name, job in WORKFLOW["jobs"].items() for step in job.get("steps", [])
                if "-tags=integration " in step.get("run", "") and "./test/integration/..." in step["run"]]
        self.assertEqual(runs, ["go-integration"])
        self.assertIn("go-integration", WORKFLOW["jobs"]["test-gate"]["needs"])

    def test_every_go_test_reports_and_every_job_has_a_budget(self):
        for name, job in WORKFLOW["jobs"].items():
            budget = job.get("timeout-minutes", 999)
            if name == "go-guest":  # 20 by day; the nightly limit is checked by the nightly test above
                budget = int(re.fullmatch(r"\$\{\{ \(github\.event_name == 'schedule' \|\| github\.event_name == "
                                          r"'workflow_dispatch'\) && 100 \|\| (\d+) \}\}", budget).group(1))
            self.assertLessEqual(budget, 20, f"job {name}: timeout-minutes")
            for step in job.get("steps", []):
                for line in step.get("run", "").splitlines():
                    if re.search(r"\bgo test\b", line):
                        self.assertIn("go test -json", line, f"job {name}: {line.strip()}")
                        self.assertRegex(line, r"2>&1 \| python3 (\.\./\.\./)?\.github/scripts/go_test_report\.py", name)
                        self.assertEqual(job.get("defaults", {}).get("run", {}).get("shell"), "bash",
                                         f"job {name}: a pipe needs pipefail (shell: bash)")
        for name in ("go-test", "go-integration"):
            self.assertNotIn("guest", "\n".join(step.get("run", "") for step in WORKFLOW["jobs"][name]["steps"]), name)

    def test_only_pull_requests_cancel_runs(self):
        for workflow in ("test.yml", "docker.yml"):
            text = (ROOT / ".github/workflows" / workflow).read_text(encoding="utf-8")
            concurrency = yaml.safe_load(text)["concurrency"]
            self.assertEqual(concurrency["cancel-in-progress"], "${{ github.event_name == 'pull_request' }}", workflow)
            # A run that is not a pull request is a group of its own: never cancelled, never queued behind another.
            self.assertTrue(concurrency["group"].endswith("${{ github.event.pull_request.number || github.run_id }}"),
                            workflow)


def run_report(lines, *args):
    out = io.StringIO()
    code = report.main(list(args), io.StringIO("".join(line + "\n" for line in lines)), out)
    return code, out.getvalue()


def event(action, test="", elapsed=None, output=None, package="example.com/p", time=None):
    fields = {"Action": action, "Package": package}
    if time:
        fields["Time"] = time
    if test:
        fields["Test"] = test
    if elapsed is not None:
        fields["Elapsed"] = elapsed
    if output is not None:
        fields["Output"] = output
    return json.dumps(fields)


class ReportTests(unittest.TestCase):
    def test_a_failure_is_printed_when_it_happens(self):
        code, out = run_report([
            event("run", "TestA"), event("output", "TestA", output="    a_test.go:9: boom\n"),
            event("fail", "TestA", 0.15),
            event("run", "TestB"), event("output", "TestB", output="quiet\n"), event("pass", "TestB", 600.0),
            event("fail", elapsed=601.0),
        ])
        self.assertEqual(code, 1)
        self.assertLess(out.index("a_test.go:9: boom"), out.index("TestB"))
        self.assertIn("::error title=FAIL TestA::", out)
        self.assertNotIn("quiet", out)  # the output of a passing test stays hidden, as without -json
        slowest = out[out.index("20 slowest tests:"):]
        self.assertLess(slowest.index("TestB"), slowest.index("TestA"))

    def test_a_shard_that_matches_nothing_fails(self):
        code, out = run_report([event("output", output="testing: warning: no tests to run\n"), event("pass", elapsed=0.1)])
        self.assertEqual(code, 1)
        self.assertIn("No test passed", out)

    def test_a_skipped_expected_test_fails_the_shard(self):
        lines = [event("run", "TestLBApplianceUDP"),
                 event("output", "TestLBApplianceUDP", output="    lb_udp_test.go:190: no IPVS\n"),
                 event("skip", "TestLBApplianceUDP", 1.0),
                 event("run", "TestLBApplianceUDPChanges"), event("pass", "TestLBApplianceUDPChanges", 2.0),
                 event("pass", elapsed=3.0)]
        code, out = run_report(lines, "--expect", "TestLBApplianceUDP TestLBApplianceUDPChanges")
        self.assertEqual(code, 1)
        self.assertIn("TestLBApplianceUDP is in this job's expected list and it did not pass", out)
        self.assertIn("lb_udp_test.go:190: no IPVS", out)  # the reason of a skip is in the summary
        code, _ = run_report(lines[3:], "--expect", "TestLBApplianceUDPChanges")
        self.assertEqual(code, 0)

    def test_a_skipped_subtest_fails_an_expected_test(self):
        # The UDP tests skip inside their per-distribution subtests: the top-level test still says PASS.
        lines = [event("run", "TestLBApplianceUDP"), event("run", "TestLBApplianceUDP/debian:trixie"),
                 event("output", "TestLBApplianceUDP/debian:trixie", output="    lb_udp_test.go:196: no IPVS\n"),
                 event("skip", "TestLBApplianceUDP/debian:trixie", 0.5),
                 event("pass", "TestLBApplianceUDP", 0.6), event("pass", elapsed=1.0)]
        code, out = run_report(lines, "--expect", "TestLBApplianceUDP")
        self.assertEqual(code, 1)
        self.assertIn("TestLBApplianceUDP is in this job's expected list and a subtest of it skipped", out)
        self.assertIn("TestLBApplianceUDP/debian:trixie\n    lb_udp_test.go:196: no IPVS", out)
        self.assertEqual(run_report(lines)[0], 0)  # without --expect a skipped subtest is reported, not failed

    def test_a_test_takes_its_wall_time(self):
        # The parent of parallel subtests reports an Elapsed of about 0; its subtests ran for ten minutes.
        code, out = run_report([
            event("run", "TestLBApplianceUDPStopStart", time="2026-12-02T18:16:00.123456789Z"),
            event("pass", "TestLBApplianceUDPStopStart", 0.0, time="2026-12-02T18:26:00.123456789Z"),
            event("run", "TestQuick", time="2026-12-02T18:26:00Z"), event("pass", "TestQuick", 1.0, time="2026-12-02T18:26:01Z"),
            event("pass", elapsed=601.0),
        ])
        self.assertEqual(code, 0)
        self.assertIn("600.0s  pass  example.com/p TestLBApplianceUDPStopStart", out)

    def test_a_package_that_dies_prints_its_running_tests(self):
        code, out = run_report([
            event("run", "TestSlow"), event("output", "TestSlow", output="started\n"),
            event("output", output="panic: test timed out after 17m0s\n"), event("fail", elapsed=1020.0),
        ])
        self.assertEqual(code, 1)
        self.assertIn("panic: test timed out", out)
        self.assertIn("started", out)

    def test_a_build_failure_fails(self):
        code, out = run_report([
            '{"ImportPath":"example.com/p","Action":"build-output","Output":"p.go:1: syntax error\\n"}',
            '{"ImportPath":"example.com/p","Action":"build-fail"}',
            event("run", "TestOther", package="example.com/q"), event("pass", "TestOther", 1.0, package="example.com/q"),
        ])
        self.assertEqual(code, 1)
        self.assertIn("syntax error", out)


if __name__ == "__main__":
    unittest.main(verbosity=2)
