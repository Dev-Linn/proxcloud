"""update_check_key.py: the key of one release, and the check of the built image, with a stand-in for docker."""
import base64
import gzip
import hashlib
import hmac
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / "update_check_key.py"
# The worked example of the contract: internal/updatecheck/updatecheck_test.go and update-receiver/worker.test.mjs.
MASTER = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
KEY = bytes.fromhex("c144312423eed67980e1405f7b7544b00f58156297ba83dec63dc9e8b52909bb")
KEY_0_17_1 = bytes.fromhex("06c824bb86c2a5da2e6a090fe34eeda38fa84ccd36e92d8112817238de1ba399")
BINARY = b"\x7fELF https://updates.mutex.solutions/v1/proxcloud/check "
CONFIG = b'{"config":{"Entrypoint":["/usr/local/bin/proxcloud-api"]},"history":[{"created_by":"RUN x"}]}'


def answer(version="0.17.0", key=KEY, sent=None):
    """The output of `proxcloud-api update-check`."""
    token = hmac.new(key, b"id:1798000000:nonce", hashlib.sha256).hexdigest() if key else "none: no key"
    return (f"version: {version}\nsigning key: {'present' if key else 'absent'}\nrequest: GET https://x\n"
            f"X-Client-Session: id\nX-Client-Version: {sent or version}\nX-Request-Id: nonce\n"
            f"X-Request-Time: 1798000000\nX-Request-Token: {token}\n")


class UpdateCheckKeyTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.dir = Path(directory.name)

    def script(self, *arguments, master=MASTER, tag="v0.17.0"):
        return subprocess.run([sys.executable, str(SCRIPT), *arguments], capture_output=True, text=True, env={
            "PATH": f"{self.dir}:{os.environ['PATH']}", "UPDATE_CHECK_MASTER": master, "GITHUB_REF_NAME": tag,
            "GITHUB_OUTPUT": str(self.dir / "output")})

    def check(self, said, binary=BINARY, config=CONFIG, compress=False, **kwargs):
        layer = io.BytesIO()
        with tarfile.open(fileobj=layer, mode="w") as tar:
            entry = tarfile.TarInfo("usr/local/bin/proxcloud-api")
            entry.size = len(binary)
            tar.addfile(entry, io.BytesIO(binary))
        layer = gzip.compress(layer.getvalue()) if compress else layer.getvalue()
        with tarfile.open(self.dir / "saved.tar", "w") as tar:
            for name, data in (("blobs/sha256/layer", layer), ("blobs/sha256/config", config)):
                entry = tarfile.TarInfo(name)
                entry.size = len(data)
                tar.addfile(entry, io.BytesIO(data))
        (self.dir / "said").write_text(said)
        docker = self.dir / "docker"
        docker.write_text(f'#!/bin/sh\nif [ "$1" = save ]; then cp {self.dir}/saved.tar "$3"; else cat {self.dir}/said; fi\n')
        docker.chmod(0o755)
        run = self.script("check", "image", **kwargs)
        self.assertNotIn(KEY.hex(), run.stdout + run.stderr)
        self.assertNotIn(MASTER, run.stdout + run.stderr)
        return run

    def test_each_release_has_its_own_key(self):
        for tag, master, key in (("v0.17.0", MASTER, KEY), ("v0.17.0", MASTER + "\n", KEY), ("v0.17.1", MASTER, KEY_0_17_1)):
            run = self.script("derive", str(self.dir / "key"), tag=tag, master=master)
            self.assertEqual((run.returncode, run.stdout), (0, f"::add-mask::{key.hex()}\n"), run.stderr)
            self.assertEqual((self.dir / "key").read_text(), key.hex())
            self.assertEqual((self.dir / "key").stat().st_mode & 0o777, 0o600)
            self.assertEqual((self.dir / "output").read_text(), f"secret=update_check_key={self.dir}/key\n")
            (self.dir / "output").unlink()

    def test_without_the_master_key_a_release_builds_with_a_warning(self):
        run = self.script("derive", str(self.dir / "key"), master="")
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertIn("::warning::", run.stdout)
        self.assertFalse((self.dir / "key").exists() or (self.dir / "output").exists())

    def test_the_image_signs_as_its_release(self):
        for said, kwargs, problem in (
                (answer(), {}, None),
                (answer("0.17.1", KEY_0_17_1), {"tag": "v0.17.1"}, None),
                (answer(key=None), {}, "does not sign"),                        # a cached build without the key
                (answer(key=KEY_0_17_1), {}, "does not sign"),                  # or with the key of another release
                (answer("0.17.0-dev"), {}, "another version"),
                (answer(sent="0.17.1"), {}, "another version"),
                (answer("0.17.0-dev", None), {"master": "", "tag": "main"}, None),
                (answer("0.17.0-dev"), {"master": "", "tag": "main"}, "must have no signing key")):
            with self.subTest(said=said, **kwargs):
                run = self.check(said, **kwargs)
                self.assertEqual(run.returncode, 1 if problem else 0, run.stdout + run.stderr)
                self.assertIn(problem or "", run.stdout)
                self.assertEqual("::error::" in run.stdout, bool(problem))

    def test_a_readable_key_is_found_wherever_it_is(self):
        master = bytes.fromhex(MASTER)
        for value in (KEY, KEY.hex().encode(), KEY.hex().upper().encode(), base64.b64encode(KEY), base64.urlsafe_b64encode(KEY),
                      base64.b64encode(KEY.hex().encode()), MASTER.encode(), master, base64.b64encode(master)):
            for compress in (False, True):
                with self.subTest(value=value, compress=compress):
                    run = self.check(answer(), binary=BINARY + value, compress=compress)
                    self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
                    self.assertIn("is readable in blobs/sha256/layer", run.stdout)
        for place in ("Env", "Labels"):
            run = self.check(answer(), config=CONFIG + json.dumps({place: "KEY=" + KEY.hex()}).encode())
            self.assertIn("is readable in blobs/sha256/config", run.stdout)
        run = self.check(answer(), binary=BINARY + b"not hexadecimal", master="not hexadecimal")
        self.assertIn("the text of the master key is readable", run.stdout)

    def test_a_blind_search_is_no_proof(self):
        for kwargs in ({"binary": b"\x7fELF"}, {"config": b"{}"}):
            run = self.check(answer(), **kwargs)
            self.assertEqual(run.returncode, 1)
            self.assertIn("it proves nothing", run.stdout)


if __name__ == "__main__":
    unittest.main()
