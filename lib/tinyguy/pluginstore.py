"""Plugin sources and installed copies: the git side of plugins (as root).

Each source has a cache: a bare clone in /var/lib/tinyguy/plugin-sources/<hash of its
address>/ (root's). fetch() updates it (branches and tags). Nothing in it is ever checked
out: catalog.toml and each plugin.toml are read with `git cat-file` at a commit, and a
version is installed by streaming `git archive <commit> <path>` through extract(), which
writes only plain files and folders inside the new version's folder.

Pins (plugins.json): the first time a source's (normalized address) plugin version is seen,
the commit its tag points to is recorded ("pins", by id@version), and the folder the catalog
gives for each id ("paths"). A version whose tag later points to another commit, or a plugin
whose folder changed, is "moved": it is shown, and installing it is refused. An install also
carries the commit the admin saw, and is refused when the tag points elsewhere by then.

git runs as root, with a fixed environment (no terminal prompts, no system or global git
config, only the https and file transports) and limits: a fetch has 120 seconds, a source
at most MAX_TAGS tags, and its cache at most MAX_CACHE bytes (a larger one is deleted). A
file:// source is read only when every folder of its path is root's and no one else may
write to it. The caches are in a folder only root can open (700).
"""
from __future__ import annotations

import hashlib
import os
import re
import secrets
import shutil
import stat
import subprocess
import tarfile
from pathlib import Path, PurePosixPath

from . import plugins as pl

COMMIT_RE = re.compile(r"[0-9a-f]{40}(?:[0-9a-f]{24})?")
MAX_FILES = 5000
MAX_FILE = 10 * 1024 * 1024
MAX_TOTAL = 50 * 1024 * 1024
MAX_DEPTH = 12
NAME_PART_RE = re.compile(r"[A-Za-z0-9_+-][A-Za-z0-9._+-]{0,99}|\.[A-Za-z0-9_][A-Za-z0-9._+-]{0,98}")
GIT_TIMEOUT = 300
FETCH_TIMEOUT = 120
MAX_TAGS = 2000
MAX_CACHE = 100 * 1024 * 1024
TRUSTED_OWNERS = {0}            # who may own the folders of a file:// source (tests add their own uid)


def git_env() -> dict:
    """git's environment: nothing from the caller's, no prompts, only https and file."""
    return {"PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": "/nonexistent", "LANG": "C.UTF-8",
            "GIT_TERMINAL_PROMPT": "0", "GIT_ASKPASS": "/bin/false", "SSH_ASKPASS": "/bin/false",
            "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
            "GIT_ALLOW_PROTOCOL": "https:file", "GIT_PROTOCOL_FROM_USER": "0"}


def git(args: list[str], repo: Path | None = None, timeout: float = GIT_TIMEOUT, binary: bool = False,
        source: str = ""):
    """git <args> (in the bare repository <repo>); its stdout. PluginError when it fails.
    <source>: a file:// source's folder, which git may read although root doesn't own it."""
    cmd = ["git", "-c", "core.hooksPath=/dev/null", "-c", "protocol.allow=never", "-c", "protocol.https.allow=always",
           "-c", "protocol.file.allow=always"]
    if source.startswith("file://"):
        cmd += ["-c", f"safe.directory={source[len('file://'):].rstrip('/') or '/'}"]
    if repo is not None:
        cmd += ["-c", f"safe.directory={repo}", "--git-dir", str(repo)]
    try:
        r = subprocess.run(cmd + args, capture_output=True, timeout=timeout, check=False, env=git_env(), cwd="/")
    except subprocess.TimeoutExpired:
        raise pl.PluginError(f"git {args[0]} took longer than {timeout:g}s") from None
    if r.returncode:
        why = (r.stderr.decode(errors="replace").strip().splitlines() or ["?"])[-1][:300]
        raise pl.PluginError(f"git {args[0]}: {why}")
    return r.stdout if binary else r.stdout.decode(errors="replace")


# ------------------------------------------------------------------ the cache
def cache_dir(url: str, cache: Path | None = None) -> Path:
    """A source's bare clone: named by the first 16 hex digits of its address's SHA-256."""
    return (cache or pl.CACHE) / hashlib.sha256(url.encode()).hexdigest()[:16]


def check_file_source(url: str) -> None:
    """A file:// source's folder, and every folder above it, must belong to root (or
    TRUSTED_OWNERS) and be writable by no one else; links on the way must be root's too."""
    path = url[len("file://"):] or "/"
    p = Path("/")
    for part in Path(path).parts[1:] + ("",):
        for q in (p, Path(os.path.realpath(p))):
            try:
                st = os.lstat(q)
            except OSError:
                raise pl.PluginError(f"{url}: {q} doesn't exist") from None
            if st.st_uid not in TRUSTED_OWNERS or (not stat.S_ISLNK(st.st_mode) and st.st_mode & 0o022):
                raise pl.PluginError(f"{url}: {q} must belong to root and be writable by no one else")
        if part:
            p = p / part


