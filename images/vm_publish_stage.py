#!/usr/bin/env python3
"""Publisher-side authorization of the export job's bundle and bounded ZIP extraction; no
network/subprocess/image parser.

The only accepted producer is the `export` job of the SAME run of .github/workflows/vm-artifact-export.yml
(the publisher is called from that run as a reusable workflow). The hosted workflow supplies API
responses from fixed same-repository endpoints. This module treats those responses and the archive
as data, never as executable code.
"""
import argparse
import datetime
import os
import re
import stat
import struct
import sys
import zipfile

import vm_artifact as contract

REPOSITORY = "mutex-solutions/proxcloud"
EXPORT_WORKFLOW = ".github/workflows/vm-artifact-export.yml"
WORKFLOW_REF = REPOSITORY + "/" + EXPORT_WORKFLOW + "@refs/heads/main"
EXPORT_JOB = "export"
EXPORT_LABELS = ["self-hosted", "linux", "x64", "proxcloud-vm-artifact-export"]
# What `gh attestation verify` must be given to accept only an attestation signed by the export workflow on
# main: without the last two flags a copy of the workflow on any branch of this repository would satisfy it.
VERIFY_FLAGS = "--repo %s --signer-workflow %s/%s --source-ref refs/heads/main" % (REPOSITORY, REPOSITORY, EXPORT_WORKFLOW)
EVIDENCE = "vm-export-evidence.json"
CLOCK_SKEW = datetime.timedelta(minutes=5)  # Between the export runner's clock and GitHub's.
MEMBERS = {"disk.qcow2": contract.MAX_DISK_BYTES - 1, "manifest.json": 65536, "SHA256SUMS": 65536}
MAX_PAYLOAD_BYTES = sum(MEMBERS.values())
MAX_ARCHIVE_BYTES = MAX_PAYLOAD_BYTES + 1024 ** 2
MAX_METADATA_BYTES = 1024 ** 2
NAME = (r"vm-export-(ubuntu-2404|ubuntu-2604|debian-12|debian-13|debian-13-desktop|cachyos|cachyos-desktop"
        r"|ubuntu-2404-desktop|ubuntu-2604-desktop)-([0-9]{14})-([0-9a-f]{12})")
# Separate, narrower selector for the accepted Kubernetes node template lines (Ubuntu 26.04 only).
K8S_NAME = r"vm-k8s-export-(ubuntu-2604)-([0-9]{14})-([0-9a-f]{12})"
# The Kubernetes versions accepted for publication: an explicit allowlist, kept equal to the sanitizer's
# (vm_sanitize.K8S_VERSIONS) and the copy policy's (k8s_copy_policy.K8S_VERSIONS) by a test.
K8S_VERSIONS = ("1.35.10", "1.35.11", "1.35.12", "1.36.6", "1.36.7", "1.36.8", "1.37.2", "1.37.3", "1.37.4")


def selector(name):
    """(os, build_version, source_prefix, variant) or refusal; never a free-form variant."""
    require(type(name) is str)
    for pattern, variant in ((NAME, "os"), (K8S_NAME, "kubernetes")):
        found = re.fullmatch(pattern, name, flags=re.ASCII)
        if found is not None:
            datetime.datetime.strptime(found[2], "%Y%m%d%H%M%S")
            return found[1], found[2], found[3], variant
    require(False)


def manifest_matches(manifest, selected):
    """The manifest says what was dispatched, at the commit and in the run that publish it."""
    require(manifest["variant"] == selected["variant"] and manifest["os"] == selected["os"])
    require(manifest["build_version"] == selected["build_version"])
    require(manifest["source_commit"] == selected["publisher_sha"])
    require(manifest.get("kubernetes_version") == selected["kubernetes_version"])
    require(manifest["clean_export_receipt"]["run_ref"] ==
            "https://github.com/%s/actions/runs/%d" % (REPOSITORY, selected["run_id"]))


def require(ok):
    if not ok:
        raise ValueError("staging publication refused")


def positive(value):
    return type(value) is int and 0 < value <= 10 ** 20 - 1


