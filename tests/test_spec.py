"""The .tinyguy.toml spec's machine-readable files (spec/): Tiny Guy's parser gives every
example's expected result, and spec/schema.json has the keys the parser accepts."""
import json
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import serve as srv  # noqa: E402

SPEC = ROOT / "spec"
SCHEMA = json.loads((SPEC / "schema.json").read_text())


def read_example(toml: Path) -> tuple[str, list[str]]:
    """(the error, "" when it's read; its x- names) from Tiny Guy's parser, for a copy with
    this file and a compose file in its top level and in its dir."""
    with tempfile.TemporaryDirectory() as d:
        copy = Path(d)
        text = toml.read_text()
        (copy / srv.RECIPE_FILE).write_text(text)
        (copy / "compose.yaml").write_text("services: {}\n")
        try:
            folder = (tomllib.loads(text).get("serve") or {}).get("dir")
        except (tomllib.TOMLDecodeError, AttributeError):
            folder = None
        if isinstance(folder, str) and srv._rel_ok(folder):
            (copy / folder).mkdir(parents=True, exist_ok=True)
            (copy / folder / "compose.yaml").write_text("services: {}\n")
        r = srv.detect(copy)
        _, opt_err = srv.declared_options(copy)
        return "; ".join(e for e in (r.error, opt_err) if e), r.ignored


class ExampleTests(unittest.TestCase):
    def test_every_example_has_its_expected_result(self):
        examples = sorted(SPEC.glob("examples/*.toml"))
        self.assertGreater(len(examples), 10)
        for toml in examples:
            with self.subTest(toml.name):
                want = json.loads(toml.with_suffix(".json").read_text())
                self.assertLessEqual(set(want), {"valid", "ignored", "error_contains"}, "result keys")
                err, ignored = read_example(toml)
                if want["valid"]:
                    self.assertEqual(err, "")
                    self.assertEqual(sorted(ignored), sorted(want.get("ignored", [])))
                else:
                    self.assertNotEqual(err, "", "refused")
                    self.assertIn(want["error_contains"], err)

    def test_every_example_has_a_result_file(self):
        tomls = {p.stem for p in SPEC.glob("examples/*.toml")}
        results = {p.stem for p in SPEC.glob("examples/*.json")}
        self.assertEqual(tomls, results)

    def test_documented_files_are_examples(self):
        """Every complete file in docs/REPO-CONFIG.md (a TOML block with [serve]) is one of the examples."""
        import re
        doc = (ROOT / "docs" / "REPO-CONFIG.md").read_text()
        blocks = [b for b in re.findall(r"```toml\n(.*?)```", doc, re.S) if "[serve]" in b]
        examples = [tomllib.loads(p.read_text()) for p in SPEC.glob("examples/*.toml")]
        for b in blocks:
            with self.subTest(b.splitlines()[0]):
                self.assertIn(tomllib.loads(b), examples)


