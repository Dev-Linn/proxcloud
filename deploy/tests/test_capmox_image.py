#!/usr/bin/env python3
"""The proxcloud-capmox image (deploy/capmox): source pin, patches, build and workflow. Standard library plus PyYAML.

  python3 deploy/tests/test_capmox_image.py

No cluster, registry or Docker daemon: the Dockerfile, its patches and .github/workflows/capmox.yml are read as
text and compared with the pins they must keep (the installer's versions, the BOM, the clusterctl image's builder and
gate, the provenance action of the VM image export).
"""
import hashlib
from pathlib import Path
import re
import unittest

import yaml

ROOT = Path(__file__).resolve().parents[2]
IMAGE = ROOT / "deploy/capmox"
DOCKERFILE = (IMAGE / "Dockerfile").read_text()
WORKFLOW = (ROOT / ".github/workflows/capmox.yml").read_text()
CLUSTERCTL_DOCKERFILE = (ROOT / "deploy/clusterctl/Dockerfile").read_text()
CLUSTERCTL_WORKFLOW = (ROOT / ".github/workflows/clusterctl.yml").read_text()
VERSIONS = yaml.safe_load((ROOT / "installer/playbooks/group_vars/all/versions.yml").read_text())["pc_versions"]
BOM = yaml.safe_load((ROOT / "deploy/platform/platform-bom.yaml").read_text())
UPSTREAM = "https://github.com/ionos-cloud/cluster-api-provider-proxmox"
PATCHES = ["capmox-%s-go-proxmox-v0.12.0.patch" % VERSIONS["capmox"], "capmox-%s-modules.patch" % VERSIONS["capmox"],
           "capmox-%s-delete-identity.patch" % VERSIONS["capmox"]]
VERSION = re.compile(r"^v[0-9]+\.[0-9]+\.[0-9]+-pc\.[0-9]+$")


def label():
    return re.search(r'org\.opencontainers\.image\.version="([^"]+)"', DOCKERFILE).group(1)


