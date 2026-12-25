#!/usr/bin/env python3
"""What drill.py removes, and what it takes for defect D4, without a cluster: every command it runs is a stand-in."""
import importlib.util
import os
import pathlib
import subprocess
import tempfile
import unittest
from unittest import mock


class DrillTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = pathlib.Path(tmp.name)
        self.other = self.dir / "notes.txt"
        self.other.write_text("not the drill's")
        spec = importlib.util.spec_from_file_location("drill", pathlib.Path(__file__).with_name("drill.py"))
        self.drill = importlib.util.module_from_spec(spec)
        with mock.patch.dict(os.environ, DRILL_DIR=str(self.dir)):
            spec.loader.exec_module(self.drill)
        self.clusters, self.calls = ["proxcloud-mariadb-drill", "work"], []
        for name, stand_in in {"run": self.run_command, "pulled": lambda *a: "chart", "s3": lambda *a: "<Name>", "say": lambda *a: None}.items():
            patch = mock.patch.object(self.drill, name, stand_in)
            patch.start()
            self.addCleanup(patch.stop)

    def run_command(self, *args, check=True, **_):
        args = [str(a) for a in args]
        self.calls.append(args)
        if args[:3] == ["kind", "get", "clusters"]:
            return "\n".join(self.clusters)
        if args[:3] == ["kind", "create", "cluster"]:
            self.clusters.append(args[args.index("--name") + 1])
        if args[:3] == ["kind", "delete", "cluster"]:
            self.clusters.remove(args[args.index("--name") + 1])
        return "" if check else subprocess.CompletedProcess(args, 0, "{}", "")

    def test_only_its_own_cluster_and_directory_go(self):
        self.drill.main(["up"])
        self.assertEqual(len(self.clusters), 3)
        self.drill.main(["up"])  # a second time: the same cluster
        self.assertEqual(len(self.clusters), 3)
        self.drill.main(["down"])
        self.assertEqual(self.clusters, ["proxcloud-mariadb-drill", "work"])
        self.assertEqual([p.name for p in self.dir.iterdir()], ["notes.txt"])
        self.drill.main(["down"])  # nothing left to do, and nothing is done
        self.assertEqual(self.clusters, ["proxcloud-mariadb-drill", "work"])

    def test_a_directory_of_someone_else_is_refused(self):
        self.drill.WORK.mkdir()
        theirs = self.drill.WORK / "data"
        theirs.write_text("x")
        for step in ("up", "all"):
            with self.assertRaises(SystemExit):
                self.drill.main([step])
        self.drill.main(["down"])
        self.assertTrue(theirs.exists() and self.other.exists())
        self.assertEqual(self.calls, [])

    def test_the_whole_drill_does_not_take_over_a_cluster_that_is_up(self):
        self.drill.main(["up"])
        with self.assertRaises(SystemExit):
            self.drill.main(["all"])
        self.assertEqual(len(self.clusters), 3)

    def test_the_whole_drill_cleans_up_when_it_cannot_start(self):
        with mock.patch.object(self.drill, "pulled", side_effect=RuntimeError("no registry")):
            with self.assertRaises(RuntimeError):
                self.drill.main(["all"])
        self.assertEqual(self.clusters, ["proxcloud-mariadb-drill", "work"])
        self.assertEqual([p.name for p in self.dir.iterdir()], ["notes.txt"])

    def test_only_the_held_schedule_is_d4(self):
        out = lambda code, text: subprocess.CompletedProcess([], code, "", text)  # noqa: E731
        self.assertTrue(self.drill.refused(out(1, "admission webhook denied the request: 'spec.schedule.cron' field is immutable")))
        self.assertFalse(self.drill.refused(out(0, "")))
        for text in ("connection refused", "'spec.storage' field is immutable"):
            with self.assertRaises(RuntimeError):
                self.drill.refused(out(1, text))


if __name__ == "__main__":
    unittest.main()
