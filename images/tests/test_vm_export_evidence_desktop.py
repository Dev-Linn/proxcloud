"""The evidence schema expects the desktop cold-boot checks exactly for a desktop OS, as the cold boot reports them."""
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "vm_export"))
import coldboot_guest  # noqa: E402
import evidence  # noqa: E402


def clone_checks(os_slug):
    plan = {"os": os_slug, "variant": "os", "kubernetes_version": None, "tool_image_id": "sha256:" + "0" * 64,
            "run_id": 1, "build_version": "20261215000000", "source_commit": "0" * 40}
    shape = evidence.schema(plan)
    return set(shape["coldboot"]["clones"][0]["checks"])


class DesktopEvidenceTests(unittest.TestCase):
    def test_a_desktop_export_expects_the_desktop_checks(self):
        for slug in ("ubuntu-2604-desktop", "ubuntu-2404-desktop", "debian-13-desktop", "cachyos-desktop"):
            with self.subTest(slug=slug):
                self.assertTrue(set(coldboot_guest.DESKTOP) <= clone_checks(slug))

    def test_a_server_export_does_not(self):
        for slug in ("ubuntu-2604", "debian-13", "cachyos"):
            with self.subTest(slug=slug):
                self.assertFalse(set(coldboot_guest.DESKTOP) & clone_checks(slug))


if __name__ == "__main__":
    unittest.main()
