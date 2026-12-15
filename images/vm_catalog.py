#!/usr/bin/env python3
"""The VM catalog producer (docs/vm-catalog.md). Stdlib only, like vm_artifact.py.

Run by .github/workflows/vm-catalog.yml, a hosted-only workflow that takes no input: the catalog is rebuilt from
images/vm_catalog/{entries,withdrawn}.json at the workflow's commit and from registry reads it verifies itself. The
previous catalog is never an input to the content; it is read (after its own attestation verified) only to stop an
unchanged catalog, to refuse a tree older than the published one and to keep the serial increasing.

  guard        exit 1 on a re-run (GITHUB_RUN_ATTEMPT != 1) or when GITHUB_SHA is no longer the head of main
  build        rebuild the catalog into --out; prints the step outputs publish= and serial=
  pushed       check the exact ORAS export against --catalog and --serial; print the digest of --manifest
  attested     the exact attestation check of a local manifest file (--manifest, --workflow, --subject, --bundle)
  bundle       check the attestation bundle file that is pushed as v1-<serial>-bundle (--file)
  pointer      exit 1 unless an anonymous read of v1 is the digest --digest
  trust-hash   each entry's approval hash (docs/vm-catalog.md)
  floor        the serial of the verified current v1, for the portal's compiled floor
"""
import argparse
import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import urllib.error
import urllib.parse
import urllib.request

IMAGES = Path(__file__).resolve().parent
sys.path.insert(0, str(IMAGES))
import vm_artifact as contract  # noqa: E402
import vm_sanitize  # noqa: E402

REPOSITORY = "mutex-solutions/proxcloud"
REMOTE = "https://github.com/" + REPOSITORY
REPOSITORY_ID, OWNER_ID = "1429848902", "341487370"
ISSUER = "https://token.actions.githubusercontent.com"
EXPORT_WORKFLOW, CATALOG_WORKFLOW = "vm-artifact-export.yml", "vm-catalog.yml"
TRIGGERS = {EXPORT_WORKFLOW: ("workflow_dispatch",), CATALOG_WORKFLOW: ("workflow_dispatch", "schedule")}
SLSA = "https://slsa.dev/provenance/v1"
REGISTRY = "ghcr.io"
OWNER = "mutex-solutions"
CATALOG_REPO = OWNER + "/proxcloud-vm-catalog"
CATALOG_PACKAGE = REGISTRY + "/" + CATALOG_REPO
POINTER = "v1"
ARTIFACT_TYPE = "application/vnd.proxcloud.vm-catalog.v1+json"
CATALOG_MEDIA = "application/vnd.proxcloud.vm-catalog.catalog.v1+json"
BUNDLE_MEDIA = "application/vnd.dev.sigstore.bundle.v0.3+json"
OCI_MANIFEST = "application/vnd.oci.image.manifest.v1+json"
TITLE = "org.opencontainers.image.title"
MAX_CATALOG = 256 * 1024
MAX_BUNDLE = 64 * 1024
MAX_SMALL = 65536
PER_LINE = 5
GIB = 1024 ** 3
RUN_REF = r"https://github\.com/mutex-solutions/proxcloud/actions/runs/[1-9][0-9]{0,19}"
K8S = r"[1-9][0-9]{0,2}\.(?:0|[1-9][0-9]{0,2})\.(?:0|[1-9][0-9]{0,2})"
CORE = r"(?:0|[1-9][0-9]{0,3})\.(?:0|[1-9][0-9]{0,3})\.(?:0|[1-9][0-9]{0,3})"
PLAIN = r"[A-Za-z0-9 .,:;()/+_'-]{1,200}"
ADVISORY = r"https://github\.com/mutex-solutions/proxcloud/[A-Za-z0-9._/#-]{1,300}"

