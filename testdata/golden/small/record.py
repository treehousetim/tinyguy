#!/usr/bin/env python3.12
"""Record golden fixtures of the Python code for the Go port: area "small".

Covers lib/tinyguy/sshkeys.py, apitokens.py, printers.py and markdown.py. Each module gets
one JSON file here:

    {"module": "...", "notes": [...], "cases": [
        {"name", "fn", "args", "kwargs", "setup"?, "result" | "error", "after"?, "note"?}]}

  result  what the Python returned, JSON-encoded (tuples as lists, Paths as strings,
          dataclasses as objects: a sshkeys.Key also carries its fingerprint, id and line
          properties, marked by "_key": true; bytes as {"base64": "..."}).
  error   {"type": <exception class name>, "message": str(e)} (apitokens.Refusal adds "code").
  setup   the state the call ran against, as data: files (paths relative to a temporary
          folder named in the case), a stand-in sshd, stand-in commands for printers, the
          stubbed randomness for apitokens.create.
  after   state the call changed (files written, the data dict mutated, commands run).

Run (from anywhere): python3.12 testdata/golden/small/record.py
Nothing touches the system: tests/hermetic.py points every TINYGUY_* path at a temporary
folder before tinyguy is imported, every file case uses its own temporary folder, and
printers' commands are stand-ins (no CUPS, SANE or avahi is run).
"""

from __future__ import annotations

import base64
import contextlib
import dataclasses
import hashlib
import io
import json
import os
import secrets
import struct
import subprocess
import sys
import tempfile
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401

from tinyguy import apitokens, markdown, printers, sshkeys  # noqa: E402


# ------------------------------------------------------------------ encoding
def enc(v):
    if isinstance(v, sshkeys.Key):
        return {"_key": True, **dataclasses.asdict(v), "fingerprint": v.fingerprint, "id": v.id, "line": v.line}
    if dataclasses.is_dataclass(v) and not isinstance(v, type):
        return dataclasses.asdict(v)
    if isinstance(v, (bytes, bytearray)):
        return {"base64": base64.b64encode(bytes(v)).decode()}
    if isinstance(v, Path):
        return str(v)
    if isinstance(v, dict):
        return {str(k): enc(x) for k, x in v.items()}
    if isinstance(v, (list, tuple, set, frozenset)):
        return [enc(x) for x in v]
    if isinstance(v, subprocess.CompletedProcess):
        return {"returncode": v.returncode, "stdout": enc(v.stdout), "stderr": enc(v.stderr)}
    return v


def err(e: BaseException) -> dict:
    d = {"type": type(e).__name__, "message": str(e)}
    if isinstance(e, apitokens.Refusal):
        d["code"] = e.code
    return d


class Book:
    def __init__(self, module: str):
        self.module, self.cases, self.notes, self.names = module, [], [], set()

    def add(self, name, fn, call, args=(), kwargs=None, setup=None, after=None, note=None):
        """Run call(); record what it returned or raised. after: a function returning the
        state afterward (run in either case)."""
        assert name not in self.names, name
        self.names.add(name)
        c = {"name": name, "fn": fn, "args": enc(list(args)), "kwargs": enc(kwargs or {})}
        if setup is not None:
            c["setup"] = enc(setup)
        try:
            c["result"] = enc(call())
        except Exception as e:  # noqa: BLE001
            c["error"] = err(e)
        if after is not None:
            c["after"] = enc(after())
        if note:
            c["note"] = note
        self.cases.append(c)
        return c

    def write(self) -> int:
        out = {"module": self.module, "notes": self.notes, "cases": self.cases}
        (HERE / f"{self.module.split('.')[-1]}.json").write_text(
            json.dumps(out, indent=1, ensure_ascii=False, sort_keys=False) + "\n")
        return len(self.cases)


def files_in(d: Path) -> dict:
    """Every file under d: {relative path: {"text", "mode"}}."""
    out = {}
    if not d.exists():
        return out
    for p in sorted(d.rglob("*")):
        if p.is_file():
            try:
                text = p.read_text()
            except UnicodeDecodeError:
                text = None
            out[str(p.relative_to(d))] = {"text": text, "mode": oct(p.stat().st_mode & 0o777)}
    return out


def put(d: Path, files: dict) -> None:
    for rel, text in files.items():
        p = d / rel
        if text is None:          # a folder
            p.mkdir(parents=True, exist_ok=True)
            continue
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text)


# ====================================================================== markdown
def record_markdown() -> int:
    b = Book("tinyguy.markdown")
    b.notes += [
        "markdown._inline and markdown._cells are private but carry most of the rules; recorded too.",
        "docs/*.md and README.md are recorded by sha256 only (input_sha256, result_sha256) so no real "
        "hostnames land in the fixtures: a Go test renders the repo's file, skips the case when the "
        "input hash differs (the doc changed), and compares the output hash.",
    ]
    slugs = ["Hello World", "Doesn't stop", "Doesn’t stop", "<code>x.toml</code>: the file",
             "  leading and trailing  ", "Ünïcödé café", "a--b__c", "123 Go", "", "!!!", "C++ & Go",
             "`[secrets]`: values", "Tabs\tand\nnewlines", "MiXeD CaSe 42", "under_score", "dots.in.name",
             "<a href=\"/x\">link</a> text", "emoji \U0001F600 here", "it's 'quoted'", "x<y>z"]
    for i, t in enumerate(slugs):
        b.add(f"slug_{i}", "markdown.slug", lambda t=t: markdown.slug(t), [t])
    b.add("slug_of_inline", "markdown.slug",
          lambda: markdown.slug(markdown._inline("`[secrets]`: values the repository needs and doesn't hold")),
          [markdown._inline("`[secrets]`: values the repository needs and doesn't hold")])

    inl = ["plain text", "**bold**", "*italic*", "**bold** and *italic*", "`code`", "`a` and `b`",
           "**`.tinyguy.toml`**: x", "*a `b` c*", "[`x`](/docs)", "`**not bold** <b>`", "[bad](javascript:x)",
           "a\x00 0\x00 b", "<script>alert(1)</script>", "a & b < c > d \"q\" 'a'", "[link](https://example.com/a?b=1&c=2)",
           "[anchor](#section)", "[rel](docs/API.md)", "[abs](/docs/API.md)", "[sp](/a b)", "[x](http://example.com)",
           "[x](ftp://example.com)", "[x](mailto:a@example.com)", "2 * 3 * 4", "a*b*c", "*not italic *", "* x*",
           "**unclosed", "*unclosed", "``", "` `", "`unclosed", "***both***", "**a** **b**", "*a* *b*",
           "snake_case_name", "__dunder__", "[**bold link**](/x)", "[a](/x) and [b](/y)", "x\x00y",
           "\x001\x00", "`a`\x000\x00", "[text](/url \"title\")", "nested **bold *italic* inside**",
           "*italic **bold** inside*", "trailing *star", "(*paren*)", "word*star*word", "&amp; already",
           "[[double]](/x)", "[x](/a)b)", "**`a`** *`b`* [`c`](/d)", "é — ’",
           "[x](javascript:alert(1))", "[x](//example.com)", "[x](https://example.com/\"quote)"]
    for i, t in enumerate(inl):
        b.add(f"inline_{i}", "markdown._inline", lambda t=t: markdown._inline(t), [t])

    cells = ["| a | b |", "a | b", "|a|b|c|", "| `a|b` | c |", "|  |  |", "| single |", "no pipes",
             "  | x | y |  ", "| a | b", "a | b |", "| `x` | `y|z` | `w |", "||", "|"]
    for i, t in enumerate(cells):
        b.add(f"cells_{i}", "markdown._cells", lambda t=t: markdown._cells(t), [t])

    docs = {
        "empty": "",
        "blank_lines": "\n\n\n",
        "paragraph": "One line.",
        "paragraph_two_lines": "First line\n  second line indented\nthird",
        "two_paragraphs": "One.\n\nTwo.",
        "headings": "# H1\n## H2 with `code`\n### H3 **bold**\n#### H4\n##### H5\n###### H6\n####### H7 is a paragraph",
        "heading_no_space": "#NoSpace\n# \n#  spaced  out  ",
        "heading_breaks_paragraph": "para line\n# Heading\nmore",
        "fence": "```\ncode <here> & \"there\"\n  indented\n```",
        "fence_lang": "```bash\necho \"hi\" > /tmp/x\n```",
        "fence_lang_odd": "```c++ <x>\nint x;\n```",
        "fence_unclosed": "```python\nprint(1)\nno end",
        "fence_empty": "```\n```",
        "fence_inside_para": "text before\n```\ncode\n```\ntext after",
        "fence_four_backticks": "````\nx\n````",
        "table": "| Name | Value |\n|---|---|\n| a | 1 |\n| `b|c` | **2** |",
        "table_align": "| L | C | R |\n|:--|:-:|--:|\n| 1 | 2 | 3 |",
        "table_no_rows": "| A | B |\n| --- | --- |",
        "table_more_cells": "| A |\n|---|\n| 1 | 2 | 3 |",
        "table_fewer_cells": "| A | B | C |\n|---|---|---|\n| 1 |",
        "table_html_header": "| <b>x</b> | `code` | **bold** | [l](/x) | a&b |\n|---|---|---|---|---|\n| 1 | 2 | 3 | 4 | 5 |",
        "table_empty_header": "|  | B |\n|---|---|\n| 1 | 2 |",
        "table_then_para": "| A |\n|---|\n| 1 |\nafter",
        "table_short_sep": "| A |\n|--|\n| 1 |",
        "table_sep_no_leading_pipe": "| A | B |\n---|---\n| 1 | 2 |",
        "table_indented": "  | A |\n  |---|\n  | 1 |",
        "pipe_line_without_sep": "| not | a table |\nnext line",
        "bullets": "- one\n- two\n- three",
        "bullets_star": "* one\n* two",
        "bullets_mixed_markers": "- one\n* two\n- three",
        "bullets_continuation": "- one\n  continues here\n- two\n\tcontinues with tab\n- three",
        "bullets_blank_between": "- one\n\n- two",
        "numbered": "1. one\n2. two\n10. ten",
        "numbered_then_bullets": "1. one\n- two\n2. three",
        "bullets_then_numbered": "- a\n1. b",
        "list_after_para": "para\n- item",
        "nested_list_flattened": "- outer\n  - inner\n- outer2",
        "indented_list": "   - indented item\n   - another",
        "list_no_space": "-not a list\n1.not either",
        "list_inline": "- **bold** and `code` and [l](/x)\n- <b>&</b>",
        "blockquote": "> quoted\n> more",
        "blockquote_nospace": ">tight\n>  spaced",
        "blockquote_inline": "> **bold** `code`",
        "blockquote_then_para": "> q\nnot quote",
        "html_escape": "<div>raw & \"html\"</div>",
        "everything": ("# Title\n\nIntro with **bold**, *em*, `code` and [a link](https://example.com).\n\n"
                       "## Steps\n\n1. First\n2. Second\n   more\n\n- bullet\n\n> note\n\n"
                       "| Col | Other |\n|-----|-------|\n| x | y |\n\n```sh\nls -la\n```\n\nEnd."),
        "crlf": "# Title\r\n\r\npara\r\n- a\r\n- b\r\n",
        "trailing_spaces_blank": "a\n   \nb",
        "nul_bytes": "a\x00b `c\x00d`",
    }
    for name, text in docs.items():
        b.add(f"render_{name}", "markdown.render", lambda t=text: markdown.render(t), [text])

    for p in [*sorted((ROOT / "docs").glob("*.md")), ROOT / "README.md"]:
        text = p.read_text()
        rel = str(p.relative_to(ROOT))
        out = markdown.render(text)
        b.cases.append({"name": f"render_file_{rel}", "fn": "markdown.render", "args": [{"file": rel}], "kwargs": {},
                        "input_sha256": hashlib.sha256(text.encode()).hexdigest(),
                        "result_sha256": hashlib.sha256(out.encode()).hexdigest(),
                        "note": "args[0] is the repo file's text; result is sha256 of the UTF-8 output"})
        b.names.add(f"render_file_{rel}")
    return b.write()


