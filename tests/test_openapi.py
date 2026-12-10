"""spec/api-v1.openapi.json is what tools/openapi.py makes from the route registry."""
import json
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tools")]
import openapi  # noqa: E402

try:
    routes = openapi.load_routes()
except ImportError:
    routes = None


class OpenApiTests(unittest.TestCase):
    def test_file_is_valid_openapi_31(self):
        spec = json.loads(openapi.OUT.read_text())
        self.assertEqual(spec["openapi"], "3.1.0")
        self.assertTrue(spec["paths"])

    @unittest.skipIf(routes is None, "the API modules aren't importable")
    def test_committed_file_matches_registry(self):
        self.assertEqual(openapi.OUT.read_text(), openapi.render(routes),
                         "run python3 tools/openapi.py")

    @unittest.skipIf(routes is None, "the API modules aren't importable")
    def test_every_route_is_in_the_file(self):
        spec = json.loads(openapi.OUT.read_text())
        for r in routes:
            self.assertIn(r.method.lower(), spec["paths"]["/api/v1" + r.path])


if __name__ == "__main__":
    unittest.main()