class PinTests(unittest.TestCase):
    def test_the_source_and_the_bases_are_pinned_by_sha256(self):
        self.assertEqual(re.findall(r"^ADD --checksum=sha256:[0-9a-f]{64} \\\n    (https://\S+) (\S+)$", DOCKERFILE, flags=re.M),
                         [("%s/archive/refs/tags/%s.tar.gz" % (UPSTREAM, VERSIONS["capmox"]), "/src/capmox.tar.gz")])
        self.assertEqual(len(re.findall(r"^ADD ", DOCKERFILE, flags=re.M)), 1)
        froms = re.findall(r"^FROM (.+)$", DOCKERFILE, flags=re.M)
        self.assertEqual(len(froms), 2)
        # One builder for both images: a Go fix reaches the two with one digest.
        self.assertEqual(froms[0], re.search(r"^FROM (golang@sha256:[0-9a-f]{64}) AS go$", CLUSTERCTL_DOCKERFILE, flags=re.M).group(1) + " AS build")
        self.assertRegex(froms[1], r"^gcr\.io/distroless/static@sha256:[0-9a-f]{64}$")
        for item in ("curl", "wget", ":latest", "apk add", "apt-get"):
            self.assertNotIn(item, DOCKERFILE)

    def test_the_patches_are_the_pinned_bytes(self):
        self.assertEqual(sorted(path.name for path in (IMAGE / "patches").iterdir()), sorted(PATCHES))
        self.assertIn("\nCOPY %s /src/\n" % " ".join("patches/" + name for name in PATCHES), DOCKERFILE)
        applied = []
        for name in PATCHES:
            digest = hashlib.sha256((IMAGE / "patches" / name).read_bytes()).hexdigest()
            self.assertIn('echo "%s  %s" | sha256sum -c -; \\\n' % (digest, name), DOCKERFILE)
            applied.append(DOCKERFILE.index("git apply ../%s;" % name))
        # Checked before they are applied, and applied before anything is tested or built.
        positions = [DOCKERFILE.index("sha256sum -c -"), DOCKERFILE.rindex("sha256sum -c -"), *applied,
                     DOCKERFILE.index("go test ./"), DOCKERFILE.index("go build -o /out/manager")]
        self.assertEqual(positions, sorted(positions))

    def test_the_upstream_patch_is_pull_request_978_and_nothing_else(self):
        text = (IMAGE / "patches" / PATCHES[0]).read_text()
        self.assertEqual(re.findall(r"^From ([0-9a-f]{40}) ", text, flags=re.M),
                         ["b56b69007b7ed085c5af098f21fda42359f2b4c6", "26a50a4a41f823b2a5c77483cbc1c82b844621ec"])
        self.assertEqual(sorted(set(re.findall(r"^\+\+\+ b/(\S+)$", text, flags=re.M))),
                         ["go.mod", "go.sum", "internal/inject/inject_test.go", "pkg/proxmox/goproxmox/api_client.go",
                          "pkg/proxmox/goproxmox/api_client_test.go"])
        self.assertIn("\n-\tgithub.com/luthermonson/go-proxmox v0.8.2\n+\tgithub.com/luthermonson/go-proxmox v0.12.0\n", text)
        # The one source file it changes outside tests only swaps the deprecated constructor.
        source = text.split("diff --git a/pkg/proxmox/goproxmox/api_client.go")[1].split("diff --git ")[0]
        changed = re.findall(r"^[+-](?![+-])\s*(.*)$", source, flags=re.M)
        self.assertEqual(len(changed), 10)
        for line in changed:
            self.assertRegex(line, r"^node := (\(&proxmox\.Node\{\}\)\.New\(c\.Client, |c\.Client\.NodeRef\()[A-Za-z.]+\)$")
        # Its regression test asks the delete path for both messages of /cluster/nextid.
        for wording in ('"VM %d already exists"', '"guest ID %d is already in use"'):
            self.assertIn(wording, text)

    def test_the_module_patch_changes_only_go_mod_and_go_sum(self):
        text = (IMAGE / "patches" / PATCHES[1]).read_text()
        self.assertEqual(re.findall(r"^(?:---|\+\+\+) (\S+)$", text, flags=re.M), ["a/go.mod", "b/go.mod", "a/go.sum", "b/go.sum"])
        wanted = dict(re.findall(r"\b(GO_PROXMOX|X_NET|X_TEXT)=(v[0-9.]+)", DOCKERFILE))
        self.assertEqual(sorted(wanted), ["GO_PROXMOX", "X_NET", "X_TEXT"])
        # The versions the Trivy gate asked of the clusterctl image.
        self.assertEqual({key: wanted[key] for key in ("X_NET", "X_TEXT")},
                         dict(re.findall(r"\b(X_NET|X_TEXT)=(v[0-9.]+)", CLUSTERCTL_DOCKERFILE)))
        for module, version in (("net", wanted["X_NET"]), ("text", wanted["X_TEXT"])):
            self.assertRegex(text, r"(?m)^\+\tgolang\.org/x/%s %s // indirect$" % (module, re.escape(version)))
            for suffix in ("", "/go.mod"):
                self.assertRegex(text, r"(?m)^\+golang\.org/x/%s %s%s h1:[A-Za-z0-9+/]{43}=$" % (module, re.escape(version), suffix))
        for line in re.findall(r"^[+-](?![+-])(.*)$", text.split("--- a/go.sum")[0], flags=re.M):
            self.assertRegex(line, r"^\tgolang\.org/x/[a-z]+ v[0-9.]+ // indirect$")

    def test_the_identity_patch_changes_only_the_delete_and_its_test(self):
        text = (IMAGE / "patches" / PATCHES[2]).read_text()
        self.assertEqual(re.findall(r"^\+\+\+ b/(\S+)$", text, flags=re.M),
                         ["internal/service/vmservice/delete.go", "internal/service/vmservice/delete_test.go", "pkg/proxmox/client.go",
                          "pkg/proxmox/goproxmox/api_client.go", "pkg/proxmox/goproxmox/api_client_test.go",
                          "pkg/proxmox/proxmoxtest/mock_client.go"])
        self.assertIn("\n+\tcsiDiskOwnerID = 9999\n", text)
        # Its test runs in the build, with one case for each answer the machine's VM ID can give.
        for case in ("vm 9999 is never deleted", "id is free", "another vm by its uuid", "no provider id, another name",
                     "own vm, renamed by hand", "own vm, destroy still running", "own vm, destroy failed, no task",
                     "destroy ends between the reads, by uuid", "another vm has the id",
                     "not readable after an accepted delete"):
            self.assertIn('{name: "%s"' % case, text)

    def test_the_binary_is_built_from_the_patched_source_and_says_which_modules_it_links(self):
        env = DOCKERFILE.split("\nENV CGO_ENABLED=0 ", 1)[1].split("\n\n", 1)[0].replace("\\\n", " ").split()
        for item in ("GOTOOLCHAIN=local", "GOWORK=off", 'GOFLAGS="-mod=readonly', '-trimpath"', "GONOSUMDB=", "GONOPROXY=",
                     "GOPRIVATE=", "GOINSECURE=", "GOPROXY=https://proxy.golang.org", "GOSUMDB=sum.golang.org"):
            self.assertIn(item, env)
        for item in ("go get", "go mod", "-mod=mod", "-mod=vendor", "GOFLAGS=-"):
            self.assertNotIn(item, DOCKERFILE)
        self.assertIn("tar -xzf ../capmox.tar.gz --strip-components=1; \\\n", DOCKERFILE)
        self.assertIn("go test ./internal/inject/... ./internal/service/vmservice/... ./pkg/proxmox/...; \\\n", DOCKERFILE)
        self.assertIn('go build -o /out/manager -ldflags "-s -w" ./cmd/main.go; \\\n', DOCKERFILE)
        for module, variable in (("github.com/luthermonson/go-proxmox", "GO_PROXMOX"), ("golang.org/x/net", "X_NET"),
                                 ("golang.org/x/text", "X_TEXT")):
            self.assertIn('grep -q "%s[[:space:]]$%s[[:space:]]" /out/manager.modules' % (module, variable), DOCKERFILE)
        self.assertIn("GO_PROXMOX=v0.12.0 ", DOCKERFILE)

    def test_the_runtime_is_upstreams_and_the_version_names_the_provider_version(self):
        self.assertIn("\nRUN --network=none /out/manager --help ", DOCKERFILE)
        self.assertIn('\nCOPY --from=build /out/manager /manager\nUSER 65532:65532\nENTRYPOINT ["/manager"]\n', DOCKERFILE)
        self.assertRegex(label(), VERSION)
        # The provider version every other pin names (capi.*.infrastructure, the clusterctl inventory) leads the tag.
        self.assertTrue(label().startswith(VERSIONS["capmox"] + "-pc."))
        for side in ("seed", "workload"):
            self.assertEqual(BOM["capi"][side]["infrastructure"], "proxmox:" + VERSIONS["capmox"])
        # The pin follows the published build, so the source may be ahead of it and never behind.
        package, tag = BOM["images"]["capmox"].split("@")[0].rsplit(":", 1)
        self.assertEqual(package, "ghcr.io/mutex-solutions/proxcloud-capmox")
        self.assertRegex(tag, VERSION)
        self.assertEqual(tag.rsplit(".", 1)[0], label().rsplit(".", 1)[0])
        self.assertLessEqual(int(tag.rsplit(".", 1)[1]), int(label().rsplit(".", 1)[1]))


