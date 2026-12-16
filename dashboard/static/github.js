"use strict";
// Settings → GitHub tokens (needs accounts.js: $, el, api, busy, say). A person's tokens,
// each covering the repositories it can push to, and the shared ones an admin added. For
// each repository, your copies use your newest token covering it, else the newest shared one.

// The settings for a new fine-grained token, in the order GitHub's form asks for them: the
// welcome wizard's GitHub step and Settings → GitHub tokens. <s>: /api/welcome/status's answer.
function ghHowto(s) {
  const owners = [...new Set(s.repos.map((r) => r.split("/")[0]))];
  const b = (text) => el("b", { text });
  const perm = (name, access) => el("li", {}, b(name), `: ${access}`);
  return el("ol", { class: "howto" },
    el("li", {}, "Open ", el("a", { href: "https://github.com/settings/personal-access-tokens/new", target: "_blank",
      rel: "noopener", text: "Settings → Developer settings → Fine-grained tokens → Generate new token" }), "."),
    el("li", {}, b("Token name:"), " ", el("code", { text: `${s.dashboard} (${s.account})` })),
    el("li", {}, b("Resource owner:"), " ",
      el("code", { text: owners.join(", ") || "the organization that owns the code (e.g. example-org)" }),
      " (the account that owns the repositories, usually the organization)"),
    el("li", {}, b("Expiration:"), " your choice (you'll come back here for a new one when it expires)"),
    el("li", {}, b("Repository access:"), " Only select repositories → ", s.repos.length
      ? `${s.repos.map((r) => r.split("/")[1]).join(", ")} (this server's projects), plus any you'll add`
      : "the repositories you'll work on here (you add them as projects on the dashboard afterwards)"),
    el("li", {}, b("Permissions → Repositories:"), " add these (Metadata, read-only, is included automatically):",
      el("ul", {},
        perm("Contents", "Read and write (commits, branches, tags and releases)"),
        perm("Pull requests", "Read and write"),
        perm("Issues", "Read and write (reading issues and commenting on them, for the issues plugin)"),
        perm("Actions", "Read and write (see CI runs, re-run or cancel them)"),
        el("li", {}, b("Workflows"), ": Read and write (without it GitHub refuses any push that changes ",
          el("code", { text: ".github/workflows/" }), ")"),
        perm("Commit statuses", "Read-only (CI results on commits and pull requests)"))),
    el("li", {}, b("To create repositories from here"), " (Add repository → New repository): make the token for your own account, with ",
      b("Resource owner"), " your own account, ", b("Repository access"), " All repositories, and one more permission, ",
      b("Administration"), ": Read and write. GitHub refuses to create a repository with a token made for selected repositories."),
    el("li", {}, b("Generate token"), ", copy it, paste it here. If it says \"pending\", an organization owner has to approve it first."));
}

function expiryOf(t) {
  const exp = t.expires ? new Date(t.expires.replace(" UTC", "Z").replace(/ ([+-]\d{4})$/, "$1")) : null;
  if (!exp || isNaN(exp)) return null;
  const warn = exp.getTime() < Date.now() + 7 * 864e5;
  return el("span", { class: `badge${warn ? " warn" : ""}`, text: `${warn ? "expires soon: " : "expires "}${exp.toLocaleDateString()}` });
}

