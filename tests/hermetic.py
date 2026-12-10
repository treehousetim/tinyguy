"""The tests' own paths: imported by every test module before tinyguy.

The tinyguy modules read their paths from TINYGUY_* variables when they are imported,
and fall back to the machine's own files (/etc/tinyguy/config.toml, projects.d,
groups.d, users.json, /var/lib/tinyguy/...). On a Tiny Guy machine those exist, so a
test that reaches one of them would read that machine's projects, groups and people.
This sets every one of them (the catalog's folders and the people's lists among them) to
the template config or to a file or folder in a temporary folder (empty, removed when the tests end), whatever the environment says.
Subprocesses started by the tests inherit them.
"""

import atexit
import os
import shutil
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
TEMPLATE = ROOT / "config" / "TEMPLATE.toml.example"


def _private_base() -> str | None:
    """A folder for the tests' temporary files whose every parent is owned by root or by
    whoever runs the tests and is writable by no one else. Plugin sources on file:// must
    sit on such a path (lib/tinyguy/pluginstore.py), and the system temporary folder
    (/tmp, writable by everyone) isn't one. None: the system's (it qualifies, as macOS's
    per-user folder does)."""
    def ok(path: Path) -> bool:
        for part in [path, *path.parents]:
            st = part.stat()
            if st.st_uid not in (0, os.getuid()) or st.st_mode & 0o022:
                return False
        return True
    if ok(Path(tempfile.gettempdir()).resolve()):
        return None
    for parent in (Path.home() / ".cache", Path.home()):   # ~/.cache may be group-writable
        if parent.is_dir() and ok(parent.resolve()):
            base = parent / ("tinyguy-tests" if parent.name == ".cache" else ".tinyguy-tests")
            base.mkdir(mode=0o700, exist_ok=True)
            os.chmod(base, 0o700)
            return str(base)
    return None   # nowhere qualifies: the plugin-source tests then report that, and fail


os.umask(0o022)   # folders and files the tests make: writable by their owner only (some accounts default to 002)
tempfile.tempdir = _private_base() or tempfile.gettempdir()     # every test's temporary folders go here
TMP = Path(tempfile.mkdtemp(prefix="tinyguy-tests-"))
atexit.register(shutil.rmtree, TMP, True)

for sub in ("projects.d", "groups.d", "projects", "certificates", "doppler", "npm", "plugins", "bin"):
    (TMP / sub).mkdir()

PATHS = {
    "TINYGUY_CONFIG": TEMPLATE,
    "TINYGUY_MACHINE_CONFIG": TMP / "config.toml",          # not created: there is none
    "TINYGUY_MACHINE_FILE": TMP / "machine",
    "TINYGUY_PROJECTS_D": TMP / "projects.d",
    "TINYGUY_GROUPS_D": TMP / "groups.d",
    "TINYGUY_CATALOG_D": TMP / "catalog.d",              # not created: an empty catalog
    "TINYGUY_CATALOG_GROUPS_D": TMP / "catalog-groups.d",
    "TINYGUY_LISTS_DIR": TMP / "lists",                  # not created: everyone's list is empty
    "TINYGUY_USERS_FILE": TMP / "users.json",
    "TINYGUY_PROJECTS": TMP / "projects",
    "TINYGUY_SERVE_DB": TMP / "serve.json",
    "TINYGUY_OPTIONS_DB": TMP / "options.json",
    "TINYGUY_UPGRADE_STATE": TMP / "upgrade.json",
    "TINYGUY_MIGRATIONS_DONE": TMP / "migrations.done",
    "TINYGUY_AGENTS_APPLY_STATE": TMP / "agents-apply.json",
    "TINYGUY_AGENTS_VERSIONS": TMP / "agents-versions.json",
    "TINYGUY_AGENTS_PENDING": TMP / "agents-apply.pending",
    "TINYGUY_DNS_APPLY_STATE": TMP / "dns-apply.json",
    "TINYGUY_CERT_DIR": TMP / "certificates",
    "TINYGUY_DOPPLER_DIR": TMP / "doppler",
    "TINYGUY_SEED_DIR": TMP / "seed",              # not created: no seed files
    "TINYGUY_GITHUB_DIR": TMP / "github",          # not created: no shared GitHub tokens
    "TINYGUY_NPM_PREFIX": TMP / "npm",
    "TINYGUY_PROVISION_SOCKET": TMP / "provision.sock",
    "TINYGUY_PLUGINS_DIR": TMP / "plugins",
    "TINYGUY_PLUGINS_STATE": TMP / "plugins.json",
    "TINYGUY_PLUGINS_INDEX": TMP / "plugins-index.json",
    "TINYGUY_PLUGINS_CACHE": TMP / "plugin-sources",
    "TINYGUY_PLUGINS_BIN": TMP / "bin",
    "TINYGUY_PLUGINS_JOB": TMP / "plugins-job.json",
    "TINYGUY_REBOOT_STATE": TMP / "reboot.json",
    "TINYGUY_REBOOT_NOTICE": TMP / "reboot-notice.json",
    "TINYGUY_CLEANUP": TMP / "cleanup.json",            # not created: cleanup is off
    "TINYGUY_CLEANUP_LAST": TMP / "cleanup-last.json",
    "TINYGUY_SSH": TMP / "ssh.json",                    # not created: SSH for people is off
    "TINYGUY_SSH_KEYS": TMP / "ssh-keys",               # not created: nobody has a key
    "TINYGUY_SSH_PEOPLE_CONF": TMP / "sshd_config.d" / "30-tinyguy-people.conf",
    "TINYGUY_API_TOKENS": TMP / "api" / "tokens.json",    # not created: no API tokens
}
for name, path in PATHS.items():
    os.environ[name] = str(path)