class WorkflowTests(unittest.TestCase):
    def setUp(self):
        self.check, rest = WORKFLOW.split("\n  check:\n", 1)[1].split("\n  publish:\n", 1)
        self.publish, self.attest = rest.split("\n  attest:\n", 1)

    def test_actions_are_sha_pins_already_used_elsewhere(self):
        used = re.findall(r"uses: (\S+)", WORKFLOW)
        self.assertEqual(len(used), 6)
        pinned = re.findall(r"uses: ([A-Za-z0-9_./-]+@[0-9a-f]{40}) # v\S+", WORKFLOW)
        self.assertEqual(used, pinned)
        elsewhere = CLUSTERCTL_WORKFLOW + (ROOT / ".github/workflows/vm-artifact-export.yml").read_text()
        for pin in pinned:
            self.assertIn("uses: " + pin, elsewhere)

    def test_triggers_and_least_privilege(self):
        triggers = WORKFLOW.split("\non:\n", 1)[1].split("\npermissions:", 1)[0]
        self.assertEqual(triggers, '  push:\n    tags: ["proxcloud-capmox-v*"]\n  pull_request:\n'
                                   '    branches: [main, "release/**"]\n    paths: ["deploy/capmox/**", '
                                   '"deploy/tests/test_capmox_image.py", ".github/workflows/capmox.yml"]\n')
        self.assertIn("\npermissions:\n  contents: read\n", WORKFLOW)
        self.assertEqual(re.findall(r"^\s+[a-z-]+: write$", self.check + self.publish, flags=re.M), ["      packages: write"])
        self.assertEqual(re.findall(r"^\s+[a-z-]+: write$", self.attest, flags=re.M),
                         ["      id-token: write", "      attestations: write", "      packages: write"])
        # Everything but the runner of `check`, an expression that test_ci_outside.py holds to the letter.
        rest = re.sub(r"(?m)^    runs-on: \$\{\{ vars\.CI_OWN_RUNNERS .*\n", "", WORKFLOW)
        for item in ("self-hosted", "secrets.", "continue-on-error", "|| true", "pull_request_target", "workflow_run",
                     "workflow_dispatch", "docker/login-action", "docker/build-push-action", ":latest", "set +e"):
            self.assertNotIn(item, rest)

    def test_pull_request_job_cannot_log_in_or_push(self):
        self.assertTrue(self.check.startswith("    if: github.event_name == 'pull_request'\n"))
        for item in ("permissions:", "docker login", "docker push", "docker tag", "github.token", "GH_TOKEN"):
            self.assertNotIn(item, self.check)

    def test_the_gate_is_the_one_of_the_clusterctl_image(self):
        def gate(text):
            return text.split("      - name: Download and verify official Trivy release", 1)[1].split("      - name: Preserve reports", 1)[0]
        wanted = gate(CLUSTERCTL_WORKFLOW).replace("clusterctl-trivy", "capmox-trivy")
        self.assertEqual(gate(self.check), wanted)
        self.assertEqual(gate(self.publish), wanted)
        self.assertIn('--expected-image-id "$(<result/image-id.txt)" result/scan.json', wanted)
        scan = (ROOT / ".github/workflows/security-scan.yml").read_text()
        for line in re.findall(r"^  TRIVY_(?:VERSION|SHA256): .+$", WORKFLOW, flags=re.M):
            self.assertIn(line + "\n", scan)
        build = "      - name: Build the image locally without publishing\n"
        self.assertIn(self.check.split(build, 1)[1].split("      - name: Preserve reports", 1)[0], self.publish)

    def test_publish_runs_only_on_the_tag_in_this_repository_after_the_gate(self):
        self.assertTrue(self.publish.startswith(
            "    if: github.event_name == 'push' && github.repository == 'mutex-solutions/proxcloud'"
            " && startsWith(github.ref, 'refs/tags/proxcloud-capmox-v')\n"))
        self.assertIn("  PACKAGE: ghcr.io/mutex-solutions/proxcloud-capmox\n", WORKFLOW)
        order = ['git merge-base --is-ancestor "$SOURCE_SHA" origin/main', "docker build --pull", "--expected-image-id",
                 "docker login ghcr.io", 'org.opencontainers.image.version"}}\')" = "$tag"',
                 "stage.absent_tag(status, raw)", 'docker push "$PACKAGE:$tag"', "docker manifest inspect",
                 "printf 'digest=%s\\n' \"${reference#*@}\" >> \"$GITHUB_OUTPUT\"", "docker logout ghcr.io"]
        positions = [self.publish.index(item) for item in order]
        self.assertEqual(positions, sorted(positions))
        tag = re.search(r'\[\[ "\$version" =~ (\S+) \]\]', self.publish).group(1)
        self.assertEqual(tag.replace("\\.", "."), VERSION.pattern.replace("\\.", "."))
        self.assertIn("      digest: ${{ steps.push.outputs.digest }}\n", self.publish)

        def probe(text):
            return text.split("python3 - \"$tag\" <<'PY'\n", 1)[1].split("          PY\n", 1)[0]
        self.assertEqual(probe(self.publish), probe(CLUSTERCTL_WORKFLOW))

    def test_the_pushed_digest_is_attested_and_the_attestation_verified(self):
        self.assertTrue(self.attest.startswith("    if: github.event_name == 'push'\n    needs: publish\n"))
        export = (ROOT / ".github/workflows/vm-artifact-export.yml").read_text()
        action = re.search(r"uses: (actions/attest-build-provenance@[0-9a-f]{40}) ", self.attest).group(1)
        self.assertIn("uses: " + action, export)
        self.assertIn("          subject-name: ${{ env.PACKAGE }}\n          subject-digest: ${{ needs.publish.outputs.digest }}\n"
                      "          push-to-registry: true\n", self.attest)
        verify = ('gh attestation verify "oci://$PACKAGE@$DIGEST" --repo mutex-solutions/proxcloud --signer-workflow '
                  'mutex-solutions/proxcloud/.github/workflows/capmox.yml --source-ref "$GITHUB_REF" ')
        order = ['[[ "$DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]]', "docker login ghcr.io", "uses: " + action, verify, "docker logout ghcr.io"]
        positions = [self.attest.index(item) for item in order]
        self.assertEqual(positions, sorted(positions))
        self.assertNotIn("actions/checkout", self.attest)  # nothing of the repository runs with the signing token


if __name__ == "__main__":
    unittest.main(verbosity=2)