def cache_size(d: Path) -> int:
    total = 0
    for root, _dirs, files in os.walk(d):
        for f in files:
            try:
                total += os.lstat(os.path.join(root, f)).st_size
            except OSError:
                pass
    return total


def fetch(url: str, cache: Path | None = None) -> Path:
    """Clone the source (bare) the first time, then fetch its branches and tags, replacing
    any that changed (the pins catch a moved tag). Refused: a file:// source someone other
    than root could change, more than MAX_TAGS tags, a cache over MAX_CACHE bytes (deleted).
    Returns the clone's path."""
    from . import config as cfg
    if not cfg.PLUGIN_SOURCE_RE.fullmatch(url):
        raise pl.PluginError(f"{url!r} isn't a plugin source address")
    if url.startswith("file://"):
        check_file_source(url)
    d = cache_dir(url, cache)
    d.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(d.parent, 0o700)
    if not (d / "HEAD").is_file():
        tmp = d.with_name(f".{d.name}.{secrets.token_hex(4)}")
        try:
            git(["clone", "--bare", "--quiet", "--no-tags", "--", url, str(tmp)], timeout=FETCH_TIMEOUT, source=url)
            os.replace(tmp, d)
        finally:
            shutil.rmtree(tmp, ignore_errors=True)
    try:
        git(["fetch", "--quiet", "--prune", "--prune-tags", "--force", "--no-recurse-submodules", "--", url,
             "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*"], d, timeout=FETCH_TIMEOUT, source=url)
        if cache_size(d) > MAX_CACHE:
            raise pl.PluginError(f"{url} is larger than {MAX_CACHE // (1024 * 1024)} MB; its copy was deleted")
        tags(d)
    except pl.PluginError:
        if cache_size(d) > MAX_CACHE:
            shutil.rmtree(d, ignore_errors=True)
        raise
    return d


def head(repo: Path) -> str:
    """The commit of the source's default branch."""
    c = git(["rev-parse", "--verify", "--quiet", "HEAD^{commit}"], repo).strip()
    if not COMMIT_RE.fullmatch(c):
        raise pl.PluginError("the source has no default branch")
    return c


def tags(repo: Path) -> dict[str, str]:
    """{tag: the commit it points to} (annotated tags followed to their commit)."""
    out = {}
    text = git(["for-each-ref", "--format=%(refname:strip=2) %(objecttype) %(objectname) %(*objecttype) %(*objectname)",
                "refs/tags"], repo)
    lines = text.splitlines()
    if len(lines) > MAX_TAGS:
        raise pl.PluginError(f"the source has more than {MAX_TAGS} tags")
    for line in lines:
        f = line.split()
        if len(f) == 3 and f[1] == "commit":
            out[f[0]] = f[2]
        elif len(f) == 5 and f[1] == "tag" and f[3] == "commit":
            out[f[0]] = f[4]
    return out


def read_file(repo: Path, commit: str, rel: str, limit: int = 256 * 1024) -> str:
    """The text of <rel> at <commit> (a blob no larger than <limit>)."""
    if not COMMIT_RE.fullmatch(commit) or pl.safe_rel(rel) is None:
        raise pl.PluginError("bad commit or path")
    spec = f"{commit}:{rel}"
    if git(["cat-file", "-t", spec], repo).strip() != "blob":
        raise pl.PluginError(f"{rel} isn't a file")
    if int(git(["cat-file", "-s", spec], repo).strip() or 0) > limit:
        raise pl.PluginError(f"{rel} is larger than {limit // 1024} KB")
    return git(["cat-file", "blob", spec], repo)


# ------------------------------------------------------------------ looking at a source
def pin(st: dict, url: str, pid: str, version: str, commit: str) -> str:
    """The commit pinned for <url>'s <pid> <version>: the first one seen (recorded now when
    this is the first time)."""
    return st["pins"].setdefault(url, {}).setdefault(f"{pid}@{version}", commit)


def pinned_path(st: dict, url: str, pid: str, path: str) -> str:
    """The folder pinned for <url>'s <pid>: the first one its catalog gave."""
    return st["paths"].setdefault(url, {}).setdefault(pid, path)


