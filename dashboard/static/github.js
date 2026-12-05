"use strict";
// My setup → GitHub tokens (needs accounts.js: $, el, api, busy, say). A person's tokens,
// each covering the repositories it can push to; the newest covering one is used.
async function githubSection() {
  const list = $("#gh-list"), msg = $("#gh-msg");
  if (!list) return;
  const r = await api("/api/github/list");
  list.replaceChildren();
  if (r.ok === false) { say(msg, r.error, "bad"); return; }
  if (!r.tokens.length) list.append(el("p", { class: "muted", text: "No tokens yet." }));
  const soon = Date.now() + 7 * 864e5;
  for (const t of r.tokens) {
    const exp = t.expires ? new Date(t.expires.replace(" UTC", "Z").replace(/ ([+-]\d{4})$/, "$1")) : null;
    const warn = exp && !isNaN(exp) && exp.getTime() < soon;
    const row = el("div", { class: "dop-token" },
      el("div", { class: "dop-head" }, el("b", { text: t.name }), el("span", { class: "muted", text: `GitHub: ${t.login || "?"}` }),
        exp && !isNaN(exp) ? el("span", { class: `badge${warn ? " warn" : ""}`, text: `${warn ? "expires soon: " : "expires "}${exp.toLocaleDateString()}` }) : null),
      el("div", { class: "muted dop-repos", text: `Covers ${t.repos.join(", ")}` }));
    const re = el("button", { type: "button", text: "Recheck",
      title: "Test this token against the server's repositories again (permissions on GitHub can change). This check also runs daily." });
    re.addEventListener("click", async () => {
      busy(re, true, "Checking with GitHub…");
      const x = await api("/api/github/recheck", { id: t.id });
      busy(re, false);
      if (!x.ok) { say(msg, x.error, "bad"); return; }
      const c = (x.changes || [])[0];
      say(msg, !c ? `${t.name}: no change.` : [c.added.length ? `gained access to ${c.added.join(", ")}` : "",
        c.removed.length ? `lost access to ${c.removed.join(", ")}` : ""].filter(Boolean).join("; ").replace(/^/, `${t.name}: `), "ok");
      githubSection();
    });
    const del = el("button", { type: "button", text: "Remove" });
    let armed = false;
    del.addEventListener("click", async () => {
      if (!armed) { armed = true; del.textContent = "Really remove?"; del.classList.add("danger"); setTimeout(() => { armed = false; del.textContent = "Remove"; del.classList.remove("danger"); }, 4000); return; }
      const x = await api("/api/github/remove", { id: t.id });
      if (!x.ok) say(msg, x.error, "bad"); else githubSection();
    });
    if (t.checked) row.append(el("div", { class: "muted", text: `Checked ${new Date(t.checked * 1000).toLocaleString()}` }));
    row.append(el("div", { class: "dop-actions" }, re, del));
    list.append(row);
  }
  const none = r.repos.filter((x) => !x.using).map((x) => x.repo);
  $("#gh-uncovered").textContent = none.length ? `Not covered by any of your tokens: ${none.join(", ")}.` : "";
}

(() => {
  const f = $("#f-gh-add");
  if (!f) return;
  f.addEventListener("submit", async (e) => {
    e.preventDefault();
    const btn = f.querySelector("button.primary");
    busy(btn, true, "Checking with GitHub…");
    const r = await api("/api/github/add", { name: f.elements.name.value, token: f.elements.token.value });
    busy(btn, false);
    f.elements.token.value = "";
    if (!r.ok) { say($("#gh-msg"), r.error, "bad"); return; }
    f.reset();
    const covers = Object.entries(r.repos).filter(([, v]) => v === "read and write").map(([k]) => k);
    say($("#gh-msg"), `Saved: it covers ${covers.join(", ")}.`, "ok");
    githubSection();
  });
  githubSection();
})();
