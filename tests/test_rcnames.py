"""Remote Control session names (lib/tinyguy/remotecontrol.py): the machine prefix's default,
the parts on a person's list (lib/tinyguy/lists.py repo_names, rc_name), the titles made from
them, [remote_control] in the machine's config, whether a Claude window's prompt is empty
(so /rename may be typed into it), and u_sync's renaming.

Run: cd tests && python3.12 -m unittest test_rcnames
"""

import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import lists  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import remotecontrol as rcs  # noqa: E402

M = "example"


def a_list() -> lists.PersonalList:
    lst = lists.PersonalList("pat", (cfg.Project("web", "Org/web", "Web"), cfg.Project("web-2", "Org/web", "Web 2"),
                                     cfg.Project("api", "Org/api", "API"), cfg.Project("lib", "Org/lib", "Lib")))
    return lst.with_group(cfg.Workspace("shop", "Shop", [lst.copy("api"), lst.copy("lib")]))


def head(home: Path, name: str, text: str) -> None:
    git = home / "projects" / name / ".git"
    git.mkdir(parents=True, exist_ok=True)
    (git / "HEAD").write_text(text)


class Prefix(unittest.TestCase):
    def test_default_prefix(self):
        for fqdn, want in (("tinyguy.sunflowerroad.com", "sunflowerroad"), ("tinyguy.ownx.org", "ownx"),
                           ("tinyguy.dev.example.com", "dev"), ("tinyguy.com", "tinyguy"),
                           ("box.example.com", "box"), ("TinyGuy.Example.com", "example"),
                           ("tinyguy.example.com.", "example"), ("localhost", "localhost"), ("", "")):
            self.assertEqual(rcs.default_prefix(fqdn), want, fqdn)

    def test_machine_prefix(self):
        c = cfg.Config("example.com", ())
        self.assertEqual(rcs.machine_prefix(c), "example")
        c = cfg.Config("example.com", (), dashboard_host="tg.lab.example.com")
        self.assertEqual(rcs.machine_prefix(c), "tg")
        c = cfg.Config("example.com", (), remote_control=cfg.RemoteControlConfig("Home lab"))
        self.assertEqual(rcs.machine_prefix(c), "Home lab")

    def test_repo_default(self):
        self.assertEqual(rcs.repo_default("Org/web"), "web")
        self.assertEqual(rcs.repo_default("Org/web.site"), "web.site")