# ====================================================================== sshkeys
def s(x: bytes) -> bytes:
    return struct.pack(">I", len(x)) + x


def blob(ktype: str, seed: int = 1, app: bytes = b"ssh:") -> bytes:
    curve, sk = sshkeys.TYPES.get(ktype, ("", False))
    if ktype == "ssh-rsa":
        return s(b"ssh-rsa") + s(b"\x01\x00\x01") + s(bytes([0]) + bytes([seed]) * 256)
    if ktype == "ssh-dss":
        return s(b"ssh-dss") + b"".join(s(bytes([seed]) * 20) for _ in range(4))
    parts = [s(ktype.encode())]
    if curve:
        parts += [s(curve.encode()), s(b"\x04" + bytes([seed]) * (sshkeys.POINT_SIZE[curve] - 1))]
    else:
        parts.append(s(bytes([seed]) * 32))
    if sk:
        parts.append(s(app))
    return b"".join(parts)


def b64(x: bytes) -> str:
    return base64.b64encode(x).decode()


def line(ktype="ssh-ed25519", seed=1, comment="pat@laptop") -> str:
    return f"{ktype} {b64(blob(ktype, seed))}" + (f" {comment}" if comment else "")


def noncanonical(d: str) -> str:
    """The same bytes, with nonzero bits in the last character's unused low bits (one "=" pad:
    two unused bits). Python's b64decode accepts it; parse returns the canonical encoding."""
    assert d.endswith("=") and not d.endswith("==")
    abc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
    return d[:-2] + abc[abc.index(d[-2]) | 1] + "="


class FakeSshd:
    """The stand-in sshd, described by data (setup.sshd):
    test: what sshd -t says ("" = accepts); base_allow: AllowUsers from sshd's own files;
    override: settings that win over 30-tinyguy-people.conf for each listed person;
    drop_after_write: accounts sshd stops listing in AllowUsers once the file is written;
    effective_error: {user: message}: sshd -T -C user=<user> fails with OSError(message).
    effective(user): the defaults below; when <user> is listed in the conf file, PERSON_SETTINGS
    (with the keys folder) then override; allowusers = base_allow + the conf file's people."""

    DEFAULTS = {"authorizedkeysfile": [".ssh/authorized_keys .ssh/authorized_keys2"], "passwordauthentication": ["no"],
                "kbdinteractiveauthentication": ["no"], "authorizedkeyscommand": ["none"],
                "authorizedprincipalsfile": ["none"], "hostbasedauthentication": ["no"], "pubkeyauthentication": ["yes"],
                "authenticationmethods": ["any"], "trustedusercakeys": ["none"], "allowtcpforwarding": ["yes"],
                "allowstreamlocalforwarding": ["yes"], "permittunnel": ["no"]}

    def __init__(self, conf: Path, base: Path, spec: dict):
        self.conf, self.base, self.spec = conf, base, spec
        self.calls, self.reloads, self.tested = [], 0, []

    def test(self) -> str:
        self.calls.append(["test"])
        self.tested.append(self.conf.read_text() if self.conf.exists() else None)
        return self.spec.get("test", "")

    def effective(self, user: str) -> dict:
        self.calls.append(["effective", user])
        if user in self.spec.get("effective_error", {}):
            raise OSError(self.spec["effective_error"][user])
        allow = list(self.spec.get("base_allow", ["tinyguy", "root"]))
        if self.conf.exists():
            allow = [u for u in allow if u not in self.spec.get("drop_after_write", [])]
        eff = {k: list(v) for k, v in self.DEFAULTS.items()}
        people = sshkeys.current(self.conf)
        allow += people
        if user in people:
            eff.update({k: [v.format(d=self.base)] for k, v in sshkeys.PERSON_SETTINGS.items()})
            eff.update(self.spec.get("override", {}).get(user, {}))
        eff["allowusers"] = allow
        return eff

    def reload(self):
        self.calls.append(["reload"])
        self.reloads += 1


