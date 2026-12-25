"use strict";
// Printers and scanners (docs/PRINTERS.md): the box's print queues and jobs, printers found
// on the local network (admins add them), and scanning to a file you download (the last 5
// kept for each person: Recent scans). The
// /printers page (printers.html); uses el(), api() and busy() from accounts.js.
(() => {
  const panel = document.getElementById("printers");
  if (!panel) return;

  const box = (title, ...kids) => el("div", { class: "pr-box" }, el("h3", { text: title }), ...kids);
  const wide = (b) => { b.classList.add("wide"); return b; };   // a table: the page's full width
  const btn = (text, title, fn) => {
    const b = el("button", { type: "button", class: "rc-switch", text, title: title || "" });
    b.addEventListener("click", () => fn(b));
    return b;
  };
  const msg = el("div", { class: "msg", hidden: true });
  const say = (text, cls) => { msg.textContent = text; msg.className = `msg ${cls || ""}`; msg.hidden = !text; };

  // The message goes beside what it is about: the form or the box the button is in.
  const sayAt = (b) => { say(""); (b.closest("form") || b.closest(".pr-box") || panel).append(msg); };

  async function admin(action, body, b, label) {
    sayAt(b);
    busy(b, true, label);
    const r = await api("/api/admin/printers", { action, ...body });
    busy(b, false);
    if (!r.ok) say(r.error, "bad"); else { say(action === "test" ? "Test page sent." : "Done.", "ok"); load(); }
    return r.ok;
  }

  // The page is built once; the refresh redraws only the queues and the jobs, so a search
  // for printers or a scan being set up stays as it is.
  let latest = { manage: false, queues: [] };
  let asking = "";   // the queue whose AirPrint form is open
  let form = null;   // that form; a refresh keeps it
  const qbox = wide(box("Print queues"));
  const jbox = wide(box("Jobs"));
  const qbody = el("div");
  const jbody = el("div");
  qbox.append(qbody);
  jbox.append(jbody);
  let built = false;

  // What AirPrint lets others do: shown before it is turned on, and to everyone while it is on.
  function airprint(q, r) {
    const on = r.airprint.includes(q.name);
    return [on ? el("p", { text: `AirPrint is on, as “${r.airprint_names[q.name]}”: anyone on this machine's local network can print to it without signing in.` }) : null,
      r.manage && asking === q.name ? form : null].filter(Boolean);
  }

  // The form to turn AirPrint on for a queue or, when it is on, to change its name.
  function ask(q, r) {
    const on = r.airprint.includes(q.name);
    const close = () => { asking = ""; form = null; load(); };
    const name = el("input", { value: r.airprint_names[q.name], size: "30", maxlength: "63", required: true, autocomplete: "off", spellcheck: "false" });
    const go = el("button", { type: "submit", class: "rc-switch", text: on ? "Save" : "Turn on" });
    asking = q.name;
    form = el("form", {},
      on ? null : el("p", { text: "Anyone on this machine's local network will be able to find this printer and print to it, without signing in to Tiny Guy or being on the tailnet." }),
      el("label", {}, "AirPrint name ", name), go, btn("Cancel", "", close));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (await admin("airprint-on", { name: q.name, as: name.value }, go, on ? "Saving…" : "Turning on…")) close();
    });
    load().then(() => name.focus());
  }

  async function load() {
    const r = await api("/api/printers");
    if (!r.ok && form) return;   // the open form stays; the next refresh tries again
    if (!r.ok) { qbody.replaceChildren(el("p", { class: "msg bad", text: r.error })); if (!built) build(); return; }
    latest = r;
    // Building the table moves the open form into it, so not while someone types in the form.
    if (!form || !form.contains(document.activeElement)) drawQueues(r);
    drawJobs(r);
    if (!built) build();
  }

  function drawQueues(r) {
    const queues = el("table", {}, el("tr", {}, el("th", { text: "Queue" }), el("th", { text: "State" }), el("th", { text: "" })));
    for (const q of r.queues) {
      const acts = el("div", { class: "pr-actions" });
      if (r.manage) {
        acts.append(btn("Test page", "Print one test page", (b) => admin("test", { name: q.name }, b, "Sending…")));
        if (!q.default) acts.append(btn("Make default", "", (b) => admin("default", { name: q.name }, b, "…")));
        const on = r.airprint.includes(q.name);
        if (asking !== q.name) acts.append(btn(on ? "Rename on AirPrint" : "Turn on AirPrint", "", () => ask(q, r)));
        if (on) acts.append(btn("Turn off AirPrint", "", (b) => {
          if (asking === q.name) { asking = ""; form = null; }   // saving it would turn AirPrint on again
          return admin("airprint-off", { name: q.name }, b, "Turning off…");
        }));
        acts.append(btn("Remove", "Remove this queue (the printer itself is not changed)", (b) => {
          if (b.dataset.armed) return admin("remove", { name: q.name }, b, "Removing…");
          b.dataset.armed = "1"; b.textContent = "Really remove?"; b.classList.add("danger");
          setTimeout(() => { delete b.dataset.armed; b.textContent = "Remove"; b.classList.remove("danger"); }, 4000);
        }));
      }
      queues.append(el("tr", {},
        el("td", {}, el("b", { text: q.info || q.name }), q.default ? el("span", { class: "badge", text: " default" }) : null,
          el("div", { class: "muted", text: `${q.name}${q.location ? ` · ${q.location}` : ""}${q.shared ? " · shared on the tailnet" : ""}` }),
          el("div", { class: "muted" }, el("code", { text: q.device })),
          ...airprint(q, r)),
        el("td", { class: "short", text: q.state, "data-label": "State" }), el("td", { class: "pr-acts" }, acts)));
    }
    qbody.replaceChildren(r.queues.length ? el("div", { class: "pr-table" }, queues) : el("p", { class: "muted", text: "No printers are set up." }));
    if (r.queues.length) qbody.append(el("p", { class: "muted" }, "Print from any device on your tailnet to ",
      el("code", { text: `ipp://${location.hostname.split(".")[0]}:631/printers/<queue>` }), "."));
  }

  function drawJobs(r) {
    const jl = el("table", {}, el("tr", {}, ...["Job", "Sent by", "Time", "State"].map((t) => el("th", { text: t }))));
    const all = [...r.jobs.active.map((j) => ({ ...j, active: true })), ...r.jobs.recent];
    for (const j of all) {
      const canCancel = j.active && (r.manage || j.user === r.me);
      jl.append(el("tr", {}, el("td", { class: "short", text: j.id }),
        el("td", { class: "short", text: j.user === "unknown" ? "not recorded" : j.user, title: j.user === "unknown" ? "The device that sent it didn't say who it was" : "", "data-label": "Sent by" }),
        el("td", { class: "muted", text: j.when, "data-label": "Time" }),
        el("td", { class: "short", "data-label": "State" }, j.active ? (canCancel ? btn("Cancel", "", async (b) => {
          sayAt(b); busy(b, true, "…"); const x = await api("/api/printers/cancel", { job: j.id }); busy(b, false);
          if (!x.ok) say(x.error, "bad"); else load();
        }) : el("span", { text: "printing" })) : el("span", { class: "muted", text: "done" }))));
    }
    jbody.replaceChildren(all.length ? el("div", { class: "pr-table" }, jl) : el("p", { class: "muted", text: "No jobs." }));
  }

  function build() {
    built = true;
    // find printers (admins add them)
    const found = el("div");
    const fbox = box("Printers on the network", found,
      btn("Find printers", "Look for printers announcing themselves on this machine's local network (takes a few seconds)", async (b) => {
        busy(b, true, "Looking…");
        const x = await api("/api/printers/discover");
        busy(b, false);
        found.replaceChildren();
        if (!x.ok) { found.append(el("p", { class: "msg bad", text: x.error })); return; }
        if (!x.printers.length) found.append(el("p", { class: "muted", text: "None found. Is the printer on and on the same network as this machine?" }));
        for (const p of x.printers) {
          const row = el("div", { class: "pr-actions" }, el("b", { text: p.model }), el("span", { class: "muted", text: p.address || p.host }));
          if (p.queue) row.append(el("span", { class: "badge", text: `set up as ${p.queue}` }));
          else if (latest.manage) {
            const name = el("input", { value: p.suggested_name, size: "16", pattern: "[A-Za-z0-9][A-Za-z0-9_-]*", title: "Queue name", "aria-label": "Queue name",
              autocomplete: "off", autocapitalize: "off", autocorrect: "off", spellcheck: "false" });
            row.append(name, btn("Add", "Set it up on this machine, shared on the tailnet", (bb) =>
              admin("add", { name: name.value, uri: p.uri, info: p.model, default: !latest.queues.length }, bb, "Adding…")));
          }
          found.append(row);
        }
      }));
    // scan
    const sbox = box("Scan", el("p", { class: "muted", text: "Looking for scanners…" }));
    panel.replaceChildren(qbox, jbox, fbox, sbox);
    loadScanners(sbox);
  }

  let scannerCache = null;
  async function loadScanners(sbox) {
    if (!scannerCache) scannerCache = await api("/api/scanners");
    const r = scannerCache;
    const keep = sbox.firstChild;
    sbox.replaceChildren(keep);
    if (!r.ok || !r.scanners.length) { sbox.append(el("p", { class: "muted", text: "No scanners found on the network." })); scannerCache = null; return; }
    const dev = el("select", { "aria-label": "Scanner" }, ...r.scanners.map((s) => el("option", { value: s.device, text: s.description })));
    const mode = el("select", { "aria-label": "Color" }, el("option", { value: "Color", text: "Color" }), el("option", { value: "Gray", text: "Gray" }));
    const res = el("select", { "aria-label": "Resolution" }, ...[150, 200, 300, 600].map((d) => el("option", { value: String(d), text: `${d} dpi`, selected: d === 300 })));
    const fmt = el("select", { "aria-label": "File format" }, el("option", { value: "pdf", text: "PDF" }), el("option", { value: "jpeg", text: "JPEG" }), el("option", { value: "png", text: "PNG" }));
    const go = el("button", { type: "submit", class: "primary", text: "Scan" });
    const f = el("form", {}, dev, mode, res, fmt, go);
    f.addEventListener("submit", async (e) => {
      e.preventDefault();
      busy(go, true, "Scanning…");
      sayAt(go);
      try {
        const resp = await fetch("/api/scan", { method: "POST", headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ device: dev.value, mode: mode.value, resolution: Number(res.value), format: fmt.value }) });
        if (!resp.ok) { const x = await resp.json().catch(() => ({})); say(x.error || `scan failed (${resp.status})`, "bad"); return; }
        const blob = await resp.blob();
        const name = (resp.headers.get("Content-Disposition") || "").match(/filename="([^"]+)"/)?.[1] || "scan";
        const a = el("a", { href: URL.createObjectURL(blob), download: name });
        document.body.append(a); a.click(); a.remove();
        say(`Scanned: ${name}`, "ok");
        loadRecent();
      } finally { busy(go, false); }
    });
    sbox.append(el("p", { class: "muted", text: `Put the page on the glass, then Scan. The file downloads to this device. The machine keeps your last 5 scans; only you and admins can see them.` }), f, recent);
    loadRecent();
  }

  // Recent scans: the person's last 5 kept scans; for admins, everyone's (/api/scans?all=1).
  const recent = el("div");
  const FORMATS = { pdf: "PDF", jpeg: "JPEG", png: "PNG" };
  const size = (n) => n < 1024 ? `${n} bytes` : n < 1048576 ? `${Math.round(n / 1024)} KB` : `${(n / 1048576).toFixed(1)} MB`;
  async function loadRecent() {
    let r = await api("/api/scans");
    if (r.ok && r.admin) r = await api("/api/scans?all=1");
    if (!r.ok) { recent.replaceChildren(el("p", { class: "msg bad", text: r.error })); return; }
    if (!r.scans.length) { recent.replaceChildren(); return; }
    const all = !!r.admin;
    const head = ["Time", "Format", "Size", ...(all ? ["Who"] : []), ""];
    const t = el("table", {}, el("tr", {}, ...head.map((h) => el("th", { text: h }))));
    for (const s of r.scans) {
      const path = all ? `/api/scans/${encodeURIComponent(s.folder)}/${encodeURIComponent(s.name)}` : `/api/scans/${encodeURIComponent(s.name)}`;
      const del = btn("Delete", "", async (b) => {
        if (!b.dataset.armed) {
          b.dataset.armed = "1"; b.textContent = "Really delete?"; b.classList.add("danger");
          setTimeout(() => { delete b.dataset.armed; b.textContent = "Delete"; b.classList.remove("danger"); }, 4000);
          return;
        }
        sayAt(b);
        busy(b, true, "Deleting…");
        const x = await api("/api/scans/delete", all ? { name: s.name, folder: s.folder } : { name: s.name });
        busy(b, false);
        if (!x.ok) say(x.error, "bad"); else loadRecent();
      });
      t.append(el("tr", {},
        el("td", { class: "short", text: new Date(s.time * 1000).toLocaleString() }),
        el("td", { class: "short", text: FORMATS[s.format] || s.format, "data-label": "Format" }),
        el("td", { class: "short", text: size(s.size), "data-label": "Size" }),
        all ? el("td", { class: "short", text: s.mine ? `${s.login} (you)` : s.login, "data-label": "Who" }) : null,
        el("td", { class: "pr-acts" }, el("div", { class: "pr-actions" }, el("a", { href: path, download: s.name, text: "Download" }), del))));
    }
    recent.replaceChildren(el("h4", { text: "Recent scans" }), el("div", { class: "pr-table" }, t));
  }

  load();
  setInterval(() => { if (!document.hidden) load(); }, 15000);
})();