# The family table: a mirror of the portal's (internal/templateupdates/family.go). The catalog chooses a family; it
# cannot make one. Slug grammar, default user and whether a Kubernetes line exists are code, here and in the portal.
FAMILIES = {
    "ubuntu": {"slug": r"ubuntu-[0-9]{2}(?:04|10)(?:-desktop)?", "user": "ubuntu", "kubernetes": True},
    "debian": {"slug": r"debian-[1-9][0-9]?(?:-desktop)?", "user": "debian", "kubernetes": False},
    "cachyos": {"slug": r"cachyos(?:-desktop)?", "user": "cachyos", "kubernetes": False},
}
CAPS = {"vcpu": (1, 8), "memory_mib": (512, 16384), "disk_gib": (1, 100)}
ENTRY = ("package", "slug", "family", "variant", "display_name", "os_release", "rolling", "default_user",
         "min_resources", "stability", "min_portal", "deprecated")
# The approval hash covers what decides what a template is, never presentation or gating.
TRUSTED = ("package", "slug", "family", "variant", "os_release", "default_user", "rolling", "min_resources")
IMAGE = ("tag", "digest", "build_version", "manifest_sha256", "disk_sha256", "disk_bytes", "virtual_size_bytes",
         "source_commit", "run_ref")

require = contract.require
match = contract.match
keys = contract.keys
decode = contract.decode
sha = contract.sha


def identity(workflow):
    return "%s/.github/workflows/%s@refs/heads/main" % (REMOTE, workflow)


def encode(obj):
    return contract.encode(obj)


def is_int(value, low, high):
    return type(value) is int and low <= value <= high