def record_sshkeys() -> int:
    b = Book("tinyguy.sshkeys")
    b.notes += [
        "Key material is made up (tests/test_ssh.py's blob()): sshkeys checks structure only, so any "
        "32 bytes make an ed25519 key and 0x04+bytes a point.",
        "A Key result is its fields plus fingerprint, id and line (properties), with \"_key\": true.",
        "Paths: KEYS_BASE (\"/etc/tinyguy/ssh\") is passed as base wherever only its text is used "
        "(people_conf, person_problems, apply, keys_file); file cases use a temporary folder, named "
        "\"<dir>\" in setup/after, with files relative to it.",
        "Sshd (the real one: sshd -t, sshd -T, systemctl) is skipped: it needs root and a real sshd. "
        "apply() runs against the data-described stand-in sshd in setup.sshd (see FakeSshd in record.py).",
        "_replace/prepare_dir chown only as root; recorded as a normal user, so modes are recorded but "
        "ownership isn't.",
    ]
    BASE = Path("/etc/tinyguy/ssh")

    # constants
    b.add("constants", "sshkeys.<constants>", lambda: {
        "MAX_KEYS": sshkeys.MAX_KEYS, "MAX_INPUT": sshkeys.MAX_INPUT, "MAX_COMMENT": sshkeys.MAX_COMMENT,
        "TYPES": sshkeys.TYPES, "POINT_SIZE": sshkeys.POINT_SIZE, "OPTIONS": sorted(sshkeys.OPTIONS),
        "HOW": sshkeys.HOW, "HEADER": sshkeys.HEADER, "PERSON_SETTINGS": sshkeys.PERSON_SETTINGS})

    # fingerprint
    for i, (desc, data) in enumerate([("ed25519", b64(blob("ssh-ed25519", 1))), ("ecdsa256", b64(blob("ecdsa-sha2-nistp256", 2))),
                                       ("empty", ""), ("abc", b64(b"abc")), ("sk", b64(blob("sk-ssh-ed25519@openssh.com", 5)))]):
        b.add(f"fingerprint_{desc}", "sshkeys.fingerprint", lambda d=data: sshkeys.fingerprint(d), [data])
    b.add("fingerprint_invalid_base64", "sshkeys.fingerprint", lambda: sshkeys.fingerprint("not base64!"), ["not base64!"],
          note="b64decode without validate drops non-alphabet characters, then fails on padding")

    # clean_comment
    comments = ["pat@laptop", "  spaced   out  ", "tab\there", "new\nline", "ctl\x01\x7f\x1bchars", "",
                "x" * 150, ("word " * 30), "café — \U0001F600", "zero​width", " nbsp ",
                "line sep", "a" * 99 + " b", "a" * 100 + " b", " " * 10,
                "　ideographic　space", "trailing at 100" + " " * 85 + "x"]
    for i, t in enumerate(comments):
        b.add(f"clean_comment_{i}", "sshkeys.clean_comment", lambda t=t: sshkeys.clean_comment(t), [t])

    # _strings / _check_blob
    strings_cases = {"empty": b"", "one": s(b"abc"), "two": s(b"a") + s(b""), "short_len": b"\x00\x00\x00",
                     "len_over": b"\x00\x00\x00\x05abc", "trailing": s(b"abc") + b"\x00"}
    for n, x in strings_cases.items():
        b.add(f"_strings_{n}", "sshkeys._strings", lambda x=x: sshkeys._strings(x), [{"base64": b64(x)}],
              note="args[0] is bytes, base64")
    checks = {
        "ed25519_ok": ("ssh-ed25519", blob("ssh-ed25519")),
        "ed25519_short": ("ssh-ed25519", s(b"ssh-ed25519") + s(b"\x01" * 31)),
        "ed25519_extra_field": ("ssh-ed25519", blob("ssh-ed25519") + s(b"x")),
        "ed25519_no_key": ("ssh-ed25519", s(b"ssh-ed25519")),
        "wrong_type": ("ecdsa-sha2-nistp256", blob("ssh-ed25519")),
        "empty": ("ssh-ed25519", b""),
        "ecdsa256_ok": ("ecdsa-sha2-nistp256", blob("ecdsa-sha2-nistp256")),
        "ecdsa384_ok": ("ecdsa-sha2-nistp384", blob("ecdsa-sha2-nistp384")),
        "ecdsa521_ok": ("ecdsa-sha2-nistp521", blob("ecdsa-sha2-nistp521")),
        "ecdsa_wrong_curve": ("ecdsa-sha2-nistp256", s(b"ecdsa-sha2-nistp256") + s(b"nistp384") + s(b"\x04" + b"\x01" * 64)),
        "ecdsa_wrong_size": ("ecdsa-sha2-nistp256", s(b"ecdsa-sha2-nistp256") + s(b"nistp256") + s(b"\x04" + b"\x01" * 63)),
        "ecdsa_compressed": ("ecdsa-sha2-nistp256", s(b"ecdsa-sha2-nistp256") + s(b"nistp256") + s(b"\x02" + b"\x01" * 64)),
        "ecdsa_empty_point": ("ecdsa-sha2-nistp256", s(b"ecdsa-sha2-nistp256") + s(b"nistp256") + s(b"")),
        "sk_ed_ok": ("sk-ssh-ed25519@openssh.com", blob("sk-ssh-ed25519@openssh.com")),
        "sk_ecdsa_ok": ("sk-ecdsa-sha2-nistp256@openssh.com", blob("sk-ecdsa-sha2-nistp256@openssh.com")),
        "sk_app_empty": ("sk-ssh-ed25519@openssh.com", blob("sk-ssh-ed25519@openssh.com", app=b"")),
        "sk_app_256": ("sk-ssh-ed25519@openssh.com", blob("sk-ssh-ed25519@openssh.com", app=b"a" * 256)),
        "sk_app_257": ("sk-ssh-ed25519@openssh.com", blob("sk-ssh-ed25519@openssh.com", app=b"a" * 257)),
        "sk_app_space": ("sk-ssh-ed25519@openssh.com", blob("sk-ssh-ed25519@openssh.com", app=b"ssh: x")),
        "sk_app_del": ("sk-ssh-ed25519@openssh.com", blob("sk-ssh-ed25519@openssh.com", app=b"ssh:\x7f")),
        "sk_app_tilde": ("sk-ecdsa-sha2-nistp256@openssh.com", blob("sk-ecdsa-sha2-nistp256@openssh.com", app=b"~")),
        "sk_app_high": ("sk-ssh-ed25519@openssh.com", blob("sk-ssh-ed25519@openssh.com", app=b"ssh:\xc3\xa9")),
        "sk_missing_app": ("sk-ssh-ed25519@openssh.com", blob("ssh-ed25519").replace(s(b"ssh-ed25519"), s(b"sk-ssh-ed25519@openssh.com"))),
        "truncated": ("ssh-ed25519", blob("ssh-ed25519")[:-1]),
    }
    for n, (t, x) in checks.items():
        b.add(f"_check_blob_{n}", "sshkeys._check_blob", lambda t=t, x=x: sshkeys._check_blob(t, x),
              [t, {"base64": b64(x)}], note="args[1] is bytes, base64; result null = accepted")

    # parse
    parse_ok = {f"type_{t}": line(t, 3, "a key") for t in sshkeys.TYPES}
    parse_ok.update({
        "no_comment": line(comment=""),
        "surrounding_whitespace": "  \n" + line() + "  \n\n",
        "trailing_newline": line() + "\n",
        "comment_spaces": line(comment="pat   at   laptop  "),
        "comment_tabs": line("ssh-ed25519", 1, "") + "\tpat\tlaptop",
        "comment_control": line(comment="pat\x01\x02x"),
        "comment_long": line(comment="c" * 150),
        "comment_unicode": line(comment="café \U0001F600"),
        "separator_tab": f"ssh-ed25519\t{b64(blob('ssh-ed25519'))}\tcomment here",
        "separator_many_spaces": f"ssh-ed25519    {b64(blob('ssh-ed25519'))}    c",
        "noncanonical_padding_bits": "ecdsa-sha2-nistp256 " + noncanonical(b64(blob("ecdsa-sha2-nistp256"))),
        "exactly_max_input": (line() + " " * (sshkeys.MAX_INPUT - len(line()))),
        "crlf": line() + "\r\n",
    })
    parse_bad = {
        "not_str_none": None, "not_str_int": 123, "not_str_list": ["ssh-ed25519"],
        "too_long": line() + " " * (sshkeys.MAX_INPUT - len(line()) + 1),
        "empty": "", "whitespace": " \n\t ",
        "openssh_private": "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----",
        "rsa_private": "-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----",
        "pem_public": "-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEA\n-----END PUBLIC KEY-----",
        "private_key_word": "here is my PRIVATE KEY text",
        "putty_private": "PuTTY-User-Key-File-3: ssh-ed25519\nEncryption: none",
        "putty_public": "---- BEGIN SSH2 PUBLIC KEY ----\nComment: \"x\"\nAAAAC3NzaC1lZDI1NTE5\n---- END SSH2 PUBLIC KEY ----",
        "two_keys": line() + "\n" + line(seed=2),
        "two_keys_blank_between": line() + "\n\n  \n" + line(seed=2),
        "split_line": "ssh-ed25519 " + b64(blob("ssh-ed25519"))[:20] + "\n" + b64(blob("ssh-ed25519"))[20:],
        "type_only": "ssh-ed25519", "type_only_spaces": "ssh-ed25519    ",
        "bad_base64": "ssh-ed25519 not*base64 c",
        "base64_no_padding": "ssh-ed25519 " + b64(blob("ssh-ed25519")).rstrip("="),
        "base64_wrong_type": "ecdsa-sha2-nistp256 " + b64(blob("ssh-ed25519")),
        "base64_truncated": "ssh-ed25519 " + b64(blob("ssh-ed25519")[:-4]),
        "ed25519_short": "ssh-ed25519 " + b64(s(b"ssh-ed25519") + s(b"\x01" * 31)),
        "sk_bad_app": "sk-ssh-ed25519@openssh.com " + b64(blob("sk-ssh-ed25519@openssh.com", app=b"")),
        "ssh_rsa": line("ssh-rsa"), "rsa_sha2_256": "rsa-sha2-256 AAAA", "rsa_sha2_512": "rsa-sha2-512 AAAA",
        "ssh_rsa_cert": "ssh-rsa-cert-v01@openssh.com AAAA c",
        "ssh_dss": line("ssh-dss"), "ssh_dss_cert": "ssh-dss-cert-v01@openssh.com AAAA",
        "ed25519_cert": "ssh-ed25519-cert-v01@openssh.com AAAA c",
        "ecdsa_cert": "ecdsa-sha2-nistp256-cert-v01@openssh.com AAAA",
        "sk_cert": "sk-ssh-ed25519-cert-v01@openssh.com AAAA",
        "option_command": 'command="ls" ' + line(),
        "option_from": 'from="*.example.com" ' + line(),
        "option_restrict": "restrict " + line(),
        "option_list": "no-pty,no-port-forwarding " + line(),
        "option_upper": "RESTRICT " + line(),
        "option_cert_authority": "cert-authority " + line(),
        "option_environment": 'environment="A=b" ' + line(),
        "option_unknown": "foo=bar " + line(),
        "plain_text": "hello world",
        "base64_alone": b64(blob("ssh-ed25519")),
        "ssh_ed448": "ssh-ed448 AAAA",
        "uppercase_type": "SSH-ED25519 " + b64(blob("ssh-ed25519")),
        "ecdsa_unknown_curve": "ecdsa-sha2-nistp224 AAAA",
    }
    for n, t in {**parse_ok, **parse_bad}.items():
        b.add(f"parse_{n}", "sshkeys.parse", lambda t=t: sshkeys.parse(t), [t])
    b.add("parse_added", "sshkeys.parse", lambda: sshkeys.parse(line(), 1700000000), [line(), 1700000000])
    b.add("parse_added_kw", "sshkeys.parse", lambda: sshkeys.parse(line("ecdsa-sha2-nistp384", 9), added=5),
          [line("ecdsa-sha2-nistp384", 9)], {"added": 5})

    # Key methods
    for n, k in {"with_comment": sshkeys.Key("ssh-ed25519", b64(blob("ssh-ed25519", 7)), "pat@laptop", 1700000000),
                 "no_comment": sshkeys.Key("ecdsa-sha2-nistp521", b64(blob("ecdsa-sha2-nistp521", 8)))}.items():
        b.add(f"Key_public_{n}", "sshkeys.Key.public", lambda k=k: k.public(), [k])
        b.add(f"Key_line_{n}", "sshkeys.Key.line", lambda k=k: k.line, [k])
        b.add(f"Key_id_{n}", "sshkeys.Key.id", lambda k=k: k.id, [k])

    # keys_file
    b.add("keys_file_base", "sshkeys.keys_file", lambda: sshkeys.keys_file("pat", BASE), ["pat", str(BASE)])
    b.add("keys_file_default", "sshkeys.keys_file", lambda: str(sshkeys.keys_file("pat")).replace(str(sshkeys.KEYS_DIR), "<KEYS_DIR>"),
          ["pat"], note="KEYS_DIR (TINYGUY_SSH_KEYS, default /etc/tinyguy/ssh) shown as <KEYS_DIR>")

    # render_keys
    k1 = sshkeys.parse(line(seed=1, comment="pat@laptop"), 1700000000)
    k2 = sshkeys.parse(line("ecdsa-sha2-nistp256", 2, ""), 0)
    k3 = sshkeys.parse(line("sk-ssh-ed25519@openssh.com", 3, "yubikey"), 1700000500)
    b.add("render_keys_two", "sshkeys.render_keys", lambda: sshkeys.render_keys("pat", [k1, k2]), ["pat", [k1, k2]])
    b.add("render_keys_none", "sshkeys.render_keys", lambda: sshkeys.render_keys("sam", []), ["sam", []])

    # read_keys and friends, against files
    hdr = sshkeys.render_keys("pat", [])
    read_setups = {
        "missing": {},
        "rendered": {"pat": sshkeys.render_keys("pat", [k1, k2, k3])},
        "mixed": {"pat": (hdr + "# added 100\n" + line(seed=1) + "\n\n# a comment\n" + line("ssh-rsa") + "\n"
                          "#added 200\n# another comment\n" + line(seed=2, comment="two") + "\n"
                          "# added 300\nnot a key\n" + line(seed=3, comment="three") + "\n"
                          "#  added   400  \n  " + line(seed=4) + "  \n"
                          "# added 1234567890123\n" + line(seed=5) + "\n"
                          "# added 500\n# added 600\n" + line(seed=6) + "\n")},
        "empty_file": {"pat": ""},
        "only_comments": {"pat": hdr},
        "no_added_lines": {"pat": line(seed=1) + "\n" + line(seed=2) + "\n"},
        "crlf": {"pat": "# added 7\r\n" + line(seed=1) + "\r\n"},
        "options_line_skipped": {"pat": "# added 1\nrestrict " + line(seed=1) + "\n" + line(seed=2) + "\n"},
    }
    for n, files in read_setups.items():
        def call(files=files):
            with tempfile.TemporaryDirectory() as d:
                put(Path(d), files)
                return sshkeys.read_keys("pat", Path(d))
        b.add(f"read_keys_{n}", "sshkeys.read_keys", call, ["pat", "<dir>"], setup={"files": files})

    def base_is_file():
        with tempfile.TemporaryDirectory() as d:
            (Path(d) / "keys").write_text("x")
            return sshkeys.read_keys("pat", Path(d) / "keys")
    b.add("read_keys_base_is_file", "sshkeys.read_keys", base_is_file, ["pat", "<dir>/keys"],
          setup={"files": {"keys": "x"}}, note="NotADirectoryError: none")

    write_cases = {"two": ([k1, k3], {}), "none_removes": ([], {"pat": "old"}), "none_missing": ([], {}),
                   "replaces": ([k2], {"pat": "old"}), "makes_folder": ([k1], None)}
    for n, (keys, files) in write_cases.items():
        holder = {}

        def call(keys=keys, files=files, holder=holder):
            d = tempfile.mkdtemp()
            holder["d"] = Path(d)
            base = Path(d) / "keys"
            if files is not None:
                base.mkdir()
                put(base, files)
            sshkeys.write_keys("pat", keys, base)
            return None

        def after(holder=holder):
            base = holder["d"] / "keys"
            out = {"files": files_in(base), "dir_exists": base.is_dir(),
                   "dir_mode": oct(base.stat().st_mode & 0o777) if base.is_dir() else None}
            import shutil
            shutil.rmtree(holder["d"])
            return out
        b.add(f"write_keys_{n}", "sshkeys.write_keys", call, ["pat", keys, "<dir>/keys"],
              setup={"files": files, "note": "files null: the keys folder doesn't exist"}, after=after)

    acc_setups = {
        "missing": None,
        "several": {"pat": sshkeys.render_keys("pat", [k1]), "sam": sshkeys.render_keys("sam", [k2]),
                    ".hidden": sshkeys.render_keys("x", [k3]), "empty": hdr, "junk": "not a key\n", "sub": None,
                    "alex": sshkeys.render_keys("alex", [k3])},
        "empty_dir": {},
    }
    for n, files in acc_setups.items():
        def call(files=files):
            with tempfile.TemporaryDirectory() as d:
                base = Path(d) / "keys"
                if files is not None:
                    base.mkdir()
                    put(base, files)
                return sshkeys.accounts_with_keys(base)
        b.add(f"accounts_with_keys_{n}", "sshkeys.accounts_with_keys", call, ["<dir>/keys"],
              setup={"files": files, "note": "a null file value is a folder; files null: no keys folder"})

    owner_files = {"pat": sshkeys.render_keys("pat", [k1]), "sam": sshkeys.render_keys("sam", [k2, k3])}
    for n, key in {"pat": k1, "sam": k3, "nobody": sshkeys.parse(line(seed=9)),
                   "same_data_other_comment": sshkeys.Key(k2.type, k2.data, "other comment", 0)}.items():
        def call(key=key):
            with tempfile.TemporaryDirectory() as d:
                put(Path(d), owner_files)
                return sshkeys.owner_of(key, Path(d))
        b.add(f"owner_of_{n}", "sshkeys.owner_of", call, [key, "<dir>"], setup={"files": owner_files})

    # settings
    set_setups = {
        "missing": None, "on": '{"people": true, "changed_by": "pat", "changed_at": 1700000000}',
        "off": '{"people": false}', "people_string": '{"people": "yes"}', "people_one": '{"people": 1}',
        "not_json": "not json", "list": "[true]", "null": "null", "empty": "",
        "changed_by_long": json.dumps({"people": True, "changed_by": "a" * 300}),
        "changed_by_number": '{"people": true, "changed_by": 42}',
        "changed_by_null": '{"people": true, "changed_by": null}',
        "changed_at_negative": '{"changed_at": -5}', "changed_at_bool": '{"changed_at": true}',
        "changed_at_float": '{"changed_at": 1.5}', "changed_at_string": '{"changed_at": "12"}',
        "changed_at_zero": '{"changed_at": 0}', "extra_keys": '{"version": 1, "people": true, "other": 1}',
    }
    for n, text in set_setups.items():
        def call(text=text):
            with tempfile.TemporaryDirectory() as d:
                f = Path(d) / "ssh.json"
                if text is not None:
                    f.write_text(text)
                return sshkeys.read_settings(f)
        b.add(f"read_settings_{n}", "sshkeys.read_settings", call, ["<dir>/ssh.json"],
              setup={"files": {"ssh.json": text}, "note": "null: no file"})

    def settings_dir():
        with tempfile.TemporaryDirectory() as d:
            return sshkeys.read_settings(Path(d))
    b.add("read_settings_is_dir", "sshkeys.read_settings", settings_dir, ["<dir>"], note="path is a folder: OSError -> off")

    for n, st in {"on": sshkeys.Settings(True, "pat", 1700000000), "default": sshkeys.Settings(),
                  "unicode": sshkeys.Settings(False, "café", 1)}.items():
        holder = {}

        def call(st=st, holder=holder):
            holder["d"] = Path(tempfile.mkdtemp())
            sshkeys.write_settings(st, holder["d"] / "sub" / "ssh.json")

        def after(holder=holder):
            out = files_in(holder["d"])
            import shutil
            shutil.rmtree(holder["d"])
            return {"files": out}
        b.add(f"write_settings_{n}", "sshkeys.write_settings", call, [st, "<dir>/sub/ssh.json"], after=after)

    # sshd text
    for n, acc in {"one": ["pat"], "two": ["pat", "sam"], "three": ["a", "b", "c"]}.items():
        b.add(f"people_conf_{n}", "sshkeys.people_conf", lambda acc=acc: sshkeys.people_conf(acc, BASE), [acc, str(BASE)])
    b.add("people_conf_other_base", "sshkeys.people_conf", lambda: sshkeys.people_conf(["pat"], Path("/srv/keys")),
          [["pat"], "/srv/keys"])

    good = {k: [v.format(d=BASE)] for k, v in sshkeys.PERSON_SETTINGS.items()}
    pp = {
        "all_good": good, "empty": {},
        "password_yes": {**good, "passwordauthentication": ["yes"]},
        "two_bad": {**good, "authenticationmethods": ["any"], "allowtcpforwarding": ["yes"]},
        "keys_file_other": {**good, "authorizedkeysfile": [".ssh/authorized_keys .ssh/authorized_keys2"]},
        "missing_one": {k: v for k, v in good.items() if k != "permittunnel"},
        "multi_word": {**good, "authenticationmethods": ["publickey", "password"]},
        "extra_keys_ignored": {**good, "allowusers": ["tinyguy", "root"], "port": ["22"]},
    }
    for n, eff in pp.items():
        b.add(f"person_problems_{n}", "sshkeys.person_problems", lambda eff=eff: sshkeys.person_problems(eff, BASE),
              [eff, str(BASE)])

    eff_texts = {
        "basic": "port 22\nPasswordAuthentication no\nallowusers tinyguy\nallowusers root\nallowusers pat sam\n",
        "lowercase_only_for_split": "pubkeyauthentication yes\nauthorizedkeysfile .ssh/authorized_keys .ssh/authorized_keys2\n",
        "blank_and_spaces": "\n   \n  permittunnel   no  \nkey_only\n",
        "repeat_non_list": "port 22\nport 2222\n",
        "deny_and_groups": "denyusers a b\ndenyusers c\nallowgroups g1\ndenygroups g2 g3\n",
        "empty": "",
        "allowusers_empty_value": "allowusers\n",
    }
    for n, text in eff_texts.items():
        b.add(f"parse_effective_{n}", "sshkeys.parse_effective", lambda t=text: sshkeys.parse_effective(t), [text])

    for n, text in {"missing": None, "written": sshkeys.people_conf(["pat", "sam"], BASE),
                    "no_allow": "# nothing\n", "allow_first": "AllowUsers x y\nAllowUsers z\n",
                    "indented": "  AllowUsers x\n", "empty_allow": "AllowUsers \n"}.items():
        def call(text=text):
            with tempfile.TemporaryDirectory() as d:
                f = Path(d) / "30-tinyguy-people.conf"
                if text is not None:
                    f.write_text(text)
                return sshkeys.current(f)
        b.add(f"current_{n}", "sshkeys.current", call, ["<dir>/30-tinyguy-people.conf"],
              setup={"files": {"30-tinyguy-people.conf": text}})

    # apply, with the stand-in sshd
    conf_pat = sshkeys.people_conf(["pat"], BASE)
    applies = {
        "first_person": (["pat"], None, {}),
        "two_people": (["pat", "sam"], None, {}),
        "unchanged": (["pat"], conf_pat, {}),
        "nobody_removes": ([], conf_pat, {}),
        "nobody_no_file": ([], None, {}),
        "replace_list": (["sam"], conf_pat, {}),
        "sshd_t_refuses_new": (["pat"], None, {"test": "line 3: Bad configuration option: Nope"}),
        "sshd_t_refuses_restores": (["pat", "sam"], conf_pat, {"test": "bad"}),
        "sshd_t_refuses_remove": ([], conf_pat, {"test": "bad"}),
        "no_base_allowusers": (["pat"], None, {"base_allow": []}),
        "no_base_allowusers_only_people": (["sam"], conf_pat, {"base_allow": []}),
        "would_lose_admin": (["pat"], None, {"drop_after_write": ["tinyguy"]}),
        "would_lose_two": (["pat"], None, {"drop_after_write": ["tinyguy", "root"]}),
        "person_overridden": (["pat"], None, {"override": {"pat": {"passwordauthentication": ["yes"]}}}),
        "second_person_overridden": (["pat", "sam"], None,
                                     {"override": {"sam": {"authenticationmethods": ["any"], "trustedusercakeys": ["/etc/ca"]}}}),
        "effective_root_fails": (["pat"], None, {"effective_error": {"root": "sshd -T exited 255"}}),
        "effective_person_fails": (["pat"], conf_pat.replace("pat", "old"), {"effective_error": {"pat": "no such user"}}),
    }
    for n, (acc, before, spec) in applies.items():
        holder = {}

        def call(acc=acc, before=before, spec=spec, holder=holder):
            d = Path(tempfile.mkdtemp())
            conf = d / "sshd_config.d" / "30-tinyguy-people.conf"
            if before is not None:
                conf.parent.mkdir(parents=True)
                conf.write_text(before)
            holder.update(d=d, conf=conf, sshd=FakeSshd(conf, BASE, spec))
            return sshkeys.apply(acc, "tinyguy", holder["sshd"], conf, BASE)

        def after(holder=holder):
            out = {"files": files_in(holder["d"]), "sshd_calls": holder["sshd"].calls,
                   "reloads": holder["sshd"].reloads, "tested": holder["sshd"].tested}
            import shutil
            shutil.rmtree(holder["d"])
            return out
        b.add(f"apply_{n}", "sshkeys.apply", call, [acc, "tinyguy", "<sshd>", "<dir>/sshd_config.d/30-tinyguy-people.conf", str(BASE)],
              setup={"files": {"sshd_config.d/30-tinyguy-people.conf": before}, "sshd": spec}, after=after)
    return b.write()


