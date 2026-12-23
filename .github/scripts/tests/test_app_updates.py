#!/usr/bin/env python3
"""The app-updates image (update-receiver/): its pins, its workflow and the workflow an app publishes with. Standard
library only, no network and no Docker daemon. app-updates.yml is capmox.yml with other names, so the two are compared.
"""
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[3]


def read(path):
    return (ROOT / path).read_text(encoding="utf-8")


DOCKERFILE = read("update-receiver/Dockerfile")
WORKFLOW = read(".github/workflows/app-updates.yml")
CAPMOX = read(".github/workflows/capmox.yml")


def jobs(text):
    return text.split("\njobs:\n", 1)[1]


class ImageTests(unittest.TestCase):
    def test_the_bases_are_pinned_and_the_go_version_is_the_one_of_the_product(self):
        froms = re.findall(r"^FROM (\S+)", DOCKERFILE, re.M)
        go = re.search(r"^toolchain go(\S+)$", read("update-receiver/go.mod"), re.M).group(1)
        self.assertEqual(len(froms), 2)
        self.assertRegex(froms[0], rf"^golang:{re.escape(go)}-bookworm@sha256:[0-9a-f]{{64}}$")
        self.assertRegex(froms[1], r"^gcr\.io/distroless/static:nonroot@sha256:[0-9a-f]{64}$")
        self.assertIn(f"\ntoolchain go{go}\n", read("go.mod"))
        job = read(".github/workflows/test.yml").split("\n  update-receiver:\n", 1)[1].split("\n  installer:\n", 1)[0]
        self.assertIn(f"go-version: '{go}'", job)

    def test_one_version_names_the_image_and_the_binary(self):
        self.assertEqual(len(re.findall(r"^ARG VERSION=v[0-9]+\.[0-9]+\.[0-9]+$", DOCKERFILE, re.M)), 1)
        self.assertIn('org.opencontainers.image.version="$VERSION"', DOCKERFILE)
        self.assertIn("-X main.version=$VERSION", DOCKERFILE)

    def test_the_tests_run_before_the_build_and_the_image_runs_as_nobody(self):
        self.assertLess(DOCKERFILE.index("go test ./..."), DOCKERFILE.index("go build "))
        self.assertIn('\nUSER 65532:65532\nEXPOSE 8080 9090\nENTRYPOINT ["/app-updates"]\n', DOCKERFILE)

    def test_the_module_stands_alone(self):
        for path in (ROOT / "update-receiver").glob("*.go"):
            self.assertNotIn('"github.com/mutex-solutions/', path.read_text(encoding="utf-8"), path.name)


class WorkflowTests(unittest.TestCase):
    def test_the_jobs_are_those_of_the_capmox_image(self):
        want = jobs(CAPMOX)
        # What the two builds say about themselves.
        want = re.sub(r"          # The build checks the source archive.*?\n(?=          docker build)", "", want, flags=re.S)
        want = re.sub(r"            echo\n            echo 'Pending: .*?\n.*?\n(?=          } >>)", "", want, flags=re.S)
        for old, new in (("deploy/capmox/Dockerfile", "update-receiver/Dockerfile"), ('"$LOCAL_IMAGE" deploy/capmox ', '"$LOCAL_IMAGE" update-receiver '),
                         ("proxcloud-capmox published; the platform uses it only once its digest is pinned in the BOM",
                          "app-updates published; the service runs it once the infrastructure repository pins this digest"),
                         (r"-pc\.[0-9]+$", "$"), ("proxcloud-capmox", "app-updates"), ("capmox", "app-updates")):
            self.assertIn(old, want)
            want = want.replace(old, new)
        self.assertEqual(jobs(WORKFLOW), want)
        for name in ("TRIVY_VERSION", "TRIVY_SHA256"):
            line = re.search(rf"^  {name}: .+$", CAPMOX, re.M).group(0)
            self.assertIn(line + "\n", WORKFLOW)

    def test_triggers_and_the_token(self):
        self.assertEqual(WORKFLOW.split("\non:\n", 1)[1].split("\npermissions:", 1)[0],
                         '  push:\n    tags: ["app-updates-v*"]\n  pull_request:\n    branches: [main, "release/**"]\n'
                         '    paths: ["update-receiver/**", ".github/scripts/tests/test_app_updates.py", ".github/workflows/app-updates.yml"]\n')
        self.assertIn("\npermissions:\n  contents: read\n", WORKFLOW)
        self.assertNotIn("secrets.", WORKFLOW)


class PublishUpdateTests(unittest.TestCase):
    def test_the_readme_shows_the_workflow_proxcloud_uses(self):
        block = read("update-receiver/README.md").split("```yaml\nname: publish-update\n", 1)[1].split("```", 1)[0]
        ours = re.sub(r"(?m)^#.*\n", "", read(".github/workflows/publish-update.yml")).split("name: publish-update\n", 1)[1]
        self.assertEqual(block.replace("/v1/<app>", "/v1/proxcloud"), ours)

    def test_only_a_person_or_a_release_starts_it_and_no_input_enters_the_script(self):
        flow = read(".github/workflows/publish-update.yml")
        self.assertEqual(re.findall(r"^  (\w+):$", flow.split("\npermissions:", 1)[0], re.M), ["workflow_dispatch"])
        self.assertEqual(re.findall(r"\w[\w-]*: write", flow), ["id-token: write"])
        self.assertNotIn("${{", flow.split("        run: |\n", 1)[1])
        self.assertNotIn("uses:", flow)


if __name__ == "__main__":
    unittest.main(verbosity=2)
