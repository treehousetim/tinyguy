"""The tests' own paths: imported by every test module before tinyguy.

The tinyguy modules read their paths from TINYGUY_* variables when they are imported,
and fall back to the machine's own files (/etc/tinyguy/config.toml, projects.d,
groups.d, users.json, /var/lib/tinyguy/...). On a Tiny Guy machine those exist, so a
test that reaches one of them would read that machine's projects, groups and people.
This sets every one of them to the template config or to a file or folder in a
temporary folder (empty, removed when the tests end), whatever the environment says.
Subprocesses started by the tests inherit them.
"""

import atexit
import os
import shutil
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
TEMPLATE = ROOT / "config" / "TEMPLATE.toml.example"
TMP = Path(tempfile.mkdtemp(prefix="tinyguy-tests-"))
atexit.register(shutil.rmtree, TMP, True)

for sub in ("projects.d", "groups.d", "projects", "certificates", "doppler", "npm"):
    (TMP / sub).mkdir()

PATHS = {
    "TINYGUY_CONFIG": TEMPLATE,
    "TINYGUY_MACHINE_CONFIG": TMP / "config.toml",          # not created: there is none
    "TINYGUY_MACHINE_FILE": TMP / "machine",
    "TINYGUY_PROJECTS_D": TMP / "projects.d",
    "TINYGUY_GROUPS_D": TMP / "groups.d",
    "TINYGUY_USERS_FILE": TMP / "users.json",
    "TINYGUY_PROJECTS": TMP / "projects",
    "TINYGUY_SERVE_DB": TMP / "serve.json",
    "TINYGUY_OPTIONS_DB": TMP / "options.json",
    "TINYGUY_UPGRADE_STATE": TMP / "upgrade.json",
    "TINYGUY_MIGRATIONS_DONE": TMP / "migrations.done",
    "TINYGUY_AGENTS_APPLY_STATE": TMP / "agents-apply.json",
    "TINYGUY_AGENTS_VERSIONS": TMP / "agents-versions.json",
    "TINYGUY_DNS_APPLY_STATE": TMP / "dns-apply.json",
    "TINYGUY_CERT_DIR": TMP / "certificates",
    "TINYGUY_DOPPLER_DIR": TMP / "doppler",
    "TINYGUY_NPM_PREFIX": TMP / "npm",
    "TINYGUY_PROVISION_SOCKET": TMP / "provision.sock",
}
for name, path in PATHS.items():
    os.environ[name] = str(path)
