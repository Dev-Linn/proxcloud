"""Tests of images/vm_catalog.py: sources, field rules, the exact attestation check, the fresh-run guard and the build.

No network and no gh: the registry and the attestation check are fakes; the guard and the ancestry check run against
temporary Git repositories.
"""
import copy
import datetime
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

IMAGES = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(IMAGES))
import vm_artifact  # noqa: E402
import vm_catalog as cat  # noqa: E402
import vm_sanitize  # noqa: E402

FIXTURE = Path(__file__).resolve().parent / "fixtures" / "vm_catalog_gh_verify_cachyos.json"
CACHYOS = "sha256:fbdee4380dcf1eb452deb347dca064fed644943318054976c9c675be744e4c2a"
GIB = 1024 ** 3


def git(cwd, *args):
    return subprocess.run(["git", *args], cwd=cwd, check=True, capture_output=True, text=True,
                          env=dict(os.environ, GIT_AUTHOR_NAME="t", GIT_AUTHOR_EMAIL="t@example.invalid",
                                   GIT_COMMITTER_NAME="t", GIT_COMMITTER_EMAIL="t@example.invalid")).stdout.strip()


def commit(cwd, message):
    git(cwd, "commit", "--allow-empty", "-q", "-m", message)
    return git(cwd, "rev-parse", "HEAD")


class SourceTests(unittest.TestCase):
    def test_entries_list_every_published_package_with_the_owner_stability(self):
        entries, withdrawn = cat.load_sources()
        self.assertEqual({entry["package"]: entry["stability"] for entry in entries}, {
            "proxcloud-vm-ubuntu-2404": "stable", "proxcloud-vm-ubuntu-2604": "stable",
            "proxcloud-vm-ubuntu-2604-k8s": "stable", "proxcloud-vm-debian-12": "stable",
            "proxcloud-vm-debian-13": "stable",
            # D7: preview until their canaries in docs/template-os-baseline.md pass.
            "proxcloud-vm-debian-13-desktop": "preview", "proxcloud-vm-cachyos": "preview",
            "proxcloud-vm-cachyos-desktop": "preview", "proxcloud-vm-ubuntu-2404-desktop": "preview",
            "proxcloud-vm-ubuntu-2604-desktop": "preview"})
        # Every exportable OS has its line; nothing that cannot be exported is listed.
        self.assertEqual({entry["slug"] for entry in entries}, set(vm_sanitize.OS))
        for entry in entries:
            self.assertEqual(entry["default_user"], vm_sanitize.OS[entry["slug"]][3])
            self.assertEqual(entry["min_portal"], "0.15.2")
        self.assertTrue(all(item["digest"].startswith("sha256:") for item in withdrawn))

    def test_the_known_defective_ubuntu_2604_digests_are_withdrawn(self):
        _, withdrawn = cat.load_sources()
        self.assertEqual(len(withdrawn), 10)
        self.assertEqual({item["package"] for item in withdrawn},
                         {"proxcloud-vm-ubuntu-2604", "proxcloud-vm-ubuntu-2604-k8s"})
        doc = (IMAGES.parent / "docs" / "public-vm-sanitization.md").read_text()
        table = doc.split("| Affected tag | Digest |", 1)[1].split("\n\n", 1)[0]
        for item in withdrawn:
            self.assertIn(item["package"] + "@" + item["digest"], table)


