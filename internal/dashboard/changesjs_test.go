package dashboard

// The Changes page's working parts (dashboard/static/changes-diff.js), run in node.

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestChangesReadDiff(t *testing.T) {
	var got map[string]any
	runNode(t, readStatic(t, "changes-diff.js")+`
const d = parseDiff("diff --git a/x b/x\nold mode 100644\nnew mode 100755\n--- a/x\n+++ b/x\n@@ -4,3 +4,3 @@ func a()\n one\n-two\n+2\n three\n\\ No newline at end of file\n");
const bin = parseDiff("diff --git a/p b/p\nBinary files a/p and b/p differ\n");
const both = parseDiff("diff --cc x\n@@@ -1,1 -1,1 +1,3 @@@\n++<<<<<<< ours\n +a\n- b\n");
const link = parseDiff("diff --git a/x b/x\ndeleted file mode 100644\n--- a/x\n+++ /dev/null\n@@ -1 +0,0 @@\n-one\ndiff --git a/x b/x\nnew file mode 120000\n--- /dev/null\n+++ b/x\n@@ -0,0 +1 @@\n+y\n");
const removed = parseDiff("--- a/x\n+++ b/x\n@@ -1,2 +0,0 @@\n--- a line that starts with dashes\n-b\n");
console.log(JSON.stringify({
  notes: d.notes, head: d.hunks[0].head, at: d.hunks[0].at,
  lines: d.hunks[0].lines.map((l) => [l.kind, l.text, l.at, l.old, l.no, l.end]),
  binary: bin.binary, none: parseDiff("").hunks.length,
  combined: both.combined, kinds: both.hunks[0].lines.map((l) => l.kind).join(""),
  link: [link.split, link.hunks.map((h) => h.lines.map((l) => l.kind + l.text))],
  dashes: removed.hunks[0].lines[0].text,
  ranges: ranges([9, 3, 4, 5, 11]),
}));`, &got)
	sameJSON(t, "notes", got["notes"], `["Mode was 100644","Mode is 100755"]`)
	sameJSON(t, "head", []any{got["head"], got["at"]}, `["func a()",5]`)
	sameJSON(t, "lines", got["lines"], `[[" ","one",6,4,4,true],["-","two",7,5,0,true],["+","2",8,0,5,true],[" ","three",9,6,6,false]]`)
	sameJSON(t, "binary, empty", []any{got["binary"], got["none"]}, `[true,0]`)
	sameJSON(t, "a conflict", []any{got["combined"], got["kinds"]}, `[true,"++-"]`)
	sameJSON(t, "a file that became a link", got["link"], `[true,[["-one"],["+y"]]]`)
	sameJSON(t, "a removed line of dashes", got["dashes"], `"-- a line that starts with dashes"`)
	sameJSON(t, "ranges", got["ranges"], `[[3,5],[9,9],[11,11]]`)
}

func TestChangesWords(t *testing.T) {
	var got map[string]any
	runNode(t, readStatic(t, "changes-diff.js")+`
const line = (kind, text) => ({ kind, text });
const show = (rows) => rows.map((r) => [r.left && r.left.text, r.right && r.right.text]);
const w = changedWords("const total = price * count;", "const total = price * amount;");
const rows = arrange([line(" ", "a"), line("-", "let one = first(a);"), line("-", "gone"), line("+", "added before it"), line("+", "let one = second(a);"), line(" ", "z")]);
const parts = marked([["k", "const"], ["", " total"]], [[3, 7]]);
console.log(JSON.stringify({ a: w.a, b: w.b, near: w.same > 0.7, rows: show(rows), marks: rows.map((r) => r.left && r.left.marks || null), parts,
  far: changedWords("alpha beta", "{ 1 + 2 }").same, big: arrange([...Array(500)].flatMap((_, i) => line("-", "x" + i)).concat([line("+", "y")])).length }));`, &got)
	sameJSON(t, "changed words", []any{got["a"], got["b"], got["near"]}, `[[[22,27]],[[22,28]],true]`)
	sameJSON(t, "rows", got["rows"], `[["a","a"],[null,"added before it"],["let one = first(a);","let one = second(a);"],["gone",null],["z","z"]]`)
	sameJSON(t, "marks", got["marks"], `[null,null,[[10,15]],null,null]`)
	sameJSON(t, "marked parts", got["parts"], `[["k","con",false],["k","st",true],[""," t",true],["","otal",false]]`)
	sameJSON(t, "unlike lines, a large block", []any{got["far"], got["big"]}, `[0,500]`)
}

