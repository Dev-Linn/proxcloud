#!/usr/bin/env python3
"""The signing key of a release's daily update check (docs/update-check.md), for docker.yml (stdlib only).

Each release has its own key: HMAC-SHA256(UPDATE_CHECK_MASTER, the version without its v). The master key is a
secret of the environment `release` that only this file reads; the image build gets the key of its one release.

  update_check_key.py derive FILE   writes the key of the tag GITHUB_REF_NAME to FILE, hides it in the log and names it
                                    in the step output `secret`. Without UPDATE_CHECK_MASTER: a warning and no output,
                                    and the release never asks for updates.
  update_check_key.py check IMAGE   asks the built image, because BuildKit does not put a secret in its cache key, so a
                                    cache can hand out a build without the key or one with another. With
                                    UPDATE_CHECK_MASTER the image must sign as the tag's version with the tag's key,
                                    and neither the key nor the master key may be in a layer, the history, the labels
                                    or the environment, as bytes, hexadecimal or base64. Without it the image must have
                                    no key.
"""
import base64
import gzip
import hashlib
import hmac
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile

# In every image of the API: the address of the receiver in the binary, and the configuration with the history. A search
# that does not find them is blind.
CONTROLS = {"the binary": b"https://updates.mutex.solutions/v1/proxcloud/check", "the image configuration": b'"Entrypoint"'}


def release_key(master, version):
    """The key of one release. The update service derives the same one."""
    return hmac.new(master.strip().encode(), version.encode(), hashlib.sha256).digest()


def forms(name, raw):
    """{what it is: bytes} of every way to write a secret that anybody would try first."""
    text = raw.hex().encode()
    found = {f"{name} as bytes": raw, f"{name} in hexadecimal": text, f"{name} in capital hexadecimal": text.upper()}
    for what, value in (("", raw), (" of its hexadecimal", text)):
        found[f"{name} in base64{what}"] = base64.b64encode(value).rstrip(b"=")
        found[f"{name} in URL base64{what}"] = base64.urlsafe_b64encode(value).rstrip(b"=")
    return found


def readable(archive, secrets):
    """What `docker save` holds of the secrets, as text for people. The names only, never a value."""
    missing, found = dict(CONTROLS), []
    with tarfile.open(archive) as image:
        for member in image:
            if not member.isfile():
                continue
            data = image.extractfile(member).read()
            if data.startswith(b"\x1f\x8b"):  # the containerd image store saves its layers compressed
                data = gzip.decompress(data)
            found += [f"{what} is readable in {member.name}" for what, value in secrets.items() if value in data]
            missing = {what: value for what, value in missing.items() if value not in data}
    return found + [f"the search did not find {what}: it proves nothing" for what in missing]


def problems(image, tag, master):
    said = subprocess.run(["docker", "run", "--rm", "--network", "none", image, "update-check"],
                          check=True, capture_output=True, text=True).stdout
    print(said)
    got = dict(line.split(": ", 1) for line in said.splitlines() if ": " in line)
    if not master:
        return [] if got.get("signing key") == "absent" else ["this build must have no signing key"]
    version = tag.removeprefix("v")
    key = release_key(master, version)
    found = []
    if got.get("version") != version or got.get("X-Client-Version") != version:
        found.append("the update check would send another version than the tag")
    message = ":".join(got.get(name, "") for name in ("X-Client-Session", "X-Request-Time", "X-Request-Id"))
    want = hmac.new(key, message.encode(), hashlib.sha256).hexdigest()
    if got.get("signing key") != "present" or not hmac.compare_digest(want, got.get("X-Request-Token", "")):
        found.append("the image does not sign with the key of this release")
    secrets = forms("the key of the release", key)
    try:
        secrets |= forms("the master key", bytes.fromhex(master.strip()))
    except ValueError:
        pass  # not hexadecimal: the text below is all there is
    secrets["the text of the master key"] = master.strip().encode()
    with tempfile.TemporaryDirectory() as directory:
        archive = Path(directory) / "image.tar"
        subprocess.run(["docker", "save", "-o", str(archive), image], check=True)
        return found + readable(archive, secrets)


def main(command, target):
    master = os.environ.get("UPDATE_CHECK_MASTER", "")
    tag = os.environ.get("GITHUB_REF_NAME", "")
    if command == "check":
        found = problems(target, tag, master)
        for problem in found:
            print(f"::error::{problem}")
        return 1 if found else 0
    if command != "derive":
        raise SystemExit(__doc__)
    if not master.strip():
        print("::warning::no UPDATE_CHECK_MASTER secret: this release never asks for updates and is not counted")
        return 0
    key = release_key(master, tag.removeprefix("v")).hex()
    print(f"::add-mask::{key}")
    path = Path(target)
    path.touch(mode=0o600)
    path.write_text(key, encoding="utf-8")
    with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as output:
        output.write(f"secret=update_check_key={path}\n")
    return 0


if __name__ == "__main__":
    if len(sys.argv) != 3:
        raise SystemExit(__doc__)
    raise SystemExit(main(*sys.argv[1:]))