class FieldRuleTests(unittest.TestCase):
    def setUp(self):
        self.entries = cat.load_sources()[0]
        self.by = {entry["package"]: entry for entry in self.entries}

    def refused(self, entry):
        with self.assertRaises((ValueError, KeyError, TypeError)):
            cat.check_entry(entry, False)

    def test_each_family_takes_its_slugs_and_refuses_neighbours(self):
        for family, slugs, neighbours in (
                ("ubuntu", ["ubuntu-2804", "ubuntu-2410-desktop"], ["ubuntu-2405", "ubuntu-24.04", "ubuntu-2404-server"]),
                ("debian", ["debian-14", "debian-13-desktop"], ["debian-13-desktopx", "debian-013", "debian"]),
                ("cachyos", ["cachyos", "cachyos-desktop"], ["cachyos-server", "cachyos-2"])):
            for slug in slugs:
                self.assertRegex(slug, "^(?:%s)$" % cat.FAMILIES[family]["slug"])
            for slug in neighbours:
                self.assertNotRegex(slug, "^(?:%s)$" % cat.FAMILIES[family]["slug"])

    def test_a_new_member_of_a_known_family_is_data(self):
        entry = dict(self.by["proxcloud-vm-ubuntu-2404"], package="proxcloud-vm-ubuntu-2804-desktop",
                     slug="ubuntu-2804-desktop", variant="desktop",
                     os_release={"id": "ubuntu", "version_id": "28.04", "build_id": None})
        cat.check_entry(entry, False)

    def test_one_refusal_per_rule(self):
        base = self.by["proxcloud-vm-debian-13"]
        cases = {
            "unknown family": dict(base, family="fedora"),
            "slug not in family": dict(base, slug="debian-13x", package="proxcloud-vm-debian-13x"),
            "os_release mismatch": dict(base, os_release={"id": "debian", "version_id": "12", "build_id": None}),
            "default user": dict(base, default_user="root"),
            "rolling": dict(base, rolling=True),
            "desktop without the suffix": dict(base, variant="desktop"),
            "kubernetes on debian": dict(base, variant="kubernetes", package="proxcloud-vm-debian-13-k8s"),
            "package of another slug": dict(base, package="proxcloud-vm-debian-12"),
            "markup in display_name": dict(base, display_name="<b>Debian</b>"),
            "display_name too long": dict(base, display_name="D" * 49),
            "min_portal pre-release": dict(base, min_portal="0.15.2-rc.1"),
            "min_portal two parts": dict(base, min_portal="0.15"),
            "min_portal leading zero": dict(base, min_portal="00.15.2"),
            "stability": dict(base, stability="beta"),
            "vcpu over the cap": dict(base, min_resources=dict(base["min_resources"], vcpu=9)),
            "float memory": dict(base, min_resources=dict(base["min_resources"], memory_mib=2048.0)),
            "boolean vcpu": dict(base, min_resources=dict(base["min_resources"], vcpu=True)),
            "unknown key": dict(base, extra=1),
            "images in the source": dict(base, images=[]),
            "deprecated reason markup": dict(base, deprecated={"since": "2026-12-01", "reason": "<x>", "replacement": None}),
        }
        for name, entry in cases.items():
            with self.subTest(name):
                self.refused(entry)
        cat.check_entry(dict(base, deprecated={"since": "2026-12-01", "reason": "end of life",
                                               "replacement": "proxcloud-vm-debian-13"}), False)
        missing = dict(base)
        del missing["stability"]
        self.refused(missing)

    def test_the_rolling_family_has_no_version(self):
        entry = self.by["proxcloud-vm-cachyos"]
        self.assertEqual(entry["os_release"], {"id": "cachyos", "version_id": None, "build_id": "rolling"})
        self.assertIs(entry["rolling"], True)
        self.assertIs(self.by["proxcloud-vm-ubuntu-2604-k8s"]["rolling"], False)

    def test_entries_must_be_sorted_and_unique(self):
        with self.assertRaises(ValueError):
            cat.check_entries(list(reversed(self.entries)), False)
        with self.assertRaises(ValueError):
            cat.check_entries(self.entries + [self.entries[-1]], False)

    def test_withdrawn_advisory_links_only_this_repository(self):
        item = {"package": "proxcloud-vm-ubuntu-2604", "digest": "sha256:" + "a" * 64, "since": "2026-11-16",
                "reason": "known issue"}
        cat.check_withdrawn([item, dict(item, digest="sha256:" + "b" * 64,
                                        advisory="https://github.com/mutex-solutions/proxcloud/issues/1")])
        for advisory in ("https://example.com/x", "https://github.com/mutex-solutions/proxcloud-evil/x",
                         "https://github.com/mutex-solutions/proxcloud/../other/x", "javascript:alert(1)"):
            with self.subTest(advisory), self.assertRaises(ValueError):
                cat.check_withdrawn([dict(item, advisory=advisory)])
        with self.assertRaises(ValueError):
            cat.check_withdrawn([item, item])

    def test_trust_hash_covers_exactly_the_trusted_fields(self):
        entry = self.by["proxcloud-vm-cachyos"]
        before = cat.trust_hash(entry)
        for key, value in (("display_name", "Other"), ("stability", "stable"), ("min_portal", "0.16.0"),
                           ("deprecated", {"since": "2026-12-01", "reason": "x", "replacement": None})):
            self.assertEqual(cat.trust_hash(dict(entry, **{key: value})), before, key)
        for key, value in (("default_user", "root"), ("rolling", False), ("slug", "cachyos-desktop"),
                           ("variant", "desktop"), ("family", "debian"), ("package", "x"),
                           ("min_resources", dict(entry["min_resources"], vcpu=4)),
                           ("os_release", dict(entry["os_release"], build_id=None))):
            self.assertNotEqual(cat.trust_hash(dict(entry, **{key: value})), before, key)
        canonical = json.dumps({key: entry[key] for key in cat.TRUSTED}, sort_keys=True, separators=(",", ":"))
        self.assertEqual(before, hashlib.sha256(canonical.encode()).hexdigest())