def date(value):
    require(match(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", value))
    datetime.date.fromisoformat(value)


def stamp(value):
    """A 14-digit serial or build version that is a real UTC time."""
    require(match(r"[0-9]{14}", value))
    return datetime.datetime.strptime(value, "%Y%m%d%H%M%S")


def os_release(family, slug):
    """What the family derives from the slug: the catalog must state exactly this."""
    base = slug.removesuffix("-desktop")
    if family == "ubuntu":
        return {"id": "ubuntu", "version_id": base[7:9] + "." + base[9:11], "build_id": None}
    if family == "debian":
        return {"id": "debian", "version_id": base[7:], "build_id": None}
    return {"id": "cachyos", "version_id": None, "build_id": "rolling"}


def check_image(entry, image, kubernetes):
    keys(image, set(IMAGE) | ({"kubernetes_version"} if kubernetes else set()))
    require(match(r"sha256:[0-9a-f]{64}", image["digest"]) and match(r"[0-9a-f]{40}", image["source_commit"]))
    require(all(match(r"[0-9a-f]{64}", image[key]) for key in ("manifest_sha256", "disk_sha256")))
    stamp(image["build_version"])
    require(is_int(image["disk_bytes"], 1, contract.MAX_DISK_BYTES - 1))
    require(is_int(image["virtual_size_bytes"], contract.MIN_VIRTUAL_BYTES, contract.MAX_VIRTUAL_BYTES))
    require(image["virtual_size_bytes"] >= entry["min_resources"]["disk_gib"] * GIB)
    require(match(RUN_REF, image["run_ref"]))
    line = "k8s-" + image["kubernetes_version"] if kubernetes else "os"
    require(not kubernetes or match(K8S, image["kubernetes_version"]))
    require(image["tag"] == "%s-%s-%s-%s" % (entry["slug"], line, image["build_version"], image["source_commit"][:12]))
    return line


def check_entry(entry, with_images):
    """The field rules of a catalog entry (docs/vm-catalog.md); with_images: as published, else as in entries.json."""
    keys(entry, set(ENTRY) | ({"images"} if with_images else set()))
    slug, family, variant = entry["slug"], entry["family"], entry["variant"]
    require(family in FAMILIES and match(FAMILIES[family]["slug"], slug))
    require(variant in ("server", "desktop", "kubernetes") and (variant == "desktop") == slug.endswith("-desktop"))
    kubernetes = variant == "kubernetes"
    require(not kubernetes or FAMILIES[family]["kubernetes"])
    require(entry["package"] == "proxcloud-vm-" + slug + ("-k8s" if kubernetes else ""))
    require(match(r"[A-Za-z0-9 .()+-]{1,48}", entry["display_name"]))
    keys(entry["os_release"], {"id", "version_id", "build_id"})
    require(entry["os_release"] == os_release(family, slug))
    require(entry["rolling"] is (entry["os_release"]["version_id"] is None))
    require(entry["default_user"] == FAMILIES[family]["user"])
    keys(entry["min_resources"], set(CAPS))
    require(all(is_int(entry["min_resources"][key], *bounds) for key, bounds in CAPS.items()))
    require(entry["stability"] in ("stable", "preview") and match(CORE, entry["min_portal"]))
    deprecated = entry["deprecated"]
    if deprecated is not None:
        keys(deprecated, {"since", "reason", "replacement"})
        date(deprecated["since"])
        require(match(PLAIN, deprecated["reason"]))
        require(deprecated["replacement"] is None or match(r"proxcloud-vm-[a-z0-9-]{1,64}", deprecated["replacement"]))
    if with_images:
        images = entry["images"]
        require(type(images) is list)
        lines = [check_image(entry, image, kubernetes) for image in images]
        require(all(lines.count(line) <= PER_LINE for line in lines))
        require(len({image["digest"] for image in images}) == len(images))
        order = [(image["build_version"], image["tag"]) for image in images]
        require(order == sorted(order, reverse=True))  # newest first


def check_withdrawn(items):
    require(type(items) is list and len(items) <= 512)
    for item in items:
        keys(item, {"package", "digest", "since", "reason"}, {"advisory"})
        require(match(r"proxcloud-vm-[a-z0-9-]{1,64}", item["package"]) and match(r"sha256:[0-9a-f]{64}", item["digest"]))
        date(item["since"])
        require(match(PLAIN, item["reason"]))
        require("advisory" not in item or (match(ADVISORY, item["advisory"]) and ".." not in item["advisory"]))
    require(len({item["digest"] for item in items}) == len(items))


def check_entries(entries, with_images):
    require(type(entries) is list and 1 <= len(entries) <= 64)
    for entry in entries:
        check_entry(entry, with_images)
    packages = [entry["package"] for entry in entries]
    require(packages == sorted(set(packages)))  # unique and sorted


def check_catalog(doc):
    """A whole catalog.json, closed: an unknown or missing field anywhere refuses it."""
    keys(doc, {"schema", "serial", "generated_at", "source", "entries", "withdrawn"})
    require(type(doc["schema"]) is int and doc["schema"] == 1)
    require(doc["generated_at"] == stamp(doc["serial"]).strftime("%Y-%m-%dT%H:%M:%SZ"))
    keys(doc["source"], {"repository", "commit", "run_ref"})
    require(doc["source"]["repository"] == REPOSITORY and match(r"[0-9a-f]{40}", doc["source"]["commit"]))
    require(match(RUN_REF, doc["source"]["run_ref"]))
    check_entries(doc["entries"], True)
    check_withdrawn(doc["withdrawn"])


def load_sources(root=IMAGES):
    """entries.json and withdrawn.json, checked; only exportable OSes are listed (vm_sanitize.OS)."""
    entries = decode((root / "vm_catalog" / "entries.json").read_bytes())
    withdrawn = decode((root / "vm_catalog" / "withdrawn.json").read_bytes())
    check_entries(entries, False)
    check_withdrawn(withdrawn)
    for entry in entries:
        require(entry["slug"] in vm_sanitize.OS and entry["default_user"] == vm_sanitize.OS[entry["slug"]][3])
    return entries, withdrawn


def trust_hash(entry):
    canonical = json.dumps({key: entry[key] for key in TRUSTED}, sort_keys=True, separators=(",", ":"),
                           ensure_ascii=False)
    return hashlib.sha256(canonical.encode("utf-8")).hexdigest()


# ---- the exact attestation check -------------------------------------------------------------------------------

def attested(results, workflow, name, digest):
    """The certificate of one verified result that is exactly this workflow on main and exactly this subject.

    gh attestation verify --signer-workflow builds an unescaped prefix regex, so it is never relied on: gh runs with
    --cert-identity (an exact SAN match) and this function checks again, over its JSON, the SAN and the Build Signer
    URI, the repository and owner ids, a hosted runner, the trigger, and the one subject's name and digest."""
    want = identity(workflow)
    require(type(results) is list and match(r"sha256:[0-9a-f]{64}", digest))
    subject = [{"name": name, "digest": {"sha256": digest[7:]}}]
    for result in results:
        try:
            cert = result["verificationResult"]["signature"]["certificate"]
            statement = result["verificationResult"]["statement"]
            ok = (cert["subjectAlternativeName"] == want and cert["buildSignerURI"] == want
                  and cert["buildConfigURI"] == want and cert["issuer"] == ISSUER
                  and cert["sourceRepositoryURI"] == REMOTE and cert["sourceRepositoryRef"] == "refs/heads/main"
                  and cert["sourceRepositoryIdentifier"] == REPOSITORY_ID
                  and cert["sourceRepositoryOwnerIdentifier"] == OWNER_ID
                  and cert["runnerEnvironment"] == "github-hosted" and cert["buildTrigger"] in TRIGGERS[workflow]
                  and match(r"[0-9a-f]{40}", cert["sourceRepositoryDigest"])
                  and match(RUN_REF + "/attempts/[1-9][0-9]{0,3}", cert["runInvocationURI"])
                  # A re-run signs the old run's commit: a catalog is trusted from a first attempt only.
                  and (workflow != CATALOG_WORKFLOW or cert["runInvocationURI"].endswith("/attempts/1"))
                  and statement["predicateType"] == SLSA and statement["subject"] == subject)
        except (KeyError, TypeError):
            continue
        if ok:
            return cert
    raise ValueError("no attestation of %s for this subject" % workflow)


def gh_verify(path, workflow, bundle=None, run=subprocess.run):
    """gh attestation verify of a local file (its sha256 is the OCI digest of a manifest file), as JSON."""
    argv = ["gh", "attestation", "verify", str(path), "--repo", REPOSITORY, "--cert-oidc-issuer", ISSUER,
            "--cert-identity", identity(workflow), "--source-ref", "refs/heads/main", "--deny-self-hosted-runners",
            "--format", "json"] + (["--bundle", str(bundle)] if bundle else [])
    done = run(argv, capture_output=True, timeout=180)
    require(done.returncode == 0)
    return decode(done.stdout)


def verify_manifest(raw, workflow, name, digest, bundle=None):
    """The exact attestation check of the manifest bytes `raw` (whose sha256 is `digest`)."""
    require("sha256:" + sha(raw) == digest)
    with tempfile.TemporaryDirectory() as work:
        path = Path(work) / "manifest.json"
        path.write_bytes(raw)
        return attested(gh_verify(path, workflow, bundle), workflow, name, digest)


# ---- registry reads ----------------------------------------------------------------------------------------------

class _Redirect(urllib.request.HTTPRedirectHandler):
    """A blob redirects to storage on another host: follow it over HTTPS only, and never with the registry token."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        require(newurl.startswith("https://"))
        new = super().redirect_request(req, fp, code, msg, headers, newurl)
        if new is not None:
            new.remove_header("Authorization")
        return new


class Registry:
    """Reads of ghcr.io: anonymous, or with Basic credentials (the job token) for the catalog package."""

    def __init__(self, credentials=None):
        self.credentials = credentials
        self.tokens = {}
        self.opener = urllib.request.build_opener(_Redirect())

    def get(self, url, headers, limit):
        try:
            response = self.opener.open(urllib.request.Request(url, headers=headers), timeout=60)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            body = response.read(limit + 1)
            require(len(body) <= limit)
            return response.status, body, response.headers

    def token(self, repo):
        if repo not in self.tokens:
            query = urllib.parse.urlencode({"service": REGISTRY, "scope": "repository:%s:pull" % repo})
            headers = {}
            if self.credentials:
                import base64
                headers["Authorization"] = "Basic " + base64.b64encode(":".join(self.credentials).encode()).decode()
            status, body, _ = self.get("https://%s/token?%s" % (REGISTRY, query), headers, MAX_SMALL)
            require(status == 200)
            token = decode(body)["token"]
            require(type(token) is str and 0 < len(token) <= 16384 and "\n" not in token and "\r" not in token)
            self.tokens[repo] = token
        return {"Authorization": "Bearer " + self.tokens[repo]}

    def tags(self, repo):
        found, url = [], "https://%s/v2/%s/tags/list?n=1000" % (REGISTRY, repo)
        for _ in range(50):
            status, body, headers = self.get(url, self.token(repo), 4 * 1024 ** 2)
            require(status == 200)
            page = decode(body)
            require(page.get("name") == repo and type(page.get("tags")) is list)
            found += [tag for tag in page["tags"] if type(tag) is str]
            link = re.fullmatch(r'<(/v2/[^>]+)>; *rel="next"', headers.get("Link", "") or "")
            if not link:
                return found
            require(link[1].startswith("/v2/%s/tags/list?" % repo))
            url = "https://" + REGISTRY + link[1]
        raise ValueError("too many pages of tags")

    def manifest(self, repo, reference):
        """The manifest bytes, or None when the registry says the tag or the repository does not exist."""
        headers = dict(self.token(repo), Accept=OCI_MANIFEST)
        status, body, _ = self.get("https://%s/v2/%s/manifests/%s" % (REGISTRY, repo, reference), headers, MAX_SMALL)
        if status == 404:
            errors = decode(body).get("errors")
            require(type(errors) is list and errors and all(
                type(error) is dict and error.get("code") in ("MANIFEST_UNKNOWN", "NAME_UNKNOWN") for error in errors))
            return None
        require(status == 200)
        return body

    def blob(self, repo, digest, limit):
        require(match(r"sha256:[0-9a-f]{64}", digest))
        status, body, _ = self.get("https://%s/v2/%s/blobs/%s" % (REGISTRY, repo, digest), self.token(repo), limit)
        require(status == 200 and "sha256:" + sha(body) == digest)
        return body


def layers(raw, artifact_type, titles):
    """{title: layer} of an OCI image manifest of this artifact type with exactly these titled layers."""
    oci = decode(raw)
    require(type(oci) is dict and oci.get("schemaVersion") == 2 and oci.get("mediaType") == OCI_MANIFEST)
    require((oci.get("artifactType") or (oci.get("config") or {}).get("mediaType")) == artifact_type)
    found = oci.get("layers")
    require(type(found) is list and len(found) == len(titles))
    by_title = {}
    for layer in found:
        require(type(layer) is dict and type(layer.get("annotations")) is dict)
        title = layer["annotations"].get(TITLE)
        require(title in titles and title not in by_title and layer.get("mediaType") == titles[title])
        require(match(r"sha256:[0-9a-f]{64}", layer.get("digest")) and is_int(layer.get("size"), 1, 2 ** 40))
        by_title[title] = layer
    return by_title


# ---- the build ---------------------------------------------------------------------------------------------------

def tag_line(entry, tag):
    """(update line, build version) of a contract tag of this entry's package, else None."""
    if entry["variant"] == "kubernetes":
        found = re.fullmatch(re.escape(entry["slug"]) + r"-k8s-(" + K8S + r")-([0-9]{14})-[0-9a-f]{12}", tag)
    else:
        found = re.fullmatch(re.escape(entry["slug"]) + r"-os-()([0-9]{14})-[0-9a-f]{12}", tag)
    try:
        return (found[1] or "os", stamp(found[2]).strftime("%Y%m%d%H%M%S")) if found else None
    except ValueError:
        return None


def image_record(entry, tag, raw, digest, registry, verify):
    """The catalog's record of one published image, or ValueError: contract, hashes and its own attestation."""
    repo = OWNER + "/" + entry["package"]
    found = layers(raw, contract.ARTIFACT_TYPE, {"disk.qcow2": "application/x-qemu-disk", "SHA256SUMS": "text/plain",
                                                 "manifest.json": "application/vnd.proxcloud.vm-template.manifest.v1+json"})
    manifest_raw = registry.blob(repo, found["manifest.json"]["digest"], MAX_SMALL)
    m = decode(manifest_raw)
    contract.validate(m)
    # The tag must be the one the contract derives (ImageTagFor) in this very package: a re-tag cannot move a
    # digest to another line.
    require(contract.plan(m)["reference"] == "%s/%s:%s" % (REGISTRY, repo, tag))
    require(found["disk.qcow2"]["digest"] == "sha256:" + m["disk"]["sha256"] and found["disk.qcow2"]["size"] == m["disk"]["bytes"])
    require(registry.blob(repo, found["SHA256SUMS"]["digest"], MAX_SMALL) == contract.sums(m, manifest_raw))
    # The subject name rules out the export identity's evidence attestations (subject vm-export-evidence.json).
    verify(raw, EXPORT_WORKFLOW, REGISTRY + "/" + repo, digest)
    image = {"tag": tag, "digest": digest, "build_version": m["build_version"], "manifest_sha256": sha(manifest_raw),
             "disk_sha256": m["disk"]["sha256"], "disk_bytes": m["disk"]["bytes"],
             "virtual_size_bytes": m["disk"]["virtual_size_bytes"], "source_commit": m["source_commit"],
             "run_ref": m["clean_export_receipt"]["run_ref"]}
    if entry["variant"] == "kubernetes":
        image["kubernetes_version"] = m["kubernetes_version"]
    check_image(entry, image, entry["variant"] == "kubernetes")
    return image


def collect(entry, registry, verify, withdrawn, report):
    """The newest PER_LINE published images of each update line of the entry that are not withdrawn and verify."""
    repo = OWNER + "/" + entry["package"]
    lines = {}
    for tag in registry.tags(repo):
        found = tag_line(entry, tag)
        if found:
            lines.setdefault(found[0], []).append((found[1], tag))
    images = []
    for line in sorted(lines):
        taken = 0
        for _, tag in sorted(lines[line], reverse=True):
            if taken == PER_LINE:
                break
            raw = registry.manifest(repo, tag)
            if raw is None:
                continue
            digest = "sha256:" + sha(raw)
            if digest in withdrawn or digest in {image["digest"] for image in images}:
                continue
            taken += 1
            try:
                images.append(image_record(entry, tag, raw, digest, registry, verify))
            except (ValueError, KeyError, TypeError) as error:
                report.append("%s:%s left out (%s)" % (entry["package"], tag, error or type(error).__name__))
    return sorted(images, key=lambda image: (image["build_version"], image["tag"]), reverse=True)


class Unverified(Exception):
    pass


def current(registry, verify):
    """The published v1 catalog: None when there is none, {digest, doc} when it verifies, else Unverified."""
    raw = registry.manifest(CATALOG_REPO, POINTER)
    if raw is None:
        return None
    digest = "sha256:" + sha(raw)
    try:
        layer = layers(raw, ARTIFACT_TYPE, {"catalog.json": CATALOG_MEDIA})["catalog.json"]
        require(layer["size"] <= MAX_CATALOG)
        cert = verify(raw, CATALOG_WORKFLOW, CATALOG_PACKAGE, digest)
        doc = decode(registry.blob(CATALOG_REPO, layer["digest"], MAX_CATALOG))
        check_catalog(doc)
        # The body is bound to the signature's statement, not only to the digest.
        require(cert["sourceRepositoryDigest"] == doc["source"]["commit"])
        require(cert["runInvocationURI"] == doc["source"]["run_ref"] + "/attempts/1")
    except (ValueError, KeyError, TypeError) as error:
        raise Unverified("%s: %s" % (digest, error or type(error).__name__))
    return {"digest": digest, "doc": doc}


def guard(env, remote=REMOTE, root=IMAGES.parent):
    """None when this run may sign, else why not: a first attempt, at the commit that is the head of main now."""
    if env.get("GITHUB_RUN_ATTEMPT") != "1":
        return "run attempt %r: a re-run signs nothing (it would sign the old commit); dispatch a new run" % env.get("GITHUB_RUN_ATTEMPT")
    listed = subprocess.run(["git", "ls-remote", "--exit-code", remote, "refs/heads/main"], cwd=root,
                            capture_output=True, text=True, timeout=60)
    head = listed.stdout.split("\t", 1)[0] if listed.returncode == 0 else ""
    if not match(r"[0-9a-f]{40}", head) or head != env.get("GITHUB_SHA"):
        return "%s is not the head of main (%s): this run signs nothing; the next run does" % (env.get("GITHUB_SHA"), head or "unknown")
    return None


def ancestor(commit, sha_, root=IMAGES.parent):
    """True when `commit` is `sha_` or one of its ancestors; False otherwise, also when git cannot tell."""
    require(match(r"[0-9a-f]{40}", commit) and match(r"[0-9a-f]{40}", sha_))
    done = subprocess.run(["git", "merge-base", "--is-ancestor", commit, sha_], cwd=root, capture_output=True, timeout=60)
    return done.returncode == 0


def build(env, out, registry, verify, now=None, root=IMAGES, repo_root=None):
    """Rebuild the catalog. Returns (publish, serial, report); writes out/catalog.json when publish."""
    repo_root = repo_root or root.parent
    entries, withdrawn = load_sources(root)
    sha_, run_id = env.get("GITHUB_SHA", ""), env.get("GITHUB_RUN_ID", "")
    require(match(r"[0-9a-f]{40}", sha_) and match(r"[1-9][0-9]{0,19}", run_id))
    report, gone = [], {item["digest"] for item in withdrawn}
    built = [dict(entry, images=collect(entry, registry, verify, gone, report)) for entry in entries]
    try:
        previous = current(registry, verify)
    except Unverified as error:
        report.append("the current %s is not verified and is ignored: %s" % (POINTER, error))
        previous = None
    if previous:
        published = previous["doc"]
        if not ancestor(published["source"]["commit"], sha_, repo_root):
            raise ValueError("the published catalog's commit %s is not an ancestor of %s: this tree is older than, "
                             "or diverged from, what is published" % (published["source"]["commit"], sha_))
        if (published["entries"], published["withdrawn"]) == (built, withdrawn):
            report.append("unchanged: %s stays %s (serial %s)" % (POINTER, previous["digest"], published["serial"]))
            return False, published["serial"], report
    moment = now() if now else datetime.datetime.now(datetime.timezone.utc)
    serial = moment.strftime("%Y%m%d%H%M%S")
    if previous and previous["doc"]["serial"] >= serial:
        raise ValueError("serial %s is not above the published %s (clock or race)" % (serial, previous["doc"]["serial"]))
    if registry.manifest(CATALOG_REPO, POINTER + "-" + serial) is not None:
        raise ValueError("the tag %s-%s exists: never replaced" % (POINTER, serial))
    doc = {"schema": 1, "serial": serial, "generated_at": moment.strftime("%Y-%m-%dT%H:%M:%SZ"),
           "source": {"repository": REPOSITORY, "commit": sha_, "run_ref": REMOTE + "/actions/runs/" + run_id},
           "entries": built, "withdrawn": withdrawn}
    check_catalog(doc)
    raw = encode(doc)
    require(len(raw) <= MAX_CATALOG)
    out.mkdir(mode=0o700, exist_ok=True)
    (out / "catalog.json").write_bytes(raw)
    return True, serial, report


def catalog_manifest(body, serial):
    """Reproduce the pinned ORAS 1.3.0 image-spec v1.0 encoding, including field order and no final newline."""
    require(0 < len(body) <= MAX_CATALOG)
    doc = decode(body)
    check_catalog(doc)
    require(doc["serial"] == serial)
    # A disconnected portal receives the original layer and the detached bundle.
    # Hash the layer as delivered, not a re-serialization of its parsed JSON.
    layer = {"mediaType": CATALOG_MEDIA, "digest": "sha256:" + sha(body), "size": len(body),
             "annotations": {TITLE: "catalog.json"}}
    manifest = {"schemaVersion": 2, "mediaType": OCI_MANIFEST,
                "config": {"mediaType": ARTIFACT_TYPE, "digest": "sha256:" + sha(b"{}"), "size": 2},
                "layers": [layer], "annotations": {"org.opencontainers.image.created": doc["generated_at"]}}
    return json.dumps(manifest, separators=(",", ":")).encode("ascii")


def pushed(manifest_path, catalog_path, serial):
    """Refuse an unreproducible push before signing. The subject is always the actual exported bytes."""
    with Path(manifest_path).open("rb") as stream:
        raw = stream.read(MAX_SMALL + 1)
    require(0 < len(raw) <= MAX_SMALL)
    with Path(catalog_path).open("rb") as stream:
        body = stream.read(MAX_CATALOG + 1)
    if raw != catalog_manifest(body, serial):
        raise ValueError("the exported catalog manifest cannot be reproduced from catalog.json")
    return "sha256:" + sha(raw)


def check_bundle(path):
    raw = Path(path).read_bytes()
    require(0 < len(raw) <= MAX_BUNDLE)
    bundle = decode(raw)
    require(type(bundle) is dict and match(r"application/vnd\.dev\.sigstore\.bundle(?:\.v0\.3)?\+json(?:;version=0\.3)?",
                                           bundle.get("mediaType")))


def summary(lines, env):
    path = env.get("GITHUB_STEP_SUMMARY")
    if path and lines:
        with open(path, "a", encoding="utf-8") as out:
            out.write("".join("- %s\n" % line for line in lines))


def main(argv=None, env=None):
    env = os.environ if env is None else env
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("command", choices=("guard", "build", "pushed", "attested", "bundle", "pointer", "trust-hash",
                                            "floor"))
    parser.add_argument("--out")
    parser.add_argument("--manifest")
    parser.add_argument("--catalog")
    parser.add_argument("--serial")
    parser.add_argument("--workflow", choices=(EXPORT_WORKFLOW, CATALOG_WORKFLOW))
    parser.add_argument("--subject")
    parser.add_argument("--bundle")
    parser.add_argument("--file")
    parser.add_argument("--digest")
    a = parser.parse_args(argv)
    try:
        if a.command == "guard":
            why = guard(env)
            if why:
                summary(["refused: " + why], env)
                print("::error::" + why, file=sys.stderr)
                return 1
            print("first attempt, at the head of main")
        elif a.command == "build":
            require(a.out is not None and os.path.isabs(a.out))
            registry = Registry((env.get("GITHUB_ACTOR", ""), env["GH_TOKEN"]) if env.get("GH_TOKEN") else None)
            publish, serial, report = build(env, Path(a.out), registry, verify_manifest)
            summary(report, env)
            for line in report:
                print(line, file=sys.stderr)
            print("publish=%s\nserial=%s" % ("true" if publish else "false", serial))
        elif a.command == "pushed":
            print("digest=" + pushed(a.manifest, a.catalog, a.serial))
        elif a.command == "attested":
            raw = Path(a.manifest).read_bytes()
            verify_manifest(raw, a.workflow, a.subject, "sha256:" + sha(raw), a.bundle)
            print("attested by %s for %s" % (identity(a.workflow), a.subject))
        elif a.command == "bundle":
            check_bundle(a.file)
        elif a.command == "pointer":
            raw = Registry().manifest(CATALOG_REPO, POINTER)
            require(raw is not None and "sha256:" + sha(raw) == a.digest)
            print("%s:%s is %s" % (CATALOG_PACKAGE, POINTER, a.digest))
        elif a.command == "trust-hash":
            for entry in load_sources()[0]:
                print(entry["package"], trust_hash(entry))
        else:
            registry = Registry((env.get("GITHUB_ACTOR", ""), env["GH_TOKEN"]) if env.get("GH_TOKEN") else None)
            found = current(registry, verify_manifest)
            require(found is not None)
            print(found["doc"]["serial"])
        return 0
    except Unverified as error:
        print("::error::the current %s is not a verified catalog: %s" % (POINTER, error), file=sys.stderr)
        return 1
    except (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError) as error:
        print("::error::vm_catalog %s refused: %s" % (a.command, error or type(error).__name__), file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