# ====================================================================== apitokens
def tok(n: int) -> str:
    return "tg_" + base64.urlsafe_b64encode(hashlib.sha256(f"token-{n}".encode()).digest()).decode().rstrip("=")


def tid(n: int) -> str:
    return hashlib.sha256(f"id-{n}".encode()).hexdigest()[:12]


def trec(n, login="pat", account="pat", name=None, scopes=("read",), created=1700000000, expires=1800000000, last_used=0):
    return {"id": tid(n), "hash": apitokens.hash_token(tok(n)), "login": login, "account": account,
            "name": name or f"token {n}", "scopes": list(scopes), "created": created, "expires": expires,
            "last_used": last_used}


PEOPLE = [
    {"login": "pat@example.com", "unix": "pat", "role": "member", "status": "active"},
    {"login": "ada@example.com", "unix": "ada", "role": "admin", "status": "active"},
    {"login": "bob@example.com", "unix": "bob", "role": "admin", "status": "active"},
    {"login": "sam@example.com", "unix": "sam", "role": "member", "status": "revoked"},
    {"login": "ivy@example.com", "unix": "ivy", "role": "member", "status": "invited"},
    {"login": "new@example.com", "unix": "new", "role": "", "status": ""},
    {"login": "Cap@Example.com", "unix": "Cap", "role": "member", "status": "active"},
    {"login": "gone@example.com", "unix": "gone", "role": "member", "status": "active"},
]