class AttestedTests(unittest.TestCase):
    """The exact check over recorded `gh attestation verify --format json` output (a real image attestation)."""

    def setUp(self):
        self.good = json.loads(FIXTURE.read_text())
        self.name = "ghcr.io/mutex-solutions/proxcloud-vm-cachyos"

    def mutate(self, change):
        results = copy.deepcopy(self.good)
        change(results[0]["verificationResult"])
        return results

    def refused(self, results, workflow=cat.EXPORT_WORKFLOW, name=None, digest=CACHYOS):
        with self.assertRaises(ValueError):
            cat.attested(results, workflow, name or self.name, digest)

    def test_the_recorded_image_attestation_passes(self):
        cert = cat.attested(self.good, cat.EXPORT_WORKFLOW, self.name, CACHYOS)
        self.assertEqual(cert["sourceRepositoryDigest"], "6109cdead2770e92f1c5e6aae99f7022d19c1cd2")

    def test_san_equal_but_build_signer_different_is_refused(self):
        other = "https://github.com/mutex-solutions/proxcloud/.github/workflows/reusable.yml@refs/heads/main"
        self.refused(self.mutate(lambda r: r["signature"]["certificate"].update(buildSignerURI=other)))

    def test_identities_with_a_suffix_are_refused(self):
        for value in ("https://github.com/mutex-solutions/proxcloud/.github/workflows/vm-artifact-export.yml-evil.yml@refs/heads/main",
                      "https://github.com/mutex-solutions/proxcloud/.github/workflows/vm-artifact-export.yml@refs/heads/main-x"):
            with self.subTest(value):
                self.refused(self.mutate(lambda r: r["signature"]["certificate"].update(
                    subjectAlternativeName=value, buildSignerURI=value, buildConfigURI=value)))

    def test_subject_name_and_digest_must_both_match(self):
        self.refused(self.good, digest="sha256:" + "0" * 64)
        # The export identity also signs runner-chosen evidence digests, under the subject vm-export-evidence.json.
        evidence = self.mutate(lambda r: r["statement"]["subject"][0].update(name="vm-export-evidence.json"))
        self.refused(evidence)
        self.refused(self.good, name="ghcr.io/mutex-solutions/proxcloud-vm-catalog")
        self.refused(self.mutate(lambda r: r["statement"]["subject"].append(r["statement"]["subject"][0])))

    def test_the_rest_of_the_policy(self):
        for key, value in (("sourceRepositoryIdentifier", "1"), ("sourceRepositoryOwnerIdentifier", "1"),
                           ("runnerEnvironment", "self-hosted"), ("buildTrigger", "push"),
                           ("sourceRepositoryRef", "refs/heads/release/v0.15"), ("issuer", "https://example.com")):
            with self.subTest(key):
                self.refused(self.mutate(lambda r: r["signature"]["certificate"].update({key: value})))
        self.refused(self.mutate(lambda r: r["statement"].update(predicateType="https://example.com/v1")))
        self.refused(self.mutate(lambda r: r.pop("statement")))

    def test_the_catalog_identity_is_another_workflow(self):
        # An export attestation is never a catalog attestation, whatever its subject.
        self.refused(self.good, workflow=cat.CATALOG_WORKFLOW)
        catalog = cat.identity(cat.CATALOG_WORKFLOW)

        def as_catalog(r, attempt="1", trigger="schedule"):
            r["signature"]["certificate"].update(subjectAlternativeName=catalog, buildSignerURI=catalog,
                                                 buildConfigURI=catalog, buildTrigger=trigger,
                                                 runInvocationURI=cat.REMOTE + "/actions/runs/5/attempts/" + attempt)
            r["statement"]["subject"][0]["name"] = cat.CATALOG_PACKAGE
        cat.attested(self.mutate(as_catalog), cat.CATALOG_WORKFLOW, cat.CATALOG_PACKAGE, CACHYOS)
        self.refused(self.mutate(lambda r: as_catalog(r, attempt="2")), cat.CATALOG_WORKFLOW, cat.CATALOG_PACKAGE)
        self.refused(self.mutate(lambda r: as_catalog(r, trigger="workflow_run")), cat.CATALOG_WORKFLOW,
                     cat.CATALOG_PACKAGE)

    def test_one_good_result_among_several_passes(self):
        bad = self.mutate(lambda r: r["statement"]["subject"][0].update(name="vm-export-evidence.json"))
        cat.attested(bad + [{"junk": 1}, None] + self.good, cat.EXPORT_WORKFLOW, self.name, CACHYOS)
        self.refused([])
        self.refused({"not": "a list"})

    def test_gh_is_called_with_the_exact_identity_never_the_prefix_flag(self):
        seen = []

        def run(argv, **kwargs):
            seen.append(argv)
            return subprocess.CompletedProcess(argv, 0, stdout=FIXTURE.read_bytes())
        cat.gh_verify("/tmp/m.json", cat.EXPORT_WORKFLOW, run=run)
        argv = seen[0]
        self.assertNotIn("--signer-workflow", argv)
        self.assertEqual(argv[argv.index("--cert-identity") + 1], cat.identity(cat.EXPORT_WORKFLOW))
        for flag in ("--deny-self-hosted-runners", "--source-ref", "--cert-oidc-issuer", "--repo"):
            self.assertIn(flag, argv)
        with self.assertRaises(ValueError):
            cat.gh_verify("/tmp/m.json", cat.EXPORT_WORKFLOW,
                          run=lambda argv, **kw: subprocess.CompletedProcess(argv, 1, stdout=b"[]"))


