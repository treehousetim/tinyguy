"""The dashboard's routes for Remote Control session names (dashboard/server.py): each maps its
body to the account helper's rc_names, rc_names_get or rc_prefix request."""

import sys
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401

ADMIN = {"actor": "alice@example.com", "role": "admin"}


def _server():
    sys.path.insert(0, str(ROOT / "dashboard"))
    import server
    return server


class RcNamesRouteTests(unittest.TestCase):
    def setUp(self):
        self.server = _server()
        self.h = mock.Mock()
        self.h._login.return_value = "bob@example.com"
        self.h._actor.return_value = dict(ADMIN)

    def post(self, path, body):
        return self.server.Handler.POSTS[path](self.h, body)

    def test_names_pass_only_the_keys_sent(self):
        self.assertEqual(self.post("/api/projects/rc-names", {"name": "web", "repo_prefix": "w", "copy_name": ""}),
                         {"op": "rc_names", "login": "bob@example.com", "name": "web", "repo_prefix": "w",
                          "copy_name": ""})
        self.assertEqual(self.post("/api/projects/rc-names", {"name": "team", "group_prefix": None, "role": "admin"}),
                         {"op": "rc_names", "login": "bob@example.com", "name": "team", "group_prefix": None})
        self.assertEqual(self.post("/api/projects/rc-names", {}), {"op": "rc_names", "login": "bob@example.com", "name": ""})

    def test_names_get(self):
        self.assertEqual(self.post("/api/projects/rc-names/get", {"name": "web", "login": "eve@example.com"}),
                         {"op": "rc_names_get", "login": "bob@example.com", "name": "web"})

    def test_prefix_is_an_admin_route(self):
        self.assertEqual(self.post("/api/admin/rc-prefix", {"prefix": "lab", "role": "member"}),
                         {"op": "rc_prefix", **ADMIN, "prefix": "lab"})
        self.assertFalse(self.server.path_allowed("member", "/api/admin/rc-prefix"))
        self.assertTrue(self.server.path_allowed("member", "/api/projects/rc-names"))

    def test_names_change_the_list(self):
        self.assertIn("rc_names", self.server.Handler.LIST_OPS)
        self.assertNotIn("rc_names_get", self.server.Handler.LIST_OPS)


if __name__ == "__main__":
    unittest.main()
