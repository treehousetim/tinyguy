"use strict";
// The machine monitor's Utilization rings (sysviz.js draws them) open a dialog with what
// adds up to each: CPU, the 20 busiest processes; memory, the 20 largest processes and
// memory by owner; disk, the 20 largest folders and files (admins: the whole machine;
// everyone else: their home). Nothing is read until a ring is opened
// (/api/system/detail, /api/system/disk).
const tgSysDetail = (() => {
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
  const get = (path) => fetch(path, { cache: "no-store" })
    .then(async (r) => { try { return await r.json(); } catch { return { ok: false, error: `the server answered ${r.status}` }; } })
    .catch(() => ({ ok: false, error: "the server didn't answer" }));

  // ------------------------------------------------------------- formatting
  function bytes(n) {
    const u = ["B", "KB", "MB", "GB", "TB"]; let i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return `${n.toFixed(i && n < 100 ? 1 : 0)} ${u[i]}`;
  }

  // How long a process has run: "45s", "12m", "3h 5m", "2d 4h".
  function duration(s) {
    s = Math.max(0, Math.floor(s));
    if (s < 60) return `${s}s`;
    if (s < 3600) return `${Math.floor(s / 60)}m`;
    if (s < 86400) return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`;
    return `${Math.floor(s / 86400)}d ${Math.floor((s % 86400) / 3600)}h`;
  }

  // What a process or a memory owner belongs to, in words.
  function ownerText(o) {
    if (!o) return "";
    if (o.kind === "container") return `${o.name} (container)`;
    if (o.kind === "service") return `${o.name} (service)`;
    return o.name;
  }

  // A disk answer's note: when it was read, what it covered, and whether it stopped early.
  function diskNote(d, now) {
    const parts = [`Read ${when(d.read_at, now)}`, `${Number(d.entries).toLocaleString("en-US")} entries in ${d.seconds}s`];
    if (d.partial) parts.push(d.stopped === "time" ? "stopped at the time limit, so the lists are partial"
      : "stopped at the entry limit, so the lists are partial");
    if (d.unreadable) parts.push(`${Number(d.unreadable).toLocaleString("en-US")} folder${d.unreadable === 1 ? "" : "s"} not readable`);
    return parts.join(" · ");
  }

  function when(t, now) {
    const ago = Math.max(0, Math.round(now / 1000 - t));
    const clock = new Date(t * 1000).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
    if (ago < 60) return `at ${clock}`;
    return `at ${clock} (${Math.floor(ago / 60)} min ago)`;
  }

  // ------------------------------------------------------------- the dialog
  let dialog = null, shown = null, seq = 0;
  function frame() {
    if (!dialog) {
      dialog = mk("dialog", { class: "confirm-dialog sysdetail-dialog", "aria-labelledby": "sd-title" });
      dialog.addEventListener("close", () => { shown = null; seq++; });
      document.body.append(dialog);
    }
    return dialog;
  }
  const TITLES = { cpu: "CPU", mem: "Memory", disk: "Disk" };

  function fill(kind, ...body) {
    const again = mk("button", { type: "button", text: "Read again", onclick: () => load(kind, true) });
    const close = mk("button", { type: "button", text: "Close", onclick: () => dialog.close() });
    dialog.replaceChildren(mk("h2", { id: "sd-title", text: TITLES[kind] }), ...body,
      mk("div", { class: "row" }, again, close));
  }

  // One process: a summary line (command, owner, CPU, memory), opened for every field and
  // the whole command.
  function procRow(p) {
    const cmd = p.cmd || `[${p.name}]`;
    const facts = mk("dl", {},
      mk("dt", { text: "Process ID" }), mk("dd", { text: String(p.pid) }),
      mk("dt", { text: "User" }), mk("dd", { text: p.user }),
      mk("dt", { text: "Belongs to" }), mk("dd", { text: ownerText(p.owner) }),
      mk("dt", { text: "CPU" }), mk("dd", { text: `${p.cpu.toFixed(1)}% of one core` }),
      mk("dt", { text: "Memory" }), mk("dd", { text: bytes(p.rss) }),
      mk("dt", { text: "Running for" }), mk("dd", { text: duration(p.elapsed) }),
      mk("dt", { text: "Command" }), mk("dd", { class: "sd-cmd", text: cmd }));
    return mk("details", { class: "sd-row" },
      mk("summary", {},
        mk("span", { class: "sd-pid", text: String(p.pid) }),
        mk("span", { class: "sd-user", text: p.user }),
        mk("span", { class: "sd-main", title: cmd, text: cmd }),
        mk("span", { class: "sd-own", text: ownerText(p.owner) }),
        mk("span", { class: "sd-n", text: `${p.cpu.toFixed(1)}%` }),
        mk("span", { class: "sd-n", text: bytes(p.rss) }),
        mk("span", { class: "sd-n sd-el", text: duration(p.elapsed) })),
      facts);
  }
  const procHead = () => mk("div", { class: "sd-row sd-head", "aria-hidden": "true" },
    ...["ID", "User", "Command", "Belongs to", "CPU", "Memory", "Running"].map((t, i) =>
      mk("span", { class: ["sd-pid", "sd-user", "sd-main", "sd-own", "sd-n", "sd-n", "sd-n sd-el"][i], text: t })));
  const procList = (rows) => mk("div", { class: "sd-list sd-procs" }, procHead(), ...rows.map(procRow));

  function sizeList(rows, label) {
    if (!rows.length) return mk("p", { class: "muted", text: "Nothing found." });
    return mk("ol", { class: "sd-sizes", "aria-label": label },
      ...rows.map((e) => mk("li", {}, mk("span", { class: "sd-path", text: e.path }), mk("span", { class: "sd-n", text: bytes(e.size) }))));
  }

  function render(kind, d) {
    if (!d || d.ok === false) {
      fill(kind, mk("div", { class: "msg bad", text: (d && d.error) || "couldn't read the details" }));
      return;
    }
    const now = Date.now();
    if (kind === "cpu") {
      fill(kind, mk("p", { text: `The 20 processes that used the most CPU in the last few seconds, of ${d.count}. 100% is one core. Read ${when(d.read_at, now)}.` }),
        procList(d.procs));
    } else if (kind === "mem") {
      const apps = mk("ol", { class: "sd-sizes", "aria-label": "Memory by owner" },
        ...d.apps.map((a) => mk("li", {},
          mk("span", { class: "sd-path", text: `${ownerText(a)} · ${a.procs} process${a.procs === 1 ? "" : "es"}${a.source === "rss" ? " · added up from its processes" : ""}` }),
          mk("span", { class: "sd-n", text: bytes(a.mem) }))));
      fill(kind, mk("p", { text: `Read ${when(d.read_at, now)}.` }),
        mk("h3", { text: "By owner" }), apps,
        mk("h3", { text: "Largest processes" }), procList(d.procs));
    } else {
      const where = d.scope === "machine" ? `the whole machine (${d.root}, one file system)` : `your home folder (${d.root})`;
      fill(kind, mk("p", { text: `The largest folders and files in ${where}. A folder's size includes everything in it.` }),
        mk("p", { class: d.partial ? "msg warn" : "muted", text: diskNote(d, now) }),
        mk("h3", { text: "Folders" }), sizeList(d.dirs, "Largest folders"),
        mk("h3", { text: "Files" }), sizeList(d.files, "Largest files"));
    }
  }

  async function load(kind, fresh) {
    const mine = ++seq;
    shown = kind;
    const wait = kind === "disk" ? "Reading the disk. This can take a minute." : "Reading…";
    fill(kind, mk("p", { class: "muted", text: wait, role: "status" }));
    const d = kind === "disk" ? await get(`/api/system/disk${fresh ? "?fresh=1" : ""}`)
      : await get(`/api/system/detail?kind=${kind}`);
    if (mine !== seq || shown !== kind) return; // closed, or another ring opened meanwhile
    render(kind, d);
  }

  function open(kind) {
    const d = frame();
    if (!d.open) d.showModal();
    load(kind, false);
  }

  for (const kind of ["cpu", "mem", "disk"]) {
    const b = document.getElementById(`g-${kind}`);
    if (b) b.addEventListener("click", () => open(kind));
  }
  return { open };
})();
