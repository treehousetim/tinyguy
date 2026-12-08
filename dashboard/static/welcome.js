// The welcome wizard (/welcome?code=…): account, git identity, GitHub token, Claude.
// Every step is checked on the server (/api/welcome/status), so reloading the page
// or coming back later picks up where you left off. Someone whose steps are all done is
// sent to Settings (/welcome#doppler to /settings#doppler; /welcome to /settings#personal);
// someone who finishes them here sees "You're set up."
"use strict";
const code = new URLSearchParams(location.search).get("code") || "";
let st = null;
let first = true;

// Finished steps you may redo (a new GitHub token, a different commit e-mail):
// "Change" opens the step again; saving it closes it.
const CHANGEABLE = new Set(["s-git", "s-github"]);
const editing = new Set();

function mark(id, done, open) {
  const li = $(`#${id}`);
  if (CHANGEABLE.has(id)) {
    let ch = li.querySelector("button.change");
    if (!ch) {
      ch = el("button", { type: "button", class: "change", text: "Change" });
      // "Change" reopens a finished step; while it's open the same button is "Cancel".
      ch.addEventListener("click", () => { if (editing.has(id)) editing.delete(id); else editing.add(id); refresh(); });
      li.querySelector("h2").after(ch);
    }
    const changing = editing.has(id) && done;
    if (changing) done = false;
    ch.textContent = changing ? "Cancel" : "Change";
    ch.hidden = !(done || changing);
    ch.disabled = false;
  }
  li.classList.toggle("done", done);
  li.classList.toggle("locked", !open && !done);
  for (const c of li.querySelectorAll("button, input, a.button")) {
    if (c.id === "b-term" || c.id === "b-check" || c.classList.contains("change")) continue;
    c.disabled = done || !open;
  }
}

async function refresh() {
  const s = await api("/api/welcome/status");
  if (s.ok === false) { say($("#top-msg"), s.error, "bad"); return; }
  st = s;
  const d = s.steps;
  const finished = (x) => x.account && x.git && x.github && (!("claude" in x) || x.claude);
  if (first && finished(d)) {
    location.replace(`/settings${location.hash || "#personal"}`);
    return;
  }
  first = false;
  $("#steps").hidden = false;
  $("#acct").textContent = s.account;
  $("#gh-howto").replaceChildren(ghHowto(s));
  mark("s-account", d.account, s.status === "invited" && !!code);
  mark("s-git", d.git, d.account);
  mark("s-github", d.github, d.account);
  // Claude's step only while Claude Code is turned on on this machine (no "claude" step otherwise)
  const claudeOn = "claude" in d;
  $("#s-claude").hidden = !claudeOn;
  mark("s-claude", d.claude, d.account);
  $("#s-claude").classList.toggle("locked", !d.account);
  $("#b-term").hidden = !d.account;
  $("#b-check").hidden = !d.account;
  if (s.status === "invited" && !code) say($("#m-account"), "Open the link from your invitation (it has the code in it).", "bad");
  if (d.git && s.git_email) say($("#m-git"), `Commits will use ${s.git_email}.`, "ok");
  // A shared token in use (an admin's, for everyone): said in the GitHub step, which it can complete.
  const shared = s.github_shared || [];
  const mg = $("#m-github");
  if (shared.length && (mg.hidden || mg.dataset.shared)) {
    const by = new Map();
    for (const x of shared) by.set(x.name || "an admin's", [...(by.get(x.name || "an admin's") || []), x.repo]);
    const others = s.github_uncovered || [];
    say(mg, `Your copies use a shared token: ${[...by].map(([n, r]) => `${n} for ${r.join(", ")}`).join("; ")}.` +
      (d.github || !others.length ? " A token of your own for a repository is used before a shared one."
        : ` ${others.join(", ")} need${others.length === 1 ? "s" : ""} a token of your own.`), d.github ? "ok" : "");
    mg.dataset.shared = "1";
  }
  // Not set yet: filled in from GitHub (step 2), ready to save or change.
  const pf = $("#s-git form");
  if (pf && !d.git && s.github_noreply) {
    if (!pf.elements.name.value) pf.elements.name.value = s.github_name || s.github_login || "";
    if (!pf.elements.email.value) pf.elements.email.value = s.github_noreply;
  }
  // Changing them: start from what's set now.
  const gf = $("#s-git form");
  if (gf && editing.has("s-git")) {
    if (!gf.elements.name.value) gf.elements.name.value = s.git_name || "";
    if (!gf.elements.email.value) gf.elements.email.value = s.git_email || "";
  }
  $("#done").hidden = !finished(d);
}

$("#b-account").addEventListener("click", async (e) => {
  busy(e.target, true, "Creating your account… (about a minute)");
  const r = await api("/api/welcome/account", { code });
  busy(e.target, false);
  if (r.ok) { say($("#m-account"), `Done: ${r.done.join(", ") || "account ready"}.`, "ok"); history.replaceState(null, "", "/welcome"); }
  else say($("#m-account"), r.error, "bad");
  refresh();
});

$("#f-git").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = new FormData(e.target);
  const r = await api("/api/welcome/git", { name: f.get("name"), email: f.get("email") });
  if (r.ok) editing.delete("s-git");
  say($("#m-git"), r.ok ? "Saved." : r.error, r.ok ? "ok" : "bad");
  refresh();
});

$("#f-github").addEventListener("submit", async (e) => {
  e.preventDefault();
  const btn = e.target.querySelector("button");
  busy(btn, true, "Checking with GitHub…");
  const r = await api("/api/welcome/github", { token: new FormData(e.target).get("token") });
  busy(btn, false);
  e.target.reset();
  const t = $("#t-repos"); t.replaceChildren();
  if (r.repos) {
    for (const [repo, access] of Object.entries(r.repos)) {
      t.append(el("tr", {}, el("td", { text: repo }), el("td", { class: access === "read and write" ? "ok" : "bad", text: access })));
    }
    t.hidden = false;
  }
  delete $("#m-github").dataset.shared;
  if (r.ok) {
    editing.delete("s-github");
    const covers = Object.entries(r.repos || {}).filter(([, v]) => v === "read and write").length;
    say($("#m-github"), covers ? `GitHub knows you as ${r.user}. All set.`
      : `GitHub knows you as ${r.user}. Your token doesn't reach any repository on this server. After setup, use Add repository on the dashboard to pick one it can reach.`, "ok");
  }
  else say($("#m-github"), r.error || "The token works, but it can't write to every project: fix the repositories or permissions on GitHub and paste a new one.", "bad");
  refresh();
});

$("#b-check").addEventListener("click", async () => {
  await refresh();
  if (st && "claude" in st.steps && !st.steps.claude) say($("#m-claude"), "Claude isn't logged in: in your terminal, run claude, then /login.", "bad");
});

refresh();