def inputs(run_id, run_attempt, artifact_name, manifest_sha, disk_sha, publisher_sha, repository, workflow_ref,
           variant, os_name, kubernetes_version):
    """variant, os_name and kubernetes_version are the DISPATCH inputs ("none" or "" for a native export): the
    artifact name the export job reports must stand for exactly what was dispatched, at this commit."""
    require(contract.match(r"[1-9][0-9]{0,19}", run_id) and contract.match(r"[1-9][0-9]{0,3}", run_attempt))
    require(repository == REPOSITORY and workflow_ref == WORKFLOW_REF)  # The caller workflow, on main.
    require(all(contract.match(r"[0-9a-f]{64}", value) for value in (manifest_sha, disk_sha)))
    require(contract.match(r"[0-9a-f]{40}", publisher_sha))
    named_os, build_version, source_prefix, named_variant = selector(artifact_name)
    version = "" if kubernetes_version == "none" else kubernetes_version
    require((variant, os_name) == (named_variant, named_os) and publisher_sha.startswith(source_prefix))
    require(version in K8S_VERSIONS if variant == "kubernetes" else version == "")
    return dict(run_id=int(run_id), run_attempt=int(run_attempt), artifact_name=artifact_name, manifest_sha=manifest_sha,
                disk_sha=disk_sha, publisher_sha=publisher_sha, os=os_name, build_version=build_version,
                source_prefix=source_prefix, variant=variant, kubernetes_version=version or None)


def export_job(jobs, selected):
    """The one `export` job of this run attempt, concluded success on the export runner. The publisher runs
    inside the same run, so the run itself is still in progress: the job, not the run, is what completed.
    A job kept from an earlier attempt (re-run of failed jobs only) reports that attempt's number."""
    require(type(jobs) is dict and type(jobs.get("total_count")) is int and type(jobs.get("jobs")) is list)
    require(0 < jobs["total_count"] == len(jobs["jobs"]) <= 100)  # One page holds every job: none is hidden.
    require(all(type(row) is dict for row in jobs["jobs"]))
    found = [row for row in jobs["jobs"] if row.get("name") == EXPORT_JOB]
    require(len(found) == 1)
    job = found[0]
    require(positive(job.get("id")) and job.get("run_id") == selected["run_id"])
    require(job.get("head_sha") == selected["publisher_sha"] and job.get("labels") == EXPORT_LABELS)
    require(job.get("status") == "completed" and job.get("conclusion") == "success")
    require(type(job.get("run_attempt")) is int and 1 <= job["run_attempt"] <= selected["run_attempt"])
    return job["id"]


def authorize(workflow, run, jobs, listing, selected, now=None):
    """Bind exactly one unexpired artifact of the exact name to the successful export job of this run."""
    require(type(workflow) is dict and positive(workflow.get("id")))
    require(workflow.get("path") == EXPORT_WORKFLOW and workflow.get("state") == "active")
    require(type(run) is dict and run.get("id") == selected["run_id"])
    require(run.get("workflow_id") == workflow["id"] and run.get("path") == EXPORT_WORKFLOW)
    require(run.get("event") == "workflow_dispatch" and run.get("head_branch") == "main")
    # This very run, this very attempt, still running: a completed run cannot be calling the publisher.
    require(run.get("status") == "in_progress" and run.get("conclusion") is None)
    require(type(run.get("run_attempt")) is int and run["run_attempt"] == selected["run_attempt"])
    require(run.get("head_sha") == selected["publisher_sha"])
    # The build time in the name (and so in the tag) is this run's: not before it was created, not in the future.
    require(type(run.get("created_at")) is str)
    created = datetime.datetime.strptime(run["created_at"], "%Y-%m-%dT%H:%M:%SZ")
    built = datetime.datetime.strptime(selected["build_version"], "%Y%m%d%H%M%S")
    now = now or datetime.datetime.now(datetime.timezone.utc).replace(tzinfo=None)
    require(created - CLOCK_SKEW <= built <= now + CLOCK_SKEW)
    repo, head = run.get("repository"), run.get("head_repository")
    require(type(repo) is dict and type(head) is dict and positive(repo.get("id")))
    require(repo.get("full_name") == head.get("full_name") == REPOSITORY and repo["id"] == head.get("id"))
    export_job(jobs, selected)
    # The listing is asked for the exact name: other artifacts of the run (the public evidence) are not in it.
    require(type(listing) is dict and type(listing.get("total_count")) is int and listing["total_count"] == 1)
    rows = listing.get("artifacts")
    require(type(rows) is list and len(rows) == 1 and type(rows[0]) is dict)
    artifact = rows[0]
    require(positive(artifact.get("id")) and artifact.get("name") == selected["artifact_name"])
    require(artifact.get("expired") is False)
    require(type(artifact.get("size_in_bytes")) is int and 0 < artifact["size_in_bytes"] <= MAX_ARCHIVE_BYTES)
    artifact_id = artifact["id"]
    require(artifact.get("archive_download_url") ==
            "https://api.github.com/repos/%s/actions/artifacts/%s/zip" % (REPOSITORY, artifact_id))
    producer = artifact.get("workflow_run")
    require(type(producer) is dict and producer.get("id") == selected["run_id"])
    require(producer.get("repository_id") == producer.get("head_repository_id") == repo["id"])
    require(producer.get("head_branch") == "main" and producer.get("head_sha") == selected["publisher_sha"])
    return artifact_id