func TestChangesColors(t *testing.T) {
	var got map[string]any
	runNode(t, readStatic(t, "changes-diff.js")+`
const c = (path, text, state = "") => colorLine(languageOf(path), text, state);
const of = (path, text, state) => c(path, text, state).parts.filter((p) => p[0]).map((p) => p.join(":"));
const lines = [{ kind: " ", text: "still a comment" }, { kind: "-", text: "end */ return 1" }, { kind: "+", text: "end */ return 2" }];
colorLines(languageOf("a.js"), lines);
const samples = { "a.go": "func a() { return \"x\\\"y\" } // done", "a.yml": "name: web # the site", "a.json": "{\"a\": \"b\", \"n\": 12}", "a.html": "<a href=\"/x\">if</a>",
  "a.css": ".top { color: red; }", "a.sql": "select id from users", "a.sh": "echo $# # hash", "a.txt": "return 1" };
console.log(JSON.stringify({
  go: of("a.go", samples["a.go"]), yml: of("a.yml", samples["a.yml"]), json: of("a.json", samples["a.json"]), html: of("a.html", samples["a.html"]),
  sql: of("a.sql", samples["a.sql"]), sh: of("a.sh", samples["a.sh"]), txt: of("a.txt", samples["a.txt"]),
  open: c("a.js", "x /* on").state, tag: c("a.html", "<a").state, shut: of("a.js", "on */ return", c("a.js", "x /* on").state),
  lines: lines.map((l) => l.parts[0]),
  whole: Object.entries(samples).every(([p, s]) => c(p, s).parts.map((x) => x[1]).join("") === s),
}));`, &got)
	sameJSON(t, "Go", got["go"], `["k:func","f:a","k:return","s:\"x\\\"y\"","c:// done"]`)
	sameJSON(t, "YAML", got["yml"], `["f:name","c:# the site"]`)
	sameJSON(t, "JSON", got["json"], `["f:\"a\"","s:\"b\"","f:\"n\"","n:12"]`)
	sameJSON(t, "HTML", got["html"], `["k:<a","f:href","s:\"/x\"","k:>","k:</a>"]`)
	sameJSON(t, "SQL", got["sql"], `["k:select","k:from"]`)
	sameJSON(t, "shell", got["sh"], `["k:echo","c:# hash"]`)
	sameJSON(t, "plain text", got["txt"], `[]`)
	sameJSON(t, "over lines", []any{got["open"], got["tag"], got["shut"]}, `["c*/","tag",["c:on */","k:return"]]`)
	sameJSON(t, "a hunk that starts in a comment", got["lines"], `[["c","still a comment"],["c","end */"],["c","end */"]]`)
	sameJSON(t, "nothing is lost", got["whole"], `true`)
}

func TestChangesGraph(t *testing.T) {
	var got map[string]any
	runNode(t, readStatic(t, "changes-diff.js")+`
const c = (hash, ...parents) => ({ hash, parents });
// m merges b into a; both come from r
const all = [c("m", "a", "b"), c("b", "r"), c("a", "r"), c("r")];
const lanes = [], once = graphRows(all, lanes);
const more = [], twice = [...graphRows(all.slice(0, 2), more), ...graphRows(all.slice(2), more)];
console.log(JSON.stringify({ cols: once.map((r) => r.col), merge: once[0].lines.map((l) => l.slice(0, 3)), root: once[3].lines.map((l) => l.slice(0, 3)),
  left: lanes.length, same: JSON.stringify(once) === JSON.stringify(twice) }));`, &got)
	sameJSON(t, "columns", got["cols"], `[0,1,0,0]`)
	sameJSON(t, "the merge's lines", got["merge"], `[[0,0,"bottom"],[0,1,"bottom"]]`)
	sameJSON(t, "the first commit's lines", got["root"], `[[0,0,"top"],[1,0,"top"]]`)
	sameJSON(t, "lanes left, read in two parts", []any{got["left"], got["same"]}, `[0,true]`)
}

