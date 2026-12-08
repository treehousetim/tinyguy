"use strict";
// Restarts (lib/tinyguy/reboot.py), on the dashboard and the Settings page:
//   - everyone: a notice when the machine is about to restart (Reboot now counting down, a
//     restart in progress, or a scheduled restart within a few hours), from /api/reboot;
//   - admins: Reboot now's dialog (tgReboot.open()): the kernel it starts, the checks, who
//     is working (attached terminals, the dashboard open in the last 5 minutes), then a
//     restart in one minute, which an admin can cancel until it happens.
// Self-contained (its own DOM helpers), so it works beside app.js or accounts.js.
const tgReboot = (() => {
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
  const clock = (t) => new Date(t * 1000).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  const left = (t) => {
    const s = Math.max(0, Math.round(t - Date.now() / 1000));
    return s >= 60 ? `${Math.floor(s / 60)} min ${String(s % 60).padStart(2, "0")} s` : `${s} s`;
  };
  const isAdmin = () => (typeof me !== "undefined" && me && me.role === "admin") || document.body.dataset.admin === "1";

  // ------------------------------------------------------------- everyone's notice
  let notice = null, tick = null, timer = null;
  // A full-width bar straight under the page's header, on every page (the dashboard's <main>
  // is its two-column layout, where a banner inside it would sit in one column).
  function banner() {
    let b = document.getElementById("reboot-banner");
    if (!b) {
      b = mk("div", { id: "reboot-banner", class: "reboot-banner", role: "status", hidden: true });
      const head = document.querySelector("header.top");
      if (head) head.after(b); else document.body.prepend(b);
    }
    return b;
  }
  function draw() {
    const b = banner();
    if (!b) return;
    clearInterval(tick);
    if (!notice || !notice.kind) { b.hidden = true; b.replaceChildren(); return; }
    const n = notice;
    const why = n.kernel && n.kernel !== n.running ? ` to use kernel ${n.kernel}` : "";
    const line = mk("span");
    const paint = () => {
      if (n.kind === "restarting" || (n.kind === "now" && n.at <= Date.now() / 1000)) {
        line.textContent = "This machine is restarting now. This page comes back by itself when it is up again.";
      } else if (n.kind === "now") {
        line.textContent = `This machine restarts at ${clock(n.at)} (in ${left(n.at)})${why}. Save your work before then.`;
      } else {
        line.textContent = `This machine restarts at ${clock(n.at)}${why}. Save your work before then.`;
      }
    };
    paint();
    if (n.kind === "now") tick = setInterval(paint, 1000);
    const kids = [mk("b", { text: "Restart. " }), line];
    if (isAdmin() && n.kind !== "restarting") {
      const c = mk("button", { type: "button", text: n.kind === "now" ? "Cancel the restart" : "Cancel this restart" });
      c.addEventListener("click", async () => {
        c.disabled = true;
        const r = await post("/api/admin/reboot/cancel", {});
        if (!r.ok) { c.disabled = false; b.append(mk("span", { class: "bad", text: ` ${r.error}` })); return; }
        load();
        document.dispatchEvent(new CustomEvent("tg-reboot-changed"));
      });
      kids.push(" ", c);
    }
    b.replaceChildren(...kids);
    b.hidden = false;
  }
  async function load() {
    const r = await get("/api/reboot");
    if (r && r.ok) notice = r.kind ? r : null;
    draw();
    clearTimeout(timer);
    // every 10 s, so Reboot now's 1-minute countdown shows everywhere with most of its minute left;
    // every 5 s while one counts down
    timer = setTimeout(load, notice && notice.kind !== "schedule" ? 5000 : 10000);
  }

  // ------------------------------------------------------------- Reboot now (admins)
  let dialog = null;
  function frame() {
    if (!dialog) {
      dialog = mk("dialog", { class: "confirm-dialog reboot-dialog", "aria-labelledby": "rb-title" });
      dialog.addEventListener("cancel", (e) => { e.preventDefault(); dialog.close(); });
      document.body.append(dialog);
    }
    return dialog;
  }
  function working(s) {
    const terms = s.working || [], dash = s.dashboard || [];
    const people = new Map();
    for (const t of terms) {
      const ago = t.typed ? Math.max(0, Math.round(Date.now() / 1000 - t.typed)) : null;
      people.set(t.login.toLowerCase(), [`${t.login}: terminal attached (${t.sessions.join(", ")})` +
        (ago != null ? `, typed ${ago < 60 ? "just now" : `${Math.round(ago / 60)} min ago`}` : "")]);
    }
    for (const d of dash) {
      const k = d.login.toLowerCase();
      const what = `dashboard open (${d.ago < 60 ? "just now" : `${Math.round(d.ago / 60)} min ago`})`;
      if (people.has(k)) people.get(k).push(what); else people.set(k, [`${d.login}: ${what}`]);
    }
    if (!people.size) return mk("p", { text: "No one has a terminal attached or the dashboard open." });
    return mk("div", {}, mk("p", { text: "Working now:" }),
      mk("ul", {}, ...[...people.values()].map((v) => mk("li", { text: v.join("; ") }))));
  }
  async function open() {
    const d = frame();
    d.replaceChildren(mk("p", { text: "Loading…" }));
    if (!d.open) d.showModal();
    const s = await get("/api/admin/reboot");
    if (!s || !s.ok) {
      d.replaceChildren(mk("h2", { id: "rb-title", text: "Restart this machine" }),
        mk("div", { class: "msg bad", text: (s && s.error) || "couldn't read the machine's state" }),
        mk("div", { class: "row" }, mk("button", { type: "button", text: "Close", onclick: () => d.close() })));
      return;
    }
    if (s.pending) { counting(s.pending); return; }
    const target = s.waiting || s.running;
    const blocked = (s.checks || []).length > 0;
    const go = mk("button", { type: "button", class: "danger-solid", text: "Restart in 1 minute", disabled: blocked });
    const msg = mk("div", { class: "msg", hidden: true });
    go.addEventListener("click", async () => {
      go.disabled = true; go.textContent = "Starting…";
      const r = await post("/api/admin/reboot/now", {});
      if (!r.ok) { go.textContent = "Restart in 1 minute"; msg.textContent = r.error; msg.className = "msg bad"; msg.hidden = false; return; }
      load();
      document.dispatchEvent(new CustomEvent("tg-reboot-changed"));
      counting({ at: r.at, kernel: r.kernel, previous: r.previous });
    });
    d.replaceChildren(...[       // (nulls left out: replaceChildren would show them as the word "null")
      mk("h2", { id: "rb-title", text: "Restart this machine?" }),
      mk("p", { text: s.waiting
        ? `It restarts in 1 minute to use kernel ${s.waiting} (running now: ${s.running}). Everyone's dashboard shows the time meanwhile.`
        : `It restarts in 1 minute with the same kernel (${s.running}). Everyone's dashboard shows the time meanwhile.` }),
      s.waiting ? mk("p", { text: `Kernel ${s.waiting} is used for this start only. If Tailscale, the dashboard, the account ` +
        `helper or the web server isn't back within 10 minutes, the machine restarts into ${s.running}. Sites that ` +
        `don't come back are reported.` }) : null,
      blocked ? mk("div", { class: "msg bad" }, mk("b", { text: `It can't restart into ${target} now:` }),
        mk("ul", {}, ...s.checks.map((c) => mk("li", { text: c })))) : null,
      working(s),
      msg,
      mk("div", { class: "row" }, mk("button", { type: "button", text: "Cancel", onclick: () => d.close() }), go),
    ].filter((k) => k != null));
  }
  function counting(p) {
    const d = frame();
    const line = mk("p");
    const paint = () => {
      line.textContent = p.at > Date.now() / 1000
        ? `The machine restarts at ${clock(p.at)} (in ${left(p.at)})` + (p.kernel && p.kernel !== p.previous ? ` to use kernel ${p.kernel}.` : ".")
        : "The machine is restarting now. This page comes back by itself when it is up again.";
    };
    paint();
    const t = setInterval(() => { if (!d.open) clearInterval(t); else paint(); }, 1000);
    const stop = mk("button", { type: "button", class: "danger", text: "Cancel the restart" });
    const msg = mk("div", { class: "msg", hidden: true });
    stop.addEventListener("click", async () => {
      stop.disabled = true;
      const r = await post("/api/admin/reboot/cancel", {});
      msg.textContent = r.ok ? r.note : r.error; msg.className = `msg ${r.ok ? "ok" : "bad"}`; msg.hidden = false;
      if (r.ok) { clearInterval(t); line.textContent = "The restart was cancelled."; load(); document.dispatchEvent(new CustomEvent("tg-reboot-changed")); }
      else stop.disabled = false;
    });
    d.replaceChildren(mk("h2", { id: "rb-title", text: "Restarting" }), line, msg,
      mk("div", { class: "row" }, stop, mk("button", { type: "button", text: "Close", onclick: () => d.close() })));
    if (!d.open) d.showModal();
  }

  setTimeout(load, 800);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) load(); });
  return { open, load };
})();