def zip_members(archive):
    """Validate every member before creating a destination or writing payload bytes."""
    rows = archive.infolist()
    require(len(rows) == len(MEMBERS) and {row.filename for row in rows} == MEMBERS.keys())
    require(not archive.comment)
    for row in rows:
        require(row.orig_filename == row.filename and row.filename in MEMBERS)
        require(not row.is_dir() and not (row.flag_bits & 1))
        mode = row.external_attr >> 16
        require(stat.S_IFMT(mode) in (0, stat.S_IFREG) and not (row.external_attr & 0x10))
        require(row.compress_type in (zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED))
        require(0 < row.file_size <= MEMBERS[row.filename] and 0 < row.compress_size <= MAX_ARCHIVE_BYTES)
        # The producer should upload with compression-level: 0. Do not admit a high-ratio bomb.
        require(row.file_size <= row.compress_size * 100)
    require(sum(row.file_size for row in rows) <= MAX_PAYLOAD_BYTES)
    return rows


def zip_directory_bound(raw, size):
    """Bound central-directory allocation before stdlib ZipFile reads it (ZIP64 too)."""
    require(size >= 22)
    raw.seek(size - 22)
    end = struct.unpack("<4s4H2IH", raw.read(22))
    require(end[0] == b"PK\x05\x06" and end[1:3] == (0, 0) and end[7] == 0)
    count_disk, count, directory_bytes, offset = end[3:7]
    boundary = size - 22
    # ZIP64 may appear even if only the offset, rather than the entry count, needs it.
    if size >= 42:
        raw.seek(size - 42)
        locator = raw.read(20)
        if locator[:4] == b"PK\x06\x07":
            signature, disk, position, disks = struct.unpack("<4sIQI", locator)
            require(disk == 0 and disks == 1 and 0 <= position <= size - 98)
            raw.seek(position)
            record = struct.unpack("<4sQ2H2I4Q", raw.read(56))
            require(record[0] == b"PK\x06\x06" and record[1] == 44 and record[4:6] == (0, 0))
            require(position + 56 == size - 42)
            count_disk, count, directory_bytes, offset = record[6:10]
            boundary = position
    require(count_disk == count == len(MEMBERS) and 0 < directory_bytes <= 65536)
    require(0 <= offset and offset + directory_bytes == boundary)
    raw.seek(0)