class Titles(unittest.TestCase):
    def setUp(self):
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        self.home = Path(d.name)

    def test_spec(self):
        lst = a_list().with_repo_name("org/WEB", "site").with_rc_name("web-2", "review")
        self.assertEqual(rcs.spec(lst, M), {
            "web": {"kind": "copy", "parts": [M, "site", ""]},
            "web-2": {"kind": "copy", "parts": [M, "site", "review"]},
            "shop": {"kind": "group", "parts": [M, "Shop", ""]}})
        lst = lst.with_rc_name("shop", "Store")
        self.assertEqual(rcs.spec(lst, M)["shop"]["parts"], [M, "Store", ""])
        self.assertEqual(json.loads(json.dumps(rcs.spec(lst, M))), rcs.spec(lst, M))

    def test_branch_or_name(self):
        head(self.home, "web", "ref: refs/heads/fix/login\n")
        head(self.home, "web-2", "0123456789abcdef0123456789abcdef01234567\n")      # detached
        out = rcs.titles(str(self.home), rcs.spec(a_list(), M))
        self.assertEqual(out["web"], {"title": "example · web · fix/login", "branch": "fix/login"})
        self.assertEqual(out["web-2"], {"title": "example · web · web-2"})
        self.assertEqual(out["shop"], {"title": "example · Shop"})                   # a group: never a branch

    def test_worktree_git_file(self):
        (self.home / "projects" / "web").mkdir(parents=True)
        (self.home / "projects" / "web" / ".git").write_text("gitdir: ../gitdirs/web\n")
        (self.home / "projects" / "gitdirs" / "web").mkdir(parents=True)
        (self.home / "projects" / "gitdirs" / "web" / "HEAD").write_text("ref: refs/heads/main\n")
        self.assertEqual(rcs.branch(self.home / "projects" / "web"), "main")
        self.assertEqual(rcs.branch(self.home / "projects" / "nope"), "")

    def test_set_copy_name_wins_over_the_branch(self):
        head(self.home, "web", "ref: refs/heads/main\n")
        out = rcs.titles(str(self.home), rcs.spec(a_list().with_rc_name("web", "Login fix"), M))
        self.assertEqual(out["web"], {"title": "example · web · Login fix", "branch": "main"})

    def test_empty_parts_are_left_out(self):
        out = rcs.titles(str(self.home), {"g": {"kind": "group", "parts": ["", "Shop", ""]},
                                          "w": {"kind": "copy", "parts": ["", "web", "x"]}})
        self.assertEqual((out["g"]["title"], out["w"]["title"]), ("Shop", "web · x"))

    def test_equal_titles_get_their_names(self):
        head(self.home, "web", "ref: refs/heads/main\n")
        head(self.home, "web-2", "ref: refs/heads/main\n")
        out = rcs.titles(str(self.home), rcs.spec(a_list(), M))
        self.assertEqual(out["web"]["title"], "example · web · main · web")
        self.assertEqual(out["web-2"]["title"], "example · web · main · web-2")
        self.assertEqual(out["shop"]["title"], "example · Shop")
        # A group named like a copy's title.
        lst = a_list().with_rc_name("shop", "web · main")
        out = rcs.titles(str(self.home), rcs.spec(lst.with_rc_name("web-2", "other"), M))
        self.assertEqual(out["web"]["title"], "example · web · main · web")
        self.assertEqual(out["shop"]["title"], "example · web · main · shop")

    def test_cut_to_name_max(self):
        long = "x" * cfg.RC_PART_MAX
        lst = a_list().with_rc_name("web", long).with_rc_name("web-2", long).with_repo_name("Org/web", long)
        out = rcs.titles(str(self.home), rcs.spec(lst, M))
        self.assertEqual(len(out["web"]["title"]), rcs.NAME_MAX)
        self.assertTrue(out["web"]["title"].endswith(" · web"))         # the name that tells them apart is kept
        self.assertTrue(out["web-2"]["title"].endswith(" · web-2"))
        self.assertEqual(len(out["web-2"]["title"]), rcs.NAME_MAX)
        # A cut right after a separator doesn't leave it at the end.
        out = rcs.titles(str(self.home), {"w": {"kind": "copy", "parts": ["a" * 62, "web", "x"]}})
        self.assertEqual(out["w"]["title"], "a" * 62)


