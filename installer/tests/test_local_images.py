#!/usr/bin/env python3
"""The version stage 35 stamps into the API image it builds, rendered from the real variables in throwaway repositories.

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
