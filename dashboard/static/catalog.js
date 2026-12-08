// Settings → Catalog, for admins (settings.html loads this file for admins only): the
// repositories anyone with an account here can add to their own list (Add repository on the
// dashboard). Add checks the repository with the admin's own GitHub access; Edit changes its
// label and the branch copies start on; Remove leaves a tombstone: nobody can add it from the
// catalog, and the copies people have keep working. The helper's catalog_admin,
// catalog_add, catalog_update and catalog_remove do the work.
"use strict";
(() => {
  const box = $("#cat-list");
  if (!box) return;
  const msg = $("#m-cat");
  const form = $("#f-cat-add");
  const when = (t) => (t ? new Date(t * 1000).toLocaleDateString([], { dateStyle: "medium" }) : "");
  const tell = (text, ok) => say(msg, text, ok ? "ok" : "bad");

  // Remove's confirmation: an in-page dialog, never a browser popup.
  function confirmRemove(e) {
    return new Promise((resolve) => {
      const ok = el("button", { type: "submit", class: "danger-solid", text: "Remove" });
      const d = el("dialog", { class: "confirm-dialog", "aria-labelledby": "cat-rm-title" },
        el("form", { method: "dialog" },
          el("h2", { id: "cat-rm-title", text: `Remove ${e.repo} from the catalog?` }),
          el("p", { text: "No one can add it from the catalog. Copies people have keep running." }),
          el("div", { class: "row" }, el("button", { type: "button", text: "Cancel", onclick: () => d.close("") }), ok)));
      d.addEventListener("submit", (ev) => { ev.preventDefault(); d.close("yes"); });
      d.addEventListener("close", () => { resolve(d.returnValue === "yes"); d.remove(); });
      document.body.append(d);
      d.showModal();
      ok.focus();
    });
  }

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
      actions.append(el("span", { class: "muted", text: "in config.toml" }));
    } else if (e.removed_at) {
      actions.append(el("button", { type: "button", text: "Add again", onclick: async (ev) => {
        busy(ev.target, true, "Adding…");
        const r = await api("/api/admin/catalog/add", { repo: e.repo, label: e.label, branch: e.branch });
        busy(ev.target, false);
        if (!r.ok) tell(r.error); else { tell(`${e.repo} is in the catalog again.`, true); load(); }
      } }));
    } else {
      actions.append(el("button", { type: "button", text: "Edit", onclick: () => edit(tr, e) }),
        el("button", { type: "button", class: "danger", text: "Remove", onclick: async () => {
          if (!(await confirmRemove(e))) return;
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

  function render(r) {
    const entries = r.entries || [];
    const live = entries.filter((e) => !e.removed_at), gone = entries.filter((e) => e.removed_at);
    const table = (rows) => el("table", { class: "users catalog-table" },
      el("thead", {}, el("tr", {}, el("th", { text: "Repository" }), el("th", { text: "Copies start on" }),
        el("th", { text: "Added" }), el("th"))),
      el("tbody", {}, ...rows.map(row)));
    const out = [live.length ? table(live)
      : el("p", { class: "muted", text: "The catalog is empty: nobody can add a repository from it yet." })];
    if (gone.length) out.push(el("h3", { text: "Removed" }), table(gone));
    box.replaceChildren(...out);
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