class ListFile(unittest.TestCase):
    def test_round_trip(self):
        lst = a_list().with_repo_name("Org/web", "  my   site ").with_rc_name("web", " fix   login")
        lst = lst.with_rc_name("shop", "Store")
        self.assertEqual(lst.repo_name("ORG/WEB"), "my site")
        self.assertEqual(lst.copy("web").rc_name, "fix login")
        self.assertEqual(lst.group("shop").rc_name, "Store")
        text = lists.dumps(lst)
        d = json.loads(text)
        self.assertEqual(d["repo_names"], {"Org/web": "my site"})
        self.assertEqual(d["copies"][0]["rc_name"], "fix login")
        self.assertNotIn("rc_name", d["copies"][1])                     # the default: left out
        self.assertEqual(d["groups"][0]["rc_name"], "Store")
        self.assertEqual(lists.parse(text, "pat"), lst)
        self.assertEqual(lists.PersonalList.from_dict(lst.as_dict()), lst)
        self.assertNotIn("repo_names", lists.PersonalList("pat").as_dict())
        self.assertNotIn("rc_name", json.loads(lists.dumps(a_list()))["groups"][0])

    def test_group_members_follow_their_copy(self):
        lst = a_list().with_rc_name("api", "core")
        self.assertEqual(lst.group("shop").members[0].rc_name, "core")
        self.assertEqual(lists.parse(lists.dumps(lst), "pat"), lst)

    def test_set_and_clear(self):
        lst = a_list().with_repo_name("Org/web", "site").with_repo_name("org/web", "web site")
        self.assertEqual(lst.repo_names, (("org/web", "web site"),))
        self.assertEqual(lst.with_repo_name("Org/WEB", " ").repo_names, ())
        self.assertEqual(lst.with_rc_name("web", "x").with_rc_name("web", "").copy("web").rc_name, "")
        with self.assertRaises(KeyError):
            lst.with_rc_name("nope", "x")
        for bad in ("x" * (cfg.RC_PART_MAX + 1), "a\nb", "a\x1bb", None, 5):
            with self.assertRaises(lists.ListError):
                lst.with_rc_name("web", bad)
            with self.assertRaises(lists.ListError):
                lst.with_repo_name("Org/web", bad)
        with self.assertRaises(lists.ListError):
            lst.with_repo_name("not a repo", "x")

    def test_other_changes_keep_them(self):
        lst = a_list().with_repo_name("Org/web", "site")
        self.assertEqual(lst.with_copy(cfg.Project("new", "Org/new", "New")).repo_names, lst.repo_names)
        self.assertEqual(lst.with_removed("web", 5).repo_names, lst.repo_names)
        self.assertEqual(lst.without_group("shop").repo_names, lst.repo_names)

    def test_parse_refuses(self):
        good = json.loads(lists.dumps(a_list()))
        for change, words in ((lambda d: d["copies"][0].update(rc_name="x" * 41), "rc_name"),
                              (lambda d: d["copies"][0].update(rc_name=5), "rc_name"),
                              (lambda d: d["groups"][0].update(rc_name="a\nb"), "rc_name"),
                              (lambda d: d.update(repo_names=["Org/web"]), "repo_names"),
                              (lambda d: d.update(repo_names={"web": "x"}), "isn't a repository"),
                              (lambda d: d.update(repo_names={"Org/web": 1}), "Org/web"),
                              (lambda d: d.update(repo_names={"Org/web": "a\tb"}), "Org/web")):
            d = json.loads(json.dumps(good))
            change(d)
            with self.assertRaises(lists.ListError) as e:
                lists.parse(json.dumps(d), "pat")
            self.assertIn(words, str(e.exception))

    def test_parse_leaves_out_empty_repo_names(self):
        d = json.loads(lists.dumps(a_list()))
        d["repo_names"] = {"Org/web": ""}
        self.assertEqual(lists.parse(json.dumps(d), "pat").repo_names, ())


class ConfigTable(unittest.TestCase):
    def test_parse_remote_control(self):
        self.assertEqual(cfg.parse_remote_control(None), cfg.RemoteControlConfig(""))
        self.assertEqual(cfg.parse_remote_control({}), cfg.RemoteControlConfig(""))
        self.assertEqual(cfg.parse_remote_control({"prefix": "  Home   lab "}).prefix, "Home lab")
        for bad in ("x", {"prefix": "x" * 41}, {"prefix": "a\nb"}, {"prefix": 5}, {"name": "x"}):
            with self.assertRaises(cfg.ConfigError):
                cfg.parse_remote_control(bad)

    def test_toml_round_trip(self):
        import tomllib
        r = cfg.RemoteControlConfig('lab "one"')
        self.assertEqual(cfg.parse_remote_control(tomllib.loads(cfg.remote_control_toml(r))), r)


# Screens as `tmux capture-pane -p -e` gives them (SGR 2 dim, 7 reverse; 38;5 / 38;2 colors).
RULE = "\x1b[38;5;244m" + "─" * 60 + "\x1b[39m"
EMPTY_PLACEHOLDER = "\n".join([
    "\x1b[1m⏺\x1b[0m Done. The tests pass.",
    "",
    RULE,
    "❯ \x1b[7mT\x1b[27m\x1b[2mry \"write a test for login.py\"\x1b[22m",
    RULE,
    "  \x1b[2m? for shortcuts\x1b[22m                                  \x1b[38;2;153;153;153m◯ /ide\x1b[39m",
    ""])
EMPTY_BOXED = "\n".join([
    "\x1b[38;5;246m╭" + "─" * 58 + "╮\x1b[39m",
    "\x1b[38;5;246m│\x1b[39m > \x1b[7m \x1b[27m" + " " * 54 + "\x1b[38;5;246m│\x1b[39m",
    "\x1b[38;5;246m╰" + "─" * 58 + "╯\x1b[39m",
    "  \x1b[2m? for shortcuts\x1b[0m",
    ""])
