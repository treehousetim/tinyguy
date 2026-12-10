"use strict";
// Admins: a banner when a newer release of Tiny Guy is available (the daily check, or
// Check now), with the notes of every release between this machine's and the newest, and
// Upgrade. The upgrade runs as its own job; nav.js covers every page while it runs and
// reloads it when it's done. The offer is checked every minute, so a release found by the
// daily check (or Check now) shows without reloading the page.
(() => {
  const box = document.getElementById("upgrade-banner");
  if (!box) return;
  // Program output without terminal color codes (as stripAnsi in accounts.js, which this page doesn't load).
  const stripAnsi = (t) => String(t || "").replace(/\x1b\[[0-?]*[ -\/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()*+][0-9A-Za-z]|\x1b[@-Z\\-_]/g, "");

  async function state() {
    try { return await (await fetch("/api/upgrade", { cache: "no-store" })).json(); } catch { return null; }
  }
  const post = (path, body) => fetch(path, { method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body || {}) }).then((r) => r.json()).catch(() => ({ ok: false, error: "the server didn't answer" }));

  function show(s) {
    box.replaceChildren();
    if (!s || !s.ok || s.current === undefined) { box.hidden = true; return; }
    if (s.running) { box.hidden = true; return; }      // nav.js covers the page
    const avail = s.available || [];
    // A failed upgrade: said on its own while nothing newer is available; with a newer release
    // (a fix, say), the offer comes first and the failure is a line under it.
    let failed = null;
    if (s.error) {
      const out = el("pre", { class: "upgrade-output", hidden: "", text: stripAnsi(s.output) });
      const more = el("button", { type: "button", class: "rc-switch", text: "Output" });
      more.addEventListener("click", () => { out.hidden = !out.hidden; });
      failed = [el("b", { text: "The last upgrade failed; the machine went back to the version it was on. " }),
        el("span", { text: s.error.split("\n")[0] }), " ", more, out];
      if (!avail.length) { box.hidden = false; box.append(...failed); return; }
    }
    const requested = s.plugin_requested || [];
    if (!avail.length) {
      // a plugin to install (agent messaging after the upgrade that made it a plugin, say)
      if (!requested.length) { box.hidden = true; return; }
      box.hidden = false;
      box.append(el("b", { text: `${requested.join(", ")}: a plugin to install. ` }),
        el("span", { class: "muted", text: ((s.plugin_notes || [])[0] || "") + " " }),
        el("a", { href: "/settings#plugins", text: "Settings → Plugins" }));
      return;
    }
    box.hidden = false;
    const newest = avail[0];
    const notes = el("div", { class: "upgrade-notes", hidden: "" });      // read and built when first opened
    const showNotes = el("button", { type: "button", class: "rc-switch", text: "Release notes" });
    let read = false;
    showNotes.addEventListener("click", async () => {
      notes.hidden = !notes.hidden;
      if (read) return;
      read = true;
      let got = {};
      try { got = await (await fetch(`/api/upgrade/notes?start=0&count=${Math.min(50, avail.length)}`, { cache: "no-store" })).json(); }
      catch { got = { ok: false }; }
      const text = Object.fromEntries((got.releases || []).map((n) => [n.tag, n.notes]));
      notes.append(...avail.map((r) => {
        const md = got.ok ? (text[r.tag] || "(no notes)") : "(couldn't read the notes)";
        return el("div", {}, el("h4", {}, el("a", { href: r.url, target: "_blank", rel: "noopener", text: r.name })),
          typeof tgMarkdown === "function" ? tgMarkdown(md) : el("pre", { text: md }));
      }));
    });
    const go = el("button", { type: "button", class: "primary", text: `Upgrade to ${newest.tag}` });
    go.addEventListener("click", async () => {
      go.disabled = true; go.textContent = "Starting…";
      const r = await post("/api/admin/upgrade", {});
      if (!r.ok) { go.disabled = false; go.textContent = `Upgrade to ${newest.tag}`; box.append(el("div", { class: "msg bad", text: r.error })); return; }
      show({ ok: true, current: s.current, running: true });
      if (typeof tgUpgradeStarted === "function") tgUpgradeStarted();
    });
    box.append(el("b", { text: `Tiny Guy ${newest.tag} is available` }),
      el("span", { class: "muted", text: ` (this machine: ${s.current}${avail.length > 1 ? `; ${avail.length} releases` : ""}) ` }),
      showNotes, " ", go, notes);
    if (failed) box.append(el("div", { class: "upgrade-failed muted" }, ...failed));
  }

  async function load() {
    if (typeof me === "undefined" || me.role !== "admin") return;
    show(await state());
  }
  setTimeout(load, 1500);
  setInterval(() => { if (!document.hidden) load(); }, 60 * 1000);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) load(); });
  document.addEventListener("tg-upgrade-finished", load);     // it failed: the banner says so
})();