def scan(url: str, repo: Path, st: dict, tinyguy: tuple[int, int, int]) -> dict:
    """A source's plugins and their versions, for the index. <st> (plugins.json) gains the
    pins seen for the first time; a version whose tag points elsewhere now, or every version
    of a plugin whose folder changed, is marked moved."""
    out: dict = {"url": url, "error": "", "plugins": []}
    try:
        catalog = pl.parse_catalog(read_file(repo, head(repo), "catalog.toml"))
    except pl.PluginError as e:
        out["error"] = f"catalog.toml: {e}"
        return out
    all_tags = tags(repo)
    for entry in catalog:
        first_path = pinned_path(st, url, entry.id, entry.path)
        versions = []
        for tag, commit in all_tags.items():
            v = pl.version_of_tag(entry.path, tag)
            if not v:
                continue
            first = pin(st, url, entry.id, v, commit)
            versions.append(version_info(repo, entry, v, tag, commit, first, tinyguy, first_path != entry.path))
        versions.sort(key=lambda x: pl.version_tuple(x["version"]), reverse=True)
        out["plugins"].append({"id": entry.id, "name": entry.name, "description": entry.description,
                               "path": entry.path, "path_moved": first_path != entry.path,
                               "pinned_path": first_path, "versions": versions})
    return out


def version_info(repo: Path, entry: pl.CatalogEntry, v: str, tag: str, commit: str, first: str,
                 tinyguy: tuple[int, int, int], path_moved: bool = False) -> dict:
    """One version of a plugin: its manifest read at the tag's commit and checked."""
    d = {"version": v, "tag": tag, "commit": commit, "moved": commit != first or path_moved,
         "compatible": False, "error": "", "manifest": None}
    try:
        m = pl.parse_manifest(read_file(repo, commit, f"{entry.path}/plugin.toml"), entry.id)
        if m.version != v:
            raise pl.PluginError(f"its plugin.toml says version {m.version}, its tag {v}")
        d["manifest"] = m.summary()
        d["compatible"] = pl.compatible(m, tinyguy)
    except pl.PluginError as e:
        d["error"] = str(e)
    return d


def newest(plugin: dict) -> dict | None:
    """A scanned plugin's newest version that can be installed: compatible, not moved."""
    return next((v for v in plugin["versions"] if v["compatible"] and not v["moved"] and not v["error"]), None)


# ------------------------------------------------------------------ installing a version
def extract(stream, path: str, dest: Path) -> list[str]:
    """Write the tar <stream> (git archive of <path>) into the new folder <dest>: the members
    under <path>/, with that prefix taken off. Only folders (755) and plain files (644; 755
    when git marks them executable) are written; a link, a device or any other kind of
    member, a name with a . or .. part, or too many or too large files refuse the whole
    archive. Files are created new (O_EXCL, O_NOFOLLOW). Returns the files written."""
    dest.mkdir(mode=0o755)
    written, total = [], 0
    with tarfile.open(fileobj=stream, mode="r|") as tar:
        for member in tar:
            rel = _member_rel(member.name, path)
            if rel is None:
                continue
            if member.isdir():
                _mkdirs(dest, rel)
                continue
            if not member.isreg():
                raise pl.PluginError(f"{path}/{rel}: only plain files and folders may be in a plugin "
                                     "(no links or other special files)")
            if len(written) >= MAX_FILES or member.size > MAX_FILE or total + member.size > MAX_TOTAL:
                raise pl.PluginError("the plugin has too many or too large files")
            _mkdirs(dest, rel.parent)
            src = tar.extractfile(member)
            total += _write_new(dest / rel, src, member.size, 0o755 if member.mode & 0o111 else 0o644)
            written.append(str(rel))
    return written


def _member_rel(name: str, path: str) -> PurePosixPath | None:
    """The member's path under <path>/ (None for <path> itself). Refuses anything else."""
    name = name.rstrip("/")
    if name == path:
        return None
    if not name.startswith(path + "/"):
        raise pl.PluginError(f"the archive holds {name!r}, outside {path}/")
    rel = pl.safe_rel(name[len(path) + 1:])
    if rel is None or len(rel.parts) > MAX_DEPTH or not all(NAME_PART_RE.fullmatch(x) for x in rel.parts):
        raise pl.PluginError(f"{name!r}: a file name in a plugin is letters, digits, . _ + - (no . or .. parts)")
    return rel


def _mkdirs(dest: Path, rel: PurePosixPath) -> None:
    """Each folder of <rel> under <dest>, mode 755; an existing one must be a real folder."""
    d = dest
    for part in rel.parts:
        d = d / part
        try:
            os.mkdir(d, 0o755)
        except FileExistsError:
            if not stat.S_ISDIR(os.lstat(d).st_mode):
                raise pl.PluginError(f"{part} is both a file and a folder") from None
        os.chmod(d, 0o755)