class GuardTests(unittest.TestCase):
    def setUp(self):
        self.work = tempfile.TemporaryDirectory()
        root = Path(self.work.name)
        self.remote, self.clone = root / "remote.git", root / "clone"
        git(root, "init", "-q", "--bare", "-b", "main", str(self.remote))
        git(root, "clone", "-q", str(self.remote), str(self.clone))
        git(self.clone, "checkout", "-q", "-b", "main")
        self.first = commit(self.clone, "first")
        self.second = commit(self.clone, "second")
        git(self.clone, "push", "-q", "origin", "main")

    def tearDown(self):
        self.work.cleanup()

    def guard(self, sha, attempt="1"):
        return cat.guard({"GITHUB_RUN_ATTEMPT": attempt, "GITHUB_SHA": sha}, remote=str(self.remote), root=self.clone)

    def test_a_first_attempt_at_the_head_passes(self):
        self.assertIsNone(self.guard(self.second))

    def test_a_rerun_is_refused(self):
        for attempt in ("2", "", None):
            with self.subTest(attempt=attempt):
                self.assertIn("re-run", self.guard(self.second, attempt))

    def test_a_commit_that_is_not_the_head_is_refused(self):
        self.assertIn("not the head of main", self.guard(self.first))
        self.assertIn("not the head of main", self.guard(""))

    def test_main_moving_between_the_start_and_the_signature_is_refused(self):
        self.assertIsNone(self.guard(self.second))  # the first step of the job
        third = commit(self.clone, "merged meanwhile")
        git(self.clone, "push", "-q", "origin", "main")
        self.assertIn("not the head of main", self.guard(self.second))  # the step before the signature
        self.assertIsNone(self.guard(third))

    def test_ancestry(self):
        self.assertTrue(cat.ancestor(self.first, self.second, self.clone))
        self.assertTrue(cat.ancestor(self.second, self.second, self.clone))
        self.assertFalse(cat.ancestor(self.second, self.first, self.clone))  # published is newer than this tree
        git(self.clone, "checkout", "-q", "-b", "side", self.first)
        side = commit(self.clone, "diverged")
        self.assertFalse(cat.ancestor(side, self.second, self.clone))
        self.assertFalse(cat.ancestor("f" * 40, self.second, self.clone))  # unknown to git: refused


# ---- the build against a fake registry ------------------------------------------------------------------------

def oci(artifact_type, files):
    """(manifest bytes, {digest: bytes}) of an image-spec v1.0 artifact with these titled layers."""
    blobs, layers = {}, []
    for title, media, body in files:
        digest = "sha256:" + hashlib.sha256(body).hexdigest()
        blobs[digest] = body
        layers.append({"mediaType": media, "digest": digest, "size": len(body),
                       "annotations": {"org.opencontainers.image.title": title}})
    raw = json.dumps({"schemaVersion": 2, "mediaType": cat.OCI_MANIFEST,
                      "config": {"mediaType": artifact_type, "digest": "sha256:" + "4" * 64, "size": 2},
                      "layers": layers}).encode()
    return raw, blobs