def record_apitokens() -> int:
    b = Book("tinyguy.apitokens")
    b.notes += [
        "Randomness: apitokens.create calls secrets.token_urlsafe(32) (the token after tg_) and "
        "secrets.token_hex(6) (the id). Those are stubbed per case; setup.random gives the values "
        "returned, in call order. new_token is recorded by shape only (see new_token_shape).",
        "Tokens in fixtures are made up: tg_ + urlsafe base64 of sha256(\"token-<n>\").",
        "check()'s account_exists argument is data here: setup.existing_accounts lists the accounts "
        "for which it returns true (absent: always true, the default).",
        "people are dicts (users.User objects take the same names).",
        "load() of invalid JSON quotes Python's json error text verbatim (e.g. \"Expecting value: line 1 "
        "column 1 (char 0)\"); a Go port will word it differently, so compare only the prefix "
        "\"the API token file can't be read: \" there.",
        "Mutating calls (create, revoke, forget_person, note_acted, touch) record the data/record "
        "afterward in after.",
    ]
    b.add("constants", "apitokens.<constants>", lambda: {
        "PREFIX": apitokens.PREFIX, "SCOPES": apitokens.SCOPES, "ADMIN_SCOPES": sorted(apitokens.ADMIN_SCOPES),
        "DEFAULT_DAYS": apitokens.DEFAULT_DAYS, "MAX_DAYS": apitokens.MAX_DAYS, "MAX_TOKENS": apitokens.MAX_TOKENS,
        "ACTED_KEEP": apitokens.ACTED_KEEP, "LAST_USED_EVERY": apitokens.LAST_USED_EVERY,
        "NAME_RE": apitokens.NAME_RE.pattern, "TOKEN_RE": apitokens.TOKEN_RE.pattern, "ID_RE": apitokens.ID_RE.pattern})

    for i, t in enumerate(["", "tg_abc", tok(1), "café", "a" * 100]):
        b.add(f"hash_token_{i}", "apitokens.hash_token", lambda t=t: apitokens.hash_token(t), [t])

    b.add("new_token_shape", "apitokens.new_token", lambda: (lambda t: {
        "matches_TOKEN_RE": bool(apitokens.TOKEN_RE.fullmatch(t)), "length": len(t), "prefix": t[:3]})(apitokens.new_token()),
        note="result describes the token: it is random")
    b.add("empty", "apitokens.empty", apitokens.empty)

    # load
    for n, text in {"missing": None, "valid": json.dumps({"tokens": [trec(1)], "acted": {}}),
                    "no_keys": "{}", "only_tokens": '{"tokens": []}', "list": "[]", "null": "null",
                    "string": '"x"', "invalid": "not json", "empty": "", "extra": '{"tokens": [], "acted": {}, "x": 1}'}.items():
        def call(text=text):
            with tempfile.TemporaryDirectory() as d:
                f = Path(d) / "tokens.json"
                if text is not None:
                    f.write_text(text)
                return apitokens.load(f)
        b.add(f"load_{n}", "apitokens.load", call, ["<dir>/tokens.json"], setup={"files": {"tokens.json": text}})

    def load_dir():
        with tempfile.TemporaryDirectory() as d:
            return apitokens.load(Path(d))
    b.add("load_is_dir", "apitokens.load", load_dir, ["<dir>"], note="message names the folder: Python's IsADirectoryError text with the temp path; compare the prefix only")
    b.cases[-1]["error"]["message"] = b.cases[-1]["error"]["message"].split(":")[0] + ": <os error>"

    holder = {}

    def save_call():
        holder["d"] = Path(tempfile.mkdtemp())
        apitokens.save({"tokens": [trec(1)], "acted": {"pat": [{"by": "ada", "at": 1, "what": "x", "token": tid(2)}]}},
                       holder["d"] / "api" / "tokens.json")

    def save_after():
        out = {"files": files_in(holder["d"]), "dir_mode": oct((holder["d"] / "api").stat().st_mode & 0o777)}
        import shutil
        shutil.rmtree(holder["d"])
        return out
    b.add("save", "apitokens.save", save_call,
          [{"tokens": [trec(1)], "acted": {"pat": [{"by": "ada", "at": 1, "what": "x", "token": tid(2)}]}}, "<dir>/api/tokens.json"],
          after=save_after, note="json.dump(indent=1, sort_keys=True), no trailing newline")

    # public / mine / acted
    b.add("public", "apitokens.public", lambda: apitokens.public(trec(1, last_used=5)), [trec(1, last_used=5)])
    r = trec(2)
    del r["last_used"]
    b.add("public_no_last_used", "apitokens.public", lambda r=r: apitokens.public(r), [r])
    data = {"tokens": [trec(1, created=100), trec(2, created=300), trec(3, account="sam", login="sam"),
                       trec(4, created=200, expires=150)], "acted": {"pat": [{"by": "ada", "at": 5, "what": "GET /x", "token": tid(9)}],
                                                                       "sam": None}}
    b.add("mine_pat", "apitokens.mine", lambda: apitokens.mine(data, "pat"), [data, "pat"])
    b.add("mine_nobody", "apitokens.mine", lambda: apitokens.mine(data, "zed"), [data, "zed"])
    b.add("acted_pat", "apitokens.acted", lambda: apitokens.acted(data, "pat"), [data, "pat"])
    b.add("acted_none_value", "apitokens.acted", lambda: apitokens.acted(data, "sam"), [data, "sam"])
    b.add("acted_missing", "apitokens.acted", lambda: apitokens.acted(data, "zed"), [data, "zed"])

    # clean_scopes
    sc = [(["read"], False), (["agents", "read"], False), (["read", "read"], False), (["admin"], True),
          (["admin"], False), (["admin", "read"], False), ([], False), (None, False), ("read", False),
          (["read", 1], False), (["zed", "abc", "read"], False), (["READ"], False), (["control", "agents", "read", "admin"], True),
          ([""], False), ({"read": True}, False), (["admin", "zzz"], False)]
    for i, (scopes, adm) in enumerate(sc):
        b.add(f"clean_scopes_{i}", "apitokens.clean_scopes", lambda s_=scopes, a=adm: apitokens.clean_scopes(s_, a), [scopes, adm])

    # create
    NOW = 1700000000

    def existing(n=0, account="pat"):
        return {"tokens": [trec(100 + i, login=account, account=account, name=f"t{i}") for i in range(n)], "acted": {}}

    creates = {
        "ok_default_days": (existing(), dict(name="laptop", scopes=["read"], days=None)),
        "ok_strip_name": (existing(), dict(name="  laptop  ", scopes=["control", "read"], days=30)),
        "ok_admin_scope": (existing(), dict(name="ci", scopes=["admin"], days=365, is_admin=True)),
        "ok_one_day": (existing(), dict(name="x", scopes=["agents"], days=1)),
        "ok_60_chars": (existing(), dict(name="n" * 60, scopes=["read"], days=90)),
        "ok_unicode_name": (existing(), dict(name="café — phone", scopes=["read"], days=2)),
        "ok_same_name_other_account": (existing(1, "sam"), dict(name="t0", scopes=["read"], days=1)),
        "ok_19_existing": (existing(19), dict(name="last", scopes=["read"], days=1)),
        "name_none": (existing(), dict(name=None, scopes=["read"], days=1)),
        "name_empty": (existing(), dict(name="", scopes=["read"], days=1)),
        "name_spaces": (existing(), dict(name="   ", scopes=["read"], days=1)),
        "name_number": (existing(), dict(name=5, scopes=["read"], days=1)),
        "name_61": (existing(), dict(name="n" * 61, scopes=["read"], days=1)),
        "name_angle": (existing(), dict(name="a<b", scopes=["read"], days=1)),
        "name_control": (existing(), dict(name="a\tb", scopes=["read"], days=1)),
        "name_duplicate_case": (existing(1), dict(name="T0", scopes=["read"], days=1)),
        "duplicate_before_scopes": (existing(1), dict(name="t0", scopes=[], days=0)),
        "scopes_empty": (existing(), dict(name="x", scopes=[], days=1)),
        "scopes_unknown": (existing(), dict(name="x", scopes=["write"], days=1)),
        "scopes_admin_not_admin": (existing(), dict(name="x", scopes=["admin"], days=1)),
        "scopes_before_days": (existing(), dict(name="x", scopes=None, days=0)),
        "days_zero": (existing(), dict(name="x", scopes=["read"], days=0)),
        "days_366": (existing(), dict(name="x", scopes=["read"], days=366)),
        "days_negative": (existing(), dict(name="x", scopes=["read"], days=-1)),
        "days_bool": (existing(), dict(name="x", scopes=["read"], days=True)),
        "days_float": (existing(), dict(name="x", scopes=["read"], days=1.5)),
        "days_string": (existing(), dict(name="x", scopes=["read"], days="30")),
        "days_before_count": (existing(20), dict(name="x", scopes=["read"], days=0)),
        "too_many": (existing(20), dict(name="x", scopes=["read"], days=1)),
    }
    for i, (n, (d0, kw)) in enumerate(creates.items()):
        holder = {"data": json.loads(json.dumps(d0))}
        is_admin = kw.pop("is_admin", False)
        args = [d0, "pat@example.com", "pat", is_admin, kw["name"], kw["scopes"], kw["days"]]
        rnd = {"token_urlsafe(32)": tok(1000 + i)[3:], "token_hex(6)": tid(1000 + i)}

        def call(holder=holder, is_admin=is_admin, kw=kw, rnd=rnd):
            with mock.patch.object(secrets, "token_urlsafe", lambda n: rnd["token_urlsafe(32)"]), \
                 mock.patch.object(secrets, "token_hex", lambda n: rnd["token_hex(6)"]):
                return apitokens.create(holder["data"], "pat@example.com", "pat", is_admin, kw["name"], kw["scopes"],
                                        kw["days"], now=NOW)
        b.add(f"create_{n}", "apitokens.create", call, args, {"now": NOW}, setup={"random": rnd},
              after=lambda holder=holder: {"data": holder["data"]})

    # revoke / forget_person
    base_data = {"tokens": [trec(1), trec(2), trec(3, login="sam", account="sam")], "acted": {}}
    for n, (acc, t_) in {"ok": ("pat", tid(2)), "other_account": ("pat", tid(3)), "missing": ("pat", "000000000000"),
                         "not_str": ("pat", 5)}.items():
        holder = {"data": json.loads(json.dumps(base_data))}
        b.add(f"revoke_{n}", "apitokens.revoke", lambda h=holder, a=acc, t_=t_: apitokens.revoke(h["data"], a, t_),
              [base_data, acc, t_], after=lambda h=holder: {"data": h["data"]})
    for n, acc in {"pat": "pat", "nobody": "zed"}.items():
        holder = {"data": json.loads(json.dumps(base_data))}
        b.add(f"forget_person_{n}", "apitokens.forget_person", lambda h=holder, a=acc: apitokens.forget_person(h["data"], a),
              [base_data, acc], after=lambda h=holder: {"data": h["data"]})

    # note_acted
    full = {"tokens": [], "acted": {"pat": [{"by": "ada", "at": i, "what": f"w{i}", "token": "t"} for i in range(10, 0, -1)]}}
    for n, (d0, what, now) in {"first": (apitokens.empty(), "GET /api/v1/copies", 1700000000),
                               "long_what": (apitokens.empty(), "x" * 250, 1700000000.9),
                               "keeps_ten": (full, "newest", 99),
                               "null_list": ({"tokens": [], "acted": {"pat": None}}, "w", 1)}.items():
        holder = {"data": json.loads(json.dumps(d0))}
        b.add(f"note_acted_{n}", "apitokens.note_acted",
              lambda h=holder, what=what, now=now: apitokens.note_acted(h["data"], "pat", "ada@example.com", what, tid(5), now),
              [d0, "pat", "ada@example.com", what, tid(5), now], after=lambda h=holder: {"data": h["data"]})

    # _person
    for n, key in {"by_login": "pat@example.com", "by_login_case": "PAT@EXAMPLE.COM", "by_unix": "ada",
                   "unix_case_mismatch": "Cap", "login_mixed_case": "cap@example.com", "spaces": "  ada  ",
                   "empty": "", "none": None, "unknown": "zed", "defaults": "new"}.items():
        b.add(f"_person_{n}", "apitokens._person", lambda key=key: apitokens._person(PEOPLE, key), [PEOPLE, key])

    class U:
        def __init__(self, **kw):
            self.__dict__.update(kw)
    b.add("_person_object", "apitokens._person",
          lambda: apitokens._person([U(login="o@example.com", unix="o", role=None, status=None)], "o"),
          [[{"login": "o@example.com", "unix": "o", "role": None, "status": None}], "o"],
          note="people[0] is an object with these attributes (users.User), not a dict")

    # check
    NOWC = 1750000000
    cdata = {"tokens": [
        trec(1, login="pat@example.com", account="pat", scopes=["read", "control"], expires=1800000000),
        trec(2, login="ada@example.com", account="ada", scopes=["read", "admin"], expires=1800000000),
        trec(3, login="pat@example.com", account="pat", expires=NOWC),
        trec(4, login="sam@example.com", account="sam"),
        trec(5, login="ivy@example.com", account="ivy"),
        trec(6, login="nobody@example.com", account="nobody"),
        trec(7, login="pat@example.com", account="other"),
        trec(8, login="pat", account="pat"),
        trec(9, login="Cap@Example.com", account="Cap"),
    ], "acted": {}}
    checks = {
        "ok_member": (tok(1), ""), "ok_admin": (tok(2), ""), "not_str": (None, ""), "int": (12, ""),
        "no_prefix": ("abc", ""), "short": ("tg_abc", ""), "long": (tok(1) + "a", ""),
        "bad_char": ("tg_" + "!" * 43, ""), "unknown": (tok(50), ""), "expired_at_now": (tok(3), ""),
        "revoked_person": (tok(4), ""), "invited_person": (tok(5), ""), "unknown_person": (tok(6), ""),
        "account_mismatch": (tok(7), ""), "login_by_unix": (tok(8), ""), "mixed_case_login": (tok(9), ""),
        "act_as_by_member": (tok(1), "ada"), "act_as_member": (tok(2), "pat"), "act_as_login": (tok(2), "pat@example.com"),
        "act_as_spaces": (tok(2), "  pat  "), "act_as_self": (tok(2), "ada"), "act_as_self_login_case": (tok(2), "ADA@example.com"),
        "act_as_admin": (tok(2), "bob"), "act_as_revoked": (tok(2), "sam"), "act_as_invited": (tok(2), "ivy"),
        "act_as_default_status": (tok(2), "new"), "act_as_unknown": (tok(2), "zed"),
        "act_as_no_account": (tok(2), "gone"), "act_as_whitespace_only": (tok(2), "   "),
        "act_as_none": (tok(2), None), "act_as_expired_token": (tok(3), "ada"),
    }
    for n, (t_, act) in checks.items():
        exists = ["pat", "ada", "bob", "sam", "ivy", "new", "Cap"]
        b.add(f"check_{n}", "apitokens.check",
              lambda t_=t_, act=act: apitokens.check(cdata, t_, PEOPLE, act, now=NOWC, account_exists=lambda u: u in exists),
              [cdata, t_, PEOPLE, act], {"now": NOWC}, setup={"existing_accounts": exists})
    b.add("check_expired_just_before", "apitokens.check",
          lambda: apitokens.check(cdata, tok(3), PEOPLE, now=NOWC - 0.5),
          [cdata, tok(3), PEOPLE], {"now": NOWC - 0.5})

    # touch
    for n, (r0, now) in {"never": ({"last_used": 0}, 1000), "recent": ({"last_used": 990}, 1000),
                         "exactly_60": ({"last_used": 940}, 1000), "59": ({"last_used": 941}, 1000),
                         "missing": ({}, 5), "null": ({"last_used": None}, 120), "float_now": ({"last_used": 0}, 100.9)}.items():
        holder = {"rec": dict(r0)}
        b.add(f"touch_{n}", "apitokens.touch", lambda h=holder, now=now: apitokens.touch(h["rec"], now), [r0, now],
              after=lambda h=holder: {"rec": h["rec"]})
    return b.write()


