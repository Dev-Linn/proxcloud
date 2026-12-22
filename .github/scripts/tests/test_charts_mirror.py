#!/usr/bin/env python3
"""charts_mirror.py against a fake helm and git: no network, no registry, standard library only."""
import hashlib
import importlib.util
import contextlib
import io
import json
import os
from pathlib import Path
import re
import tarfile
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[3]


def load(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / ".github/scripts" / (name + ".py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


cm = load("charts_mirror")
bv = load("bom_verify")

COMMIT = "c" * 40
OCI_DIGEST = "sha256:" + "a" * 64


def tgz(name, version, extra=None, mtime=0, app=None, tail=""):
    """A chart archive as bytes; file contents are str or bytes."""
    chart = "name: %s\nversion: %s\n" % (name, version) + ("appVersion: %s\n" % app if app else "") + tail
    files = dict({"Chart.yaml": chart, "templates/a.yaml": "kind: A\n"}, **(extra or {}))
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as tar:
        for path, text in files.items():
            info = tarfile.TarInfo("%s/%s" % (name, path))
            data = text if isinstance(text, bytes) else text.encode()
            info.size, info.mtime = len(data), mtime
            tar.addfile(info, io.BytesIO(data))
    return buf.getvalue()


def mirror_version_ok(manifest, bom):
    """The manifest version of a chart the BOM takes from the mirror is the BOM's, or a greater MAJOR.MINOR.PATCH
    (compared as numbers, a leading "v" ignored). With the same three numbers the whole version must be equal, so no
    order of pre-release suffixes is assumed."""
    core = lambda v: tuple(map(int, re.match(r"v?(\d+)\.(\d+)\.(\d+)", v).groups()))
    return manifest == bom or core(manifest) > core(bom)


def sha(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


CILIUM, ARGO, ETCD = tgz("cilium", "1.2.3"), tgz("argo-cd", "9.9.9"), tgz("kamaji-etcd", "0.15.0")
MANIFEST = """# a comment
schemaVersion: 1
charts:
  - {name: cilium, version: 1.2.3, repo: "https://charts.test/cilium", digest: "%s", licence: Apache-2.0}
  - {name: argo-cd, version: 9.9.9, repo: reg.test/argo/charts, digest: "%s", licence: Apache-2.0}
  - {name: kamaji, version: 26.11.2-edge, git: "https://github.com/clastix/kamaji", tag: 26.11.2-edge, commit: %s, path: charts/kamaji, appVersion: 26.11.2-edge, licence: Apache-2.0, vendorName: kamaji-etcd, vendorVersion: 0.15.0, vendorRepo: "https://charts.test/clastix", vendorDigest: "%s"}
""" % (sha(CILIUM), OCI_DIGEST, COMMIT, sha(ETCD))
# Helm 3.21.4 for a version or a package that a registry does not have (measured on 2026-11-16, anonymously, against
# ghcr.io, quay.io, registry.k8s.io, public.ecr.aws and mcr.microsoft.com).
NOT_FOUND = 'Error: failed to perform "FetchReference" on source: ghcr.io/mutex-solutions/charts-mirror/%s:%s: not found'
DENIED = "Error: GET https://ghcr.io/token: response status code 403: denied"  # GHCR, anonymous, 2026-11-16
UPSTREAM_NOTICE = "Kamaji: copyright 2022 Clastix Labs\n"
LOCK = "dependencies:\n- name: kamaji-etcd\n  repository: https://charts.test/clastix\n  version: 0.15.0\ndigest: sha256:x\n"


class Fake:
    """helm and git as charts_mirror.run: records every command, serves charts from dicts."""

    def __init__(self):
        self.https = {("https://charts.test/cilium", "cilium", "1.2.3"): CILIUM,
                      ("https://charts.test/clastix", "kamaji-etcd", "0.15.0"): ETCD}
        self.oci = {"reg.test/argo/charts/argo-cd@" + OCI_DIGEST: ARGO}
        self.mirror = {}        # (name, version) -> (bytes, digest)
        self.mirror_error = None  # None: Helm's answer for a missing version; else this text
        self.tag_commit = COMMIT
        self.tree = {"charts/kamaji/Chart.yaml": "name: kamaji\nversion: 0.0.0+latest\nappVersion: latest\n"
                                                 "annotations:\n  upstream/key: kept\n"
                                                 "dependencies:\n- name: kamaji-etcd\n  version: \">=0.15.0\"\n",
                     "charts/kamaji/Chart.lock": LOCK, "charts/kamaji/templates/a.yaml": "kind: A\n",
                     "LICENSE": "Apache License 2.0\n", "NOTICE": UPSTREAM_NOTICE}
        self.symlink = None
        self.ignored = ()       # files a .helmignore of the chart would drop
        self.drop_annotations = False
        self.calls = []
        self.push_failures = []  # the output of each helm push that fails, first one first
        self.clock = 0

    def __call__(self, cmd, env, cwd):
        self.calls.append((cmd, env, cwd))
        return getattr(self, cmd[0] + "_" + cmd[1].replace("-", "_"))(cmd[2:], env, cwd)

    def helm_pull(self, args, env, cwd):
        into = args[args.index("-d") + 1]
        if args[0].startswith("oci://" + cm.MIRROR + "/"):
            name = args[0].rsplit("/", 1)[1]
            if "@" in name:
                name, digest = name.split("@")
                found = [v for (n, _), v in self.mirror.items() if n == name and v[1] == digest]
            else:
                found = [v for key, v in self.mirror.items() if key == (name, args[args.index("--version") + 1])]
            if not found:
                if self.mirror_error is None:
                    return 1, NOT_FOUND % (name, args[args.index("--version") + 1])
                return 1, self.mirror_error
            Path(into, name + ".tgz").write_bytes(found[0][0])
            return 0, "Pulled: x\nDigest: %s\n" % found[0][1]
        if args[0].startswith("oci://"):
            data = self.oci.get(args[0][len("oci://"):])
            if data is None:
                return 1, "Error: not found"
            Path(into, "chart@sha256-x.tgz").write_bytes(data)
            return 0, "Pulled: x\nDigest: %s\n" % args[0].rsplit("@", 1)[1]
        key = (args[args.index("--repo") + 1], args[0], args[args.index("--version") + 1])
        if key not in self.https:
            return 1, "Error: chart not found in repo"
        Path(into, "%s-%s.tgz" % (key[1], key[2])).write_bytes(self.https[key])
        return 0, ""

    def helm_package(self, args, env, cwd):
        chart, into = Path(args[0]), args[args.index("-d") + 1]
        version, app = args[args.index("--version") + 1], args[args.index("--app-version") + 1]
        source = (chart / "Chart.yaml").read_text()
        name = re.search(r"^name: (\S+)", source, re.M).group(1)
        kept = "" if self.drop_annotations else "".join(re.findall(r"^annotations:\n(?:[ \t]+.*\n)*", source, re.M))
        extra = {str(p.relative_to(chart)): b"x" if p.suffix == ".tgz" else p.read_bytes() for p in chart.rglob("*")
                 if p.is_file() and p.name != "Chart.yaml" and p.name not in self.ignored}
        self.clock += 1  # like helm: another file time on every run
        Path(into, "%s-%s.tgz" % (name, version)).write_bytes(tgz(name, version, extra, self.clock, app, kept))
        return 0, "Successfully packaged chart"

    def helm_push(self, args, env, cwd):
        if self.push_failures:
            return 1, self.push_failures.pop(0)
        data = Path(args[0]).read_bytes()
        name, version = re.fullmatch(r"(.+?)-(v?\d+\..*)\.tgz", os.path.basename(args[0])).groups()
        digest = "sha256:%064d" % (len(self.mirror) + 1)
        self.mirror[(name, version)] = (data, digest)
        return 0, "Pushed: %s/%s:%s\nDigest: %s\n" % (cm.MIRROR, name, version, digest)

    def git_init(self, args, env, cwd):
        return 0, ""

    def git_fetch(self, args, env, cwd):
        return 0, ""

    def git_rev_parse(self, args, env, cwd):
        return 0, self.tag_commit + "\n"

    def git_checkout(self, args, env, cwd):
        for path, text in self.tree.items():
            target = Path(cwd, path)
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(text if isinstance(text, bytes) else text.encode())
        if self.symlink:
            os.symlink("/etc/hostname", Path(cwd, self.symlink))
        return 0, ""

    def pushes(self):
        return [cmd for cmd, _, _ in self.calls if cmd[:2] == ["helm", "push"]]


class Base(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.out = os.path.join(self.tmp.name, "out")
        self.fake = Fake()

    def go(self, text=MANIFEST, push=False):
        return cm.mirror(text, self.fake, self.out, push, log=lambda _: None)

    def fails(self, want, text=MANIFEST, push=False):
        with self.assertRaises(cm.MirrorError) as caught:
            self.go(text, push)
        self.assertIn(want, str(caught.exception))
        return caught.exception


class ManifestTest(unittest.TestCase):
    def test_shapes(self):
        kinds = [e["kind"] for e in cm.parse_manifest(MANIFEST)]
        self.assertEqual(kinds, ["https", "oci", "git"])

    def test_refused(self):
        line = '  - {name: cilium, version: 1.2.3, repo: "https://charts.test/cilium", digest: "%s", licence: Apache-2.0}' % sha(CILIUM)
        head = "schemaVersion: 1\ncharts:\n"
        for bad, want in (
                (line.replace("1.2.3", "0.0.0+latest"), "version"),
                (line.replace("1.2.3", ">=1.2.3"), "version"),
                (line.replace(sha(CILIUM), "pending"), "digest"),
                (line.replace("https://", "http://"), "neither"),
                (line.replace('"https://charts.test/cilium"', cm.MIRROR), "neither"),
                (line.replace("Apache-2.0", "GPL-3.0"), "licence"),
                (line.replace(", licence: Apache-2.0", ""), "keys"),
                (line.replace("}", ", tag: v1}"), "keys"),
                (line.replace("}", ", vendorName: x}"), "keys"),
                (line.replace("}", ", name: other}"), "twice"),
                (line + "\n" + line, "listed twice"),
                (line.replace("  - {", "  - name: cilium\n    x: {"), "shape"),
                ("  - {name: k, version: 1.0.0, git: \"https://evil.test/a/b\", tag: v1, commit: %s, path: charts/k, appVersion: 1.0.0, licence: MIT}" % COMMIT, "git"),
                ("  - {name: k, version: 1.0.0, git: \"https://github.com/a/b\", tag: v1, commit: %s, path: ../k, appVersion: 1.0.0, licence: MIT}" % COMMIT, "path"),
                ("  - {name: k, version: 1.0.0, git: \"https://github.com/a/b\", tag: v1, commit: abc, path: k, appVersion: 1.0.0, licence: MIT}", "commit"),
        ):
            with self.assertRaises(cm.MirrorError, msg=bad) as caught:
                cm.parse_manifest(head + bad + "\n")
            self.assertIn(want, str(caught.exception))
        for text in ("", "schemaVersion: 2\ncharts:\n" + line, head, "charts:\n" + line):
            with self.assertRaises(cm.MirrorError):
                cm.parse_manifest(text)

    def test_manifest_follows_the_bom(self):
        """Every third-party chart of the BOM is in the manifest, and nothing else is.

        A BOM chart from an upstream repository must be a manifest entry with that repo, version and digest; one at a
        moving 0.0.0+ version must be a git entry. A BOM chart already taken from the mirror must be a manifest entry
        of that name at the BOM's version or a newer one (its BOM digest is the mirror's manifest digest, which this
        file cannot know): a new version is published from the manifest before the BOM pins it, never the reverse."""
        self.manifest_follows_the_bom(self.manifest(), (ROOT / bv.BOM).read_text())

    def test_a_mirrored_chart_may_be_ahead_of_the_bom_not_behind(self):
        for manifest, bom, ok in (("v1.21.3", "v1.20.2", True), ("v1.20.2", "v1.20.2", True), ("v2.0.0", "v1.20.2", True),
                                  ("v1.20.10", "v1.20.9", True), ("26.11.3-edge", "26.11.2-edge", True),
                                  ("v1.20.1", "v1.20.2", False), ("v1.19.9", "v1.20.2", False),
                                  ("v1.20.9", "v1.20.10", False), ("26.11.2-rc.1", "26.11.2-edge", False)):
            self.assertEqual(mirror_version_ok(manifest, bom), ok, (manifest, bom))
        entries, bom = self.manifest(), (ROOT / bv.BOM).read_text()
        pinned = re.search(r"\{repo: %s, name: cert-manager, version: %s," % (re.escape(cm.MIRROR), bv._V), bom).group(1)
        for version, ok in ((pinned, True), ("v99.0.0", True), ("v1.0.0", False), (pinned + "-rc.1", False)):
            entries["cert-manager"] = dict(entries["cert-manager"], version=version)
            if ok:
                self.manifest_follows_the_bom(entries, bom)
            else:
                with self.assertRaises(AssertionError, msg=version):
                    self.manifest_follows_the_bom(entries, bom)

    @staticmethod
    def manifest():
        return {e["name"]: e for e in cm.parse_manifest((ROOT / cm.MANIFEST).read_text())}

    def manifest_follows_the_bom(self, entries, bom):
        used = set()
        charts = re.findall(r"\{repo: %s, name: %s, version: %s, digest: %s\}" % ((bv._V,) * 4), bom)
        self.assertTrue(charts)
        for repo, name, version, digest in charts:
            if repo.startswith("ghcr.io/mutex-solutions/") and repo != cm.MIRROR:
                continue  # our own charts
            self.assertIn(name, entries, "BOM chart %s is not in %s" % (name, cm.MANIFEST))
            entry = entries[name]
            used.add(name)
            if repo == cm.MIRROR:
                self.assertTrue(mirror_version_ok(entry["version"], version),
                                "%s: the manifest has %s, older than the BOM's %s" % (name, entry["version"], version))
            elif version.startswith("0.0.0+"):
                self.assertEqual((entry["kind"], digest), ("git", "pending"), name)
            else:
                self.assertEqual((repo, version, digest), (entry.get("repo"), entry["version"], entry.get("digest")), name)
        self.assertEqual(used, set(entries), "a manifest chart that the BOM does not use")
        self.git_entries_carry_the_image(entries, bom)

    def git_entries_carry_the_image(self, entries, bom):
        """tag = chart version = appVersion, and = the image tag when the BOM still sets one. A BOM that takes the
        chart from the mirror may drop `image.tag`: the chart then falls back to appVersion."""
        image = re.search(r"values: \{image: \{tag: ([^}\s]+)\}\}", bom)
        git = [e for e in entries.values() if e["kind"] == "git"]
        self.assertTrue(git)
        for entry in git:
            same = {entry["tag"], entry["version"], entry["appVersion"]}
            self.assertEqual(len(same), 1, "%s: tag, version and appVersion differ: %s" % (entry["name"], same))
            if image:
                self.assertEqual(same, {image.group(1)}, "%s is not the image tag of the BOM" % entry["name"])

    def test_bom_without_the_image_value(self):
        entries = {e["name"]: e for e in cm.parse_manifest((ROOT / cm.MANIFEST).read_text())}
        bom = re.sub(r"values: \{image: \{tag: [^}]+\}\}", "", (ROOT / bv.BOM).read_text())
        self.git_entries_carry_the_image(entries, bom)  # no AttributeError
        entries["kamaji"] = dict(entries["kamaji"], appVersion="26.11.3-edge")
        with self.assertRaisesRegex(AssertionError, "appVersion differ"):
            self.git_entries_carry_the_image(entries, bom)


class FetchTest(Base):
    def test_dry_run_verifies_packages_and_pushes_nothing(self):
        rows = self.go()
        self.assertEqual([r["result"] for r in rows], ["not published (would push)"] * 3)
        self.assertEqual(rows[0]["archive_sha256"], sha(CILIUM)[7:])
        self.assertEqual(sorted(os.listdir(self.out)), ["argo-cd-9.9.9.tgz", "cilium-1.2.3.tgz", "kamaji-26.11.2-edge.tgz"])
        self.assertEqual(self.fake.pushes(), [])
        package = [cmd for cmd, _, _ in self.fake.calls if cmd[:2] == ["helm", "package"]][0]
        self.assertEqual(package[3:7], ["--version", "26.11.2-edge", "--app-version", "26.11.2-edge"])
        with tarfile.open(os.path.join(self.out, "kamaji-26.11.2-edge.tgz")) as tar:
            self.assertIn("kamaji/charts/kamaji-etcd-0.15.0.tgz", tar.getnames())

    def test_no_credentials_reach_a_fetch(self):
        self.go()
        for cmd, env, _ in self.fake.calls:
            if cmd[0] == "helm":
                self.assertIn("anonymous", env["HELM_REGISTRY_CONFIG"], cmd)
                self.assertEqual(os.path.dirname(env["HELM_REGISTRY_CONFIG"]), env["DOCKER_CONFIG"], cmd)
            else:
                self.assertEqual((env["GIT_CONFIG_GLOBAL"], env["GIT_TERMINAL_PROMPT"]), (os.devnull, "0"))

    def test_https_digest_mismatch(self):
        self.fake.https[("https://charts.test/cilium", "cilium", "1.2.3")] = tgz("cilium", "1.2.3", {"evil": "x"})
        self.fails("pinned " + sha(CILIUM))

    def test_oci_digest_not_reported(self):
        real = self.fake.helm_pull
        self.fake.helm_pull = lambda args, env, cwd: (
            (real(args, env, cwd)[0], "Digest: sha256:%s\n" % ("b" * 64)) if "reg.test" in args[0] else real(args, env, cwd))
        self.fails("did not report that digest")

    def test_archive_is_another_chart(self):
        self.fake.oci["reg.test/argo/charts/argo-cd@" + OCI_DIGEST] = tgz("argo-cd", "9.9.8")
        self.fails("the manifest says 9.9.9")
        self.fake.oci["reg.test/argo/charts/argo-cd@" + OCI_DIGEST] = tgz("other", "9.9.9")
        self.out += "2"
        self.fails("does not hold exactly argo-cd/Chart.yaml")

    def test_tag_moved(self):
        self.fake.tag_commit = "d" * 40
        self.fails("points at " + "d" * 40)

    def test_symlink_in_the_chart(self):
        self.fake.symlink = "charts/kamaji/templates/link"
        self.fails("is a symlink")

    def test_dependencies_must_be_the_pinned_one(self):
        self.fake.tree["charts/kamaji/Chart.lock"] = LOCK.replace("0.15.0", "0.16.0")
        self.fails("the manifest pins")
        self.fake.tree["charts/kamaji/Chart.lock"] = LOCK + "- name: second\n  repository: https://x.test\n  version: 1.0.0\n"
        self.out += "2"
        self.fails("the manifest pins")
        del self.fake.tree["charts/kamaji/Chart.lock"]  # declared, but not locked
        self.out += "2"
        self.fails("the manifest pins")

    def test_unlisted_dependency(self):
        text = re.sub(r", vendorName.*\}", "}", MANIFEST)
        self.fails("has dependencies", text)

    def test_vendored_archive_mismatch(self):
        self.fake.https[("https://charts.test/clastix", "kamaji-etcd", "0.15.0")] = tgz("kamaji-etcd", "0.15.0", {"evil": "x"})
        self.fails("pinned " + sha(ETCD))

    def packaged(self):
        with tarfile.open(os.path.join(self.out, "kamaji-26.11.2-edge.tgz")) as tar:
            return {m.name: tar.extractfile(m).read().decode("latin-1") for m in tar if m.isfile()}

    def test_repackaged_chart_carries_licence_notice_and_the_change(self):
        first = self.go()[2]["content"]
        files = self.packaged()
        self.assertEqual(files["kamaji/LICENSE"], "Apache License 2.0\n")
        notice = files["kamaji/NOTICE"]
        self.assertTrue(notice.startswith(UPSTREAM_NOTICE + "\n"), notice)
        for want in ("https://github.com/clastix/kamaji at tag 26.11.2-edge", COMMIT, "charts/kamaji",
                     "oci://" + cm.MIRROR, "version set to 26.11.2-edge", "appVersion set to 26.11.2-edge",
                     "the annotation\ncharts-mirror/changes added", "under charts/ with its files unchanged",
                     "Files that the chart's .helmignore lists are not packaged"):
            self.assertIn(want, notice)
        self.assertNotIn("unchanged archive", notice)
        self.out += "2"  # no date in the text: the content digest is the same on the next run
        self.assertEqual(self.go()[2]["content"], first)

    def test_licence_is_copied_byte_for_byte(self):
        """CRLF line ends and bytes that are not UTF-8 reach the archive as they are."""
        licence, notice = b"Apache License\r\nVersion 2.0 \xff\r\n", b"Kamaji \xa9 Clastix\r\n"
        self.fake.tree.update({"LICENSE": licence, "NOTICE": notice})
        self.go()
        files = self.packaged()
        self.assertEqual(files["kamaji/LICENSE"].encode("latin-1"), licence)
        self.assertTrue(files["kamaji/NOTICE"].encode("latin-1").startswith(notice + b"\nThis Helm chart"))

    def test_text_that_is_not_utf8_fails_the_run_without_a_traceback(self):
        self.fake.tree["charts/kamaji/Chart.lock"] = b"dependencies: \xff\n"
        manifest = Path(self.tmp.name, "manifest.yaml")
        manifest.write_text(MANIFEST)
        real, cm.run = cm.run, self.fake
        self.addCleanup(setattr, cm, "run", real)
        with contextlib.redirect_stdout(io.StringIO()) as printed:
            self.assertEqual(cm.main(["--manifest", str(manifest), "--out", self.out]), 1)
        self.assertIn("FAIL ", printed.getvalue())

    def test_modified_chart_yaml_carries_the_change_in_an_annotation(self):
        self.go()
        chart = self.packaged()["kamaji/Chart.yaml"]
        self.assertIn('annotations:\n  charts-mirror/changes: "Modified by oci://%s: version set to 26.11.2-edge and '
                      'appVersion set to 26.11.2-edge; see NOTICE"\n  upstream/key: kept\n' % cm.MIRROR, chart)

    def test_annotation_fails_closed(self):
        tree = self.fake.tree["charts/kamaji/Chart.yaml"]
        for n, (text, drop) in enumerate((
                (tree.replace("annotations:\n  upstream/key: kept\n", ""), False),      # no annotations key
                (tree.replace("  upstream/key: kept\n", ""), False),                    # an empty one
                (tree + "annotations:\n  second: block\n", False),                     # two
                (tree.replace("upstream/key: kept", "charts-mirror/changes: theirs"), False),
        )):
            self.fake.tree["charts/kamaji/Chart.yaml"], self.fake.drop_annotations = text, drop
            self.out += str(n)
            self.fails("Chart.yaml must have exactly one annotations: block")
        self.fake.tree["charts/kamaji/Chart.yaml"], self.fake.drop_annotations = tree, True
        self.out += "x"
        self.fails("the packaged Chart.yaml lacks the annotation")

    def test_upstream_without_notice_gets_ours_only(self):
        del self.fake.tree["NOTICE"]
        self.go()
        self.assertTrue(self.packaged()["kamaji/NOTICE"].startswith("This Helm chart is a repackaging of "))

    def test_licence_files_fail_closed(self):
        self.fake.ignored = ("NOTICE",)
        self.fails("the packaged chart holds no NOTICE")
        self.fake.ignored = ()
        self.fake.tree["charts/kamaji/LICENSE"] = "another"
        self.out += "2"
        self.fails("already holds LICENSE")
        del self.fake.tree["charts/kamaji/LICENSE"]
        del self.fake.tree["LICENSE"]
        self.out += "2"
        self.fails("has no LICENSE")
        self.fake.symlink = "LICENSE"
        self.out += "2"
        self.fails("LICENSE of https://github.com/clastix/kamaji is not a regular file")

    def test_dry_run_reports_a_refused_read_and_does_not_fail(self):
        self.fake.mirror_error = DENIED
        self.assertEqual([r["result"] for r in self.go()], [cm.NOT_COMPARED] * 3)

    def test_out_must_be_empty(self):
        os.makedirs(self.out)
        Path(self.out, "old.tgz").write_text("x")
        self.fails("is not empty")


class PublishTest(Base):
    def test_a_push_ghcr_does_not_tag_yet_is_tried_again(self):
        lag = 'Error: failed to perform "Tag" on destination: sha256:' + "0a" * 32 + ": not found\n"
        with mock.patch.object(cm.time, "sleep") as sleep:
            self.fake.push_failures = [lag, lag]
            self.assertEqual([r["result"] for r in self.go(push=True)], ["pushed"] * 3)
            self.assertEqual([c.args[0] for c in sleep.call_args_list], [10, 20])

    def test_a_push_that_fails_otherwise_is_not_tried_again(self):
        with mock.patch.object(cm.time, "sleep") as sleep:
            self.fake.push_failures = ["Error: response status code 403: denied\n"]
            self.fails("status code 403: denied", push=True)
            sleep.assert_not_called()

    def test_push_then_skip(self):
        rows = self.go(push=True)
        self.assertEqual([r["result"] for r in rows], ["pushed"] * 3)
        self.assertEqual(len(self.fake.pushes()), 3)
        self.assertTrue(all(cm._DIGEST.fullmatch(r["digest"]) for r in rows))
        self.assertEqual(rows[0]["reference"], cm.MIRROR + "/cilium:1.2.3")
        # A second run: nothing is pushed, also not the repackaged chart, whose bytes differ but whose files do not.
        self.out += "2"
        again = self.go(push=True)
        self.assertEqual([r["result"] for r in again], ["already published, same content"] * 3)
        self.assertEqual([r["digest"] for r in again], [r["digest"] for r in rows])
        self.assertNotEqual(again[2]["archive_sha256"], rows[2]["archive_sha256"])
        self.assertEqual(again[2]["content"], rows[2]["content"])
        self.assertEqual(len(self.fake.pushes()), 3)

    def test_different_content_is_never_replaced(self):
        self.fake.mirror[("argo-cd", "9.9.9")] = (tgz("argo-cd", "9.9.9", {"templates/b.yaml": "x"}), OCI_DIGEST)
        self.fails("already published with different content", push=True)
        self.assertEqual(self.fake.pushes(), [])  # not even the chart before it

    def test_only_a_definite_not_found_means_absent(self):
        """Absent is only Helm's answer that names this chart and version, as the last line. An error of the token
        endpoint, of a credential helper, of a layer read or of a proxy also says "not found" and is not that."""
        mine = NOT_FOUND % ("cilium", "1.2.3")
        for n, answer in enumerate((
                DENIED, "Error: 503 Service Unavailable", "Error: unauthorized: not found",
                "Error: unexpected status code 401", "",
                'Error: GET "https://ghcr.io/token?scope=repository%3Amutex-solutions%2Fcharts-mirror%2Fcilium%3Apull": '
                "response status code 404: Not Found",
                'Error: error getting credentials - err: exec: "docker-credential-desktop": executable file not found '
                "in $PATH",
                "Error: failed to copy: httpReadSeeker: failed open: content at https://ghcr.io/v2/mutex-solutions/"
                "charts-mirror/cilium/blobs/sha256:aa not found: not found",
                "Error: proxyconnect tcp: 502; upstream host not found",
                NOT_FOUND % ("cilium", "1.2.4"), NOT_FOUND % ("cilium-x", "1.2.3"),   # another reference
                "Error: ghcr.io/mutex-solutions/charts-mirror/cilium:1.2.3: not found",  # not Helm's sentence
                mine + "\nError: 500 Internal Server Error", mine + " (cached)")):
            self.fake.mirror_error = answer
            self.out += str(n)
            self.fails("cannot tell whether", push=True)
            self.assertEqual(self.fake.pushes(), [], answer)
        self.assertTrue(cm.absent("WARNING: x\n" + mine + "\n\n", "cilium", "1.2.3"))

    def test_killed_run_leaves_the_record_of_what_it_pushed(self):
        """A run that ends without returning (job timeout, cancel) has written the record before every push and
        after it: the nearest a test gets to a kill is an exception that main() does not catch."""
        push = self.fake.helm_push

        def killed(args, env, cwd):
            if "argo-cd" in args[0]:
                raise KeyboardInterrupt
            return push(args, env, cwd)
        self.fake.helm_push = killed
        manifest = Path(self.tmp.name, "manifest.yaml")
        manifest.write_text(MANIFEST)
        real, cm.run = cm.run, self.fake
        self.addCleanup(setattr, cm, "run", real)
        with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(KeyboardInterrupt):
            cm.main(["--manifest", str(manifest), "--out", self.out, "--push"])
        got = json.loads(Path(self.out, "charts-mirror.json").read_text())
        self.assertEqual((got["complete"], got["error"]), (False, cm.UNFINISHED))
        rows = {r["name"]: r for r in got["charts"]}
        self.assertEqual((rows["cilium"]["result"], rows["cilium"]["digest"]), ("pushed", self.fake.mirror[("cilium", "1.2.3")][1]))
        self.assertEqual(rows["argo-cd"]["result"], "push attempted, not confirmed")
        table = Path(self.out, "charts-mirror.md").read_text()
        self.assertTrue(table.startswith("**Incomplete run:** " + cm.UNFINISHED), table)
        self.assertIn(rows["cilium"]["digest"], table)

    def test_failed_run_still_records_what_it_reached(self):
        push = self.fake.helm_push
        self.fake.helm_push = lambda args, env, cwd: (
            (1, "Error: 500 Internal Server Error") if "argo-cd" in args[0] else push(args, env, cwd))
        manifest = Path(self.tmp.name, "manifest.yaml")
        manifest.write_text(MANIFEST)
        real, cm.run = cm.run, self.fake
        self.addCleanup(setattr, cm, "run", real)
        with contextlib.redirect_stdout(io.StringIO()) as printed:
            code = cm.main(["--manifest", str(manifest), "--out", self.out, "--push"])
        self.assertEqual(code, 1)
        self.assertIn("FAIL helm push", printed.getvalue())
        got = json.loads(Path(self.out, "charts-mirror.json").read_text())
        self.assertFalse(got["complete"])
        self.assertIn("500 Internal Server Error", got["error"])
        rows = {r["name"]: r for r in got["charts"]}
        self.assertEqual((rows["cilium"]["result"], rows["cilium"]["digest"]), ("pushed", self.fake.mirror[("cilium", "1.2.3")][1]))
        self.assertEqual((rows["argo-cd"]["result"], rows["argo-cd"]["digest"]), ("push attempted, not confirmed", ""))
        self.assertEqual((rows["kamaji"]["result"], rows["kamaji"]["digest"]), ("not published", ""))
        table = Path(self.out, "charts-mirror.md").read_text()
        self.assertTrue(table.startswith("**Incomplete run:** helm push"), table)
        self.assertIn(rows["cilium"]["digest"], table)

    def test_complete_run_is_recorded_as_complete(self):
        manifest = Path(self.tmp.name, "manifest.yaml")
        manifest.write_text(MANIFEST)
        real, cm.run = cm.run, self.fake
        self.addCleanup(setattr, cm, "run", real)
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(cm.main(["--manifest", str(manifest), "--out", self.out]), 0)
        got = json.loads(Path(self.out, "charts-mirror.json").read_text())
        self.assertEqual((got["complete"], got["error"], len(got["charts"])), (True, None, 3))
        self.assertNotIn("Incomplete", Path(self.out, "charts-mirror.md").read_text())

    def test_nothing_is_pushed_when_a_later_chart_fails(self):
        self.fake.tag_commit = "d" * 40
        self.fails("points at", push=True)
        self.assertEqual(self.fake.pushes(), [])

    def test_read_back_must_serve_the_pushed_bytes(self):
        push = self.fake.helm_push

        def tampering(args, env, cwd):
            code, output = push(args, env, cwd)
            key = next(k for k in self.fake.mirror if k[0] == "cilium")
            self.fake.mirror[key] = (tgz("cilium", "1.2.3", {"evil": "x"}), self.fake.mirror[key][1])
            return code, output
        self.fake.helm_push = tampering
        self.fails("serves other bytes", push=True)

    def test_only_mirror_calls_use_the_login(self):
        self.go(push=True)
        for cmd, env, _ in self.fake.calls:
            mirror = any(cm.MIRROR in arg for arg in cmd)
            if cmd[0] == "helm":
                self.assertEqual("HELM_REGISTRY_CONFIG" not in env or "anonymous" not in env["HELM_REGISTRY_CONFIG"], mirror, cmd)


class WorkflowTest(unittest.TestCase):
    def test_only_the_publish_job_may_write_packages_and_push(self):
        text = (ROOT / ".github/workflows/charts-mirror.yml").read_text()
        check, publish = text.split("\n  publish:\n")
        self.assertNotIn("packages: write", check)
        self.assertNotIn("--push", check)
        self.assertNotIn("helm registry login", check)
        self.assertEqual(publish.count("packages: write"), 1)
        self.assertIn("git merge-base --is-ancestor", publish)
        self.assertLess(publish.index("git merge-base --is-ancestor"), publish.index("helm registry login"))
        # The digest record reaches the summary and the artifact also when the publish step failed.
        for step in ("Summarise the digest record", "Upload the digest record"):
            self.assertIn("- name: %s\n        if: always()\n" % step, publish)
        self.assertNotIn("GITHUB_STEP_SUMMARY", publish.split("- name: Summarise the digest record")[0])
        # A missing record does not prove that nothing was pushed (a killed run), so the summary must not say so.
        self.assertNotIn("pushed nothing", publish)
        self.assertIn("No digest record was written.", publish)
        # Both jobs install the same helm, by sha256.
        self.assertEqual(text.count('printf \'%s  %s\\n\' "$HELM_SHA256"'), 2)
        for uses in re.findall(r"uses: (\S+)", text):
            self.assertRegex(uses, r"@[0-9a-f]{40}$")


if __name__ == "__main__":
    unittest.main()