def image(slug, build, commit_, kubernetes=None, virtual=5 * GIB, tag=None):
    q = {"kind": "vm-template", "os": slug, "arch": "amd64", "variant": "kubernetes" if kubernetes else "os",
         "source_commit": commit_, "upstream_checksum": "c" * 64, "build_version": build}
    if kubernetes:
        q["kubernetes_version"] = kubernetes
    disk = hashlib.sha256((slug + build).encode()).hexdigest()
    receipt = {"kind": "CleanExportReceipt", "source_identity": "sha256:" + "d" * 64, "source_commit": commit_,
               "run_ref": cat.REMOTE + "/actions/runs/42", "request_sha256": vm_artifact.sha(vm_artifact.encode(q)),
               "disk_sha256": disk, "disk_bytes": 1000, "virtual_size_bytes": virtual,
               "checks": dict.fromkeys(vm_artifact.CHECKS, True)}
    m = dict(q, schema_version=1, image_tag=vm_artifact.image_tag(q), clean_export_receipt=receipt,
             disk={"filename": "disk.qcow2", "format": "qcow2", "sha256": disk, "bytes": 1000,
                   "virtual_size_bytes": virtual})
    vm_artifact.validate(m)
    manifest = vm_artifact.encode(m)
    raw, blobs = oci(vm_artifact.ARTIFACT_TYPE, [
        ("disk.qcow2", "application/x-qemu-disk", b""),
        ("manifest.json", "application/vnd.proxcloud.vm-template.manifest.v1+json", manifest),
        ("SHA256SUMS", "text/plain", vm_artifact.sums(m, manifest))])
    layer = json.loads(raw)
    layer["layers"][0].update(digest="sha256:" + disk, size=1000)  # the disk is never downloaded
    raw = json.dumps(layer).encode()
    return tag or m["image_tag"], raw, blobs


class FakeRegistry:
    def __init__(self):
        self.tags_, self.manifests, self.blobs = {}, {}, {}

    def put(self, repo, tag, raw, blobs):
        self.tags_.setdefault(repo, []).append(tag)
        self.manifests[repo, tag] = raw
        self.blobs.update(blobs)
        return "sha256:" + hashlib.sha256(raw).hexdigest()

    def tags(self, repo):
        return list(self.tags_.get(repo, [])) + ["sha256-" + "1" * 64]

    def manifest(self, repo, reference):
        return self.manifests.get((repo, reference))

    def blob(self, repo, digest, limit):
        body = self.blobs[digest]
        cat.require(len(body) <= limit)
        return body


class FakeVerify:
    """Image attestations: every digest verifies unless refused. Catalog attestations: only those listed."""

    def __init__(self):
        self.refused, self.catalogs, self.calls = set(), {}, []

    def __call__(self, raw, workflow, name, digest):
        self.calls.append((workflow, name, digest))
        cat.require("sha256:" + hashlib.sha256(raw).hexdigest() == digest)
        if workflow == cat.CATALOG_WORKFLOW:
            if digest not in self.catalogs:
                raise ValueError("not attested by vm-catalog.yml")
            return self.catalogs[digest]
        if digest in self.refused:
            raise ValueError("no attestation")
        return {}


