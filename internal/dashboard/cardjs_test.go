package dashboard

// A copy's row on its card (dashboard/static/app.js renderCopyRow), run in node.

import (
	"os"
	"regexp"
	"testing"
)

// cardSrc is app.js's functions that build a copy's row, between two of its markers each.
func cardSrc(t *testing.T) string {
	t.Helper()
	app, src := readStatic(t, "app.js"), ""
	for _, re := range []string{
		`(?ms)^function el\(.*?^}\n`,
		`(?m)^const dot = .*\n`,
		`(?ms)^const ICON_MORE = .*?^}\n`,
		`(?ms)^function copyAsGit\(.*?^}\n`,
		`(?ms)^function cloneText\(.*?^}\n`,
		`(?ms)^// A name or a note edited in place.*?^// A copy's named entry points`,
		`(?ms)^// The copy's dev site: https://.*?^// Reset data`,
	} {
		m := regexp.MustCompile(re).FindString(app)
		if m == "" {
			t.Fatalf("app.js has nothing like %s", re)
		}
		src += m + "\n"
	}
	return src
}

func TestCopyRow(t *testing.T) {
	dom, err := os.ReadFile("testdata/dom.js")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	runNode(t, string(dom)+cardSrc(t)+`
let me = { login: "pat" }, lastState = {}, copies = {}, posts = [], opened = [], answers = {}, errors = [];
const cloning = new Map(), optionPanels = new Map(), checkPanels = new Map(), errorPanels = new Map(), resetting = new Set();
const trunc = (n) => n, givenBy = () => null, renderRc = () => {}, renderChecksLine = () => {}, renderRemovedRow = () => null, siteLinks = () => el("span", {});
const agentsInfo = { agents: [{ id: "claude" }] }, agentInstalled = {}, agentSignedIn = {}, openSignin = () => {}, openAgent = (n, l, id) => opened.push(n + ":" + id);
const agentButtons = () => el("div", { class: "agent-btns" }), tgDropMenu = () => {}, showError = (x) => { if (x) errors.push(x); };
const openTerminal = (n) => opened.push(n), refresh = async () => {}, renderProjects = () => {}, loadCopies = async () => {};
const working = () => {}, busy = (b, on) => { b.disabled = on; }, say = (m, text) => { m.hidden = false; m.textContent = text; };
const api = async (path, body) => { posts.push([path, body]); return { ok: true, ...(answers[path] || {}) }; };
const c = { name: "web" }, day = new Date(new Date().getFullYear(), 0, 5, 12) / 1000;
const base = { exists: true, ref: "main", main_branch: "main", commit: "a1b2c3d Fix it · 2 days ago", changed: 0, ahead: 0, behind: 0, commit_at: day,
  serve: "inactive", serve_kind: "compose", site: "https://web-pat.example.com" };
const row = (copy, m = {}) => { copies = { web: { ...base, ...copy } }; return renderCopyRow(c, { name: "web", repo: "example/web", ...m }); };
const text = (n, s) => n.querySelectorAll(s).map((x) => x.textContent);
const menu = (n) => text(n, ".menu-item-name"), button = (n, name) => n.querySelectorAll("button").find((b) => b.textContent === name);
const item = (n, name) => n.querySelectorAll(".menu-item").find((b) => b.querySelector(".menu-item-name").textContent === name);
(async () => {
  const out = {};
  const plain = row({});
  out.plain = [text(plain, ".copy-title"), text(plain, ".copy-about span"), text(plain, ".copy-todo"), text(plain, ".copy-main button"), text(plain, ".serve")];
  out.menu = menu(plain);
  const noted = row({ ref: "chat", behind: 8, changed: 5, ahead: 1, serve: "active", links: [["/admin", "Admin"]], migrate: "x", reset: "y", errors_declared: true,
    checks: { checks: [{}] } }, { note: "Trying the chat feature" });
  out.noted = [text(noted, ".copy-title"), text(noted, ".copy-about .copy-name"), text(noted, ".ref"), text(noted, ".copy-todo span"), text(noted, ".copy-todo a")];
  out.open = noted.querySelector(".copy-main a").getAttribute("href");
  out.changes = noted.querySelector(".copy-todo a").getAttribute("href");
  out.notedMenu = menu(noted);
  const failed = row({ serve: "failed", serve_note: "Docker isn't running" });
  out.failed = [text(failed, ".rc-state"), text(failed, ".rc-note")];
  out.none = [text(row({ serve_kind: "none" }), ".serve"), menu(row({ serve_kind: "none" })).includes("Site logs")];
  out.missing = [text(row({ exists: false }), "button.primary"), menu(row({ exists: false }))];
  me.actor = "admin";
  const viewed = row({ changed: 5, behind: 1 });
  out.viewed = [!!button(viewed, "Update"), !!button(viewed, "Send to GitHub"), viewed.querySelectorAll("a").length];
  delete me.actor;

  answers["/api/projects/update"] = { updated: false, skipped: "it has 2 changed files" };
  button(row({ behind: 3 }), "Update").click();
  out.busy = text(row({ behind: 3 }), ".loading");
  await settle();
  out.skipped = text(row({ behind: 3 }), ".rc-note");
  out.over = text(row({}), ".rc-note");

  posts.length = 0;
  const both = { behind: 3, ahead: 1 };
  out.both = text(row(both), ".copy-todo button");
  answers["/api/projects/combine"] = { combined: false, conflicts: ["a", "b", "c", "d"], skipped: "" };
  button(row(both), "Combine").click();
  await settle();
  out.conflicts = [[...posts], text(row(both), ".rc-note"), text(row({ ahead: 1 }), ".rc-note")];
  answers["/api/projects/resolve"] = { sent: false, session: "web" };
  button(row(both), "Resolve with Claude").click();
  await settle();
  out.question = [errors.splice(0).length, opened.splice(0), text(row(both), ".copy-todo button")];
  answers["/api/projects/resolve"] = { sent: true, session: "web" };
  button(row(both), "Resolve with Claude").click();
  await settle();
  out.resolved = [errors.length, opened.splice(0), text(row(both), ".copy-todo button")];
  posts.length = 0;
  answers["/api/projects/combine"] = { combined: true, commits: 3, conflicts: [], skipped: "" };
  button(row({ behind: 3, changed: 2 }), "Combine").click();
  const ask = document.body.querySelector("form");
  ask.querySelector("input").value = "Mine";
  ask.fire("submit");
  await settle();
  out.combined = [[...posts], text(row({ ahead: 1 }), ".rc-note"), document.body.querySelectorAll("dialog").length];
  rowNote("web", "");
  answers["/api/projects/combine"] = { combined: false, conflicts: [], skipped: "Claude is working in it" };
  button(row(both), "Combine").click();
  await settle();
  out.busyCopy = text(row(both), ".rc-note");

  posts.length = 0;
  button(row({ ahead: 2 }), "Send to GitHub").click();
  await settle();
  out.push = [[...posts], document.body.querySelectorAll("dialog").length];
  posts.length = 0;
  button(row({ changed: 2 }), "Send to GitHub").click();
  const form = document.body.querySelector("form"), input = form.querySelector("input");
  form.fire("submit");
  input.value = "  Fix the header ";
  answers["/api/projects/send"] = { ok: false, error: "GitHub refused it" };
  form.fire("submit");
  await settle();
  out.refused = [text(form, ".msg"), document.body.querySelectorAll("dialog").length];
  answers["/api/projects/send"] = {};
  form.fire("submit");
  await settle();
  out.sent = [posts[posts.length - 1], posts.length, document.body.querySelectorAll("dialog").length];

  answers["/api/projects/send"] = { ok: false, error: "GitHub refused it" };
  button(row({ changed: 2 }), "Send to GitHub").click();
  const shut = document.body.querySelector("dialog"), late = shut.querySelector("form");
  late.querySelector("input").value = "Later";
  late.fire("submit");
  shut.close();
  await settle();
  out.late = errors.splice(0);

  posts.length = 0;
  const edit = row({});
  document.body.append(edit);
  item(edit, "Add a note…").click();
  const note = edit.querySelector("input");
  note.value = "For reviews";
  note.fire("keydown", { key: "Enter" });
  await settle();
  const keep = row({}, { note: "Old" });
  document.body.append(keep);
  item(keep, "Edit note…").click();
  keep.querySelector("input").fire("keydown", { key: "Escape" });
  out.note = [[...posts], text(keep, ".copy-title"), errors.splice(0)];
  posts.length = 0;
  const bad = row({}, { note: "Old" });
  document.body.append(bad);
  item(bad, "Edit note…").click();
  answers["/api/projects/note"] = { ok: false, error: "no" };
  const field = bad.querySelector("input");
  field.value = "Longer";
  field.fire("blur");
  await settle();
  field.fire("blur");
  await settle();
  out.left = [posts.length, errors.splice(0), text(bad, ".copy-title")];
  item(row({}), "Terminal").click();
  out.opened = opened;
  console.log(JSON.stringify(out));
})();`, &got)
	sameJSON(t, "a copy that matches GitHub", got["plain"], `[["web"],["changed Jan 5"],[],["Start site"],[]]`)
	sameJSON(t, "its menu", got["menu"], `["Terminal","Branch: main (a1b2c3d)","Add a note…","Rename…","Site options","Site logs","Remove my copy…"]`)
	sameJSON(t, "a copy with a note, on a branch", got["noted"],
		`[["Trying the chat feature"],["web"],["chat"],["8 updates available, 5 files and 1 commit not on GitHub"],["5 files and 1 commit not on GitHub"]]`)
	sameJSON(t, "its site's link", got["open"], `"https://web-pat.example.com/admin"`)
	sameJSON(t, "its changes", got["changes"], `"/changes?name=web"`)
	sameJSON(t, "its menu, site on", got["notedMenu"], `["Terminal","Checks","Branch: chat (a1b2c3d)","Edit note…","Rename…","Site options","Restart site","Stop site","Site logs","Site errors","Run migrations","Reset data…","Remove my copy…"]`)
	sameJSON(t, "a site that failed", got["failed"], `[["The site stopped with an error Show the log"],["Docker isn't running"]]`)
	sameJSON(t, "no site", got["none"], `[["This project has no site"],false]`)
	sameJSON(t, "no copy yet", got["missing"], `[["Get my copy"],["Add a note…","Remove from my list…"]]`)
	sameJSON(t, "an admin viewing as the person", got["viewed"], `[true,false,0]`)
	sameJSON(t, "updating", got["busy"], `["Updating…"]`)
	sameJSON(t, "left alone", got["skipped"], `["Not updated: it has 2 changed files"]`)
	sameJSON(t, "nothing left to update", got["over"], `[]`)
	sameJSON(t, "refused after the dialog was closed", got["late"], `["web: GitHub refused it"]`)
	sameJSON(t, "leaving a note that couldn't be saved", got["left"], `[1,["no"],["Old"]]`)
	sameJSON(t, "updates and commits of its own", got["both"], `["Combine"]`)
	sameJSON(t, "conflicts", got["conflicts"], `[[["/api/projects/combine",{"name":"web","message":""}]],["Not combined: GitHub and this copy changed the same lines in a, b, c and 1 more."],[]]`)
	sameJSON(t, "Claude asks something first", got["question"], `[1,["web:claude"],["Combine","Resolve with Claude"]]`)
	sameJSON(t, "handed to Claude", got["resolved"], `[0,["web:claude"],["Combine"]]`)
	sameJSON(t, "combined", got["combined"], `[[["/api/projects/combine",{"name":"web","message":"Mine"}]],["3 updates from GitHub combined with this copy."],0]`)
	sameJSON(t, "not combined", got["busyCopy"], `["Not combined: Claude is working in it"]`)
	sameJSON(t, "commits only", got["push"], `[[["/api/projects/push",{"name":"web"}]],0]`)
	sameJSON(t, "refused", got["refused"], `[["GitHub refused it"],1]`)
	sameJSON(t, "sent", got["sent"], `[["/api/projects/send",{"name":"web","message":"Fix the header"}],2,0]`)
	sameJSON(t, "the note", got["note"], `[[["/api/projects/note",{"name":"web","note":"For reviews"}]],["Old"],[]]`)
	sameJSON(t, "a terminal", got["opened"], `["~sh:web"]`)
}