def extract(archive_path, staging_dir):
    """Use fixed basenames and exclusive writes, never ZipFile.extract/extractall."""
    require(os.path.isabs(archive_path) and os.path.isabs(staging_dir))
    archive_fd = os.open(archive_path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(archive_fd, "rb") as raw:
        before = os.fstat(raw.fileno())
        require(stat.S_ISREG(before.st_mode) and before.st_nlink == 1 and 0 < before.st_size <= MAX_ARCHIVE_BYTES)
        zip_directory_bound(raw, before.st_size)
        with zipfile.ZipFile(raw) as archive:
            rows = zip_members(archive)
            os.mkdir(staging_dir, 0o700)  # A pre-existing destination, including a symlink, is refused.
            directory = os.open(staging_dir, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
            try:
                for row in rows:
                    flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW
                    out_fd = os.open(row.filename, flags, 0o600, dir_fd=directory)
                    with os.fdopen(out_fd, "wb") as out, archive.open(row) as source:
                        count = 0
                        while True:
                            block = source.read(min(1024 ** 2, row.file_size - count + 1))
                            if not block:
                                break
                            count += len(block)
                            require(count <= row.file_size and count <= MEMBERS[row.filename])
                            out.write(block)
                        require(count == row.file_size)  # ZipFile also checks CRC at EOF.
            finally:
                os.close(directory)
        after = os.fstat(raw.fileno())
        require((before.st_size, before.st_mtime_ns, before.st_ctime_ns) ==
                (after.st_size, after.st_mtime_ns, after.st_ctime_ns))


def publication_plan(staging_dir, selected):
    require(os.path.isabs(staging_dir))
    fd = os.open(staging_dir, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        require(set(os.listdir(fd)) == MEMBERS.keys())
        manifest = contract.verify(fd, selected["manifest_sha"], selected["disk_sha"])
    finally:
        os.close(fd)
    # A native name never admits a K8s manifest (or vice versa); K8s is limited to K8S_VERSIONS (inputs()).
    manifest_matches(manifest, selected)
    plan = contract.plan(manifest)  # Keep this local helper's acceptance gates false.
    plan.update(package=plan["reference"].split(":", 1)[0], source_commit=manifest["source_commit"],
                expected_manifest_sha256=selected["manifest_sha"], expected_disk_sha256=selected["disk_sha"])
    plan["argv"][2:2] = ["--annotation", "org.opencontainers.image.source=https://github.com/" + REPOSITORY,
                           "--annotation", "org.opencontainers.image.revision=" + manifest["source_commit"]]
    return plan


def push_argv(plan, exported):
    """The plan's `oras push`, made to write the manifest it pushes to the absolute path `exported`."""
    require(os.path.isabs(exported) and plan["argv"][:2] == ["oras", "push"])
    return plan["argv"][:2] + ["--export-manifest", exported] + plan["argv"][2:]


def pushed_digest(exported, plan):
    """The OCI digest of THIS push: the sha256 of the manifest bytes ORAS pushed. Never what the tag
    resolves to afterwards (another writer could have moved a tag in between). The manifest must name the
    two pinned files."""
    with os.fdopen(os.open(exported, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as source:
        require(stat.S_ISREG(os.fstat(source.fileno()).st_mode))
        raw = source.read(65537)
    require(0 < len(raw) <= 65536)
    layers = contract.decode(raw)["layers"]
    require(type(layers) is list and len(layers) == len(MEMBERS) and all(type(layer) is dict for layer in layers))
    require({"sha256:" + plan["expected_manifest_sha256"], "sha256:" + plan["expected_disk_sha256"]}
            <= {layer.get("digest") for layer in layers})
    return "sha256:" + contract.sha(raw)


def evidence_text(path, expected_sha, plan, selected):
    """The export job's public evidence record, as the hosted job downloaded it: exactly the bytes whose
    sha256 the export job reported (and the `attest` job attested), about exactly this publication."""
    require(contract.match(r"[0-9a-f]{64}", expected_sha) and os.path.isabs(path))
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as source:
        require(stat.S_ISREG(os.fstat(source.fileno()).st_mode))
        raw = source.read(MAX_METADATA_BYTES + 1)
    require(0 < len(raw) <= MAX_METADATA_BYTES and contract.sha(raw) == expected_sha)
    record = contract.decode(raw)
    require(record["kind"] == "VmExportEvidence" and record["reference"] == plan["reference"])
    require((record["run_id"], record["source_commit"]) == (selected["run_id"], selected["publisher_sha"]))
    require((record["bundle"]["manifest_sha256"], record["bundle"]["disk_sha256"]) ==
            (plan["expected_manifest_sha256"], plan["expected_disk_sha256"]))
    return raw.decode("ascii")


def public_reference(selected, package, digest):
    """package@digest of a published bundle; the package is the one the artifact name stands for."""
    expected = "ghcr.io/%s-vm-%s%s" % (REPOSITORY, selected["os"], "-k8s" if selected["variant"] == "kubernetes" else "")
    require(package == expected and contract.match(r"sha256:[0-9a-f]{64}", digest))
    return package + "@" + digest


def final_summary(plan, reference, evidence):
    """The run's last word, written by the job that pulled the digest without any credential."""
    verify = ("python3 images/vm_artifact.py verify --staging-dir \"$PWD/pull\" --expected-manifest-sha256 %s "
              "--expected-disk-sha256 %s" % (plan["expected_manifest_sha256"], plan["expected_disk_sha256"]))
    return "\n".join((
        "## VM image published, attested and verified by an anonymous pull", "",
        "| | |", "|---|---|",
        "| Package | `%s` |" % plan["package"], "| Tag | `%s` |" % plan["reference"].split(":", 1)[1],
        "| OCI digest | `%s` |" % reference.split("@", 1)[1],
        "| manifest.json sha256 | `%s` |" % plan["expected_manifest_sha256"],
        "| disk.qcow2 sha256 | `%s` |" % plan["expected_disk_sha256"],
        "| Source commit | `%s` |" % plan["source_commit"], "",
        "This job held no registry credential: it pulled the digest as anyone can and re-checked the three files.", "",
        "Verify it yourself:", "", "```text",
        "gh attestation verify oci://%s %s" % (reference, VERIFY_FLAGS),
        "oras pull --output pull %s" % reference, verify,
        "gh attestation verify %s %s" % (EVIDENCE, VERIFY_FLAGS), "```", "",
        "The QCOW2 is for a hypervisor import, not `docker run`. No `latest` tag, no deployment, no provider pin "
        "was changed.", "",
        "## Evidence record of the export (`%s`, attested by its sha256)" % EVIDENCE, "", "```json", evidence + "```", ""))


def absent_tag(status, body):
    """Only an explicit registry unknown-manifest/name 404 authorizes a first push."""
    require(status == 404)
    value = contract.decode(body)
    require(type(value) is dict and type(value.get("errors")) is list and value["errors"])
    require(all(type(error) is dict and error.get("code") in ("MANIFEST_UNKNOWN", "NAME_UNKNOWN")
                for error in value["errors"]))


def metadata_file(directory, name):
    fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        with contract.local_file(fd, name, MAX_METADATA_BYTES) as source:
            return contract.decode(source.read(MAX_METADATA_BYTES + 1))
    finally:
        os.close(fd)


ENVIRONMENT = ("EXPORT_RUN_ID", "EXPORT_RUN_ATTEMPT", "ARTIFACT_NAME", "EXPECTED_MANIFEST_SHA256", "EXPECTED_DISK_SHA256",
               "PUBLISHER_SHA", "PUBLISHER_REPOSITORY", "PUBLISHER_WORKFLOW_REF", "EXPORT_VARIANT", "EXPORT_OS",
               "EXPORT_KUBERNETES_VERSION")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("check-inputs", "authorize", "unpack", "reference", "pulled"))
    parser.add_argument("--metadata-dir")
    parser.add_argument("--archive")
    parser.add_argument("--staging-dir")
    parser.add_argument("--evidence")
    args = parser.parse_args(argv)
    try:
        selected = inputs(*(os.environ.get(key, "") for key in ENVIRONMENT))
        if args.command in ("reference", "pulled"):
            reference = public_reference(selected, os.environ.get("PACKAGE", ""), os.environ.get("DIGEST", ""))
            if args.command == "reference":
                print(reference)
            else:  # The anonymous pull holds exactly the three pinned files of this artifact name.
                require(args.staging_dir is not None)
                plan = publication_plan(args.staging_dir, selected)
                require(plan["package"] == reference.split("@", 1)[0])
                evidence = evidence_text(args.evidence, os.environ.get("EVIDENCE_SHA256", ""), plan, selected)
                print(final_summary(plan, reference, evidence), end="")
        elif args.command == "authorize":
            require(args.metadata_dir is not None and os.path.isabs(args.metadata_dir))
            artifact_id = authorize(*(metadata_file(args.metadata_dir, name) for name in
                                      ("workflow.json", "run.json", "jobs.json", "artifacts.json")), selected)
            print("artifact_id=%s\nmax_archive_bytes=%s" % (artifact_id, MAX_ARCHIVE_BYTES))
        elif args.command == "unpack":
            require(args.archive is not None and args.staging_dir is not None)
            extract(args.archive, args.staging_dir)
            print(contract.encode(publication_plan(args.staging_dir, selected)).decode(), end="")
        return 0
    except (OSError, ValueError, TypeError, KeyError, RecursionError, EOFError, RuntimeError, struct.error, zipfile.BadZipFile):
        print("staging publication refused: inputs, authority, archive or pinned bundle invalid", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