class SchemaTests(unittest.TestCase):
    """spec/schema.json and the parser accept the same keys (the standard library can't
    validate JSON Schema, so the key sets and allowed values are compared)."""

    defs = SCHEMA["$defs"]

    def keys(self, node: dict) -> set:
        return set(node.get("properties", {}))

    def test_draft_and_spec_version(self):
        self.assertEqual(SCHEMA["$schema"], "https://json-schema.org/draft/2020-12/schema")
        self.assertEqual(SCHEMA["properties"]["spec"]["const"], srv.SPEC)

    def test_top_level(self):
        self.assertEqual(self.keys(SCHEMA), set(srv.TOP_KEYS))

    def test_serve(self):
        self.assertEqual(self.keys(self.defs["serve"]), set(srv.SERVE_KEYS))
        props = self.defs["serve"]["properties"]
        self.assertEqual(set(props["kind"]["enum"]), set(srv.KINDS))
        self.assertEqual(set(props["needs"]["items"]["enum"]), set(srv.NEEDS))
        for w in srv.PREPARE_WHEN:
            self.assertRegex(w, props["prepare_when"]["pattern"])

    def test_options(self):
        self.assertEqual(self.keys(self.defs["option"]), set(srv.OPTION_KEYS))
        self.assertEqual(set(self.defs["option"]["properties"]["type"]["enum"]), {"bool", "choice", "text"})
        reserved = self.defs["reservedName"]["anyOf"]
        self.assertEqual(set(reserved[0]["enum"]), srv.RESERVED_OPTIONS)
        import re
        pattern = re.compile(reserved[1]["pattern"])
        for name in ["COMPOSE_PROFILES", "COMPOSE_PROFILESX", "PHP_X"] + [p + "X" for p in srv.RESERVED_PREFIXES]:
            with self.subTest(name):        # the prefixes, except the names that may be set (COMPOSE_PROFILES)
                self.assertEqual(bool(pattern.search(name)),
                                 name.startswith(srv.RESERVED_PREFIXES) and name not in srv.UNRESERVED)
        self.assertEqual(len(reserved), 2)
        for table in ("env", "options", "secrets"):
            self.assertEqual(self.defs[table]["patternProperties"].keys() - {"^x-"}, {srv.OPTION_NAME_RE.pattern})
        self.assertEqual(self.defs["options"]["propertyNames"], {"not": {"$ref": "#/$defs/reservedName"}})
        # options only (COMPOSE_PROFILES): [env] and [secrets] refuse them too
        self.assertEqual(set(self.defs["optionOnlyName"]["enum"]), srv.UNRESERVED)
        for table in ("env", "secrets"):
            self.assertEqual(self.defs[table]["propertyNames"],
                             {"not": {"anyOf": [{"$ref": "#/$defs/reservedName"}, {"$ref": "#/$defs/optionOnlyName"}]}})
        for name in srv.UNRESERVED:
            self.assertTrue(srv.option_allowed(name))
            self.assertFalse(srv.env_name_ok(name))
        self.assertTrue(srv.env_name_ok("LOG_LEVEL"))

    def test_checks(self):
        check = self.defs["check"]
        self.assertEqual(self.keys(check), set(srv.CHECK_KEYS))
        self.assertEqual(check["required"], ["run"])
        self.assertEqual(set(check["properties"]["needs"]["enum"]), set(srv.CHECK_NEEDS))
        names = self.defs["checks"]["propertyNames"]["anyOf"][0]["pattern"]
        self.assertEqual(names, f"^{srv.CHECK_NAME_RE.pattern}$")
        self.assertIn(f"^(?!x-){srv.CHECK_NAME_RE.pattern}$", self.defs["checks"]["patternProperties"])

    def test_seed_files(self):
        """The schema's file name rule is the parser's, apart from .. (the parser's alone)."""
        import re
        node = self.defs["seed_files"]
        names = node["propertyNames"]["anyOf"][0]
        for name in ("accounts.sql.gz", "a", "_x", "-x", "dump-2026_12.tar", "a" * 255, "x-toby-bucket"):
            with self.subTest(name):
                self.assertTrue(srv.seed_name_ok(name))
                self.assertRegex(name, names["pattern"])
        for name in (".env", "..", "dumps/a.sql", "a b", "a+b", "", "a" * 256, "/etc/passwd"):
            with self.subTest(name):
                self.assertFalse(srv.seed_name_ok(name))
                self.assertFalse(re.fullmatch(names["pattern"][1:-1], name) and len(name) <= names["maxLength"])
        self.assertFalse(srv.seed_name_ok("a..b"))

    def test_errors(self):
        from tinyguy import errorlog
        self.assertEqual(self.keys(self.defs["errors"]), set(srv.ERRORS_KEYS))
        self.assertEqual(self.defs["errorFormat"]["enum"], list(errorlog.FORMATS))
        self.assertEqual(self.keys(self.defs["errorFile"]), {"path", "format"})
        self.assertEqual(self.keys(self.defs["errorService"]), {"service", "format"})
        self.assertEqual(self.defs["serviceName"]["pattern"], "^" + srv.SERVICE_NAME.pattern + "$")
        self.assertLessEqual({"ERRORS_URL", "ERRORS_TOKEN"}, set(self.defs["reservedName"]["anyOf"][0]["enum"]))

    def test_x_names_at_every_level(self):
        tables = [SCHEMA] + [n for n in self.defs.values() if n.get("type") == "object"]
        # the top level, serve, links, seed_files, env, options, an option, checks, a check, secrets,
        # errors, an error file, an error service
        self.assertEqual(len(tables), 13)
        for t in tables:
            with self.subTest(t.get("description", "")[:30]):
                self.assertIn("^x-", t["patternProperties"])
                self.assertIs(t["additionalProperties"], False)


