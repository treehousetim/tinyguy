"use strict";
// System visualizer: an expandable HUD under the header. While open it follows
// /api/system/stream (a snapshot with 5 minutes of history, so charts are full the
// moment it opens, then each 2 s sample as it is taken), or polls /api/system every
// 2 s where the stream fails, and draws everything as inline SVG.

(() => {
  const POLL_MS = 2000;
  const $ = (s, el = document) => el.querySelector(s);
  const panel = $("#sysviz");
  const toggle = $("#sysviz-toggle");
  let timer = null;
  let last = null;

  const NS = "http://www.w3.org/2000/svg";
  const svgEl = (tag, attrs = {}) => {
    const e = document.createElementNS(NS, tag);
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
    return e;
  };

  // ------------------------------------------------------------- formatting
  const bytes = (n, d = 1) => {
    const u = ["B", "KB", "MB", "GB", "TB"]; let i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return `${n.toFixed(i && n < 100 ? d : 0)} ${u[i]}`;
  };
  const rate = (n) => `${bytes(n)}/s`;
  const pct = (n) => `${Math.round(n)}%`;
  // Sensors report Celsius; show Fahrenheit.
  const degF = (c) => `${Math.round((c * 9) / 5 + 32)}°F`;
  const ago = (s) => (s < 60 ? `${s}s ago` : `${Math.floor(s / 60)}m ${s % 60}s ago`);
  const uptime = (s) => {
    const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
    return d ? `${d}d ${h}h ${m}m` : `${h}h ${m}m`;
  };
  // Status by threshold: returns [class, word]; color never stands alone.
  const tempStatus = (c, crit) => {
    const hi = crit || 100;
    if (c >= hi - 5) return ["crit", "critical"];
    if (c >= hi - 20) return ["warn", "warm"];
    return ["good", "normal"];
  };
  const loadStatus = (v) => (v >= 90 ? ["crit", "maxed"] : v >= 70 ? ["warn", "busy"] : ["good", "ok"]);

  // ---------------------------------------------------------------- charts
  // Line/area chart with recessive grid, one y-axis, and a crosshair tooltip.
  function lineChart(host, { series, max, fmt, ts, height = 120 }) {
    host.replaceChildren();
    const W = host.clientWidth || 320, H = height, padL = 44, padR = 8, padT = 8, padB = 16;
    const n = Math.max(...series.map((s) => s.values.length), 2);
    const top = max ?? Math.max(1, ...series.flatMap((s) => s.values.filter((v) => v != null))) * 1.15;
    const x = (i) => padL + (i / (n - 1)) * (W - padL - padR);
    const y = (v) => padT + (1 - Math.min(v, top) / top) * (H - padT - padB);
    const svg = svgEl("svg", { viewBox: `0 0 ${W} ${H}`, width: W, height: H, class: "viz-chart", role: "img" });
    svg.setAttribute("aria-label", series.map((s) => `${s.name}: ${fmt(s.values.at(-1) ?? 0)} latest`).join(", "));
    for (let k = 0; k <= 3; k++) {
      const v = (top * k) / 3, yy = y(v);
      svg.append(svgEl("line", { x1: padL, x2: W - padR, y1: yy, y2: yy, class: k ? "grid" : "base" }));
      const t = svgEl("text", { x: padL - 6, y: yy + 3, class: "tick", "text-anchor": "end" });
      t.textContent = fmt(v); svg.append(t);
    }
    const tl = svgEl("text", { x: padL, y: H - 3, class: "tick" }); tl.textContent = ago(Math.round((n - 1) * 2)); svg.append(tl);
    const tr = svgEl("text", { x: W - padR, y: H - 3, class: "tick", "text-anchor": "end" }); tr.textContent = "now"; svg.append(tr);
    for (const s of series) {
      const pts = s.values.map((v, i) => [x(i + (n - s.values.length)), y(v ?? 0)]);
      if (pts.length < 2) continue;
      const d = pts.map(([a, b], i) => `${i ? "L" : "M"}${a.toFixed(1)},${b.toFixed(1)}`).join("");
      if (s.area) {
        const gid = `g${Math.random().toString(36).slice(2)}`;
        const grad = svgEl("linearGradient", { id: gid, x1: 0, x2: 0, y1: 0, y2: 1 });
        grad.append(svgEl("stop", { offset: "0", "stop-color": s.color, "stop-opacity": ".35" }));
        grad.append(svgEl("stop", { offset: "1", "stop-color": s.color, "stop-opacity": "0" }));
        const defs = svgEl("defs"); defs.append(grad); svg.append(defs);
        svg.append(svgEl("path", { d: `${d}L${pts.at(-1)[0]},${y(0)}L${pts[0][0]},${y(0)}Z`, fill: `url(#${gid})` }));
      }
      svg.append(svgEl("path", { d, fill: "none", stroke: s.color, "stroke-width": 2, "stroke-linejoin": "round", class: "glow" }));
      const [lx, ly] = pts.at(-1);
      svg.append(svgEl("circle", { cx: lx, cy: ly, r: 4, fill: s.color, class: "pulse" }));
    }
    // Hover / touch crosshair with a tooltip listing every series at that time.
    const cross = svgEl("line", { y1: padT, y2: H - padB, class: "cross", visibility: "hidden" });
    const hit = svgEl("rect", { x: padL, y: 0, width: W - padL - padR, height: H, fill: "transparent" });
    svg.append(cross, hit);
    const tip = document.createElement("div"); tip.className = "viz-tip"; tip.hidden = true;
    host.append(svg, tip);
    const show = (clientX) => {
      const r = svg.getBoundingClientRect();
      const px = ((clientX - r.left) / r.width) * W;
      const i = Math.max(0, Math.min(n - 1, Math.round(((px - padL) / (W - padL - padR)) * (n - 1))));
      cross.setAttribute("x1", x(i)); cross.setAttribute("x2", x(i)); cross.setAttribute("visibility", "visible");
      const when = ts && ts[i] ? new Date(ts[i] * 1000).toLocaleTimeString() : "";
      tip.replaceChildren();
      if (when) { const h = document.createElement("b"); h.textContent = when; tip.append(h); }
      for (const s of series) {
        const v = s.values[i - (n - s.values.length)];
        const row = document.createElement("div");
        const sw = document.createElement("i"); sw.style.background = s.color;
        row.append(sw, `${s.name} ${v == null ? "–" : fmt(v)}`);
        tip.append(row);
      }
      tip.hidden = false;
      const left = Math.min(Math.max(x(i) / W * r.width - 60, 0), r.width - 130);
      tip.style.left = `${left}px`;
    };
    const hide = () => { cross.setAttribute("visibility", "hidden"); tip.hidden = true; };
    hit.addEventListener("pointermove", (e) => show(e.clientX));
    hit.addEventListener("pointerdown", (e) => show(e.clientX));
    hit.addEventListener("pointerleave", hide);
  }

  // Ring gauge for a 0-100 value, with the number in the middle. host is a button that
  // opens the ring's details (sysdetail.js): its label carries the value and what it opens.
  function ring(host, value, label, sub, opens, cls = "") {
    host.replaceChildren();
    host.setAttribute("aria-label", `${label} ${pct(value)}${sub ? `, ${sub}` : ""}. Show ${opens}`);
    const R = 38, C = 2 * Math.PI * R;
    const svg = svgEl("svg", { viewBox: "0 0 100 100", class: `viz-ring ${cls}`, "aria-hidden": "true" });
    svg.append(svgEl("circle", { cx: 50, cy: 50, r: R, class: "track" }));
    for (let k = 0; k < 40; k++) { // tick marks around the ring
      const a = (k / 40) * 2 * Math.PI - Math.PI / 2;
      svg.append(svgEl("line", { x1: 50 + 45 * Math.cos(a), y1: 50 + 45 * Math.sin(a), x2: 50 + (k % 5 ? 43 : 41) * Math.cos(a), y2: 50 + (k % 5 ? 43 : 41) * Math.sin(a), class: "tickmark" }));
    }
    svg.append(svgEl("circle", { cx: 50, cy: 50, r: R, class: "arc glow", "stroke-dasharray": `${(C * Math.min(value, 100)) / 100} ${C}`, transform: "rotate(-90 50 50)" }));
    const t = svgEl("text", { x: 50, y: 53, "text-anchor": "middle", class: "ring-value" }); t.textContent = pct(value);
    const l = svgEl("text", { x: 50, y: 67, "text-anchor": "middle", class: "ring-label" }); l.textContent = label;
    svg.append(t, l);
    host.append(svg);
    if (sub) { const s = document.createElement("span"); s.className = "ring-sub"; s.textContent = sub; host.append(s); }
  }

  // Horizontal segmented bar (memory / disk), segments separated by a 2px gap.
  function segBar(host, parts, total) {
    host.replaceChildren();
    const bar = document.createElement("div"); bar.className = "seg";
    for (const p of parts) {
      if (p.value <= 0) continue;
      const s = document.createElement("span");
      s.style.flexGrow = p.value / total; s.style.background = p.color;
      s.title = `${p.name}: ${bytes(p.value)} (${pct((100 * p.value) / total)})`;
      bar.append(s);
    }
    const legend = document.createElement("div"); legend.className = "legend";
    for (const p of parts) {
      const it = document.createElement("span");
      const sw = document.createElement("i"); sw.style.background = p.color;
      it.append(sw, `${p.name} ${bytes(p.value)}`);
      legend.append(it);
    }
    host.append(bar, legend);
  }

  // ---------------------------------------------------------------- render
  const C = { cpu: "#338ced", rx: "#338ced", tx: "#e76624", used: "#338ced", cache: "#1757ac", free: "#2a3442" };

  function tile(id, value, label, status) {
    const t = $(`#${id}`);
    $(".v", t).textContent = value;
    $(".l", t).textContent = label;
    const st = $(".s", t);
    if (status) { st.className = `s ${status[0]}`; st.textContent = status[1]; } else { st.textContent = ""; }
  }

  // A USB drive that isn't the home drive is plugged in (admins: Settings → Machine has what to
  // do with it), or the home drive is missing and the people on it can't reach their home folder (everyone).
  let usbShown = "";
  function usbNotice(d) {
    const box = $("#usb-notice");
    if (!box) return;
    const admin = typeof me !== "undefined" && me && me.role === "admin";
    const hd = d.home_drive || {}, missing = hd.missing || [];
    const fresh = admin ? (d.usb || []).filter((u) => !u.home && !(hd.drive && !hd.mounted)) : [];
    const key = JSON.stringify([admin, hd, fresh]);
    if (key === usbShown) return;
    usbShown = key;
    box.replaceChildren();
    box.classList.toggle("bad", !!(hd.drive && (!hd.mounted || missing.length)));
    const link = () => { const a = document.createElement("a"); a.href = "/settings?tab=machine"; a.textContent = "USB drives"; return a; };
    if (hd.drive && (!hd.mounted || missing.length)) {
      box.append(missing.length
        ? `The home drive isn't in use: ${missing.join(", ")} can't reach the home folder on it until the drive is plugged in and the machine has restarted.`
        : "The home drive isn't plugged in.");
      if (admin) box.append(link());
    } else if (fresh.length) {
      box.append(`USB drive plugged in: ${fresh.map((u) => `${u.model || u.name} (${bytes(u.size)})`).join(", ")}.`, link());
    }
    box.hidden = !box.childNodes.length;
  }

  function render(d) {
    last = d;
    const h = d.history;
    const cpuNow = h.cpu.at(-1) ?? 0;
    const memPct = (100 * d.mem.used) / d.mem.total;
    const cpuTemp = h.temp.at(-1);
    const coretemp = d.temps.find((t) => t.chip === "coretemp");

    tile("t-cpu", pct(cpuNow), `CPU · ${d.cpus} cores`, loadStatus(cpuNow));
    tile("t-mem", bytes(d.mem.used), `RAM used · ${bytes(d.mem.total - d.mem.used)} available`, loadStatus(memPct));
    tile("t-load", d.load[0].toFixed(2), `load · ${d.load[1].toFixed(2)} · ${d.load[2].toFixed(2)}`, loadStatus((100 * d.load[0]) / d.cpus));
    tile("t-temp", cpuTemp == null ? "–" : degF(cpuTemp), "CPU package", cpuTemp == null ? null : tempStatus(cpuTemp, coretemp && coretemp.crit));
    tile("t-net", `↓ ${rate(h.rx.at(-1) ?? 0)}`, `↑ ${rate(h.tx.at(-1) ?? 0)} · network`, null);
    tile("t-up", uptime(d.uptime), `${d.hostname} uptime`, null);

    ring($("#g-cpu"), cpuNow, "CPU", `${d.cpus} cores`, "the busiest processes");
    ring($("#g-mem"), memPct, "MEM USED", `${bytes(d.mem.used)} of ${bytes(d.mem.total)}`, "what uses it");
    ring($("#g-disk"), (100 * d.disk.used) / d.disk.total, "DISK", `${bytes(d.disk.free)} free`, "the largest folders and files");
    usbNotice(d);

    lineChart($("#c-cpu"), { series: [{ name: "CPU", values: h.cpu, color: C.cpu, area: true }], max: 100, fmt: pct, ts: h.t });
    // Per-core bars (current) under the CPU chart.
    const cores = $("#cores"); cores.replaceChildren();
    (h.cores.at(-1) || []).forEach((v, i) => {
      const row = document.createElement("div"); row.className = "core";
      const lab = document.createElement("span"); lab.textContent = `core ${i}`;
      const track = document.createElement("div"); track.className = "track";
      const fill = document.createElement("div"); fill.className = "fill"; fill.style.width = `${Math.min(v, 100)}%`;
      track.append(fill);
      const val = document.createElement("span"); val.className = "num"; val.textContent = pct(v);
      row.append(lab, track, val); cores.append(row);
    });

    lineChart($("#c-net"), { series: [
      { name: "↓ down", values: h.rx, color: C.rx, area: true },
      { name: "↑ up", values: h.tx, color: C.tx },
    ], fmt: rate, ts: h.t });
    const ifs = $("#ifaces"); ifs.replaceChildren();
    for (const [name, v] of Object.entries(d.ifaces)) {
      const label = name === "tailscale0" ? "Tailscale" : name.startsWith("wl") ? "Wi-Fi" : name.startsWith("en") ? "Ethernet" : name;
      const r = document.createElement("div"); r.className = "kv";
      const k = document.createElement("span"); k.textContent = label;
      const val = document.createElement("span"); val.className = "num"; val.textContent = `↓ ${rate(v.rx)}  ↑ ${rate(v.tx)}`;
      r.append(k, val); ifs.append(r);
    }

    segBar($("#b-mem"), [
      { name: "used", value: d.mem.used, color: C.used },
      { name: "cache", value: d.mem.cache, color: C.cache },
      { name: "free", value: Math.max(d.mem.total - d.mem.used - d.mem.cache, 0), color: C.free },
    ], d.mem.total);
    $("#swap").textContent =
      `${bytes(d.mem.used)} used by programs; ${bytes(d.mem.total - d.mem.used)} available ` +
      `(free plus file cache, which Linux releases when a program needs the memory). ` +
      (d.mem.swap_total ? `Swap ${bytes(d.mem.swap_used)} of ${bytes(d.mem.swap_total)}.` : "No swap.");

    // Every mounted disk: how full it is. The ring above is the internal disk alone.
    const disks = $("#disks");
    if (disks) {
      disks.replaceChildren();
      for (const k of d.disks || []) {
        const full = k.total ? (100 * k.used) / k.total : 0;
        const r = document.createElement("div"); r.className = "disk-row";
        const head = document.createElement("div"); head.className = "disk-head";
        const lab = document.createElement("span"); lab.textContent = k.name;
        const val = document.createElement("span"); val.className = "num"; val.textContent = pct(full);
        head.append(lab, val);
        const track = document.createElement("div"); track.className = "track";
        track.setAttribute("role", "img"); track.setAttribute("aria-label", `${k.name}: ${bytes(k.used)} used of ${bytes(k.total)}`);
        const fill = document.createElement("div"); fill.className = `fill ${full >= 90 ? "crit" : full >= 75 ? "warn" : ""}`; fill.style.width = `${Math.min(full, 100)}%`;
        track.append(fill);
        const sub = document.createElement("div"); sub.className = "dim"; sub.textContent = `${bytes(k.used)} used of ${bytes(k.total)} · ${bytes(k.free)} free`;
        r.append(head, track, sub); disks.append(r);
      }
    }

    lineChart($("#c-disk"), { series: [
      { name: "read", values: h.read, color: C.rx, area: true },
      { name: "write", values: h.write, color: C.tx },
    ], fmt: rate, ts: h.t, height: 96 });

    const temps = $("#temps"); temps.replaceChildren();
    const seen = new Set();
    for (const t of d.temps) {
      if (seen.has(t.name)) continue; seen.add(t.name);
      const [cls, word] = tempStatus(t.c, t.crit);
      const r = document.createElement("div"); r.className = "core";
      const lab = document.createElement("span"); lab.textContent = t.name;
      const track = document.createElement("div"); track.className = "track";
      const fill = document.createElement("div"); fill.className = `fill ${cls}`; fill.style.width = `${Math.min(t.c, 100)}%`;
      track.append(fill);
      const val = document.createElement("span"); val.className = "num"; val.textContent = degF(t.c);
      val.title = word;
      r.append(lab, track, val); temps.append(r);
    }

    const table = (host, rows, cols) => {
      host.replaceChildren();
      if (!rows.length) { const p = document.createElement("p"); p.className = "dim"; p.textContent = "nothing to show"; host.append(p); return; }
      const t = document.createElement("table");
      const hr = document.createElement("tr");
      for (const [label, , num] of cols) { const th = document.createElement("th"); th.textContent = label; if (num) th.className = "num"; hr.append(th); }
      t.append(hr);
      for (const r of rows) {
        const tr = document.createElement("tr");
        for (const [, get, num] of cols) { const td = document.createElement("td"); td.textContent = get(r); if (num) td.className = "num"; tr.append(td); }
        t.append(tr);
      }
      host.append(t);
    };
    table($("#procs"), d.procs, [["process", (r) => r.name], ["user", (r) => r.user], ["cpu", (r) => `${r.cpu.toFixed(1)}%`, 1], ["mem", (r) => bytes(r.rss), 1]]);
    table($("#containers"), d.containers, [["container", (r) => r.name], ["cpu", (r) => `${r.cpu.toFixed(1)}%`, 1], ["mem", (r) => bytes(r.mem), 1]]);

    renderInfo(d.info);
    $("#sysviz-stamp").textContent = `live · ${new Date().toLocaleTimeString()}`;
  }

  // ------------------------------------------------------------- host facts
  const when = (ts) => new Date(ts * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
  function renderInfo(f) {
    if (!f) return;
    const o = f.os, m = f.machine, k = f.kernel, c = f.cpu, st = f.storage, n = f.network, sw = f.software, hl = f.health;

    // Health strip: one chip per check, word + color.
    const chips = [
      [sw.upgradable ? "warn" : "good", sw.upgradable ? `${sw.upgradable} updates (${sw.security_updates} security)` : "up to date"],
      [hl.reboot_required ? "warn" : "good", hl.reboot_required ? `reboot needed${hl.newer_kernel ? ` · kernel ${hl.newer_kernel}` : ""}` : "no reboot needed"],
      [hl.failed_units.length ? "crit" : "good", hl.failed_units.length ? `${hl.failed_units.length} failed: ${hl.failed_units.join(", ")}` : "0 failed services"],
      [hl.ntp_synced ? "good" : "warn", hl.ntp_synced ? "clock synced (NTP)" : "clock not synced"],
      [m.secure_boot === "on" ? "good" : "warn", `secure boot ${m.secure_boot}`],
      [k.tainted.length ? "warn" : "good", k.tainted.length ? `kernel tainted: ${k.tainted.join(", ")}` : "kernel untainted",
        k.tainted.length ? "Something was logged by the kernel this boot. Details: sudo journalctl -k -b | grep -B2 -A12 'cut here'" : ""],
    ];
    // "Vulnerable: No microcode" means the CPU vendor never shipped a fix: nothing
    // to do on this machine, so it is shown as a known, accepted item, not an alarm.
    const noFix = (v) => /No microcode/i.test(v.status);
    const bad = c.vulnerabilities.filter((v) => v.state === "bad" && !noFix(v));
    const accepted = c.vulnerabilities.filter((v) => v.state === "bad" && noFix(v));
    if (bad.length) chips.push(["warn", `${bad.length} CPU flaw${bad.length > 1 ? "s" : ""} unmitigated`]);
    else chips.push(["good", "CPU flaws mitigated"]);
    if (accepted.length) chips.push(["info", `${accepted.length} CPU flaw with no vendor fix (accepted)`,
      `${accepted.map((v) => v.name).join(", ")}: Intel never released microcode for this CPU.`]);
    const hs = $("#health"); hs.replaceChildren();
    for (const [cls, text, tip] of chips) {
      const s = document.createElement("span"); s.className = `chip s ${cls}`; s.textContent = text;
      if (tip) s.title = tip;
      hs.append(s);
      // Admins: Install updates' dialog (apt-updates.js), beside the updates chip.
      if (text === chips[0][1] && sw.upgradable && typeof me !== "undefined" && me.role === "admin" && typeof tgUpdates !== "undefined") {
        const b = document.createElement("button");
        b.type = "button"; b.className = "chip chip-btn"; b.textContent = "Install updates…";
        b.addEventListener("click", () => tgUpdates.open());
        hs.append(b);
      }
      // Admins: Reboot now's dialog (reboot.js), beside the "reboot needed" chip.
      if (text.startsWith("reboot needed") && typeof me !== "undefined" && me.role === "admin" && typeof tgReboot !== "undefined") {
        const b = document.createElement("button");
        b.type = "button"; b.className = "chip chip-btn"; b.textContent = "Reboot…";
        b.addEventListener("click", () => tgReboot.open());
        hs.append(b);
      }
    }

    const fmtUp = (s) => uptime(Math.floor(Date.now() / 1000) - s);
    const groups = [
      ["System", [
        ["OS", o.name], ["Release", `${o.version} “${o.codename}”`], ["Hostname", o.hostname],
        ["Booted", when(o.boot_time)], ["Uptime", fmtUp(o.boot_time)], ["Timezone", o.timezone],
        ["Init", `systemd ${sw.systemd}`], ["Logins", `${o.users} session${o.users === 1 ? "" : "s"}`],
        ["Security modules", o.lsm.join(", ")],
      ]],
      ["Machine & firmware", [
        ["Model", `${m.vendor} ${m.product}`], ["Chassis", m.chassis], ["Board", m.board],
        ["BIOS", m.bios], ["Firmware", m.firmware], ["Secure boot", m.secure_boot],
      ]],
      ["Kernel", [
        ["Release", k.release], ["Build", k.build], ["Arch", k.arch],
        ["Preemption", `${k.preempt} · ${k.hz}`], ["Modules loaded", k.modules], ["Lockdown", k.lockdown || "–"],
        ["Tainted", k.tainted.length ? k.tainted.join(", ") : "no"], ["Processes / threads", `${k.processes} / ${k.threads}`],
        ["Open files", Number(k.open_files).toLocaleString()], ["pid_max", Number(k.pid_max).toLocaleString()],
        ["Swappiness", k.swappiness], ["Entropy", `${k.entropy} bits`],
        ["Installed kernels", sw.kernels_installed.join(", ")], ["Command line", k.cmdline],
      ]],
      ["Processor", [
        ["Model", c.model], ["Topology", `${c.sockets} socket · ${c.cores} cores · ${c.threads_per_core} thread/core · ${c.logical} logical`],
        ["Family / model / step", c.family_model_stepping], ["Microcode", c.microcode],
        ["Clock", `${c.mhz_now ?? "?"} MHz current · ${c.mhz_min}–${c.mhz_max} MHz`], ["Scaling", `${c.driver} · ${c.governor} · ${c.epp}`],
        ["Cache", c.caches.join(" · ")], ["Virtualization", c.virtualization || "none"],
        ["Instruction sets", c.isa.join(" ")], ["Address sizes", c.address_sizes], ["BogoMIPS", c.bogomips],
      ]],
      ["Storage", [
        ...st.disks.map((d) => [d.name, `${d.model} · ${d.size} ${d.kind} · ${d.tran} · scheduler ${d.scheduler}`]),
        ...st.mounts.map((mt) => [mt.target, `${mt.fstype} on ${mt.source} · ${bytes(mt.used)} of ${bytes(mt.total)} (${pct((100 * mt.used) / mt.total)}) · ${mt.options}`]),
        ["LVM volumes", st.lvm.join(", ") || "none"], ["Swap", st.swap.join(", ") || "none"],
      ]],
      ["Network", [
        ...(n.wifi.iface ? [["Wi-Fi", `${n.wifi.ssid || "?"} · ${n.wifi.signal_dbm} dBm · quality ${n.wifi.quality}/70${n.wifi.freq ? ` · ${n.wifi.freq}` : ""}${n.wifi.bitrate ? ` · ${n.wifi.bitrate}` : ""}`]] : []),
        ["Gateway", `${n.gateway} via ${n.gateway_dev}`], ["DNS", n.dns.join(", ")],
        ["Tailscale", `${n.tailscale.ips?.join(", ") || "?"} · ${n.tailscale.online ? "online" : "offline"} · relay ${n.tailscale.relay || "–"}`],
        ...n.interfaces.map((i) => [i.name, `${i.state.toLowerCase()} · mtu ${i.mtu}${i.mac ? ` · ${i.mac}` : ""}${i.addrs.length ? ` · ${i.addrs.join(", ")}` : ""}`]),
      ]],
      ["Software", [
        ["Packages", `${sw.packages} installed · ${sw.upgradable} upgradable${sw.upgradable_names.length ? ` (${sw.upgradable_names.join(", ")})` : ""}`],
        ["Claude Code", sw.claude], ["Docker", `${sw.docker} · compose ${sw.compose}`], ["Tailscale", sw.tailscale],
        ["Python", sw.python], ["git", sw.git], ["tmux", sw.tmux], ["ttyd", sw.ttyd],
      ]],
    ];
    const grid = $("#info"); grid.replaceChildren();
    for (const [title, rows] of groups) {
      const sec = document.createElement("section");
      const h4 = document.createElement("h4"); h4.textContent = title; sec.append(h4);
      const dl = document.createElement("dl");
      for (const [key, val] of rows) {
        if (val === "" || val == null) continue;
        const dt = document.createElement("dt"); dt.textContent = key;
        const dd = document.createElement("dd"); dd.textContent = String(val); dd.title = String(val);
        dl.append(dt, dd);
      }
      sec.append(dl); grid.append(sec);
    }

    const vl = $("#vulns"); vl.replaceChildren();
    const order = { bad: 0, mitigated: 1, ok: 2 };
    for (const v of [...c.vulnerabilities].sort((a, b) => order[a.state] - order[b.state] || a.name.localeCompare(b.name))) {
      const row = document.createElement("div"); row.className = `vuln ${v.state}`;
      const name = document.createElement("b"); name.textContent = v.name;
      const word = document.createElement("span"); word.className = `s ${v.state === "bad" ? "crit" : v.state === "ok" ? "good" : "good"}`;
      word.textContent = v.state === "bad" ? (/No microcode/i.test(v.status) ? "no vendor fix" : "vulnerable") : v.state === "ok" ? "not affected" : "mitigated";
      const det = document.createElement("span"); det.className = "det"; det.textContent = v.status;
      row.append(name, word, det); vl.append(row);
    }
    const counts = c.vulnerabilities.reduce((a, v) => ((a[v.state] = (a[v.state] || 0) + 1), a), {});
    $("#vuln-sum").textContent = `${counts.mitigated || 0} mitigated · ${counts.ok || 0} not affected · ${counts.bad || 0} vulnerable`;
    $("#info-age").textContent = "refreshed every 5 min";
  }

  async function poll() {
    try {
      const r = await fetch("/api/system", { cache: "no-store" });
      if (r.ok) render(await r.json());
    } catch { /* keep the last frame */ }
  }

  // A tick is the newest sample of each history series and the latest details: appended
  // to the last frame's history, which keeps `keep` samples, as the server's does.
  function applyTick(prev, t) {
    const { sample, keep, ...rest } = t;
    const history = {};
    for (const [k, v] of Object.entries(prev.history)) history[k] = [...v, sample[k]].slice(-keep);
    return { ...prev, ...rest, history };
  }

  // The stream; after 3 errors in a row without an event (or a refused one) the page
  // polls instead for as long as it stays open.
  let es = null, fails = 0, streamBroken = !window.EventSource;
  function stopStream() { if (es) { es.close(); es = null; } }
  function startStream() {
    stopStream();
    es = new EventSource("/api/system/stream");
    const ok = (f) => (e) => { fails = 0; try { f(JSON.parse(e.data)); } catch { /* keep the last frame */ } };
    es.addEventListener("snapshot", ok((d) => render(d)));
    es.addEventListener("info", ok((d) => { if (last) last = { ...last, info: d }; }));
    es.addEventListener("tick", ok((d) => { if (last) render(applyTick(last, d)); }));
    es.onerror = () => {
      if (es.readyState !== EventSource.CLOSED && ++fails < 3) return;    // EventSource reconnects
      stopStream(); streamBroken = true; follow();
    };
  }

  // Follow the machine while the panel is open and the page is shown.
  function follow() {
    clearInterval(timer); timer = null;
    if (panel.hidden || document.hidden) { stopStream(); return; }
    if (!streamBroken) { if (!es) startStream(); return; }
    poll(); timer = setInterval(() => { if (!document.hidden) poll(); }, POLL_MS);
  }

  function setOpen(on) {
    panel.hidden = !on;
    toggle.setAttribute("aria-expanded", String(on));
    try { localStorage.setItem("tinyguy.sysviz", on ? "1" : "0"); } catch { /* ignore */ }
    follow();
  }
  // The Utilization rings' details (sysdetail.js) take the machine's totals from here.
  window.tgSysviz = { latest: () => last };
  toggle.addEventListener("click", () => setOpen(panel.hidden));
  document.addEventListener("visibilitychange", () => { if (!panel.hidden) follow(); });
  window.addEventListener("resize", () => { if (last && !panel.hidden) render(last); });
  let start = false;
  try { start = localStorage.getItem("tinyguy.sysviz") === "1"; } catch { /* ignore */ }
  if (location.hash === "#system") start = true; // direct link to the open panel
  setOpen(start);
})();