# ====================================================================== printers
class FakeCmds:
    """Stand-in commands (setup.commands): each entry {argv, rc, stdout, stderr, timeout?,
    stdout_base64?}; argv[0] is the command's name. A call that matches no entry returns rc 0
    with empty output. setup.installed: {name: dir} for shutil.which."""

    def __init__(self, cmds: list[dict], installed: dict):
        self.cmds, self.installed, self.calls = cmds, installed, []

    def which(self, name, mode=os.F_OK | os.X_OK, path=None):
        d = self.installed.get(name)
        if d is None or (path is not None and path != d):
            return None
        return f"{d}/{name}"

    def run(self, argv, capture_output=True, timeout=None, check=False, text=False, errors=None, **kw):
        argv = [os.path.basename(argv[0]), *argv[1:]]
        self.calls.append({"argv": argv, "timeout": timeout, "text": bool(text)})
        spec = next((c for c in self.cmds if c["argv"] == argv), {})
        if spec.get("timeout"):
            raise subprocess.TimeoutExpired(argv, timeout)
        out, errt = spec.get("stdout", ""), spec.get("stderr", "")
        if "stdout_base64" in spec:
            out = base64.b64decode(spec["stdout_base64"])
            if text:
                out = out.decode(errors="replace")
        elif not text:
            out = out.encode()
        if not text:
            errt = errt.encode()
        return subprocess.CompletedProcess(argv, spec.get("rc", 0), out, errt)


ALL_TOOLS = {n: "/usr/bin" for n in ("lpstat", "lpoptions", "ippfind", "lp", "cancel", "scanimage",
                                      "avahi-resolve-host-name")}
ALL_TOOLS.update({n: "/usr/sbin" for n in ("lpadmin", "cupsenable", "cupsaccept")})

LPSTAT_V = ("device for Office: ipp://printer-office.local:631/ipp/print\n"
            "device for Home_Laser: ipps://192.0.2.10/ipp/print\n"
            "device for Label: dnssd://Label%20Maker._ipp._tcp.local/\n")
LPSTAT_P = ("printer Home_Laser is idle.  enabled since Mon 01 Jan 2026 10:00:00 AM UTC\n"
            "\tForm mounted:\n\tDescription: Home laser\n\tLocation: Study\n"
            "printer Office now printing Office-12.  enabled since Mon 01 Jan 2026\n"
            "\tDescription: Office: colour\n\tLocation:\n"
            "printer Label disabled since Mon 01 Jan 2026 -\n\treason unknown\n"
            "printer Orphan is idle.  enabled since x\n")
LPSTAT_O = ("Office-12               pat             1024   Mon 01 Jan 2026 10:00:00 AM UTC\n"
            "Home_Laser-3            sam           204800   Mon 01 Jan 2026 09:00:00 AM UTC\n")
LPSTAT_DONE = "".join(f"Office-{i}  pat  {i}00  Sun 31 Dec 2025 0{i % 10}:00:00 PM UTC\n" for i in range(11, 0, -1))
IPPFIND = ("ipp://printer-office.local:631/ipp/print\tHP LaserJet Pro M404 series\tprinter-office.local.\n"
           "ipps://lab.local:631/ipp/print\tBrother HL-L2350DW\tlab.local\n"
           "ipp://printer-office.local:631/ipp/print\tduplicate\tx\n"
           "ipp://new.local/ipp/print\t \tnew.local.\n"
           "ipp://example.com/ipp/print\tEpson ET-2800 Series\texample.com\n"
           "http://bad.local/\tnot ipp\tbad.local\n")
SCANIMAGE_L = ("device `airscan:e0:Office Scanner' is a eSCL HP Office ip=192.0.2.10\n"
               "device `airscan:w1:Lab' is a WSD Brother Lab\n"
               "No scanners were identified.\n")