DRAFT = "\n".join([
    RULE,
    "❯ fix the login redirect\x1b[7m \x1b[27m",
    RULE,
    "  \x1b[2m? for shortcuts\x1b[22m",
    ""])
DRAFT_CURSOR_AT_START = "\n".join([RULE, "❯ \x1b[7mf\x1b[27mix it", RULE, ""])
ONE_LETTER = "\n".join([RULE, "❯ \x1b[7mx\x1b[27m", RULE, ""])
GRAY_TEXT = "\n".join([RULE, "❯ \x1b[38;2;2;2;2mtyped in a color\x1b[39m", RULE, ""])
PERMISSION = "\n".join([
    "\x1b[1m⏺\x1b[0m \x1b[1mUpdate\x1b[0m(login.py)",
    "",
    "\x1b[38;5;174m╭" + "─" * 58 + "╮\x1b[39m",
    "\x1b[38;5;174m│\x1b[39m Do you want to make this edit to \x1b[1mlogin.py\x1b[22m?" + " " * 9 + "\x1b[38;5;174m│\x1b[39m",
    "\x1b[38;5;174m│\x1b[39m \x1b[38;5;153m❯ 1. Yes\x1b[39m" + " " * 48 + "\x1b[38;5;174m│\x1b[39m",
    "\x1b[38;5;174m│\x1b[39m   2. Yes, allow all edits during this session (shift+tab) \x1b[38;5;174m│\x1b[39m",
    "\x1b[38;5;174m│\x1b[39m   3. No, and tell Claude what to do differently (\x1b[1mesc\x1b[22m)  \x1b[38;5;174m│\x1b[39m",
    "\x1b[38;5;174m╰" + "─" * 58 + "╯\x1b[39m",
    ""])
SHELL = "\n".join(["Claude exited. Restarting in 3s, continuing the conversation.",
                   "Press Ctrl-C now for a shell instead (type 'exit' there to come back).",
                   "pat@box:~/projects/web$ ", ""])
WORKING_WITH_QUOTE = "\n".join([
    "> a quoted line in Claude's answer",
    "\x1b[38;5;174m✻\x1b[39m Thinking… \x1b[2m(12s · esc to interrupt)\x1b[22m",
    RULE,
    "❯ \x1b[7m \x1b[27m",
    RULE,
    ""])


class PromptEmpty(unittest.TestCase):
    def test_empty(self):
        for name, screen in (("placeholder", EMPTY_PLACEHOLDER), ("boxed", EMPTY_BOXED),
                             ("working", WORKING_WITH_QUOTE), ("bare", "❯\n"), ("ascii", "> \n")):
            self.assertTrue(rcs.prompt_empty(screen), name)

    def test_not_empty(self):
        for name, screen in (("draft", DRAFT), ("cursor at start", DRAFT_CURSOR_AT_START),
                             ("one letter", ONE_LETTER), ("color with a 2 in it", GRAY_TEXT),
                             ("permission menu", PERMISSION), ("no prompt", SHELL), ("nothing", ""),
                             ("no space after the marker", "❯x\n"), ("draft, then a quote", "> \n❯ hi\n")):
            self.assertFalse(rcs.prompt_empty(screen), name)

    def test_claude_code_2_1(self):
        # Prompt lines captured from Claude Code 2.1 in tmux: the marker is followed by a
        # no-break space, and the placeholder is dim.
        rule = "\x1b[38;5;245m" + "─" * 40
        empty = "\n".join([rule, '\x1b[39m❯\xa0\x1b[2mTry "how do I log an error?"\x1b[0m', rule, ""])
        draft = "\n".join([rule, "\x1b[39m❯\xa0hello draft", rule, ""])
        self.assertTrue(rcs.prompt_empty(empty))
        self.assertFalse(rcs.prompt_empty(draft))

    def test_dim_reset_by_0(self):
        self.assertFalse(rcs.prompt_empty("❯ \x1b[2mTry\x1b[0m typed\n"))
        self.assertTrue(rcs.prompt_empty("❯ \x1b[2;38;5;8mTry\x1b[0m   \n"))


