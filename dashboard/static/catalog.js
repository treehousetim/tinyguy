// Settings → Catalog, for admins (settings.html loads this file for admins only): the
// repositories anyone with an account here can add to their own list (Add repository on the
// dashboard). Add checks the repository with the admin's own GitHub access; Edit changes its
// label and the branch copies start on; Remove leaves a tombstone: nobody can add it from the
// catalog, and the copies people have keep working. Groups: catalog entries worked on
// together (New group, Edit, Remove). Give to… (an entry or a group) puts a copy on the lists
// of the people picked and clones it for them. The helper's catalog_admin, catalog_add,
// catalog_update, catalog_remove, catalog_group_create, catalog_group_update,
// catalog_group_remove, give_people and give do the work.
"use strict";
(() => {
  const box = $("#cat-list");
  if (!box) return;
  const groupsBox = $("#cat-groups");
  const msg = $("#m-cat");
  const form = $("#f-cat-add");
  const when = (t) => (t ? new Date(t * 1000).toLocaleDateString([], { dateStyle: "medium" }) : "");
  const tell = (text, ok) => say(msg, text, ok ? "ok" : "bad");
  let live = [];                 // the entries not removed (a group's members are picked from these)

  // An in-page dialog, never a browser popup; closed, it is removed.
  function dialog(cls, titleId) {
    const d = el("dialog", { class: `confirm-dialog ${cls}`, "aria-labelledby": titleId });
    d.addEventListener("close", () => d.remove());
    document.body.append(d);
    return d;
  }

  // Remove's confirmation.
  function confirmRemove(title, text) {
    return new Promise((resolve) => {
      const ok = el("button", { type: "submit", class: "danger-solid", text: "Remove" });
      const d = el("dialog", { class: "confirm-dialog", "aria-labelledby": "cat-rm-title" },
        el("form", { method: "dialog" },
          el("h2", { id: "cat-rm-title", text: title }),
          el("p", { text }),
          el("div", { class: "row" }, el("button", { type: "button", text: "Cancel", onclick: () => d.close("") }), ok)));
      d.addEventListener("submit", (ev) => { ev.preventDefault(); d.close("yes"); });
      d.addEventListener("close", () => { resolve(d.returnValue === "yes"); d.remove(); });
      document.body.append(d);
      d.showModal();
      ok.focus();
    });
  }

  const giveButton = (what) => el("button", { type: "button", text: "Give to…", onclick: () => give(what) });

  function row(e) {
    const repo = el("td", { "data-label": "Repository" }, el("b", { text: e.repo }),
      e.label && e.label !== e.repo.split("/")[1] ? el("div", { class: "muted", text: e.label }) : null);
    const branch = el("td", { "data-label": "Copies start on", text: e.branch || "its default branch" });
    const added = el("td", { "data-label": "Added", class: "muted",
      text: e.removed_at ? `removed ${when(e.removed_at)}${e.removed_by ? ` by ${e.removed_by}` : ""}`
        : [e.added_by, when(e.added)].filter(Boolean).join(", ") });
    const actions = el("td", { class: "cat-actions" });
    if (e.removed_at) for (const td of [repo, branch]) td.classList.add("muted");
    const tr = el("tr", {}, repo, branch, added, actions);
    if (e.read_only) {
      actions.append(giveButton({ repo: e.repo, label: e.label || e.repo }), " ",
        el("span", { class: "muted", text: "in config.toml" }));
    } else if (e.removed_at) {
      actions.append(el("button", { type: "button", text: "Add again", onclick: async (ev) => {
        busy(ev.target, true, "Adding…");
        const r = await api("/api/admin/catalog/add", { repo: e.repo, label: e.label, branch: e.branch });
        busy(ev.target, false);
        if (!r.ok) tell(r.error); else { tell(`${e.repo} is in the catalog again.`, true); load(); }
      } }));
    } else {
      actions.append(giveButton({ repo: e.repo, label: e.label || e.repo }),
        el("button", { type: "button", text: "Edit", onclick: () => edit(tr, e) }),
        el("button", { type: "button", class: "danger", text: "Remove", onclick: async () => {
          if (!(await confirmRemove(`Remove ${e.repo} from the catalog?`,
            "No one can add it from the catalog. Copies people have keep running."))) return;
          const r = await api("/api/admin/catalog/remove", { repo: e.repo });
          if (!r.ok) tell(r.error); else { tell(`Removed ${e.repo} from the catalog.`, true); load(); }
        } }));
    }
    return tr;
  }

  // Edit in place: the label and the branch, Save or Cancel.
  function edit(tr, e) {
    const label = el("input", { value: e.label, maxlength: "60", "aria-label": `Label of ${e.repo}` });
    const branch = el("input", { value: e.branch, placeholder: "its default branch", "aria-label": `Branch copies of ${e.repo} start on`,
      autocomplete: "off", autocapitalize: "off", spellcheck: "false" });
    const save = el("button", { type: "button", class: "primary", text: "Save" });
    save.addEventListener("click", async () => {
      busy(save, true, "Saving…");
      const r = await api("/api/admin/catalog/update", { repo: e.repo, label: label.value, branch: branch.value.trim() });
      busy(save, false);
      if (!r.ok) { tell(r.error); return; }
      tell(`Saved ${e.repo}.`, true);
      load();
    });
    const cells = tr.children;
    cells[0].replaceChildren(el("b", { text: e.repo }), label);
    cells[1].replaceChildren(branch);
    cells[3].replaceChildren(save, el("button", { type: "button", text: "Cancel", onclick: () => tr.replaceWith(row(e)) }));
    label.focus();
  }

  // ------------------------------------------------------------------ groups
  function groupRow(g) {
    const repos = el("td", { "data-label": "Repositories" });
    g.repos.forEach((x, i) => {
      if (i) repos.append(", ");
      repos.append(x.removed ? el("span", { class: "muted", text: `${x.repo} (removed from the catalog)` })
        : el("span", { text: x.label, title: x.repo }));
    });
    const actions = el("td", { class: "cat-actions" });
    if (g.repos.some((x) => !x.removed)) actions.append(giveButton({ group: g.name, label: g.label }));
    if (g.read_only) actions.append(" ", el("span", { class: "muted", text: "in config.toml" }));
    else {
      actions.append(el("button", { type: "button", text: "Edit", onclick: () => groupDialog(g) }),
        el("button", { type: "button", class: "danger", text: "Remove", onclick: async () => {
          if (!(await confirmRemove(`Remove the group ${g.label}?`,
            "The groups people were given from it stay as they are."))) return;
          const r = await api("/api/admin/catalog/groups/remove", { name: g.name });
          if (!r.ok) tell(r.error); else { tell(`Removed the group ${g.label}.`, true); load(); }
        } }));
    }
    return el("tr", {}, el("td", { "data-label": "Group" }, el("b", { text: g.label })), repos, actions);
  }

  // New group / Edit: a label, and two or more catalog entries.
  function groupDialog(g) {
    const d = dialog("group-dialog", "cg-title");
    const label = el("input", { type: "text", maxlength: "60", value: g ? g.label : "", "aria-label": "Group label",
      placeholder: "Group label", autocomplete: "off" });
    const members = new Set(g ? g.repos.map((x) => x.repo.toLowerCase()) : []);
    const boxes = live.map((e, i) => el("label", { class: "check", for: `cg-${i}` },
      el("input", { type: "checkbox", id: `cg-${i}`, value: e.repo, checked: members.has(e.repo.toLowerCase()) }),
      el("span", {}, el("span", { text: e.label || e.repo }), el("span", { class: "muted ng-repo", text: e.repo }))));
    const gone = g ? g.repos.filter((x) => x.removed).map((x) => x.repo) : [];
    const err = el("div", { class: "msg bad", hidden: true });
    const save = el("button", { type: "submit", class: "primary", text: g ? "Save" : "Make the group" });
    const f = el("form", { method: "dialog" },
      el("h2", { id: "cg-title", text: g ? `Edit ${g.label}` : "New group" }),
      label,
      live.length ? el("div", { class: "group-pick" }, ...boxes) : el("p", { text: "The catalog has no repositories." }),
      gone.length ? el("p", { text: `Removed from the catalog, and left out when you save: ${gone.join(", ")}.` }) : null,
      err,
      el("div", { class: "row" }, el("button", { type: "button", text: "Cancel", onclick: () => d.close() }), save));
    f.addEventListener("submit", async (ev) => {
      ev.preventDefault();
      const repos = boxes.map((b) => b.querySelector("input")).filter((b) => b.checked).map((b) => b.value);
      if (!label.value.trim()) { say(err, "Give the group a label.", "bad"); return; }
      if (repos.length < (g ? 1 : 2)) { say(err, g ? "Pick one or more repositories." : "Pick two or more repositories.", "bad"); return; }
      busy(save, true, "Saving…");
      const r = g ? await api("/api/admin/catalog/groups/update", { name: g.name, label: label.value.trim(), repos })
        : await api("/api/admin/catalog/groups/create", { label: label.value.trim(), repos });
      busy(save, false);
      if (!r.ok) { say(err, r.error, "bad"); return; }
      d.close();
      tell(g ? `Saved ${r.group.label}.` : `Made the group ${r.group.label}.`, true);
      load();
    });
    d.append(f);
    d.showModal();
    label.focus();
  }
  $("#cat-group-new").addEventListener("click", () => groupDialog(null));

  // ------------------------------------------------------------------ Give to…
  // The active people as checkboxes (someone who has it already can't be picked); Give, then
  // one line per person saying what they got.
  async function give(what) {
    const d = dialog("group-dialog give-dialog", "give-title");
    const body = el("div", {}, el("p", { class: "muted", text: "Loading…" }));
    const err = el("div", { class: "msg bad", hidden: true });
    const ok = el("button", { type: "submit", class: "primary", text: "Give", disabled: true });
    const close = el("button", { type: "button", text: "Cancel", onclick: () => d.close() });
    const f = el("form", { method: "dialog" },
      el("h2", { id: "give-title", text: `Give ${what.label} to…` }),
      el("p", { class: "muted", text: what.group
        ? "Each person gets a copy of each of its repositories on their list, in a group of their own, cloned with their GitHub access."
        : "Each person gets a copy on their list, cloned with their GitHub access." }),
      body, err, el("div", { class: "row" }, close, ok));
    d.append(f);
    d.showModal();
    const q = what.group ? `group=${encodeURIComponent(what.group)}` : `repo=${encodeURIComponent(what.repo)}`;
    const r = await api(`/api/admin/catalog/give?${q}`);
    if (!r.ok) { body.replaceChildren(); say(err, r.error || "Couldn't read the people.", "bad"); return; }
    const short = (repo) => repo.split("/")[1];
    const names = new Map(r.people.map((p) => [p.login, p.name || p.login]));
    const boxes = r.people.map((p, i) => {
      const has = p.has_all ? "already has it" : p.has.length ? `has ${p.has.map(short).join(", ")}` : "";
      return el("label", { class: "check", for: `give-${i}` },
        el("input", { type: "checkbox", id: `give-${i}`, value: p.login, disabled: p.has_all }),
        el("span", {}, el("span", { text: p.name || p.login }),
          p.name ? el("span", { class: "muted ng-repo", text: p.login }) : null,
          has ? el("span", { class: "muted ng-repo", text: has }) : null));
    });
    body.replaceChildren(boxes.length ? el("div", { class: "group-pick" }, ...boxes)
      : el("p", { text: "No one has an active account here." }));
    ok.disabled = !r.people.some((p) => !p.has_all);
    f.addEventListener("submit", async (ev) => {
      ev.preventDefault();
      if (ok.dataset.done) { d.close(); return; }
      const people = boxes.map((b) => b.querySelector("input")).filter((b) => b.checked).map((b) => b.value);
      if (!people.length) { say(err, "Pick one or more people.", "bad"); return; }
      say(err, "");
      busy(ok, true, "Giving…");
      const g = await api("/api/admin/catalog/give", { ...(what.group ? { group: what.group } : { repo: what.repo }), people });
      busy(ok, false);
      if (!g.ok) { say(err, g.error, "bad"); return; }
      body.replaceChildren(el("ul", { class: "plain-list give-results" },
        ...g.results.map((x) => el("li", { class: x.ok && !(x.notes || []).length ? "" : "bad", text: resultLine(x, names, what) }))));
      close.remove();
      ok.textContent = "Close";
      ok.dataset.done = "1";
      ok.focus();
    });
  }

  function resultLine(x, names, what) {
    const who = names.get(x.login) || x.login;
    if (!x.ok) return `${who}: ${x.error}`;
    if (!x.added.length) return `${who}: already has it.`;
    let t = `${who}: ${x.added.join(", ")} on their list`;
    if (x.group) t += `, in the group ${what.label}`;
    t += x.added.length > (x.notes || []).length ? "; cloning." : ".";
    if (x.skipped.length) t += ` Already had a copy of ${x.skipped.join(", ")}.`;
    for (const n of x.notes || []) t += ` ${n}.`;
    return t;
  }

  // ------------------------------------------------------------------ the tab
  function render(r) {
    const entries = r.entries || [];
    live = entries.filter((e) => !e.removed_at);
    const gone = entries.filter((e) => e.removed_at);
    const table = (rows) => el("table", { class: "users catalog-table" },
      el("thead", {}, el("tr", {}, el("th", { text: "Repository" }), el("th", { text: "Copies start on" }),
        el("th", { text: "Added" }), el("th"))),
      el("tbody", {}, ...rows.map(row)));
    const out = [live.length ? table(live)
      : el("p", { class: "muted", text: "The catalog is empty: nobody can add a repository from it yet." })];
    if (gone.length) out.push(el("h3", { text: "Removed" }), table(gone));
    box.replaceChildren(...out);
    const groups = r.groups || [];
    groupsBox.replaceChildren(groups.length ? el("table", { class: "users catalog-table" },
      el("thead", {}, el("tr", {}, el("th", { text: "Group" }), el("th", { text: "Repositories" }), el("th"))),
      el("tbody", {}, ...groups.map(groupRow)))
      : el("p", { class: "muted", text: "No groups." }));
  }

  async function load() {
    const r = await api("/api/admin/catalog");
    if (!r.ok) { box.replaceChildren(el("p", { class: "msg bad", text: r.error || "Couldn't read the catalog." })); return; }
    render(r);
  }

  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const btn = form.querySelector("button.primary");
    busy(btn, true, "Checking…");
    const r = await api("/api/admin/catalog/add", { repo: form.elements.repo.value.trim(),
      label: form.elements.label.value.trim(), branch: form.elements.branch.value.trim() });
    busy(btn, false);
    if (!r.ok) { tell(r.error); return; }
    form.reset();
    tell(`Added ${r.entry.repo}. Anyone here can add it to their list with Add repository.`, true);
    load();
  });

  load();
})();
