"""Contract tests for .github/workflows/vm-catalog.yml, the only signer portals accept for the VM catalog.

Text only, like test_vm_export_workflow.py: no GitHub Actions, registry or network. Where an added line next to an
intact one would defeat a check, the test compares the whole list (steps, expressions, actions, permissions).
"""
from pathlib import Path
import re
import sys
import unittest

IMAGES = Path(__file__).resolve().parents[1]
ROOT = IMAGES.parent
sys.path.insert(0, str(IMAGES))
import vm_catalog  # noqa: E402

WORKFLOWS = ROOT / ".github" / "workflows"
TEXT = (WORKFLOWS / "vm-catalog.yml").read_text()
HEAD, BODY = TEXT.split("\njobs:\n", 1)
# The file without its comments, which name what it must never hold.
CODE = "".join(line for line in TEXT.splitlines(True) if not line.lstrip().startswith("#"))
CHECKOUT = "actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683 # v4.2.2"
ORAS = "oras-project/setup-oras@ac735097e22fe643015b0d19645f7c9a69942128 # v2.0.4"
ATTESTATION = "actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8 # v4.2.2"
GUARD = "github.repository == 'mutex-solutions/proxcloud' && github.ref == 'refs/heads/main'"
PUBLISH = "steps.build.outputs.publish == 'true'"


def steps():
    """[(first line, whole text)] of the job's steps."""
    found = re.split(r"^      - ", BODY.split("    steps:\n", 1)[1], flags=re.M)[1:]
    return [(step.splitlines()[0], step) for step in found]


def names():
    return [first for first, _ in steps()]


class TriggerTests(unittest.TestCase):
    def test_dispatch_without_inputs_and_the_schedule_are_the_only_ways_in(self):
        triggers = HEAD.split("\non:\n", 1)[1].split("\npermissions:", 1)[0]
        self.assertEqual(triggers, '  workflow_dispatch: {}\n  schedule:\n    - cron: "17 */6 * * *"\n')
        self.assertTrue(HEAD.endswith("\npermissions: {}\n"))
        self.assertEqual(re.findall(r"^([A-Za-z_-]+):", TEXT, flags=re.M), ["name", "on", "permissions", "jobs"])
        # No input in any form, from a self-hosted job or anyone else.
        for item in ("inputs", "workflow_call", "workflow_run", "github.event", "download-artifact", "environment:",
                     "secrets", "needs", "pull_request", "push:", "repository_dispatch", "continue-on-error",
                     "|| true", "set +e", "matrix", "--signer-workflow", "proxcloud-pve", "proxcloud-vm-artifact-export"):
            self.assertNotIn(item, CODE, item)

    def test_one_hosted_job_on_main_with_exactly_its_four_permissions(self):
        self.assertEqual(re.findall(r"^  ([a-z-]+):$", BODY, flags=re.M), ["catalog"])
        self.assertTrue(BODY.startswith(
            "  catalog:\n    if: " + GUARD + "\n    runs-on: ubuntu-24.04\n    timeout-minutes: 30\n"
            "    concurrency:\n      group: vm-catalog\n      cancel-in-progress: false\n"
            "    permissions:\n      contents: read\n      packages: write\n      id-token: write\n"
            "      attestations: write\n    steps:\n"))
        self.assertEqual(TEXT.count("runs-on:"), 1)
        self.assertEqual(TEXT.count("permissions:"), 2)

    def test_every_expression_is_a_known_one_and_none_sits_in_a_shell_line(self):
        self.assertEqual(sorted(set(re.findall(r"\$\{\{ (.+?) \}\}", TEXT))), sorted([
            "github.sha", "github.token", "steps.build.outputs.serial", "steps.push.outputs.digest",
            "steps.attest.outputs.bundle-path"]))
        for first, step in steps():
            script = step.split("        run: ", 1)[1] if "        run: " in step else ""
            self.assertNotIn("${{", script, first)
        self.assertEqual(re.findall(r"^        if: (.+)$", BODY, flags=re.M), [PUBLISH] * 8 + ["always()"])

    def test_actions_are_full_sha_pins_already_used_elsewhere(self):
        self.assertEqual(re.findall(r"uses: (.+)", TEXT), [CHECKOUT, ORAS, ATTESTATION])
        export = (WORKFLOWS / "vm-artifact-export.yml").read_text()
        for pin in (CHECKOUT, ORAS, ATTESTATION):
            self.assertIn("uses: " + pin, export)


