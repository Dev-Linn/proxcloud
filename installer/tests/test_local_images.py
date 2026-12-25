#!/usr/bin/env python3
"""The version stage 35 stamps into the API image it builds, rendered from the real variables in throwaway repositories, and
what stage 40 says about the update check, which only published images have a key for.

Run with the installer venv: python installer/tests/test_local_images.py
"""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

from ansible.parsing.dataloader import DataLoader
from ansible.plugins.loader import init_plugin_loader
from ansible.template import Templar

PLAYBOOKS = Path(__file__).resolve().parents[1] / "playbooks"
init_plugin_loader()
# The loader marks the strings as templates we trust, as a play does.
COMPUTED = DataLoader().load_from_file(str(PLAYBOOKS / "group_vars/all/computed.yml"))
BUILDS = DataLoader().load_from_file(str(PLAYBOOKS / "35-local-images.yml"))[1]["vars"]["builds"]


def render(root):
    """(revision, tag, builds) of a checkout at root."""
    variables = {"pc_repo_root": str(root), **{k: COMPUTED[k] for k in ("pc_build_revision", "pc_build_tag")}}
    templar = Templar(loader=DataLoader(), variables=variables)
    return tuple(templar.template(v) for v in (COMPUTED["pc_build_revision"], COMPUTED["pc_build_tag"], BUILDS))


class UpdateCheckNoticeTests(unittest.TestCase):
    def test_said_once_before_the_first_start_and_only_where_the_portal_will_ask(self):
        tasks = DataLoader().load_from_file(str(PLAYBOOKS / "40-mgmt-platform.yml"))[0]["tasks"]
        names = [task["name"] for task in tasks]
        at = names.index("Say what the update check of a new installation does")
        self.assertLess(names.index("Read the existing platform Application"), at)
        self.assertLess(at, names.index("Apply the ProxCloud Application"))
        msg = tasks[at]["ansible.builtin.debug"]["msg"]

        def said(app="", build=False, check="on", version="v0.18.0"):
            """The message, or False where the task is skipped."""
            variables = {"pc_migration_app": {"stdout": app} if app is not None else {"skipped": True},
                         "pc": {"images": {"build": build}, "update_check": check}, "pc_ver": {"proxcloud": version}}
            templar = Templar(loader=DataLoader(), variables=variables)
            when = (templar.template("{{ %s }}" % condition) for condition in tasks[at]["when"])
            return all(when) and templar.template(msg)
        self.assertNotIn("\n", said().strip())  # one line
        for part in ("when it first starts and then once a day", "counts installations", 'update_check: "off"'):
            self.assertIn(part, said())
        self.assertIn("when it first starts and", said(version="v0.18.0-rc.1"))
        self.assertIn("24 hours after its first start and", said(version="v0.17.1"))
        for version in ("v0.17.0", "v0.9.0", "dev-f6a9a11", "0.0.0-dev"):  # no key
            self.assertFalse(said(version=version), version)
        self.assertTrue(said(app=None))  # no ArgoCD yet: the read was skipped
        self.assertTrue(said(check=True))  # a bare on is a YAML boolean
        self.assertFalse(said(app='{"kind": "Application"}'))
        self.assertFalse(said(build=True))
        for check in ("off", False, "log", "nonsense"):
            self.assertFalse(said(check=check), check)


class RevisionTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name) / "a checkout"
        (self.root / "internal").mkdir(parents=True)
        (self.root / "internal/a.go").write_text("package a\n")

    def git(self, *args):
        env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_SYSTEM": os.devnull}
        return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.test", *args], cwd=self.root,
                              env=env, check=True, capture_output=True, text=True).stdout.strip()

    def commit(self):
        self.git("init", "-q")
        self.git("add", ".")
        self.git("commit", "-qm", "one")
        return self.git("rev-parse", "HEAD")

    def test_the_release_tag_else_the_commit(self):
        sha = self.commit()
        self.git("tag", "charts-mirror-v5")
        self.git("tag", "v0.17.0-beta")
        revision, untagged, builds = render(self.root)
        self.assertEqual(revision, sha)
        self.assertRegex(untagged, r"^dev-%s[0-9a-f]*-[0-9a-f]{8}$" % sha[:7])
        # Only the API image gets it: the consoles' files are public.
        self.assertEqual({b["name"]: [a for a in b["args"] if "REVISION" in a] for b in builds},
                         {"proxcloud-api": ["REVISION=" + sha], "proxcloud-web": [], "proxcloud-admin": []})

        tags = {untagged}
        for tag, want in (("v0.17.0-rc.2", "v0.17.0-rc.2"), ("v0.17.0-rc.10", "v0.17.0-rc.10"), ("v0.17.0", "v0.17.0")):
            self.git("tag", "-am", tag, tag)
            revision, build_tag, _ = render(self.root)
            self.assertEqual(revision, want)
            tags.add(build_tag)
        self.assertEqual(len(tags), 4)  # another version is another image: a pushed tag is not rebuilt

        # The site's own files are no image source; a changed or new source is.
        (self.root / "installer").mkdir()
        (self.root / "installer/site.yml").write_text("a: 1\n")
        self.assertEqual(render(self.root)[0], "v0.17.0")
        new = self.root / "internal/b.go"
        new.write_text("package a\n")
        self.assertEqual(render(self.root)[0], sha)
        new.unlink()
        (self.root / "internal/a.go").write_text("package b\n")
        self.assertEqual(render(self.root)[0], sha)

    def test_the_commit_after_a_release_is_not_the_release(self):
        self.commit()
        self.git("tag", "v0.17.0")
        self.git("commit", "-qm", "two", "--allow-empty")
        self.assertEqual(render(self.root)[0], self.git("rev-parse", "HEAD"))

    def test_without_git_there_is_no_stamp(self):
        revision, tag, builds = render(self.root)
        self.assertEqual(revision, "")
        self.assertRegex(tag, r"^dev--[0-9a-f]{8}$")  # as before: a source archive still installs
        self.assertIn("REVISION=", builds[0]["args"])


if __name__ == "__main__":
    unittest.main()
