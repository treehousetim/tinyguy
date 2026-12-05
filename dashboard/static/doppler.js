"use strict";
// My setup → Doppler tokens (needs accounts.js: $, el, api, busy, say).
// A token is its own thing: a name, its owner (you), private or shared, and the
// repositories it's applied to (any on this server's list, whoever added them). Your
// copies of a repository use your own token for it, else a shared one.

async function dopplerSection() {
  const box = $("#doppler");
  if (!box) return;
  const r = await api("/api/doppler/list");
  const list = $("#dop-list"), msg = $("#dop-msg");
  list.replaceChildren();
  if (r.ok === false) { say(msg, r.error, "bad"); return; }
  const repos = r.repos || [];
  const needs = repos.filter((x) => x.doppler.length);
  $("#dop-intro").textContent = needs.length
    ? `On this server, ${needs.map((x) => `${x.repo.split("/")[1]} reads ${x.doppler.join(", ")}`).join("; ")}.`
    : "None of this server's repositories read from Doppler.";
  const nameOf = (id) => (r.tokens.find((t) => t.id === id) || {}).name;
  if (!r.tokens.length) list.append(el("p", { class: "muted", text: "No tokens yet." }));
  for (const t of r.tokens) list.append(tokenRow(t, repos));
  const using = repos.filter((x) => x.doppler.length).map((x) => `${x.repo.split("/")[1]}: ${x.using ? nameOf(x.using) || "a token" : "none"}`);
  $("#dop-using").textContent = using.length ? `Your copies use: ${using.join(" · ")}` : "";
  repoChecks($("#dop-repos"), repos, []);
}

function repoChecks(host, repos, picked) {
  host.replaceChildren();
  for (const x of repos) {
    const id = `dr-${host.id}-${x.repo.replace(/\W/g, "-")}`;
    host.append(el("label", { class: "check", for: id },
      el("input", { type: "checkbox", id, value: x.repo, checked: picked.includes(x.repo) }),
      ` ${x.repo}`, x.doppler.length ? el("span", { class: "muted", text: ` (reads ${x.doppler.join(", ")})` }) : null));
  }
}
const pickedRepos = (host) => [...host.querySelectorAll("input:checked")].map((i) => i.value);

function tokenRow(t, repos) {
  const row = el("div", { class: "dop-token" });
  const head = el("div", { class: "dop-head" },
    el("b", { text: t.name }),
    el("span", { class: `badge${t.shared ? " shared" : ""}`, text: t.shared ? "shared" : "private" }),
    el("span", { class: "muted", text: t.mine ? "yours" : t.owner }));
  row.append(head, el("div", { class: "muted dop-repos", text: t.repos.length ? `Applied to ${t.repos.join(", ")}` : "Not applied to any repository" }));
  const msg = el("div", { class: "msg", hidden: true });
  const actions = el("div", { class: "dop-actions" });
  if (t.can_edit) {
    const share = el("button", { type: "button", text: t.shared ? "Make private" : "Share",
      title: t.shared ? "Only your copies use it" : "Everyone's copies can use it, and anyone with an account here can read it" });
    share.addEventListener("click", async () => {
      busy(share, true);
      const x = await api("/api/doppler/update", { id: t.id, shared: !t.shared });
      busy(share, false);
      if (!x.ok) say(msg, x.error, "bad"); else dopplerSection();
    });
    const edit = el("button", { type: "button", text: "Repositories…" });
    edit.addEventListener("click", () => {
      if (row.querySelector(".dop-edit")) return row.querySelector(".dop-edit").remove();
      const host = el("div", { class: "dop-repo-list", id: `e-${t.id}` });
      repoChecks(host, repos, t.repos);
      const save = el("button", { type: "button", class: "primary", text: "Save" });
      save.addEventListener("click", async () => {
        busy(save, true, "Checking with Doppler…");
        const x = await api("/api/doppler/update", { id: t.id, repos: pickedRepos(host) });
        busy(save, false);
        if (!x.ok) say(msg, x.error, "bad"); else dopplerSection();
      });
      row.insertBefore(el("div", { class: "dop-edit" }, host, save), msg);
    });
    actions.append(share, edit);
  }
  if (t.can_delete) {
    const del = el("button", { type: "button", text: "Delete" });
    let armed = false;
    del.addEventListener("click", async () => {
      if (!armed) { armed = true; del.textContent = "Really delete?"; del.classList.add("danger"); setTimeout(() => { armed = false; del.textContent = "Delete"; del.classList.remove("danger"); }, 4000); return; }
      const x = await api("/api/doppler/delete", { id: t.id });
      if (!x.ok) say(msg, x.error, "bad"); else dopplerSection();
    });
    actions.append(del);
  }
  row.append(actions, msg);
  return row;
}

function dopplerInit() {
  const f = $("#f-doppler-add");
  if (!f) return;
  f.addEventListener("submit", async (e) => {
    e.preventDefault();
    const btn = f.querySelector("button.primary");
    busy(btn, true, "Checking with Doppler…");
    const r = await api("/api/doppler/add", { name: f.elements.name.value, token: f.elements.token.value,
      shared: f.elements.shared.checked, repos: pickedRepos($("#dop-repos")) });
    busy(btn, false);
    f.elements.token.value = "";
    if (!r.ok) { say($("#dop-msg"), r.error, "bad"); return; }
    f.reset();
    say($("#dop-msg"), "Saved. Restart the sites of those repositories to use it.", "ok");
    dopplerSection();
  });
  dopplerSection();
}
dopplerInit();