class StepTests(unittest.TestCase):
    def test_the_steps_in_order(self):
        self.assertEqual(names(), [
            "name: Refuse a re-run and a commit that is no longer the head of main", "uses: " + CHECKOUT,
            "uses: " + ORAS, "name: Rebuild the catalog from the repository and the verified registry",
            "name: Authenticate for this publication only",
            "name: Push the catalog under its own new tag and record the digest of this push",
            "name: Guard again before signing", "uses: " + ATTESTATION,
            "name: Verify the attestation and its bundle exactly as a portal does",
            "name: Push the bundle beside the catalog", "name: Move v1 to the signed catalog",
            "name: Read v1 anonymously and write the summary", "name: Remove registry login"])

    def test_the_first_step_checks_the_attempt_and_the_head_of_main_before_any_checkout(self):
        first = steps()[0][1]
        self.assertIn('if [ "$GITHUB_RUN_ATTEMPT" != 1 ]; then', first)
        self.assertIn('main="$(git ls-remote --exit-code https://github.com/mutex-solutions/proxcloud refs/heads/main '
                      '| cut -f1)"', first)
        self.assertIn('if [ "$main" != "$GITHUB_SHA" ]; then', first)
        self.assertEqual(first.count("exit 1"), 2)
        self.assertNotIn("if:", first.split("\n", 1)[0])

    def test_the_checkout_is_this_commit_with_history_and_the_sparse_set(self):
        self.assertEqual(steps()[1][1].split("      #", 1)[0], (
            "uses: " + CHECKOUT + "\n        with:\n          repository: mutex-solutions/proxcloud\n"
            "          ref: ${{ github.sha }}\n          persist-credentials: false\n          fetch-depth: 0\n"
            "          filter: blob:none\n          sparse-checkout: |\n            images/vm_catalog.py\n"
            "            images/vm_catalog/\n            images/vm_artifact.py\n            images/vm_sanitize.py\n"
            "          sparse-checkout-cone-mode: false\n"))

    def test_the_guard_runs_right_before_the_signature(self):
        listed = names()
        signer = listed.index("uses: " + ATTESTATION)
        self.assertEqual(steps()[signer - 1][1],
                         "name: Guard again before signing\n        if: " + PUBLISH + "\n"
                         "        run: python3 images/vm_catalog.py guard\n")
        self.assertEqual(TEXT.count("attest-build-provenance"), 1)

    def test_the_signature_is_for_the_catalog_package_and_the_digest_of_this_push(self):
        signer = dict(steps())["uses: " + ATTESTATION]
        self.assertEqual(signer, (
            "uses: " + ATTESTATION + "\n        id: attest\n        if: " + PUBLISH + "\n        with:\n"
            "          subject-name: ghcr.io/mutex-solutions/proxcloud-vm-catalog\n"
            "          subject-digest: ${{ steps.push.outputs.digest }}\n          push-to-registry: true\n"))
        self.assertEqual(vm_catalog.CATALOG_PACKAGE, "ghcr.io/mutex-solutions/proxcloud-vm-catalog")
        push = dict(steps())["name: Push the catalog under its own new tag and record the digest of this push"]
        self.assertIn('--export-manifest "$RUNNER_TEMP/catalog-manifest.json"', push)
        self.assertIn("vm_catalog.py\" pushed --manifest", push)
        self.assertIn('"ghcr.io/mutex-solutions/proxcloud-vm-catalog:v1-$SERIAL"', push)
        self.assertIn("--artifact-type " + vm_catalog.ARTIFACT_TYPE, push)
        self.assertIn("catalog.json:" + vm_catalog.CATALOG_MEDIA, push)

    def test_offline_manifest_time_is_the_catalog_time_not_the_push_time(self):
        push = dict(steps())["name: Push the catalog under its own new tag and record the digest of this push"]
        self.assertIn("version: 1.3.0\n", dict(steps())["uses: " + ORAS])
        self.assertIn('[[ "$SERIAL" =~ ^[0-9]{14}$ ]]', push)
        self.assertIn('CREATED="${SERIAL:0:4}-${SERIAL:4:2}-${SERIAL:6:2}T${SERIAL:8:2}:${SERIAL:10:2}:${SERIAL:12:2}Z"', push)
        self.assertIn('--annotation "org.opencontainers.image.created=$CREATED"', push)
        self.assertIn('--serial "$SERIAL"', push)
        self.assertEqual(push.count("--annotation"), 1)
        self.assertLess(push.index("--export-manifest"), push.index('vm_catalog.py" pushed'))

    def test_the_signature_is_verified_with_the_exact_catalog_identity(self):
        check = dict(steps())["name: Verify the attestation and its bundle exactly as a portal does"]
        self.assertIn("--workflow vm-catalog.yml --subject ghcr.io/mutex-solutions/proxcloud-vm-catalog", check)
        self.assertIn('--bundle "$RUNNER_TEMP/bundle/bundle.json"', check)
        self.assertEqual(vm_catalog.identity(vm_catalog.CATALOG_WORKFLOW),
                         "https://github.com/mutex-solutions/proxcloud/.github/workflows/vm-catalog.yml@refs/heads/main")
        source = (IMAGES / "vm_catalog.py").read_text()
        self.assertIn('"--cert-identity", identity(workflow)', source)
        self.assertNotIn('"--signer-workflow"', source)

    def test_v1_moves_last(self):
        listed = names()
        move = listed.index("name: Move v1 to the signed catalog")
        self.assertGreater(move, listed.index("name: Push the bundle beside the catalog"))
        self.assertGreater(move, listed.index("name: Verify the attestation and its bundle exactly as a portal does"))
        # After it: an anonymous read and the logout, nothing that writes.
        self.assertEqual(listed[move + 1:], ["name: Read v1 anonymously and write the summary", "name: Remove registry login"])
        self.assertEqual(TEXT.count("oras tag "), 1)
        self.assertIn('oras tag "ghcr.io/mutex-solutions/proxcloud-vm-catalog@$DIGEST" v1', dict(steps())[listed[move]])
        self.assertEqual(TEXT.count("oras push "), 2)

    def test_the_job_token_reaches_only_the_steps_that_need_it(self):
        with_token = [first for first, step in steps() if "github.token" in step]
        self.assertEqual(with_token, ["name: Rebuild the catalog from the repository and the verified registry",
                                      "name: Authenticate for this publication only",
                                      "name: Verify the attestation and its bundle exactly as a portal does"])
        self.assertEqual(steps()[-1][1], "name: Remove registry login\n        if: always()\n        shell: bash\n"
                                         "        run: docker logout ghcr.io\n")


if __name__ == "__main__":
    unittest.main(verbosity=2)