def _write_new(target: Path, src, size: int, mode: int) -> int:
    fd = os.open(target, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    n = 0
    with os.fdopen(fd, "wb") as fh:
        while True:
            chunk = src.read(min(65536, size - n + 1))
            if not chunk:
                break
            n += len(chunk)
            if n > size:
                raise pl.PluginError(f"{target.name} is larger than the archive said")
            fh.write(chunk)
        os.fchmod(fh.fileno(), mode)
    return n


def archive(repo: Path, commit: str, path: str, dest: Path) -> list[str]:
    """`git archive <commit> -- <path>`, streamed into extract() (never held whole in memory)."""
    if not COMMIT_RE.fullmatch(commit) or not pl.PATH_RE.fullmatch(path):
        raise pl.PluginError("bad commit or path")
    cmd = ["git", "-c", f"safe.directory={repo}", "--git-dir", str(repo), "archive", "--format=tar", commit, "--", path]
    proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, env=git_env(), cwd="/")
    try:
        written = extract(proc.stdout, path, dest)
        proc.stdout.read()
    finally:
        proc.stdout.close()
        try:
            rc = proc.wait(timeout=GIT_TIMEOUT)
        except subprocess.TimeoutExpired:
            proc.kill()
            rc = proc.wait()
    if rc:
        raise pl.PluginError(f"git archive failed (exit {rc})")
    return written


def check_tree(d: Path, m: pl.Manifest) -> None:
    """The installed folder holds every file the manifest names, executable where it must be."""
    for rel, exe in m.files_needed():
        p = d / rel
        try:
            st = os.lstat(p)
        except OSError:
            raise pl.PluginError(f"the manifest names {rel}, which isn't in the plugin") from None
        if not stat.S_ISREG(st.st_mode):
            raise pl.PluginError(f"{rel} isn't a plain file")
        if exe and not st.st_mode & 0o100:
            raise pl.PluginError(f"{rel} must be executable (git's mode 755)")


def install_version(repo: Path, entry: pl.CatalogEntry, version: str, commit: str,
                    root: Path | None = None) -> tuple[pl.Manifest, Path]:
    """Put <entry>'s files at <commit> in /opt/tinyguy/plugins/<id>/<version>/ (root:root,
    folders 755, files 644 or 755) and check them. An existing folder of that version is
    replaced only once the new one is complete. Returns the manifest and the folder."""
    m = pl.parse_manifest(read_file(repo, commit, f"{entry.path}/plugin.toml"), entry.id)
    if m.version != version:
        raise pl.PluginError(f"its plugin.toml says version {m.version}, its tag {version}")
    base = (root or pl.ROOT) / entry.id
    base.mkdir(mode=0o755, parents=True, exist_ok=True)
    os.chmod(base.parent, 0o755)
    os.chmod(base, 0o755)
    tmp = base / f".new-{version}-{secrets.token_hex(4)}"
    try:
        archive(repo, commit, entry.path, tmp)
        check_tree(tmp, m)
        if pl.parse_manifest((tmp / "plugin.toml").read_text(), entry.id) != m:
            raise pl.PluginError("the archive's plugin.toml differs from the tag's")
        os.chmod(tmp, 0o755)
        final = base / version
        if final.exists():
            old = base / f".old-{version}-{secrets.token_hex(4)}"
            os.replace(final, old)
            shutil.rmtree(old)
        os.replace(tmp, final)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    return m, final


def set_current(pid: str, version: str, root: Path | None = None) -> None:
    """Point /opt/tinyguy/plugins/<id>/current at <version> (a relative link, replaced at once)."""
    base = pl.plugin_dir(pid, version, root).parent
    if not (base / version).is_dir():
        raise pl.PluginError(f"{pid} {version} isn't installed")
    tmp = base / f".current-{secrets.token_hex(4)}"
    os.symlink(version, tmp)
    os.replace(tmp, base / "current")


def current_version(pid: str, root: Path | None = None) -> str:
    """The version `current` points to ("" when none)."""
    try:
        v = os.readlink(pl.plugin_dir(pid, "current", root))
    except OSError:
        return ""
    return v if pl.VERSION_RE.fullmatch(v) else ""


def remove_version(pid: str, version: str, root: Path | None = None) -> None:
    """Delete one installed version's folder (never the one `current` points to)."""
    if version and version != current_version(pid, root):
        shutil.rmtree(pl.plugin_dir(pid, version, root), ignore_errors=True)


def remove_all(pid: str, root: Path | None = None) -> None:
    """Delete /opt/tinyguy/plugins/<id> (its links are not followed)."""
    shutil.rmtree(pl.plugin_dir(pid, "current", root).parent, ignore_errors=True)