def record_printers() -> int:
    b = Book("tinyguy.printers")
    b.notes += [
        "Commands are stand-ins (FakeCmds in record.py): setup.commands lists each command's output by "
        "argv (argv[0] is the bare name); setup.installed is what shutil.which finds ({name: dir}). "
        "after.calls lists the commands run, in order, with their timeout. Nothing real (CUPS, SANE, "
        "avahi) is run, so no root, network or printer is needed.",
        "printers.scanners() keeps a five-minute cache in a module global; it is reset before every case.",
        "main(): argparse's own errors (unknown subcommand, bad --resolution) are skipped: their usage "
        "text is argparse's, not Tiny Guy's. A missing argument prints Python's IndexError text "
        "(\"list index out of range\"), recorded verbatim.",
        "Addresses: 192.0.2.0/24 (TEST-NET-1), *.local and example.com only.",
    ]
    b.add("constants", "printers.<constants>", lambda: {
        "QUEUE_RE": printers.QUEUE_RE.pattern, "URI_RE": printers.URI_RE.pattern, "JOB_RE": printers.JOB_RE.pattern,
        "SCANNER_RE": printers.SCANNER_RE.pattern, "MODES": printers.MODES, "RESOLUTIONS": printers.RESOLUTIONS,
        "FORMATS": printers.FORMATS, "TESTPAGE": printers.TESTPAGE, "SBIN": printers.SBIN})

    # the validators
    regex_inputs = {
        "QUEUE_RE": ["Office", "Home_Laser", "a", "a-b_c9", "_lead", "-lead", "has space", "dot.name", "x" * 63, "x" * 64,
                     "", "café", "a/b", "a\n"],
        "URI_RE": ["ipp://printer.local/ipp/print", "ipps://192.0.2.10:631/ipp/print", "dnssd://Label%20Maker._ipp._tcp.local/",
                   "IPP://x", "http://x", "ipp://", "ipp://a b", "ipp://a;b", "ipp://a'b", "ipp://a\"b", "ipp://a`b",
                   "ipp://a&b", "ipp://a|b", "ipp://a<b", "ipp://a>b", "ipp://" + "x" * 300, "ipp://" + "x" * 301,
                   "socket://192.0.2.10", "ipp://x\n"],
        "JOB_RE": ["Office-12", "Home_Laser-3", "Office-", "Office-1234567890", "Office-123456789", "-12", "a-b-1",
                   "Office-12a", "Office 12", "Office-12\n"],
        "SCANNER_RE": ["airscan:e0:Office Scanner", "escl:http://192.0.2.10:80", "a", ":lead", "x" * 201, "x" * 202,
                       "a;b", "a$b", "a`b", "a&b", "a|b", "a<b", "a>b", "a\nb", "a\rb", "a\x00b", "café"],
    }
    for rname, inputs in regex_inputs.items():
        rx = getattr(printers, rname)
        for i, t in enumerate(inputs):
            b.add(f"{rname}_{i}", f"printers.{rname}.fullmatch", lambda rx=rx, t=t: rx.fullmatch(t) is not None, [t],
                  note="result: whether the whole string matches")

    for n, q in {"ok": "Office", "empty": "", "none": None, "space": "My Printer", "too_long": "x" * 64}.items():
        b.add(f"_queue_{n}", "printers._queue", lambda q=q: printers._queue(q), [q])

    # parsers
    pv = {"sample": LPSTAT_V, "empty": "", "junk": "no devices\nscheduler is running\n",
          "spaces": "  device for A: ipp://a.local/  \n", "colon_in_name": "device for A:B: ipp://x/\n"}
    for n, t in pv.items():
        b.add(f"parse_lpstat_v_{n}", "printers.parse_lpstat_v", lambda t=t: printers.parse_lpstat_v(t), [t])
    pp = {"sample": LPSTAT_P, "empty": "", "description_before_printer": "\tDescription: x\nprinter A is idle.\n",
          "no_period": "printer A is idle\n", "printing_no_period": "printer B now printing B-1\n",
          "unknown_state": "printer C is stopped.\n\tDescription: x\n", "duplicate": "printer A is idle.\nprinter A disabled since x\n",
          "description_colon": "printer A is idle.\n\tDescription: a: b: c\n\tLocation:   room 1  \n"}
    for n, t in pp.items():
        b.add(f"parse_lpstat_p_{n}", "printers.parse_lpstat_p", lambda t=t: printers.parse_lpstat_p(t), [t])
    pj = {"sample": LPSTAT_O, "empty": "", "no_size": "Office-1 pat Mon\n", "dash_queue": "My-Printer-7 pat 10 now\n",
          "no_id": "Office pat 10 now\n", "indented": "   Office-1   pat   10   a   b   \n"}
    for n, t in pj.items():
        b.add(f"parse_jobs_{n}", "printers.parse_jobs", lambda t=t: printers.parse_jobs(t), [t])
    pi = {"sample": IPPFIND, "empty": "", "one_field": "ipp://a.local/\n", "two_fields": "ipp://a.local/\tModel\n",
          "empty_model": "ipp://a.local/\t\t\n", "many_fields": "ipp://a.local/\tM\th.local.\textra\n"}
    for n, t in pi.items():
        b.add(f"parse_ippfind_{n}", "printers.parse_ippfind", lambda t=t: printers.parse_ippfind(t), [t])
    ps = {"sample": SCANIMAGE_L, "empty": "", "straight_quote": "device 'escl:x' is a Thing\n",
          "bad_device": "device `a;b' is a Thing\n", "quote_in_name": "device `a'b' is a c' d\n"}
    for n, t in ps.items():
        b.add(f"parse_scanners_{n}", "printers.parse_scanners", lambda t=t: printers.parse_scanners(t), [t])

    # with stand-in commands
    def with_cmds(n, fn, call, args, cmds, installed=ALL_TOOLS, kwargs=None, note=None, extra_after=None):
        holder = {}

        def run():
            fake = FakeCmds(cmds, installed)
            holder["fake"] = fake
            printers._SCANNERS = (0.0, [])
            with mock.patch.object(printers.shutil, "which", fake.which), \
                 mock.patch.object(printers.subprocess, "run", fake.run):
                return call()

        def after():
            out = {"calls": holder["fake"].calls}
            if extra_after:
                out.update(extra_after())
            return out
        b.add(n, fn, run, args, kwargs, setup={"commands": cmds, "installed": installed}, after=after, note=note)

    def C(argv, stdout="", rc=0, stderr="", **kw):
        return {"argv": argv, "stdout": stdout, "rc": rc, "stderr": stderr, **kw}

    with_cmds("_tool_found", "printers._tool", lambda: printers._tool("lpstat"), ["lpstat"], [])
    with_cmds("_tool_sbin", "printers._tool", lambda: printers._tool("lpadmin"), ["lpadmin"], [],
              installed={"lpadmin": "/usr/sbin"}, note="not on PATH but in /usr/sbin: found there via which(path=)")
    with_cmds("_tool_sbin_only", "printers._tool", lambda: printers._tool("lpadmin"), ["lpadmin"], [],
              installed={"lpadmin": "/sbin"})
    with_cmds("_tool_missing", "printers._tool", lambda: printers._tool("lpstat"), ["lpstat"], [], installed={})
    with_cmds("_run_ok", "printers._run", lambda: printers._run(["lpstat", "-d"]), [["lpstat", "-d"]],
              [C(["lpstat", "-d"], "system default destination: Office\n")])
    with_cmds("_run_fail_last_line", "printers._run", lambda: printers._run(["lpadmin", "-x", "A"]), [["lpadmin", "-x", "A"]],
              [C(["lpadmin", "-x", "A"], rc=1, stderr="first\nlpadmin: The printer or class does not exist.\n")])
    with_cmds("_run_fail_no_stderr", "printers._run", lambda: printers._run(["lpadmin", "-x", "A"]), [["lpadmin", "-x", "A"]],
              [C(["lpadmin", "-x", "A"], rc=2)])
    with_cmds("_run_fail_long", "printers._run", lambda: printers._run(["lp", "x"]), [["lp", "x"]],
              [C(["lp", "x"], rc=1, stderr="e" * 400)])
    with_cmds("_run_fail_nocheck", "printers._run", lambda: printers._run(["lp", "x"], check=False), [["lp", "x"]],
              [C(["lp", "x"], "out", rc=1, stderr="bad")], kwargs={"check": False})
    with_cmds("_run_timeout", "printers._run", lambda: printers._run(["lpstat", "-v"]), [["lpstat", "-v"]],
              [C(["lpstat", "-v"], timeout=True)])
    with_cmds("_run_binary_fail", "printers._run", lambda: printers._run(["scanimage", "-L"], binary=True), [["scanimage", "-L"]],
              [C(["scanimage", "-L"], rc=1, stderr="scanimage: open of device failed\n")], kwargs={"binary": True})
    with_cmds("_run_missing_tool", "printers._run", lambda: printers._run(["lpstat", "-v"]), [["lpstat", "-v"]], [], installed={})

    qcmds = [C(["lpstat", "-v"], LPSTAT_V), C(["lpstat", "-l", "-p"], LPSTAT_P),
             C(["lpstat", "-d"], "system default destination: Home_Laser\n"),
             C(["lpoptions", "-p", "Office"], "device-uri=ipp://x printer-is-shared=true printer-info=Office"),
             C(["lpoptions", "-p", "Home_Laser"], "printer-is-shared=1"),
             C(["lpoptions", "-p", "Label"], "printer-is-shared=false")]
    with_cmds("queues_sample", "printers.queues", printers.queues, [], qcmds)
    with_cmds("queues_no_default", "printers.queues", printers.queues, [],
              [C(["lpstat", "-v"], LPSTAT_V), C(["lpstat", "-d"], "no system default destination\n")])
    with_cmds("queues_no_cups", "printers.queues", printers.queues, [], [], installed={})
    with_cmds("queues_empty", "printers.queues", printers.queues, [], [])

    jcmds = [C(["lpstat", "-W", "not-completed", "-o"], LPSTAT_O), C(["lpstat", "-W", "completed", "-o"], LPSTAT_DONE)]
    with_cmds("jobs_sample", "printers.jobs", printers.jobs, [], jcmds)
    with_cmds("jobs_recent_3", "printers.jobs", lambda: printers.jobs(3), [3], jcmds)
    with_cmds("jobs_recent_0", "printers.jobs", lambda: printers.jobs(recent=0), [], jcmds, kwargs={"recent": 0})
    with_cmds("jobs_no_cups", "printers.jobs", printers.jobs, [], [], installed={})
    with_cmds("job_owner_found", "printers.job_owner", lambda: printers.job_owner("Home_Laser-3"), ["Home_Laser-3"], jcmds)
    with_cmds("job_owner_done_only", "printers.job_owner", lambda: printers.job_owner("Office-5"), ["Office-5"], jcmds)

    ipp_argv = ["ippfind", "-T", "5", "_ipp._tcp", "-x", "printf", "%s\t%s\t%s\n", "{}", "{txt_ty}", "{service_hostname}", ";"]
    dcmds = [C(ipp_argv, IPPFIND), *qcmds,
             C(["avahi-resolve-host-name", "-4", "lab.local"], "lab.local\t192.0.2.10\n"),
             C(["avahi-resolve-host-name", "-4", "new.local"], "Failed to resolve host name 'new.local'\n", rc=1)]
    with_cmds("discover_sample", "printers.discover", printers.discover, [], dcmds,
              note="lab.local resolves to 192.0.2.10, Home_Laser's address: matched by address")
    ipp2 = list(ipp_argv)
    ipp2[2] = "2"
    with_cmds("discover_seconds", "printers.discover", lambda: printers.discover(2), [2],
              [C(ipp2, "ipp://Office Jet Pro 9010 Series.local/ipp\tHP OfficeJet Pro 9010 series\tOffice Jet.local.\n"
                       "ipp://x.local/\t!!!\tx.local\n"
                       "ipp://y.local/\tModel   With   Spaces SERIES\t\n")],
              installed={k: v for k, v in ALL_TOOLS.items() if k != "avahi-resolve-host-name"})
    with_cmds("discover_nothing", "printers.discover", printers.discover, [], [])
    with_cmds("_resolve_ok", "printers._resolve", lambda: printers._resolve("lab.local"), ["lab.local"],
              [C(["avahi-resolve-host-name", "-4", "lab.local"], "lab.local\t192.0.2.10\n")])
    with_cmds("_resolve_not_local", "printers._resolve", lambda: printers._resolve("example.com"), ["example.com"], [])
    with_cmds("_resolve_empty", "printers._resolve", lambda: printers._resolve(""), [""], [])
    with_cmds("_resolve_no_avahi", "printers._resolve", lambda: printers._resolve("lab.local"), ["lab.local"], [], installed={})
    with_cmds("_resolve_odd_output", "printers._resolve", lambda: printers._resolve("lab.local"), ["lab.local"],
              [C(["avahi-resolve-host-name", "-4", "lab.local"], "lab.local 192.0.2.10 extra\n")])

    scmd = [C(["scanimage", "-L"], SCANIMAGE_L)]
    with_cmds("scanners_sample", "printers.scanners", printers.scanners, [], scmd)
    with_cmds("scanners_none", "printers.scanners", printers.scanners, [], [C(["scanimage", "-L"], "No scanners were identified.\n")])
    with_cmds("scanners_no_sane", "printers.scanners", printers.scanners, [], [], installed={})

    def cached():
        printers._SCANNERS = (0.0, [])
        first = printers.scanners()
        fake2 = FakeCmds([C(["scanimage", "-L"], "")], ALL_TOOLS)
        with mock.patch.object(printers.subprocess, "run", fake2.run):
            second = printers.scanners()
            third = printers.scanners(fresh=True)
        return {"first": first, "second_cached": second, "fresh_empty_keeps_last": third, "second_calls": fake2.calls}
    with_cmds("scanners_cache", "printers.scanners", cached, [], scmd,
              note="first call finds two; then scanimage -L finds none: the cached list comes back without "
                   "running it, and fresh=True runs it and still returns the last non-empty list")

    pdf = b"%PDF-1.4\n%\xe2\xe3\xcf\xd3\nfake\n"
    dev = "airscan:e0:Office Scanner"
    scan_argv = ["scanimage", "-d", dev, "--mode", "Color", "--resolution", "300", "--format=pdf"]
    with_cmds("scan_ok", "printers.scan", lambda: printers.scan(dev), [dev],
              [*scmd, C(scan_argv, stdout_base64=base64.b64encode(pdf).decode())])
    gray = ["scanimage", "-d", "airscan:w1:Lab", "--mode", "Gray", "--resolution", "75", "--format=png"]
    with_cmds("scan_gray_png", "printers.scan", lambda: printers.scan("airscan:w1:Lab", "Gray", 75, "png"),
              ["airscan:w1:Lab", "Gray", 75, "png"], [*scmd, C(gray, stdout_base64=base64.b64encode(b"\x89PNG").decode())])
    with_cmds("scan_unknown_device", "printers.scan", lambda: printers.scan("airscan:zz"), ["airscan:zz"], scmd,
              note="looked up twice: the cached list, then a fresh one")
    with_cmds("scan_bad_device_text", "printers.scan", lambda: printers.scan("a;rm"), ["a;rm"], scmd)
    for n, (mode, res, fmt) in {"bad_mode": ("Lineart", 300, "pdf"), "bad_res": ("Color", 301, "pdf"),
                                 "bad_fmt": ("Color", 300, "tiff")}.items():
        with_cmds(f"scan_{n}", "printers.scan", lambda m=mode, r=res, f=fmt: printers.scan(dev, m, r, f), [dev, mode, res, fmt], scmd)
    with_cmds("scan_nothing_back", "printers.scan", lambda: printers.scan(dev), [dev], [*scmd, C(scan_argv, "")])
    with_cmds("scan_fails", "printers.scan", lambda: printers.scan(dev), [dev],
              [*scmd, C(scan_argv, rc=9, stderr="scanimage: sane_start: Device busy\n")])
    with_cmds("scan_timeout", "printers.scan", lambda: printers.scan(dev), [dev], [*scmd, C(scan_argv, timeout=True)])

    # changing queues (dry: the stand-in lpadmin)
    uri = "ipp://printer-office.local:631/ipp/print"
    with_cmds("add_ok", "printers.add", lambda: printers.add("Office", uri), ["Office", uri], [])
    with_cmds("add_all", "printers.add", lambda: printers.add("Office", uri, True, "i" * 130, "Study"),
              ["Office", uri, True, "i" * 130, "Study"], [])
    with_cmds("add_bad_name", "printers.add", lambda: printers.add("My Printer", uri), ["My Printer", uri], [])
    for n, u in {"http": "http://x/", "empty": "", "none": None, "quote": "ipp://x'y"}.items():
        with_cmds(f"add_bad_uri_{n}", "printers.add", lambda u=u: printers.add("Office", u), ["Office", u], [])
    lpadd = ["lpadmin", "-p", "Office", "-E", "-v", uri, "-m", "everywhere", "-o", "printer-is-shared=true"]
    with_cmds("add_lpadmin_fails", "printers.add", lambda: printers.add("Office", uri, True), ["Office", uri, True],
              [C(lpadd, rc=1, stderr="lpadmin: Unable to connect to printer.\n")])
    with_cmds("add_enable_fails_ignored", "printers.add", lambda: printers.add("Office", uri), ["Office", uri],
              [C(["cupsenable", "Office"], rc=1, stderr="x")])
    with_cmds("add_default_fails", "printers.add", lambda: printers.add("Office", uri, True), ["Office", uri, True],
              [C(["lpadmin", "-d", "Office"], rc=1, stderr="lpadmin: nope\n")])
    with_cmds("remove_ok", "printers.remove", lambda: printers.remove("Office"), ["Office"], [])
    with_cmds("remove_bad", "printers.remove", lambda: printers.remove("../x"), ["../x"], [])
    with_cmds("remove_fails", "printers.remove", lambda: printers.remove("Gone"), ["Gone"],
              [C(["lpadmin", "-x", "Gone"], rc=1, stderr="lpadmin: The printer or class does not exist.\n")])
    with_cmds("set_default_ok", "printers.set_default", lambda: printers.set_default("Office"), ["Office"], [])
    with_cmds("set_default_bad", "printers.set_default", lambda: printers.set_default(""), [""], [])
    tp = ["lp", "-d", "Office", "-t", "Tiny Guy test page", printers.TESTPAGE]
    with_cmds("test_page_ok", "printers.test_page", lambda: printers.test_page("Office"), ["Office"],
              [C(tp, "request id is Office-13 (1 file(s))\n")])
    with_cmds("test_page_bad", "printers.test_page", lambda: printers.test_page("a b"), ["a b"], [])
    with_cmds("cancel_ok", "printers.cancel", lambda: printers.cancel("Office-12"), ["Office-12"], [])
    for n, j in {"bad": "Office", "none": None, "injection": "Office-1;x"}.items():
        with_cmds(f"cancel_{n}", "printers.cancel", lambda j=j: printers.cancel(j), [j], [])
    with_cmds("cancel_fails", "printers.cancel", lambda: printers.cancel("Office-99"), ["Office-99"],
              [C(["cancel", "Office-99"], rc=1, stderr="cancel: Job #99 does not exist.\n")])

    # main
    def main_case(n, argv, cmds, installed=ALL_TOOLS, note=None):
        def call():
            out_b, err_s = io.BytesIO(), io.StringIO()
            out_t = io.TextIOWrapper(out_b, encoding="utf-8", write_through=True)
            with contextlib.redirect_stdout(out_t), contextlib.redirect_stderr(err_s):
                rc = printers.main(argv)
            out_t.flush()
            raw = out_b.getvalue()
            try:
                stdout = raw.decode()
            except UnicodeDecodeError:
                stdout = {"base64": base64.b64encode(raw).decode()}
            return {"exit": rc, "stdout": stdout, "stderr": err_s.getvalue()}
        with_cmds(n, "printers.main", call, [argv], cmds, installed=installed,
                  note=((note + " ") if note else "") + "result: {exit, stdout, stderr}")
    main_case("main_queues", ["queues"], qcmds)
    main_case("main_jobs", ["jobs"], jcmds)
    main_case("main_scanners", ["scanners"], scmd)
    main_case("main_discover", ["discover"], dcmds)
    main_case("main_add", ["add", "Office", uri, "--default", "--info", "Front office", "--location", "Hall"], [])
    main_case("main_add_missing_uri", ["add", "Office"], [])
    main_case("main_add_bad", ["add", "bad name", uri], [])
    main_case("main_remove", ["remove", "Office"], [])
    main_case("main_remove_missing", ["remove"], [])
    main_case("main_default", ["default", "Office"], [])
    main_case("main_test", ["test", "Office"], [C(tp, "request id is Office-13 (1 file(s))\n")])
    main_case("main_cancel", ["cancel", "Office-12"], [])
    main_case("main_cancel_bad", ["cancel", "nope"], [])
    main_case("main_scan", ["scan", dev, "--format", "pdf"], [*scmd, C(scan_argv, stdout_base64=base64.b64encode(pdf).decode())],
              note="stdout is the scan's bytes (base64 when not UTF-8).")
    main_case("main_scan_bad_mode", ["scan", dev, "--mode", "Lineart"], scmd)
    main_case("main_lpadmin_fails", ["remove", "Gone"],
              [C(["lpadmin", "-x", "Gone"], rc=1, stderr="lpadmin: The printer or class does not exist.\n")])
    main_case("main_no_tool", ["default", "Office"], [], installed={})
    return b.write()


def main() -> None:
    counts = {"markdown": record_markdown(), "sshkeys": record_sshkeys(), "apitokens": record_apitokens(),
              "printers": record_printers()}
    print(json.dumps(counts), sum(counts.values()))


if __name__ == "__main__":
    main()