class ErrorsReportTests(unittest.TestCase):
    """spec/errors-report.schema.json, the body an app sends to ERRORS_URL, on its examples
    (spec/errors-report-examples/), with a validator for the keywords the schema uses."""

    schema = json.loads((SPEC / "errors-report.schema.json").read_text())
    EXAMPLES = SPEC / "errors-report-examples"
    KEYWORDS = {"$schema", "$id", "$defs", "$ref", "title", "description", "type", "required", "properties",
                "items", "enum", "maxItems", "minLength", "minimum", "pattern"}
    TYPES = {"object": dict, "array": list, "string": str, "integer": int}

    def check(self, value, node: dict, at: str = "") -> list[str]:
        """The places where value doesn't fit node: ["errors[0].level", ...]."""
        import re
        if "$ref" in node:
            return self.check(value, self.schema["$defs"][node["$ref"].removeprefix("#/$defs/")], at)
        t = node.get("type")
        if t and (not isinstance(value, self.TYPES[t]) or isinstance(value, bool)):
            return [at]
        if "enum" in node and value not in node["enum"]:
            return [at]
        if isinstance(value, str) and (len(value) < node.get("minLength", 0)
                                       or "pattern" in node and not re.search(node["pattern"], value)):
            return [at]
        if isinstance(value, int) and value < node.get("minimum", value):
            return [at]
        out = []
        if isinstance(value, list):
            if len(value) > node.get("maxItems", len(value)):
                out.append(at)
            for i, v in enumerate(value):
                out += self.check(v, node.get("items", {}), f"{at}[{i}]")
        if isinstance(value, dict):
            out += [f"{at}.{k}".lstrip(".") for k in node.get("required", []) if k not in value]
            for k, sub in node.get("properties", {}).items():
                if k in value:
                    out += self.check(value[k], sub, f"{at}.{k}".lstrip("."))
        return out

    def test_the_validator_knows_every_keyword(self):
        def walk(node):
            if isinstance(node, dict):
                for k, v in node.items():
                    if k in ("properties", "$defs"):
                        for sub in v.values():
                            walk(sub)
                    else:
                        self.assertIn(k, self.KEYWORDS)
                        walk(v)
        walk(self.schema)
        self.assertEqual(self.schema["$schema"], "https://json-schema.org/draft/2020-12/schema")

    def test_the_fields(self):
        report = self.schema["$defs"]["report"]
        self.assertEqual(report["required"], ["event_id", "occurred_at", "level", "message"])
        self.assertEqual(set(report["properties"]), {"event_id", "occurred_at", "level", "message", "kind", "file",
                                                     "line", "trace", "previous", "source", "request", "user", "context"})
        self.assertEqual(report["properties"]["level"]["enum"], ["fatal", "error", "warning", "notice"])
        self.assertEqual(report["properties"]["source"]["enum"], ["server", "cli", "browser"])
        self.assertEqual(set(self.schema["$defs"]["frame"]["properties"]), {"file", "line", "function", "class"})
        self.assertEqual(set(self.schema["$defs"]["previous"]["properties"]), {"kind", "message", "file", "line", "trace"})
        self.assertEqual(self.schema["properties"]["errors"]["maxItems"], 50)
        self.assertNotIn("additionalProperties", json.dumps(self.schema))     # a host ignores fields it doesn't know

    def test_valid_example(self):
        body = json.loads((self.EXAMPLES / "valid.json").read_text())
        self.assertEqual(self.check(body, self.schema), [])
        self.assertLess(len(json.dumps(body).encode()), 1_000_000)
        self.assertIn("release", body["errors"][0])                           # a field the schema doesn't name

    def test_invalid_example(self):
        body = json.loads((self.EXAMPLES / "invalid.json").read_text())
        self.assertEqual(sorted(self.check(body, self.schema)), [
            "errors[0].event_id",           # missing
            "errors[0].level",              # critical isn't a level
            "errors[0].line",               # text
            "errors[0].occurred_at",        # not UTC
            "errors[0].request",            # not an object
            "errors[0].source",             # not server, cli or browser
            "errors[0].trace",              # not a list
        ])

    def test_limits(self):
        one = json.loads((self.EXAMPLES / "valid.json").read_text())["errors"][1]
        self.assertEqual(self.check({"errors": [one] * 50}, self.schema), [])
        self.assertEqual(self.check({"errors": [one] * 51}, self.schema), ["errors"])
        self.assertEqual(self.check({}, self.schema), ["errors"])
        for t in ("2026-12-08T20:19:36Z", "2026-12-08T20:19:36.123456Z", "2026-12-08T20:19:36+00:00"):
            self.assertEqual(self.check({**one, "occurred_at": t}, self.schema["$defs"]["report"]), [], t)
        for t in ("2026-12-08T14:19:36-06:00", "2026-12-08 20:19:36Z", "1796761176", ""):
            self.assertEqual(self.check({**one, "occurred_at": t}, self.schema["$defs"]["report"]), ["occurred_at"], t)
        self.assertEqual(self.check({**one, "event_id": ""}, self.schema["$defs"]["report"]), ["event_id"])
        self.assertEqual(self.check({**one, "line": True}, self.schema["$defs"]["report"]), ["line"])


