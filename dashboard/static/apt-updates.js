"use strict";
// Install updates (admins): the machine's Debian package updates, from every apt source
// (internal/aptjob, through the root helper's updates_status / updates_install). The dialog
// lists the packages and what installing them restarts, then shows the run's output while
// it runs and its result after. Opened from the machine monitor's updates chip (sysviz.js)
// and Settings → Machine (admin-reboot.js). Self-contained, as reboot.js is.
const tgUpdates = (() => {
  const mk = (tag, attrs = {}, ...kids) => {
    const n = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) {
      if (k === "text") n.textContent = v;
      else if (k === "class") n.className = v;
      else if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
      else if (v !== false && v != null) n.setAttribute(k, v === true ? "" : v);
    }
    n.append(...kids.filter((k) => k != null && k !== false));
    return n;
  };
  const get = (path) => fetch(path, { cache: "no-store" }).then((r) => r.json()).catch(() => null);
  const post = (path, body) => fetch(path, { method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body || {}) }).then((r) => r.json()).catch(() => ({ ok: false, error: "the server didn't answer" }));
  const when = (t) => new Date(t * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
  const plural = (n, word) => `${n} ${word}${n === 1 ? "" : "s"}`;

  let dialog = null, timer = null, wasRunning = false;
  function frame() {
    if (!dialog) {
      dialog = mk("dialog", { class: "confirm-dialog updates-dialog", "aria-labelledby": "upd-title" });
      dialog.addEventListener("cancel", (e) => { e.preventDefault(); close(); });
      document.body.append(dialog);
    }
    return dialog;
  }
  function close() {
    clearTimeout(timer);
    if (dialog) dialog.close();
  }
  const closeRow = (...more) => mk("div", { class: "row" }, mk("button", { type: "button", text: "Close", onclick: close }), ...more);

  // A restart Debian asks for, with the way to it (Reboot now's dialog, Settings → Machine).
  function restartLine(s) {
    if (!s.reboot_required) return null;
    const pkgs = (s.reboot_pkgs || []).join(", ");
    return mk("div", { class: "msg warn" }, `A restart is needed${pkgs ? ` for: ${pkgs}` : ""}. `,
      typeof tgReboot !== "undefined"
        ? mk("button", { type: "button", text: "Reboot…", onclick: () => { close(); tgReboot.open(); } })
        : null,
      " ", mk("a", { href: "/settings?tab=machine", text: "Restart settings" }));
  }

  function lastRun(s) {
    if (!s.finished) return null;
    const who = s.actor ? `, started by ${s.actor}` : "";
    const line = s.error ? `The last run failed (${when(s.finished)}${who}): ${s.error}`
      : `The last run finished ${when(s.finished)}${who}.`;
    return mk("div", { class: `msg ${s.error ? "bad" : "ok"}` }, line,
      s.output ? mk("details", {}, mk("summary", { text: "Output" }), mk("pre", { class: "upgrade-output updates-output", text: s.output })) : null);
  }

  function preview(s) {
    const d = frame();
    const pk = s.packages || [];
    const sec = pk.filter((p) => p.security).length;
    const msg = mk("div", { class: "msg", hidden: true });
    const kids = [mk("h2", { id: "upd-title", text: "Install updates" }), lastRun(s), restartLine(s)];
    if (!pk.length) {
      kids.push(mk("p", { text: "Every package is up to date." }), closeRow());
      d.replaceChildren(...kids.filter(Boolean));
      return;
    }
    const go = mk("button", { type: "button", class: "primary", text: `Install ${plural(pk.length, "update")}` });
    go.addEventListener("click", async () => {
      go.disabled = true; go.textContent = "Starting…";
      const r = await post("/api/admin/updates/install", {});
      if (!r.ok) {
        go.disabled = false; go.textContent = `Install ${plural(pk.length, "update")}`;
        msg.textContent = r.error; msg.className = "msg bad"; msg.hidden = false;
        return;
      }
      wasRunning = true;
      poll();
    });
    kids.push(
      mk("p", { text: `Installs ${plural(pk.length, "package")}${sec ? ` (${sec} security)` : ""}, from every apt source:` }),
      mk("ul", { class: "plain-list updates-list" }, ...pk.map((p) => mk("li", {}, mk("code", { text: p.name }),
        mk("span", { class: "muted", text: ` ${p.current} → ${p.version}` }),
        p.security ? mk("span", { class: "badge", text: "security" }) : null))),
      (s.notes || []).length ? mk("ul", {}, ...s.notes.map((n) => mk("li", { text: n.text }))) : null,
      msg,
      mk("div", { class: "row" }, mk("button", { type: "button", text: "Cancel", onclick: close }), go));
    d.replaceChildren(...kids.filter(Boolean));
  }

  function running(s, lost) {
    const d = frame();
    const out = mk("pre", { class: "upgrade-output updates-output", text: s.output || "" });
    d.replaceChildren(...[
      mk("h2", { id: "upd-title", text: "Installing updates" }),
      mk("p", { text: `Running since ${when(s.started)}${s.actor ? `, started by ${s.actor}` : ""}. It carries on when this dialog is closed.` }),
      lost ? mk("p", { class: "muted", text: "The machine doesn't answer; this dialog asks again every few seconds." }) : null,
      out,
      closeRow(),
    ].filter(Boolean));
    out.scrollTop = out.scrollHeight;
  }

  let last = null;
  async function poll() {
    clearTimeout(timer);
    const s = await get("/api/admin/updates/status");
    if (!dialog || !dialog.open) return;
    if (!s || s.ok === false) {
      // Tailscale or the dashboard restarting during the run: keep asking.
      if (wasRunning && last) { running(last, true); timer = setTimeout(poll, 3000); return; }
      dialog.replaceChildren(mk("h2", { id: "upd-title", text: "Install updates" }),
        mk("div", { class: "msg bad", text: (s && s.error) || "couldn't read the updates" }), closeRow());
      return;
    }
    last = s;
    if (s.running) {
      wasRunning = true;
      running(s, false);
      timer = setTimeout(poll, 2000);
      return;
    }
    if (wasRunning) {
      wasRunning = false;
      document.dispatchEvent(new CustomEvent("tg-updates-changed"));
    }
    preview(s);
  }

  async function open() {
    const d = frame();
    d.replaceChildren(mk("p", { text: "Loading…" }));
    if (!d.open) d.showModal();
    wasRunning = false;
    poll();
  }

  return { open };
})();
