"""The consoles and the sign-in theme show the logo of the README: their files are copies of docs/assets/brand."""
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
BRAND = ROOT / "docs/assets/brand"
THEME = "deploy/charts/proxcloud/files/keycloak-theme/proxcloud/login/resources/img/logo.svg"


class BrandAssets(unittest.TestCase):
    def test_copies_equal_the_brand_files(self):
        copies = {THEME: "icon.svg"}
        for app in ("client", "admin"):
            public = f"web/{app}/public/brand/"
            copies |= {public + "favicon.svg": "icon.svg", public + "logo.svg": "logo-light.svg", public + "logo-dark.svg": "logo-dark.svg"}
        for copy, source in copies.items():
            with self.subTest(copy):
                self.assertEqual((ROOT / copy).read_bytes(), (BRAND / source).read_bytes())


if __name__ == "__main__":
    unittest.main()