class BuildTests(unittest.TestCase):
    def setUp(self):
        self.work = tempfile.TemporaryDirectory()
        self.repo = Path(self.work.name) / "repo"
        self.repo.mkdir()
        git(self.repo, "init", "-q", "-b", "main")
        self.old = commit(self.repo, "old")
        self.head = commit(self.repo, "head")
        self.registry, self.verify = FakeRegistry(), FakeVerify()
        self.env = {"GITHUB_SHA": self.head, "GITHUB_RUN_ID": "77"}
        self.clock = datetime.datetime(2026, 12, 11, 9, 30, tzinfo=datetime.timezone.utc)
        sha = "a" * 40
        self.cachyos = []
        for build in ("20261201000000", "20261202000000", "20261203000000", "20261204000000", "20261205000000",
                      "20261206000000", "20261207000000"):
            self.cachyos.append(self.registry.put("mutex-solutions/proxcloud-vm-cachyos", *image("cachyos", build, sha)))
        for version in ("1.36.7", "1.37.3"):
            self.registry.put("mutex-solutions/proxcloud-vm-ubuntu-2604-k8s",
                              *image("ubuntu-2604", "20261207000000", sha, kubernetes=version, virtual=8 * GIB))

    def tearDown(self):
        self.work.cleanup()

    def build(self, root=IMAGES):
        out = Path(self.work.name) / "out"
        return (*cat.build(self.env, out, self.registry, self.verify, now=lambda: self.clock, root=root,
                           repo_root=self.repo), out)

    def doc(self, out):
        doc = json.loads((out / "catalog.json").read_bytes())
        cat.check_catalog(doc)
        return doc

    def entry(self, doc, package):
        return next(entry for entry in doc["entries"] if entry["package"] == package)

    def test_rebuild_keeps_the_newest_five_per_line_newest_first(self):
        publish, serial, report, out = self.build()
        self.assertTrue(publish)
        self.assertEqual(serial, "20261211093000")
        doc = self.doc(out)
        self.assertEqual((doc["generated_at"], doc["source"]),
                         ("2026-12-11T09:30:00Z", {"repository": cat.REPOSITORY, "commit": self.head,
                                                   "run_ref": cat.REMOTE + "/actions/runs/77"}))
        images = self.entry(doc, "proxcloud-vm-cachyos")["images"]
        self.assertEqual([i["build_version"] for i in images],
                         ["20261207000000", "20261206000000", "20261205000000", "20261204000000", "20261203000000"])
        self.assertEqual(images[0]["digest"], self.cachyos[-1])
        k8s = self.entry(doc, "proxcloud-vm-ubuntu-2604-k8s")["images"]
        self.assertEqual(sorted(i["kubernetes_version"] for i in k8s), ["1.36.7", "1.37.3"])
        self.assertEqual(self.entry(doc, "proxcloud-vm-debian-12")["images"], [])
        self.assertEqual(report, [])
        # Each listed image was checked against the export identity with its own package as the subject name.
        self.assertIn((cat.EXPORT_WORKFLOW, "ghcr.io/mutex-solutions/proxcloud-vm-cachyos", self.cachyos[-1]),
                      self.verify.calls)

    def test_the_output_is_deterministic(self):
        first = (self.build()[3] / "catalog.json").read_bytes()
        second = (self.build()[3] / "catalog.json").read_bytes()
        self.assertEqual(first, second)
        self.assertTrue(first.endswith(b"\n"))

    def test_withdrawn_digests_are_left_out(self):
        root = Path(self.work.name) / "images"
        (root / "vm_catalog").mkdir(parents=True)
        (root / "vm_catalog" / "entries.json").write_bytes((IMAGES / "vm_catalog" / "entries.json").read_bytes())
        withdrawn = [{"package": "proxcloud-vm-cachyos", "digest": self.cachyos[-1], "since": "2026-12-10",
                      "reason": "test withdrawal"}]
        (root / "vm_catalog" / "withdrawn.json").write_text(json.dumps(withdrawn))
        doc = self.doc(self.build(root)[3])
        digests = [i["digest"] for i in self.entry(doc, "proxcloud-vm-cachyos")["images"]]
        self.assertNotIn(self.cachyos[-1], digests)
        self.assertEqual(len(digests), 5)  # the next older one takes its place
        self.assertEqual(doc["withdrawn"], withdrawn)

    def test_an_image_whose_own_attestation_fails_is_left_out_and_named(self):
        self.verify.refused.add(self.cachyos[-1])
        publish, _, report, out = self.build()
        self.assertNotIn(self.cachyos[-1], [i["digest"] for i in self.entry(self.doc(out), "proxcloud-vm-cachyos")["images"]])
        self.assertEqual(len(report), 1)
        self.assertIn("cachyos-os-20261207000000-aaaaaaaaaaaa left out", report[0])

    def test_a_tag_that_is_not_the_contract_tag_is_left_out(self):
        # A re-tag: the digest of an image of another build under this line's newest tag.
        _, raw, blobs = image("cachyos", "20261201000000", "a" * 40)
        self.registry.put("mutex-solutions/proxcloud-vm-cachyos", "cachyos-os-20261208000000-aaaaaaaaaaaa", raw, blobs)
        # And an image of another package pushed here under a tag of this package.
        _, raw, blobs = image("debian-13", "20261209000000", "a" * 40)
        self.registry.put("mutex-solutions/proxcloud-vm-cachyos", "cachyos-os-20261209000000-aaaaaaaaaaaa", raw, blobs)
        _, _, report, out = self.build()
        tags = [i["tag"] for i in self.entry(self.doc(out), "proxcloud-vm-cachyos")["images"]]
        self.assertNotIn("cachyos-os-20261208000000-aaaaaaaaaaaa", tags)
        self.assertNotIn("cachyos-os-20261209000000-aaaaaaaaaaaa", tags)
        self.assertEqual(len(report), 2)

    def test_tampered_contract_files_are_left_out(self):
        tag, raw, blobs = image("cachyos", "20261210000000", "a" * 40)
        sums = next(d for d, b in blobs.items() if b.endswith(b"manifest.json\n"))
        blobs[sums] = b"tampered"  # the fake registry serves other bytes under the digest
        self.registry.put("mutex-solutions/proxcloud-vm-cachyos", tag, raw, blobs)
        _, _, report, out = self.build()
        self.assertNotIn(tag, [i["tag"] for i in self.entry(self.doc(out), "proxcloud-vm-cachyos")["images"]])
        self.assertEqual(len(report), 1)

    def publish_previous(self, doc, attested=True, commit_=None):
        doc = copy.deepcopy(doc)
        if commit_:
            doc["source"]["commit"] = commit_
        raw, blobs = oci(cat.ARTIFACT_TYPE, [("catalog.json", cat.CATALOG_MEDIA, cat.encode(doc))])
        digest = self.registry.put(cat.CATALOG_REPO, "v1", raw, blobs)
        if attested:
            self.verify.catalogs[digest] = {"sourceRepositoryDigest": doc["source"]["commit"],
                                            "runInvocationURI": doc["source"]["run_ref"] + "/attempts/1"}
        return digest

    def test_an_unchanged_catalog_gets_no_new_serial(self):
        doc = self.doc(self.build()[3])
        self.publish_previous(doc, commit_=self.old)
        self.clock += datetime.timedelta(hours=6)
        publish, serial, report, _ = self.build()
        self.assertFalse(publish)
        self.assertEqual(serial, "20261211093000")
        self.assertIn("unchanged", report[-1])

    def test_a_change_gets_a_higher_serial(self):
        doc = self.doc(self.build()[3])
        self.publish_previous(doc, commit_=self.old)
        self.registry.put("mutex-solutions/proxcloud-vm-cachyos", *image("cachyos", "20261210000000", "a" * 40))
        self.clock += datetime.timedelta(hours=6)
        publish, serial, _, _ = self.build()
        self.assertTrue(publish)
        self.assertEqual(serial, "20261211153000")

    def test_the_previous_catalog_is_never_an_input_to_the_content(self):
        doc = self.doc(self.build()[3])
        doc["entries"][0]["images"] = []
        doc["withdrawn"] = []
        self.publish_previous(doc, commit_=self.old)
        self.clock += datetime.timedelta(hours=1)
        publish, _, _, out = self.build()
        self.assertTrue(publish)
        rebuilt = self.doc(out)
        self.assertEqual(len(self.entry(rebuilt, "proxcloud-vm-cachyos")["images"]), 5)
        self.assertEqual(len(rebuilt["withdrawn"]), 10)

    def test_a_published_catalog_of_a_newer_or_diverged_commit_refuses(self):
        doc = self.doc(self.build()[3])
        git(self.repo, "checkout", "-q", "-b", "side", self.old)
        side = commit(self.repo, "side")
        for published in (side, "f" * 40):
            with self.subTest(published=published):
                self.registry.tags_.pop(cat.CATALOG_REPO, None)
                self.publish_previous(doc, commit_=published)
                with self.assertRaisesRegex(ValueError, "not an ancestor"):
                    self.build()
        self.env["GITHUB_SHA"] = self.old  # a re-built older tree, the published one at head
        self.publish_previous(doc, commit_=self.head)
        with self.assertRaisesRegex(ValueError, "not an ancestor"):
            self.build()

    def test_a_serial_that_does_not_increase_refuses(self):
        doc = self.doc(self.build()[3])
        doc["entries"][0]["images"] = []
        self.publish_previous(doc, commit_=self.old)  # the same serial, other content
        with self.assertRaisesRegex(ValueError, "not above"):
            self.build()

    def test_an_unverifiable_v1_is_ignored_and_reported(self):
        doc = self.doc(self.build()[3])
        doc["entries"][0]["images"] = []
        self.publish_previous(doc, attested=False, commit_="f" * 40)  # not attested by vm-catalog.yml
        publish, _, report, _ = self.build()
        self.assertTrue(publish)
        self.assertIn("not verified and is ignored", report[-1])

    def test_an_existing_serial_tag_is_never_replaced(self):
        raw, blobs = oci(cat.ARTIFACT_TYPE, [("catalog.json", cat.CATALOG_MEDIA, b"{}")])
        self.registry.put(cat.CATALOG_REPO, "v1-20261211093000", raw, blobs)
        with self.assertRaisesRegex(ValueError, "never replaced"):
            self.build()

    def test_floor_needs_a_catalog_attested_by_vm_catalog_yml(self):
        doc = self.doc(self.build()[3])
        digest = self.publish_previous(doc, attested=False)
        with self.assertRaises(cat.Unverified):
            cat.current(self.registry, self.verify)
        # Signed by the catalog workflow, but for another commit than the body names: refused too.
        self.verify.catalogs[digest] = {"sourceRepositoryDigest": self.old,
                                        "runInvocationURI": doc["source"]["run_ref"] + "/attempts/1"}
        with self.assertRaises(cat.Unverified):
            cat.current(self.registry, self.verify)
        self.verify.catalogs[digest]["sourceRepositoryDigest"] = doc["source"]["commit"]
        self.assertEqual(cat.current(self.registry, self.verify)["doc"]["serial"], "20261211093000")

    def test_pushed_reads_the_digest_of_the_exported_manifest(self):
        # Synthetic one-entry catalog. The manifest digest below was measured with
        # ORAS 1.3.0 --oci-layout, not computed with the producer under test.
        out = Path(self.work.name)
        entry = {"package": "proxcloud-vm-cachyos", "slug": "cachyos", "family": "cachyos", "variant": "server",
                 "display_name": "CachyOS", "os_release": {"id": "cachyos", "version_id": None, "build_id": "rolling"},
                 "rolling": True, "default_user": "cachyos", "min_resources": {"vcpu": 2, "memory_mib": 2048, "disk_gib": 5},
                 "stability": "preview", "min_portal": "0.15.2", "deprecated": None, "images": []}
        doc = {"schema": 1, "serial": "20280229040506", "generated_at": "2028-02-29T04:05:06Z",
               "source": {"repository": cat.REPOSITORY, "commit": "a" * 40, "run_ref": cat.REMOTE + "/actions/runs/77"},
               "entries": [entry], "withdrawn": []}
        body = cat.encode(doc)
        catalog = out / "catalog.json"
        catalog.write_bytes(body)
        raw = cat.catalog_manifest(body, doc["serial"])
        manifest = out / "manifest.json"
        manifest.write_bytes(raw)
        expected = "sha256:8a5173e3089499ac5607d76d2f6c18f9d944fa91c54d03263c0f3c49769b270c"
        self.assertEqual(cat.pushed(manifest, catalog, doc["serial"]), expected)
        self.assertEqual("sha256:" + hashlib.sha256(raw).hexdigest(), expected)
        with self.assertRaises(ValueError):
            cat.pushed(manifest, catalog, "20280229040507")
        # All these still describe the very same layer. None is the signed
        # byte stream a disconnected reader can recover from the two files.
        changed = json.loads(raw)
        changed["annotations"]["org.opencontainers.image.created"] = "2028-02-29T04:05:07Z"
        for label, other in {
            "trailing newline": raw + b"\n",
            "field order": json.dumps(json.loads(raw), sort_keys=True, separators=(",", ":")).encode(),
            "push time": json.dumps(changed, separators=(",", ":")).encode(),
            "config size": raw.replace(b'"size":2}', b'"size":3}'),
            "over limit": raw + b" " * cat.MAX_SMALL,
        }.items():
            with self.subTest(change=label), self.assertRaises(ValueError):
                manifest.write_bytes(other)
                cat.pushed(manifest, catalog, doc["serial"])
        manifest.write_bytes(raw)
        catalog.write_bytes(body + b" ")
        with self.assertRaises(ValueError):
            cat.pushed(manifest, catalog, doc["serial"])

    def test_manifest_requires_the_validated_catalog_time(self):
        doc = self.doc(self.build()[3])
        for bad in (dict(doc, generated_at="2026-12-11T09:30:01Z"), dict(doc, serial="20260230000000")):
            with self.assertRaises(ValueError):
                cat.catalog_manifest(cat.encode(bad), bad["serial"])
        for body in (b"", b"{}", cat.encode(doc) + b" " * cat.MAX_CATALOG):
            with self.assertRaises(ValueError):
                cat.catalog_manifest(body, doc["serial"])

    def test_the_bundle_file_is_bounded_and_a_sigstore_bundle(self):
        path = Path(self.work.name) / "bundle.json"
        path.write_text(json.dumps({"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json"}))
        cat.check_bundle(path)
        for body in (json.dumps({"mediaType": "text/plain"}), "x" * (cat.MAX_BUNDLE + 1), "[]"):
            path.write_text(body)
            with self.subTest(body=body[:20]), self.assertRaises((ValueError, KeyError, AttributeError)):
                cat.check_bundle(path)


class RegistryTests(unittest.TestCase):
    def test_a_redirect_drops_the_token_and_must_stay_on_https(self):
        import urllib.request
        handler = cat._Redirect()
        request = urllib.request.Request("https://ghcr.io/v2/x/blobs/sha256:00", headers={"Authorization": "Bearer t"})
        new = handler.redirect_request(request, None, 307, "", {}, "https://pkg-containers.githubusercontent.com/x")
        self.assertIsNone(new.get_header("Authorization"))
        with self.assertRaises(ValueError):
            handler.redirect_request(request, None, 307, "", {}, "http://pkg-containers.githubusercontent.com/x")


if __name__ == "__main__":
    unittest.main(verbosity=2)
