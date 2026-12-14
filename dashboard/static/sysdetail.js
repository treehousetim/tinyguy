"use strict";
// The machine monitor's Utilization rings (sysviz.js draws them) open a full-screen view of
// what adds up to each, drawn in the System panel's style, with tabs for CPU, memory and
// disk. CPU: the machine's CPU by owner and the 20 busiest processes. Memory: the machine's
// memory by owner and the 20 largest processes. Disk: the file system's used and free
// space, a treemap of the largest folders, and the 20 largest folders and files (admins:
// the whole machine; everyone else: their home).
//
// Nothing is read until a ring is opened (/api/system/detail, /api/system/disk). While the
// view is open on CPU or memory, and the page is shown, it reads again every 2 s (the
// server keeps an answer 2 s and reads /proc only). The disk is read on demand: the server
// keeps a scan 10 minutes, and Read again scans anew. Machine totals (cores, CPU in use,
// free memory, disk space) come from the System panel's own stream (tgSysviz.latest()).
const tgSysDetail = (() => {
  const LIVE_MS = 2000;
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
  const NS = "http://www.w3.org/2000/svg";
  const svgEl = (tag, attrs = {}) => {
    const e = document.createElementNS(NS, tag);
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
    return e;
  };
  const get = (path) => fetch(path, { cache: "no-store" })
    .then(async (r) => { try { return await r.json(); } catch { return { ok: false, error: `the server answered ${r.status}` }; } })
    .catch(() => ({ ok: false, error: "the server didn't answer" }));
  const machine = () => (typeof tgSysviz !== "undefined" ? tgSysviz.latest() : null);
  const calm = () => window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;

  // ------------------------------------------------------------- formatting
  function bytes(n) {
    const u = ["B", "KB", "MB", "GB", "TB"]; let i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return `${n.toFixed(i && n < 100 ? 1 : 0)} ${u[i]}`;
  }

  // A percentage with one decimal at most: "0.4%", "21.7%", "5%", "100%", "<0.1%".
  function pct(v) {
    if (!Number.isFinite(v)) return "–";
    if (v > 0 && v < 0.05) return "<0.1%";
    const r = v >= 100 ? Math.round(v) : Math.round(v * 10) / 10;
    return `${Number.isInteger(r) ? r : r.toFixed(1)}%`;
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
    const parts = [`Read ${when(d.read_at, now)}`, `${Number(d.entries).toLocaleString("en-US")} entries in ${Math.round(d.seconds * 10) / 10}s`];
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

  // ------------------------------------------------------------- data shaping
  // rows (processes) added up by owner, largest first: [{kind, name, value, procs}].
  function byOwner(rows, field) {
    const groups = new Map();
    for (const r of rows) {
      const o = r.owner || { kind: "system", name: "system" };
      const key = `${o.kind}\u0000${o.name}`;
      const g = groups.get(key) || { kind: o.kind, name: o.name, value: 0, procs: 0 };
      g.value += Number(r[field]) || 0;
      g.procs++;
      groups.set(key, g);
    }
    return [...groups.values()].sort((a, b) => b.value - a.value || a.name.localeCompare(b.name));
  }

  // The machine's CPU as parts of the whole (every core, 100%): the owners of the busiest
  // processes (at most 6; the rest of them folded into "other processes" with what the
  // machine used beyond the list), then idle. used is the machine's CPU in use, percent of
  // every core (null: unknown, the listed processes stand for it). Each part: {key, kind,
  // name, value (percent of every core)}.
  function cpuParts(procs, cores, used) {
    const whole = Math.max(1, cores || 1) * 100;
    const owners = byOwner(procs, "cpu").filter((o) => o.value > 0);
    const listed = owners.reduce((s, o) => s + o.value, 0) * 100 / whole;
    const busy = Math.min(100, used == null ? listed : Math.max(used, 0));
    const parts = owners.slice(0, 6).map((o) => ({ key: `${o.kind}:${o.name}`, kind: o.kind, name: o.name, value: o.value * 100 / whole }));
    let room = busy;
    for (const p of parts) { p.value = Math.min(p.value, room); room -= p.value; }
    if (room > 0.05) parts.push({ key: "other", kind: "other", name: "other processes", value: room });
    const idle = Math.max(0, 100 - busy);
    if (idle > 0) parts.push({ key: "free", kind: "free", name: "idle", value: idle });
    return parts.filter((p) => p.value > 0);
  }

  // The machine's memory as parts of total: the largest owners (at most 6), the other
  // programs (what is in use beyond them), the file cache (Linux gives it back when a program
  // needs it), then free. used and cache come from the System panel (null: unknown, all
  // beyond the owners is "the rest"). Each part: {key, kind, name, value (bytes)}.
  function memParts(apps, total, used, cache) {
    const parts = [];
    let room = total;
    const add = (key, kind, name, v) => {
      v = Math.min(Math.max(v, 0), room);
      if (v > 0) { parts.push({ key, kind, name, value: v }); room -= v; }
      return v;
    };
    let mine = 0;
    for (const a of apps.filter((x) => x.mem > 0).slice(0, 6)) mine += add(`${a.kind}:${a.name}`, a.kind, a.name, a.mem);
    if (used == null) { add("other", "other", "the rest", room); return parts; }
    add("other", "other", "other programs", used - mine);
    add("cache", "cache", "file cache", cache || 0);
    add("free", "free", "free", room);
    return parts;
  }

  // The folder list as a two-level tree with nothing counted twice: the top folders (those
  // with no listed folder above them), and in each the listed folders deepest down (those
  // with no listed folder under them). rest: what a folder holds beyond its listed parts.
  function folderTree(dirs, root, total) {
    const inside = (a, b) => b !== a && b.startsWith(a.endsWith("/") ? a : `${a}/`);
    const list = dirs.filter((d) => d.size > 0 && inside(root, d.path));
    const tops = list.filter((d) => !list.some((o) => inside(o.path, d.path)));
    const kids = tops.map((t) => {
      const under = list.filter((d) => inside(t.path, d.path));
      const leaves = under.filter((d) => !under.some((o) => inside(d.path, o.path)))
        .map((d) => ({ path: d.path, size: d.size })).sort((a, b) => b.size - a.size);
      const held = leaves.reduce((s, d) => s + d.size, 0);
      return { path: t.path, size: t.size, leaves, rest: Math.max(0, t.size - held) };
    }).sort((a, b) => b.size - a.size);
    const held = kids.reduce((s, k) => s + k.size, 0);
    return { path: root, size: Math.max(total, held), kids, rest: Math.max(0, total - held) };
  }

  // A squarified treemap (Bruls, Huizing, van Wijk): items ({value}) laid out in the
  // rectangle x, y, w, h, each with area in proportion to its value, as near square as the
  // order allows. Returns [{x, y, w, h, item}], largest first.
  function squarify(items, x, y, w, h) {
    const out = [];
    const sum = items.reduce((s, it) => s + Math.max(0, it.value), 0);
    if (sum <= 0 || w <= 0 || h <= 0) return out;
    const scale = (w * h) / sum;
    const todo = items.filter((it) => it.value > 0).map((it) => ({ it, a: it.value * scale })).sort((p, q) => q.a - p.a);
    const worst = (row, side) => {
      const s = row.reduce((t, r) => t + r.a, 0);
      const hi = Math.max(...row.map((r) => r.a)), lo = Math.min(...row.map((r) => r.a));
      return Math.max((side * side * hi) / (s * s), (s * s) / (side * side * lo));
    };
    const lay = (row) => {
      const s = row.reduce((t, r) => t + r.a, 0);
      if (w >= h) {
        const cw = s / h; let yy = y;
        for (const r of row) { const rh = r.a / cw; out.push({ x, y: yy, w: cw, h: rh, item: r.it }); yy += rh; }
        x += cw; w -= cw;
      } else {
        const rh = s / w; let xx = x;
        for (const r of row) { const rw = r.a / rh; out.push({ x: xx, y, w: rw, h: rh, item: r.it }); xx += rw; }
        y += rh; h -= rh;
      }
    };
    let row = [];
    while (todo.length) {
      const side = Math.min(w, h);
      if (!row.length || worst([...row, todo[0]], side) <= worst(row, side)) { row.push(todo.shift()); continue; }
      lay(row); row = [];
    }
    if (row.length) lay(row);
    return out;
  }

  // ------------------------------------------------------------- pieces
  const KINDS = [["person", "person"], ["container", "container"], ["service", "service"], ["system", "system"]];
  const kindKey = () => mk("span", { class: "key sd-kinds", "aria-label": "Owner colors" },
    ...KINDS.map(([k, w]) => mk("span", {}, mk("i", { class: `k-${k}` }), w)));
  const sw = (kind) => mk("i", { class: `sd-sw k-${kind}`, "aria-hidden": "true" });

  // A tall bar of one whole split into parts, each part focusable and named; the line under
  // it says the part under the pointer or in focus; the legend lists every part and its
  // amount. update(parts) keeps each part's block (by key), so widths change smoothly.
  function partsBar(label, fmt) {
    const bar = mk("div", { class: "sd-parts", role: "group", "aria-label": label });
    const readout = mk("p", { class: "sd-readout", "aria-live": "off" });
    const legend = mk("ul", { class: "sd-legend" });
    const blocks = new Map();
    let parts = [], picked = null;
    const say = () => {
      const p = parts.find((q) => q.key === picked);
      readout.textContent = p ? `${p.name}${p.kind in KINDWORD ? ` (${KINDWORD[p.kind]})` : ""}: ${fmt(p, true)}` : "Point at or tab to a part for its amount.";
    };
    const update = (next) => {
      parts = next;
      const keys = new Set(next.map((p) => p.key));
      for (const [k, b] of blocks) if (!keys.has(k)) { b.remove(); blocks.delete(k); }
      next.forEach((p, i) => {
        let b = blocks.get(p.key);
        if (!b) {
          b = mk("span", { tabindex: "0", onpointerenter: () => { picked = p.key; say(); }, onfocus: () => { picked = p.key; say(); },
            onpointerdown: () => { picked = p.key; say(); } }, mk("span", { class: "sd-in" }));
          b.dataset.key = p.key;
          blocks.set(p.key, b);
        }
        b.className = `k-${p.kind}`;
        b.style.flexGrow = String(p.value);
        b.setAttribute("aria-label", `${p.name}: ${fmt(p, true)}`);
        b.title = `${p.name}: ${fmt(p, true)}`;
        b.firstChild.textContent = fmt(p, false);
        if (bar.children[i] !== b) bar.insertBefore(b, bar.children[i] || null);
      });
      // A block too narrow for its label prints none (the readout and legend carry it).
      requestAnimationFrame(() => {
        for (const b of blocks.values()) {
          const inner = b.firstChild;
          inner.style.visibility = inner.scrollWidth + 12 <= b.clientWidth ? "" : "hidden";
        }
      });
      legend.replaceChildren(...next.map((p) => mk("li", {}, sw(p.kind),
        mk("span", { class: "sd-lname", text: p.name }), mk("span", { class: "num", text: fmt(p, false) }))));
      say();
    };
    bar.addEventListener("pointerleave", () => { if (document.activeElement && bar.contains(document.activeElement)) return; picked = null; say(); });
    bar.addEventListener("focusout", (e) => { if (!bar.contains(e.relatedTarget)) { picked = null; say(); } });
    return { el: mk("div", { class: "sd-partsbox" }, bar, readout, legend), update };
  }
  const KINDWORD = { person: "person", container: "container", service: "service", system: "system" };

  // A list of rows with a glowing bar each, kept by key so an open row stays open, bars
  // change width smoothly and rows that change place slide there; while a row is open the
  // rows keep their places (new ones go last). update(items): items are {key, kind, name,
  // sub, value, scale, text, aside, facts: [[term, text, mono]]}.
  function barList(label) {
    const list = mk("div", { class: "sd-rows", role: "group", "aria-label": label });
    const rows = new Map();
    const update = (items) => {
      if ([...rows.values()].some((r) => r.open)) {
        const at = new Map([...list.children].map((r, i) => [r, i]));
        const place = (it) => (rows.has(it.key) ? at.get(rows.get(it.key)) : Infinity);
        items = items.map((it, i) => [it, i]).sort((a, b) => place(a[0]) - place(b[0]) || a[1] - b[1]).map(([it]) => it);
      }
      const moving = !calm() && rows.size > 0;
      const before = new Map();
      if (moving) for (const [k, r] of rows) before.set(k, r.getBoundingClientRect().top);
      const active = document.activeElement;
      const keys = new Set(items.map((it) => it.key));
      for (const [k, r] of rows) if (!keys.has(k)) { r.remove(); rows.delete(k); }
      items.forEach((it, i) => {
        let r = rows.get(it.key);
        if (!r) {
          r = mk("details", { class: "sd-row" },
            mk("summary", {},
              mk("span", { class: "sd-name" }, mk("b"), mk("span", { class: "sd-sub" })),
              mk("span", { class: "sd-track", "aria-hidden": "true" }, mk("span", { class: "sd-fill" })),
              mk("span", { class: "sd-val num" }),
              mk("span", { class: "sd-aside num" })),
            mk("dl"));
          rows.set(it.key, r);
        }
        r.dataset.kind = it.kind;
        const [name, track, val, aside] = r.firstChild.children;
        name.firstChild.textContent = it.name;
        name.firstChild.title = it.title || it.name;
        name.lastChild.replaceChildren(...(it.kind ? [sw(it.kind)] : []), mk("span", { class: "sd-subt", text: it.sub || "" }));
        track.firstChild.style.width = `${Math.max(0, Math.min(100, (100 * it.value) / (it.scale || 1)))}%`;
        val.textContent = it.text;
        aside.textContent = it.aside || "";
        r.lastChild.replaceChildren(...it.facts.flatMap(([t, v, mono]) => [mk("dt", { text: t }), mk("dd", { class: mono ? "sd-mono" : "", text: v })]));
        if (list.children[i] !== r) list.insertBefore(r, list.children[i] || null);
      });
      if (active && active !== document.activeElement && list.contains(active)) active.focus({ preventScroll: true });
      if (!moving) return;
      for (const [k, top] of before) {
        const r = rows.get(k);
        if (!r) continue;
        const dy = top - r.getBoundingClientRect().top;
        if (Math.abs(dy) < 1) continue;
        r.style.transition = "none";
        r.style.transform = `translateY(${dy}px)`;
        requestAnimationFrame(() => requestAnimationFrame(() => { r.style.transition = ""; r.style.transform = ""; }));
      }
    };
    return { el: list, update };
  }

  const card = (title, aside, ...body) => mk("section", { class: "hud-card sd-card" },
    mk("h3", {}, mk("span", { text: title }), aside), ...body);
  const hero = () => {
    const big = mk("span", { class: "sd-big" }), sub = mk("span", { class: "sd-bigsub" });
    return { el: mk("p", { class: "sd-hero" }, big, sub), set(a, b) { big.textContent = a; sub.textContent = b; } };
  };

  // A process as a row: its command, owner, bar and amount; opened, every field.
  function procItem(p, field, scale) {
    const cmd = p.cmd || `[${p.name}]`;
    return {
      key: String(p.pid), kind: p.owner && p.owner.kind, name: p.name, title: cmd,
      sub: p.owner ? `${p.owner.name}${p.owner.kind === "person" || p.owner.kind === "system" ? "" : ` · ${p.owner.kind}`}` : "",
      value: field === "cpu" ? p.cpu : p.rss, scale,
      text: field === "cpu" ? pct(p.cpu) : bytes(p.rss),
      aside: field === "cpu" ? bytes(p.rss) : pct(p.cpu),
      facts: [["Process ID", String(p.pid)], ["User", p.user], ["Belongs to", ownerText(p.owner)],
        ["CPU", `${pct(p.cpu)} of one core`], ["Memory", bytes(p.rss)], ["Running for", duration(p.elapsed)], ["Command", cmd, true]],
    };
  }

  // ------------------------------------------------------------- views
  // Each view: build() returns its nodes; show(d) draws an answer into them.
  function cpuView() {
    const h = hero(), bar = partsBar("The machine's CPU by owner", (p, long) => long ? `${pct(p.value)} of the machine` : pct(p.value));
    const rows = barList("The busiest processes");
    const head = mk("span", { class: "key", text: "" });
    return {
      el: [card("CPU by owner", kindKey(), h.el, bar.el),
        card("Busiest processes", head, mk("div", { class: "sd-colhead", "aria-hidden": "true" },
          mk("span", { text: "Process · owner" }), mk("span"), mk("span", { text: "CPU" }), mk("span", { class: "sd-aside", text: "Memory" })), rows.el)],
      show(d) {
        const m = machine();
        const cores = m ? m.cpus : 0;
        const used = m && m.history && m.history.cpu.length ? m.history.cpu.at(-1) : null;
        const parts = cpuParts(d.procs, cores, used);
        const busy = parts.filter((p) => p.kind !== "free").reduce((s, p) => s + p.value, 0);
        h.set(pct(busy), cores ? `of ${cores} cores in use` : "in use by these processes");
        bar.update(parts);
        head.textContent = `100% = one core · ${d.count} processes`;
        const top = Math.max(1, ...d.procs.map((p) => p.cpu));
        rows.update(d.procs.map((p) => procItem(p, "cpu", top)));
      },
    };
  }

  function memView() {
    const h = hero(), bar = partsBar("The machine's memory by owner", (p, long) => long ? `${bytes(p.value)} · ${pct((100 * p.value) / total)}` : bytes(p.value));
    const rows = barList("The largest processes");
    let total = 1;
    return {
      el: [card("Memory by owner", kindKey(), h.el, bar.el),
        card("Largest processes", mk("span", { class: "key", text: "resident memory" }), mk("div", { class: "sd-colhead", "aria-hidden": "true" },
          mk("span", { text: "Process · owner" }), mk("span"), mk("span", { text: "Memory" }), mk("span", { class: "sd-aside", text: "CPU" })), rows.el)],
      show(d) {
        const m = machine();
        total = d.total || (m && m.mem.total) || 1;
        const used = m ? m.mem.used : null;
        bar.update(memParts(d.apps, total, used, m ? m.mem.cache : 0));
        if (used == null) h.set(bytes(total), "of memory");
        else h.set(bytes(used), `of ${bytes(total)} in use by programs`);
        const top = Math.max(1, ...d.procs.map((p) => p.rss));
        rows.update(d.procs.map((p) => procItem(p, "mem", top)));
      },
    };
  }

  function diskView() {
    const h = hero(), fs = partsBar("The file system's space", (p, long) => long ? `${bytes(p.value)} · ${pct((100 * p.value) / fsTotal)}` : bytes(p.value));
    let fsTotal = 1;
    const map = mk("div", { class: "sd-map" });
    const mapSay = mk("p", { class: "sd-readout" });
    const dirs = barList("The largest folders"), files = barList("The largest files");
    const note = mk("p", { class: "sd-note" });
    const again = mk("button", { type: "button", class: "sd-btn", text: "Read again", onclick: () => load("disk", true) });
    let last = null;
    const view = {
      el: [card("Disk space", null, h.el, fs.el, mk("div", { class: "sd-actions" }, note, again)),
        card("Largest folders", mk("span", { class: "key", text: "a folder's size includes everything in it" }), map, mapSay),
        mk("div", { class: "sd-two" },
          card("Folders", null, dirs.el),
          card("Files", null, files.el))],
      busy(on) { again.disabled = on; again.textContent = on ? "Reading…" : "Read again"; },
      show(d) {
        last = d;
        const m = machine();
        const where = d.scope === "machine" ? `${d.root}, one file system` : `your home folder, ${d.root}`;
        note.textContent = diskNote(d, Date.now());
        note.classList.toggle("sd-partial", Boolean(d.partial));
        if (m && m.disk) {
          fsTotal = m.disk.total || 1;
          const parts = d.scope === "machine"
            ? [{ key: "used", kind: "used", name: "used", value: m.disk.used }]
            : [{ key: "home", kind: "mine", name: "your home", value: Math.min(d.total, m.disk.used) },
              { key: "used", kind: "other", name: "everything else", value: Math.max(0, m.disk.used - d.total) }];
          parts.push({ key: "free", kind: "free", name: "free", value: m.disk.free });
          fs.update(parts);
          h.set(bytes(m.disk.used), `of ${bytes(m.disk.total)} used · ${bytes(m.disk.free)} free`);
        } else {
          h.set(bytes(d.total), `in ${where}`);
        }
        drawMap(map, mapSay, folderTree(d.dirs, d.root, d.total), d.root);
        const rel = (p) => (d.root === "/" ? p : p.startsWith(`${d.root}/`) ? p.slice(d.root.length + 1) : p);
        const sizeItem = (e, scale, file) => {
          const cut = e.path.lastIndexOf("/");
          return {
            key: e.path, kind: "", name: file ? e.path.slice(cut + 1) : rel(e.path), title: e.path,
            sub: file ? rel(e.path.slice(0, cut) || "/") : "", value: e.size, scale, text: bytes(e.size),
            aside: pct((100 * e.size) / Math.max(1, d.total)),
            facts: [["Path", e.path, true], ["Size", bytes(e.size)], ["Share", `${pct((100 * e.size) / Math.max(1, d.total))} of ${where}`]],
          };
        };
        const dmax = Math.max(1, ...d.dirs.map((e) => e.size)), fmax = Math.max(1, ...d.files.map((e) => e.size));
        dirs.update(d.dirs.map((e) => sizeItem(e, dmax, false)));
        files.update(d.files.map((e) => sizeItem(e, fmax, true)));
        if (!d.dirs.length) dirs.el.replaceChildren(mk("p", { class: "dim", text: "Nothing found." }));
        if (!d.files.length) files.el.replaceChildren(mk("p", { class: "dim", text: "Nothing found." }));
      },
      redraw() { if (last) drawMap(map, mapSay, folderTree(last.dirs, last.root, last.total), last.root); },
    };
    return view;
  }

  // The folder treemap: the top folders, each holding its deepest listed folders, and what
  // the scan found outside them. Every block is focusable; the line under the map says the
  // block under the pointer or in focus.
  function drawMap(host, say, tree, root) {
    const W = Math.max(200, host.clientWidth || 600);
    const H = W < 520 ? Math.round(W * 0.78) : Math.min(380, Math.round(W * 0.42));
    const svg = svgEl("svg", { viewBox: `0 0 ${W} ${H}`, width: W, height: H, class: "sd-tree", role: "group",
      "aria-label": `The largest folders in ${root}, as areas` });
    const rel = (base, p) => (base === "/" ? p : p.slice(base.length + 1));
    const share = (n) => pct((100 * n) / Math.max(1, tree.size));
    const tell = (text) => { say.textContent = text; };
    const idle = "Point at or tab to a folder for its size.";
    tell(idle);
    const CH = 6.6; // the mono font's width at 11px
    // A label that fits w: whole, else its first folder, "…" and as much of its end as fits,
    // else "…/" and its last folder, else as much of its end as fits.
    const fit = (text, w) => {
      const n = Math.floor((w - 10) / CH);
      if (n < 3) return "";
      if (text.length <= n) return text;
      const first = text.split("/")[0], last = text.slice(text.lastIndexOf("/") + 1);
      if (first && first.length + 6 < n) return `${first}/…${text.slice(text.length - (n - first.length - 2))}`;
      if (last.length + 2 <= n) return `…/${last}`;
      return `…${text.slice(text.length - n + 1)}`;
    };
    const block = (r, cls, name, path, size, label = true, header = false) => {
      const g = svgEl("g", { class: `sd-blk ${cls}`, tabindex: "0", role: "img", "aria-label": `${path}: ${bytes(size)}, ${share(size)}` });
      const x = r.x + 1, y = r.y + 1, w = Math.max(0, r.w - 2), hh = Math.max(0, r.h - 2);
      g.append(svgEl("rect", { x, y, width: w, height: hh, rx: 3 }));
      const t = svgEl("title"); t.textContent = `${path} · ${bytes(size)} · ${share(size)}`; g.append(t);
      if (label && hh >= 16) {
        const a = fit(name, w);
        if (a) {
          const tx = svgEl("text", { x: x + 6, y: y + 13, class: "sd-tl" }); tx.textContent = a; g.append(tx);
          if (!header && hh >= 32) {
            const b = fit(bytes(size), w);
            if (b) { const ts = svgEl("text", { x: x + 6, y: y + 27, class: "sd-ts" }); ts.textContent = b; g.append(ts); }
          } else if (header) {
            const b = bytes(size);
            if ((a.length + b.length + 2) * CH + 12 < w) {
              const ts = svgEl("text", { x: x + w - 6, y: y + 13, class: "sd-ts", "text-anchor": "end" }); ts.textContent = b; g.append(ts);
            }
          }
        }
      }
      const on = () => tell(`${path} · ${bytes(size)} · ${share(size)} of ${root}`);
      g.addEventListener("pointerenter", on); g.addEventListener("focus", on); g.addEventListener("pointerdown", on);
      g.addEventListener("pointerleave", () => { if (document.activeElement !== g) tell(idle); });
      g.addEventListener("blur", () => tell(idle));
      return g;
    };
    const outer = [...tree.kids.map((k) => ({ value: k.size, k })), ...(tree.rest > 0 ? [{ value: tree.rest, rest: true }] : [])];
    const tops = [], leaves = [];
    for (const r of squarify(outer, 0, 0, W, H)) {
      if (r.item.rest) { tops.push(block(r, "sd-blk-rest", "everything else", `Everything else in ${root}`, r.item.value)); continue; }
      const k = r.item.k;
      const head = r.w > 70 && r.h > 44 && k.leaves.length;
      tops.push(block(r, "sd-blk-top", rel(root, k.path), k.path, k.size, true, Boolean(head)));
      if (!k.leaves.length) continue;
      const pad = 4, top = head ? 19 : pad;
      const inner = [...k.leaves.map((l) => ({ value: l.size, l })), ...(k.rest > 0 ? [{ value: k.rest, rest: true }] : [])];
      for (const c of squarify(inner, r.x + pad, r.y + top, r.w - 2 * pad, r.h - top - pad)) {
        if (c.item.rest) continue; // the top folder's own block shows through
        leaves.push(block(c, "sd-blk-leaf", rel(k.path, c.item.l.path), c.item.l.path, c.item.l.size));
      }
    }
    svg.append(...tops, ...leaves);
    host.replaceChildren(svg);
  }

  // ------------------------------------------------------------- the dialog
  const TITLES = { cpu: ["CPU", "TOP 20"], mem: ["MEMORY", "TOP 20"], disk: ["DISK", "LARGEST 20"] };
  const TABS = [["cpu", "CPU"], ["mem", "Memory"], ["disk", "Disk"]];
  let dialog = null, title = null, stamp = null, panel = null, tabs = null;
  let kind = null, view = null, seq = 0, timer = null, opener = null, readAt = 0, live = false;
  const answers = {}; // each kind's last answer, drawn at once when its tab is chosen again

  function frame() {
    if (dialog) return dialog;
    title = mk("h2", { id: "sd-title", class: "hud-title" });
    stamp = mk("span", { class: "hud-stamp sd-stamp" });
    const close = mk("button", { type: "button", class: "sd-close", "aria-label": "Close", onclick: () => dialog.close() });
    close.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>';
    tabs = mk("div", { class: "sd-tabs", role: "tablist", "aria-label": "Show" },
      ...TABS.map(([k, label]) => mk("button", { type: "button", role: "tab", id: `sd-tab-${k}`, "aria-controls": "sd-panel",
        "aria-selected": "false", tabindex: "-1", text: label, onclick: () => choose(k) })));
    tabs.addEventListener("keydown", (e) => {
      const i = TABS.findIndex(([k]) => k === kind);
      const j = e.key === "ArrowRight" ? i + 1 : e.key === "ArrowLeft" ? i - 1 : e.key === "Home" ? 0 : e.key === "End" ? TABS.length - 1 : null;
      if (j == null) return;
      e.preventDefault();
      const k = TABS[(j + TABS.length) % TABS.length][0];
      choose(k);
      document.getElementById(`sd-tab-${k}`).focus();
    });
    panel = mk("div", { class: "sd-body", id: "sd-panel", role: "tabpanel", tabindex: "-1" });
    dialog = mk("dialog", { class: "sd-hud", "aria-labelledby": "sd-title" },
      mk("header", { class: "sd-top" }, title, stamp, close), tabs, panel);
    dialog.addEventListener("close", () => {
      seq++; stop(); kind = null; view = null;
      window.removeEventListener("resize", onResize);
      if (opener && opener.isConnected) opener.focus();
    });
    document.body.append(dialog);
    return dialog;
  }

  function stop() { clearTimeout(timer); timer = null; }

  // The live views read again LIVE_MS after each answer, while open, chosen and shown.
  function schedule() {
    stop();
    if (!dialog || !dialog.open || kind === "disk" || document.hidden) return;
    timer = setTimeout(() => load(kind, false), LIVE_MS);
  }

  function setStamp() {
    if (!readAt) { stamp.textContent = ""; return; }
    const ago = Math.max(0, Math.round(Date.now() / 1000 - readAt));
    stamp.classList.toggle("sd-still", !live);
    stamp.textContent = live ? `live · read ${ago} s ago`
      : `read ${new Date(readAt * 1000).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" })}${ago >= 60 ? ` · ${Math.floor(ago / 60)} min ago` : ""}`;
  }

  function choose(k) {
    if (k === kind) return;
    kind = k;
    seq++; stop();
    const [a, b] = TITLES[k];
    title.replaceChildren(`${a} `, mk("span", { "aria-hidden": "true", text: "//" }), ` ${b}`);
    for (const [t] of TABS) {
      const on = t === k, tab = document.getElementById(`sd-tab-${t}`);
      tab.setAttribute("aria-selected", String(on)); tab.tabIndex = on ? 0 : -1;
    }
    panel.setAttribute("aria-labelledby", `sd-tab-${k}`);
    view = k === "cpu" ? cpuView() : k === "mem" ? memView() : diskView();
    panel.replaceChildren(...view.el);
    panel.scrollTop = 0;
    live = k !== "disk";
    readAt = 0; setStamp();
    if (answers[k]) draw(k, answers[k]);
    load(k, false);
  }

  function draw(k, d) {
    panel.querySelector(".sd-error")?.remove();
    if (!d || d.ok === false) {
      panel.prepend(mk("div", { class: "msg bad sd-error", role: "alert", text: (d && d.error) || "couldn't read the details" }));
      return;
    }
    answers[k] = d;
    readAt = d.read_at || 0;
    view.show(d);
    setStamp();
    panel.classList.remove("sd-wait");
  }

  async function load(k, fresh) {
    const mine = ++seq;
    if (!answers[k] || fresh) {
      panel.classList.add("sd-wait");
      if (!answers[k]) stamp.textContent = k === "disk" ? "reading the disk, up to a minute" : "reading…";
    }
    if (k === "disk") view.busy(true);
    const d = k === "disk" ? await get(`/api/system/disk${fresh ? "?fresh=1" : ""}`)
      : await get(`/api/system/detail?kind=${k}`);
    if (mine !== seq || k !== kind || !dialog.open) return; // closed, or another tab chosen meanwhile
    if (k === "disk") view.busy(false);
    draw(k, d);
    schedule();
  }

  let resizeT = null;
  function onResize() {
    clearTimeout(resizeT);
    resizeT = setTimeout(() => { if (view && view.redraw) view.redraw(); }, 150);
  }

  document.addEventListener("visibilitychange", () => {
    if (!dialog || !dialog.open || kind === "disk") return;
    if (document.hidden) stop(); else load(kind, false);
  });

  function open(k) {
    const d = frame();
    opener = document.activeElement;
    if (!d.open) { d.showModal(); window.addEventListener("resize", onResize); }
    choose(k);
    document.getElementById(`sd-tab-${k}`).focus();
  }

  for (const k of ["cpu", "mem", "disk"]) {
    const b = document.getElementById(`g-${k}`);
    if (b) b.addEventListener("click", () => open(k));
  }
  return { open };
})();