class OtherHostsTests(unittest.TestCase):
    """spec and x- names (docs/REPO-CONFIG.md, Spec version and other hosts' settings)."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.copy = Path(self.d.name)
        (self.copy / "compose.yaml").write_text("services: {}\n")

    def tearDown(self):
        self.d.cleanup()

    def detect(self, text: str):
        (self.copy / srv.RECIPE_FILE).write_text(text)
        return srv.detect(self.copy)

    def test_spec(self):
        for text in ("", "spec = 1\n"):
            self.assertEqual(self.detect(text + '[serve]\ncommand = "x"\n').error, "")
        r = self.detect('spec = 3\n[serve]\ncommand = "x"\nfuture = 1\n')     # the spec, not the key, is the error
        self.assertEqual((r.kind, r.error), ("none", "written for spec 3; this Tiny Guy reads up to spec 1 (upgrade Tiny Guy)"))
        self.assertEqual(r.source, ".tinyguy.toml: " + r.error)
        for bad in ('"1"', "0", "-1", "1.0", "true", "[1]"):
            with self.subTest(bad):
                self.assertEqual(self.detect(f"spec = {bad}\n").error, "spec must be a whole number, 1 or higher")

    def test_x_names_are_skipped_at_every_level(self):
        r = self.detect('[x-toby]\na = 1\n[x-toby.env]\nB = "2"\n'
                        '[serve]\ncommand = "x"\nx-toby-timeout = 900\n'
                        '[links]\n"/" = "Home"\nx-toby-pin = "/"\n'
                        '[env]\nA = "b"\nx-toby-ref = { vault = "x" }\n')
        self.assertEqual(r.error, "")
        self.assertEqual((r.kind, r.links, r.env), ("command", [["/", "Home"]], {"A": "b"}))
        self.assertEqual(r.ignored, ["x-toby", "serve.x-toby-timeout", "links.x-toby-pin", "env.x-toby-ref"])
        d = srv.describe(self.copy)
        self.assertEqual(d["ignored"], r.ignored)
        self.assertNotIn("x-", d["toml"])

    def test_x_names_in_options(self):
        (self.copy / srv.RECIPE_FILE).write_text('[options.A]\nchoices = ["1", "2"]\ndefault = "1"\nx-toby-hidden = true\n'
                                                 '[options.x-toby-region]\nlabel = "Region"\n')
        opts, err = srv.declared_options(self.copy)
        self.assertEqual((sorted(opts), err), (["A"], ""))
        self.assertEqual(srv.detect(self.copy).ignored, ["options.A.x-toby-hidden", "options.x-toby-region"])

    def test_other_unknown_names_are_errors(self):
        for text, where in (('[serve]\ncommand = "x"\nX-toby = 1\n', "X-toby"),      # x- is lowercase
                            ('[serve]\ncommand = "x"\ntoby-timeout = 1\n', "toby-timeout"),
                            ('[tasks.test]\nrun = "make"\n', "tasks"),               # not a spec 1 table
                            ('[checks.test]\nx-toby-timeout = 900\n', "checks.test: run is required"),
                            ('serve = "x"\n', "serve must be a table")):
            with self.subTest(text):
                r = self.detect(text)
                self.assertEqual(r.kind, "none")
                self.assertIn(where, r.error)
        (self.copy / srv.RECIPE_FILE).write_text('[options.A]\nlabel = 3\n[options.B]\nchoices = [1, 2]\n[options.C]\n')
        opts, err = srv.declared_options(self.copy)
        self.assertEqual(sorted(opts), ["C"])
        self.assertIn("options.A: label must be text", err)
        self.assertIn("options.B: choices must be a list of text", err)

    def test_compose_profiles_is_an_option_only(self):
        """[env] and [secrets] refuse it as they do Tiny Guy's own names; [options] declares it."""
        for name in ("COMPOSE_PROFILES", "PORT", "COMPOSE_FILE"):
            with self.subTest(name):
                self.assertEqual(self.detect(f'[env]\n{name} = "search"\n').error,
                                 f"env: {name} isn't allowed (UPPER_CASE, and not one Tiny Guy sets itself)")
                self.assertEqual(self.detect(f'[secrets]\n{name} = "x"\n').error,
                                 f"secrets: {name} isn't allowed (UPPER_CASE, and not one the host sets "
                                 "itself)")
        (self.copy / srv.RECIPE_FILE).write_text('[options.COMPOSE_PROFILES]\nchoices = ["", "search"]\ndefault = ""\n')
        self.assertEqual(sorted(srv.declared_options(self.copy)[0]), ["COMPOSE_PROFILES"])
        self.assertEqual(srv.detect(self.copy).error, "")

    def test_a_refused_file_refuses_its_options_too(self):
        (self.copy / srv.RECIPE_FILE).write_text('spec = 2\n[options.A]\ndefault = "1"\n')
        self.assertEqual(srv.declared_options(self.copy), ({}, ".tinyguy.toml: written for spec 2; this Tiny Guy "
                                                               "reads up to spec 1 (upgrade Tiny Guy)"))


if __name__ == "__main__":
    unittest.main()