class Sync(unittest.TestCase):
    """u_sync with tmux and /proc given."""

    def setUp(self):
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        self.home = Path(d.name)
        head(self.home, "web", "ref: refs/heads/main\n")
        (self.home / ".config" / "tinyguy" / "rc").mkdir(parents=True)
        (self.home / ".config" / "tinyguy" / "rc" / "web").touch()
        self.sp = rcs.spec(a_list(), M)
        self.running = {"claude-web": 10}
        self.procs = {10: {"pid": 11, "session_name": "tg-pat-web", "started": 1}}
        self.screen, self.activity, self.typed = EMPTY_PLACEHOLDER, "0", []

        def tmux(*args):
            if args[0] == "list-clients":
                return mock.Mock(returncode=0, stdout=self.activity + "\n")
            if args[0] == "capture-pane":
                return mock.Mock(returncode=0, stdout=self.screen)
            self.typed.append(args)
            return mock.Mock(returncode=0, stdout="")
        for name, fake in (("_windows", lambda: self.running), ("_procs", lambda: {1: (0, 0)}),
                           ("_rc_process", lambda pane, *a: self.procs.get(pane, {})), ("_tmux", tmux)):
            p = mock.patch.object(rcs, name, side_effect=fake)
            p.start()
            self.addCleanup(p.stop)

    def test_renames_when_safe(self):
        out = rcs.u_sync(str(self.home), self.sp, True)
        want = "example · web · main"
        self.assertEqual(out["web"], {"want": want, "branch": "main", "now": want, "on": True})
        self.assertEqual(out["shop"], {"want": "example · Shop", "on": False})
        self.assertEqual(self.typed, [("send-keys", "-t", "=claude-web:claude", "-l", f"/rename {want}"),
                                      ("send-keys", "-t", "=claude-web:claude", "Enter")])
        rec = json.loads((self.home / ".config" / "tinyguy" / "rc-titles.json").read_text())
        self.assertEqual(rec, {"web": {"pid": 11, "title": want}})
        # The same Claude: its title is the one typed; nothing more is typed.
        self.typed.clear()
        self.assertEqual(rcs.u_sync(str(self.home), self.sp, True)["web"]["now"], want)
        self.assertEqual(self.typed, [])
        # u_facts reports the typed title for that process.
        with mock.patch.object(rcs.subprocess, "run", return_value=mock.Mock(
                returncode=0, stdout="claude-web\tclaude\t5\t10\n")):
            facts = rcs.u_facts(str(self.home), ["web"])
        self.assertEqual(facts["web"]["process"]["session_name"], want)
        # A Claude started again (another pid) has the name it started with.
        self.procs[10] = {"pid": 12, "session_name": want, "started": 2}
        self.assertEqual(rcs.u_sync(str(self.home), self.sp, True)["web"]["now"], want)
        self.assertFalse((self.home / ".config" / "tinyguy" / "rc-titles.json").read_text().strip("{}\n "))

    def test_pending_while_typing_or_asked_not_to(self):
        import time
        self.activity = str(int(time.time()) - 3)
        out = rcs.u_sync(str(self.home), self.sp, True)
        self.assertEqual((out["web"]["now"], out["web"]["pending"]), ("tg-pat-web", True))
        self.activity, self.screen = "0", DRAFT
        self.assertTrue(rcs.u_sync(str(self.home), self.sp, True)["web"]["pending"])
        self.screen = EMPTY_PLACEHOLDER
        self.assertTrue(rcs.u_sync(str(self.home), self.sp, False)["web"]["pending"])
        self.assertEqual(self.typed, [])

    def test_describe_uses_want_without_a_claude(self):
        self.assertEqual(rcs.describe("web", {"on": True}, 0, "example · web · main")["session_name"],
                         "example · web · main")
        self.assertEqual(rcs.describe("web", {"on": True, "activity": 1, "process": {"pid": 1, "session_name": "a"}},
                                      5, "b")["session_name"], "a")


if __name__ == "__main__":
    unittest.main()