func TestChangesPage(t *testing.T) {
	dom, err := os.ReadFile("testdata/dom.js")
	if err != nil {
		t.Fatal(err)
	}
	ids := regexp.MustCompile(`id="(ch-[a-z]+)"`).FindAllStringSubmatch(readStatic(t, "changes.html"), -1)
	page := ""
	for _, m := range ids {
		page += `{ const n = document.createElement("div"); n.setAttribute("id", "` + m[1] + `"); document.body.append(n); }`
	}
	var got map[string]any
	runNode(t, string(dom)+page+`
const location = { search: "?name=web" };
let typing = null;
const H = (c) => c.repeat(40), posts = [], asks = [];
let files = [{ path: "src/a.js", x: "", y: "M" }, { path: "new.txt", x: "", y: "?" }], ahead = 1, head = H("a");
const state = () => ({ ok: true, branch: "main", head, upstream: "origin/main", ahead, behind: 2, files, changed: files.length,
  refs: [{ name: "main", kind: "branch", hash: H("a") }, { name: "origin/main", kind: "remote", hash: H("b") }] });
const diff = "--- a/src/a.js\n+++ b/src/a.js\n@@ -1,3 +1,3 @@\n one\n-let two = 2;\n+let two = 3;\n three\n@@ -9,1 +9,2 @@\n nine\n+ten\n";
const answers = {
  state, log: () => ({ ok: true, more: false, commits: [{ hash: H("a"), parents: [H("b")], author: "Pat", when: 1, subject: "Second" }, { hash: H("b"), parents: [], author: "Pat", when: 1, subject: "First" }] }),
  commit: () => ({ ok: true, hash: H("a"), parents: [H("b")], author: "Pat", committer: "Pat", authored: 1, when: 1, message: "Second\n\nwhy", count: 1, files: [{ path: "src/a.js", status: "M", added: 2, removed: 1 }] }),
  diff: () => ({ ok: true, diff, digest: "d1", size: diff.length }),
};
async function fetch(path, opts) {
  const b = JSON.parse(opts.body);
  if (path === "/api/changes/read" && b.what === "log") asks.push(b.ask);
  if (path === "/api/changes/read") return { ok: true, json: async () => answers[b.what]() };
  if (typing && b.do === "commit") { typing.value = "Written meanwhile"; typing = null; }
  posts.push([path, b.do || b.name, b.ask]);
  if (b.do === "stage") files = [{ path: "src/a.js", x: "M", y: "M" }, files[1]];
  if (b.do === "commit") { files = []; ahead = 2; }
  const more = path === "/api/changes/do" ? state() : path === "/api/projects/fetch" ? { errors: {} } : path === "/api/projects/combine" ? { combined: false, conflicts: [], skipped: "an agent is running" } : { branch: "main" };
  return { ok: true, json: async () => ({ ok: true, ...more }) };
}
`+readStatic(t, "accounts.js")+readStatic(t, "changes-diff.js")+readStatic(t, "changes.js")+`
(async () => {
  const out = {}, body = document.body, all = (s) => body.querySelectorAll(s), named = (s, text) => all(s).find((n) => n.textContent === text);
  const key = (k, more = {}) => body.fire("keydown", { key: k, ...more });
  await settle();
  out.title = body.querySelector("#ch-title").textContent;
  out.tools = ["Pull 2", "Push 1"].map((x) => !!named("button", x));
  out.rows = all(".ch-row").map((r) => r.querySelector(".ch-subject").textContent);
  out.files = all(".ch-path").map((n) => n.textContent);
  out.words = all(".ch-word").map((n) => n.textContent).slice(0, 2);
  posts.length = 0;
  named("button", "Stage block").click();
  await settle();
  out.block = posts.shift();
  out.sections = all("h2").map((n) => n.textContent);
  const ten = all('[data-at="9"]')[1].querySelector(".ch-sign");
  ten.fire("pointerdown");
  out.lines = !!named("button", "Stage 1 line");
  named("button", "Stage block").click();   // the block's own lines, whatever is chosen
  await settle();
  out.other = posts.shift();
  all('[data-at="9"]')[1].querySelector(".ch-sign").fire("pointerdown");
  key("s");
  await settle();
  out.line = posts.shift();
  named(".ch-acts button", "Discard").click();
  await settle();
  out.asked = body.querySelector("dialog").textContent;
  body.querySelector("dialog").querySelector("button").click();
  await settle();
  out.kept = posts.length;
  key("w");                                 // spaces left out: S on a block isn't for the whole file
  await settle();
  all(".ch-hunk-head")[0].fire("focusin");
  key("s");
  await settle();
  out.spaces = [posts.length, body.querySelector("#ch-msg").textContent];
  key("w");
  await settle();
  const box = body.querySelector("textarea");
  out.shut = body.querySelector(".ch-commit").querySelector(".primary").disabled;
  box.value = "Third"; box.fire("input");
  typing = box;
  box.fire("keydown", { key: "Enter", ctrlKey: true });
  await settle();
  out.commit = posts.shift();
  out.typed = box.value;
  out.clean = !body.querySelector(".ch-clean").hidden;
  const tick = all("input").find((n) => n.getAttribute("type") === "checkbox");
  box.value = "";
  tick.checked = true; tick.fire("change");
  await settle();
  out.last = box.value;
  head = H("c");                            // an agent commits
  intervals[0]();
  await settle();
  out.newer = [tick.checked, box.value, body.querySelector("#ch-msg").textContent];
  head = H("a");
  const pick = all("select")[0];
  pick.value = "remote:origin/main";
  pick.fire("change");
  await settle();
  out.ref = [asks[asks.length - 1].ref, pick.value];
  pick.value = ""; pick.fire("change");
  await settle();
  key("ArrowDown");
  await settle();
  out.detail = [body.querySelector(".ch-about h2").textContent, body.querySelector(".ch-body").textContent, all(".ch-line").length];
  key("t");
  out.two = all(".ch-two").length;
  key("U", { shiftKey: true });
  await settle();
  out.pull = body.querySelector("#ch-msg").textContent;
  key("?");
  out.keys = !!body.querySelector("dialog[open]");
  console.log(JSON.stringify(out));
})();`, &got)
	sameJSON(t, "title", got["title"], `"webmain"`)
	sameJSON(t, "Pull and Push", got["tools"], `[true,true]`)
	sameJSON(t, "rows", got["rows"], `["2 changed files","Second","First"]`)
	sameJSON(t, "files", got["files"], `["src/a.js","new.txt"]`)
	sameJSON(t, "changed words", got["words"], `["2","3"]`)
	sameJSON(t, "stage a block", got["block"], `["/api/changes/do","stage",{"kind":"unstaged","path":"src/a.js","context":3,"digest":"d1","ranges":[[4,5]]}]`)
	sameJSON(t, "a block beside a chosen line", got["other"], `["/api/changes/do","stage",{"kind":"unstaged","path":"src/a.js","context":3,"digest":"d1","ranges":[[4,5]]}]`)
	sameJSON(t, "a branch's commits", got["ref"], `["`+strings.Repeat("b", 40)+`","remote:origin/main"]`)
	sameJSON(t, "sections", got["sections"], `["Staged (1)","Not staged (2)"]`)
	sameJSON(t, "stage a line", []any{got["lines"], got["line"]}, `[true,["/api/changes/do","stage",{"kind":"unstaged","path":"src/a.js","context":3,"digest":"d1","ranges":[[9,9]]}]]`)
	sameJSON(t, "discard asks first", []any{got["asked"], got["kept"]}, `["Discard the changes in src/a.js?This can't be undone.CancelDiscard",0]`)
	sameJSON(t, "S on a block without its spaces", got["spaces"], `[0,"Blocks can't be staged or discarded while space changes are hidden."]`)
	sameJSON(t, "commit", []any{got["shut"], got["commit"], got["clean"]}, `[true,["/api/changes/do","commit",{"message":"Third","amend":false,"head":""}],true]`)
	sameJSON(t, "adding to the last commit when a newer one comes", []any{got["last"], got["newer"]},
		`["Second\n\nwhy",[false,"","There is a newer commit: look at it before adding to it."]]`)
	sameJSON(t, "a message written while the commit ran", got["typed"], `"Written meanwhile"`)
	sameJSON(t, "a commit", got["detail"], `["Second","why",6]`)
	sameJSON(t, "two columns", got["two"], `5`)
	sameJSON(t, "a pull that was skipped", got["pull"], `"This copy was left alone: an agent is running."`)
	sameJSON(t, "the keys", got["keys"], `true`)
}