// A token's row: name, GitHub account, expiry, what it covers, when it was last checked;
// shared: true for the shared section (its buttons ask for the shared token).
function ghTokenRow(t, shared, admin) {
  const msg = $("#gh-msg");
  const row = el("div", { class: "dop-token" },
    el("div", { class: "dop-head" }, el("b", { text: t.name }), el("span", { class: "muted", text: `GitHub: ${t.login || "?"}` }),
      expiryOf(t)),
    el("div", { class: "muted dop-repos", text: t.repos.length ? `Covers ${t.repos.join(", ")}` : "Covers none of this server's repositories" }));
  if (shared && t.owner) row.append(el("div", { class: "muted", text: `Added by ${t.mine ? "you" : t.owner}` }));
  if (t.checked) row.append(el("div", { class: "muted", text: `Checked ${new Date(t.checked * 1000).toLocaleString()}` }));
  if (shared && !t.can_manage) return row;
  const actions = el("div", { class: "dop-actions" });
  const re = el("button", { type: "button", text: "Recheck",
    title: "Test this token against the server's repositories again (permissions on GitHub can change). This check also runs daily." });
  re.addEventListener("click", async () => {
    busy(re, true, "Checking with GitHub…");
    const x = await api("/api/github/recheck", { id: t.id, shared });
    busy(re, false);
    if (!x.ok) { say(msg, x.error, "bad"); return; }
    const c = (x.changes || [])[0];
    say(msg, !c ? `${t.name}: no change.` : [c.added.length ? `gained access to ${c.added.join(", ")}` : "",
      c.removed.length ? `lost access to ${c.removed.join(", ")}` : ""].filter(Boolean).join("; ").replace(/^/, `${t.name}: `), "ok");
    githubSection();
  });
  actions.append(re);
  if (shared ? t.can_unshare : admin) {
    const sh = el("button", { type: "button", text: shared ? "Make private" : "Share",
      title: shared ? "Only your copies use it" : "Everyone's copies use it for the repositories it covers when they have no token of their own for them, and anyone with an account here can read it" });
    sh.addEventListener("click", async () => {
      busy(sh, true);
      const x = await api("/api/github/share", { id: t.id, shared: !shared });
      busy(sh, false);
      if (!x.ok) say(msg, x.error, "bad"); else githubSection();
    });
    actions.append(sh);
  }
  const del = el("button", { type: "button", text: "Remove" });
  let armed = false;
  del.addEventListener("click", async () => {
    if (!armed) { armed = true; del.textContent = "Really remove?"; del.classList.add("danger"); setTimeout(() => { armed = false; del.textContent = "Remove"; del.classList.remove("danger"); }, 4000); return; }
    const x = await api("/api/github/remove", { id: t.id, shared });
    if (!x.ok) say(msg, x.error, "bad"); else githubSection();
  });
  actions.append(del);
  row.append(actions);
  return row;
}
async function githubSection() {
  const list = $("#gh-list"), msg = $("#gh-msg");
  if (!list) return;
  const r = await api("/api/github/list");
  list.replaceChildren();
  if (r.ok === false) { say(msg, r.error, "bad"); return; }
  if (!r.tokens.length) list.append(el("p", { class: "muted", text: "No tokens of your own yet." }));
  for (const t of r.tokens) list.append(ghTokenRow(t, false, r.admin));
  const sh = $("#gh-shared"), slist = $("#gh-shared-list");
  slist.replaceChildren();
  sh.hidden = !(r.shared || []).length;
  for (const t of r.shared || []) slist.append(ghTokenRow(t, true, r.admin));
  const using = $("#gh-using");
  using.replaceChildren();
  for (const x of r.repos) {
    using.append(el("li", {}, el("span", { text: `${x.repo}: ` }),
      x.using ? el("span", { text: `${x.name || "a token"} (${x.shared ? "shared" : "yours"})` })
        : el("span", { class: "muted", text: "no token covers it" })));
  }
  $("#gh-using-box").hidden = !r.repos.length;
  for (const n of document.querySelectorAll(".gh-admin")) n.hidden = !r.admin;
}

(() => {
  const f = $("#f-gh-add");
  if (!f) return;
  f.addEventListener("submit", async (e) => {
    e.preventDefault();
    const btn = f.querySelector("button.primary");
    busy(btn, true, "Checking with GitHub…");
    const shared = !!(f.elements.shared && f.elements.shared.checked);
    const r = await api("/api/github/add", { name: f.elements.name.value, token: f.elements.token.value, shared });
    busy(btn, false);
    f.elements.token.value = "";
    if (!r.ok) { say($("#gh-msg"), r.error, "bad"); return; }
    f.reset();
    const covers = Object.entries(r.repos).filter(([, v]) => v === "read and write").map(([k]) => k);
    say($("#gh-msg"), covers.length ? `Saved${shared ? " as a shared token" : ""}: it covers ${covers.join(", ")}.`
      : `Saved${shared ? " as a shared token" : ""}: it covers none of this server's repositories yet.`, "ok");
    githubSection();
  });
  githubSection();
})();
