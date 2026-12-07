"use strict";
// Live help (needs app.js: $, el, api, open, openTerminal, me).
//
// The person being helped:
//   - a quiet notice while an admin watches one of their terminals, or acts as them;
//   - the admin's drawings (fading strokes and dots) over the matching terminal tab;
//   - their own mouse use on a watched terminal is reported, which pauses the admin's
//     typing in help mode (their typing is seen by tmux itself, from any device).
// The admin (Users page → Watch, or /?watch=<account>):
//   - a read-only live view of one of the person's terminals, and three modes:
//     View; Draw (scribble or click: fading marks on their screen); Help (type into it).
// Marks are placed in terminal cells (column, row), so they land on the same text
// whatever the size of either screen.

const FADE_MS = 2600;
const marks = [];          // {frame, kind, pts:[[col,row]], t0, mine}
let overlay = null;

// The tmux session a terminal tab shows (bin/claude-term's names).
function tmuxSessionOf(name) {
  const t = (s) => s.replace(/[.:]/g, "_");
  if (name === "~home") return "home";
  if (name.startsWith("~sh:")) return `shell-${t(name.slice(4))}`;
  if (name.startsWith("~watch:")) return name.split(":").slice(2).join(":");
  if (name.startsWith("~")) return null;
  return `claude-${t(name)}`;
}

// Where a frame's terminal cells are on the page.
function termGeom(frame) {
  try {
    const term = frame.contentWindow && frame.contentWindow.term;
    const scr = frame.contentDocument && frame.contentDocument.querySelector(".xterm-screen");
    if (!term || !scr || frame.hidden) return null;
    const fr = frame.getBoundingClientRect(), sr = scr.getBoundingClientRect();
    return { left: fr.left + sr.left, top: fr.top + sr.top, cw: sr.width / term.cols, ch: sr.height / term.rows };
  } catch { return null; }
}

function ensureOverlay() {
  if (overlay) return overlay;
  overlay = el("canvas", { class: "live-overlay", "aria-hidden": "true" });
  document.body.append(overlay);
  return overlay;
}

function paint() {
  const c = ensureOverlay();
  const dpr = window.devicePixelRatio || 1;
  if (c.width !== innerWidth * dpr || c.height !== innerHeight * dpr) { c.width = innerWidth * dpr; c.height = innerHeight * dpr; }
  const g = c.getContext("2d");
  g.setTransform(dpr, 0, 0, dpr, 0, 0);
  g.clearRect(0, 0, innerWidth, innerHeight);
  const now = performance.now();
  const color = getComputedStyle(document.documentElement).getPropertyValue("--live").trim() || "#e8590c";
  for (let i = marks.length - 1; i >= 0; i--) {
    const m = marks[i], age = now - m.t0;
    if (age > FADE_MS) { marks.splice(i, 1); continue; }
    const geo = termGeom(m.frame);
    if (!geo) continue;
    const px = (p) => [geo.left + p[0] * geo.cw, geo.top + p[1] * geo.ch];
    g.globalAlpha = Math.max(0, 1 - age / FADE_MS);
    g.strokeStyle = g.fillStyle = color;
    g.lineWidth = 3; g.lineCap = "round"; g.lineJoin = "round";
    if (m.kind === "dot") {
      const [x, y] = px(m.pts[0]);
      g.beginPath(); g.arc(x, y, 6, 0, Math.PI * 2); g.fill();
      g.beginPath(); g.arc(x, y, 6 + (age / FADE_MS) * 22, 0, Math.PI * 2); g.lineWidth = 2; g.stroke();
    } else {
      g.beginPath();
      m.pts.forEach((p, k) => { const [x, y] = px(p); if (k) g.lineTo(x, y); else g.moveTo(x, y); });
      g.stroke();
    }
  }
  g.globalAlpha = 1;
  if (marks.length) requestAnimationFrame(paint);
}
function addMark(frame, kind, pts, mine) {
  marks.push({ frame, kind, pts, t0: performance.now(), mine });
  if (marks.length === 1) requestAnimationFrame(paint);
}

// ------------------------------------------------------------------ the person being helped

let presence = { watching: [], acting: [] };
const touched = new Map();   // session -> last report time

function frameForSession(session) {
  for (const [name, t] of open) if (!name.startsWith("~watch:") && tmuxSessionOf(name) === session) return t.frame;
  return null;
}

function showPresence() {
  let pill = $("#live-pill");
  const parts = [];
  for (const a of presence.acting || []) parts.push(`${a} is using your account`);
  for (const w of presence.watching || []) parts.push(w.session === "~page" ? `${w.admin} is viewing your screen`
    : `${w.admin} is ${w.mode === "help" ? "helping in" : "watching"} ${w.session}`);
  if (!parts.length) { if (pill) pill.remove(); return; }
  if (!pill) { pill = el("span", { id: "live-pill", class: "live-pill" }); $("#who").before(pill); }
  pill.textContent = parts.join(" · ");
  pill.title = "An admin is helping you. It's logged.";
  watchActivity();
}

// Report mouse use on watched terminals (throttled), so help mode pauses for it.
function watchActivity() {
  for (const w of presence.watching || []) {
    const frame = frameForSession(w.session);
    if (!frame || frame.dataset.liveHooked) continue;
    try {
      const win = frame.contentWindow;
      const report = () => {
        const last = touched.get(w.session) || 0;
        if (Date.now() - last < 400) return;
        touched.set(w.session, Date.now());
        api("/api/watch/activity", { session: w.session });
      };
      for (const ev of ["mousemove", "mousedown", "wheel", "keydown", "touchstart"]) win.addEventListener(ev, report, { passive: true });
      frame.dataset.liveHooked = "1";
    } catch { /* not loaded yet: next presence update */ }
  }
}

// While the page is hidden it stops asking; back in view, it starts again from where things
// stand now (since=0), so the notice is current.
const whenVisible = () => new Promise((ok) => {
  if (!document.hidden) { ok(); return; }
  const go = () => { if (!document.hidden) { document.removeEventListener("visibilitychange", go); ok(); } };
  document.addEventListener("visibilitychange", go);
});
async function pollLoop() {
  let since = 0;
  for (;;) {
    if (document.hidden) { await whenVisible(); since = 0; }
    const asked = Date.now();
    const r = await api(`/api/watch/poll?since=${since}`);
    if (!r.ok) { await new Promise((res) => setTimeout(res, 5000)); continue; }
    // A later call waits on the server for news (up to 25 s); one that comes back at once with
    // nothing new waits a second here, so a server that answers at once can't be asked in a loop.
    if (since > 0 && !(r.events || []).length && Date.now() - asked < 1000) await new Promise((res) => setTimeout(res, 1000));
    since = Math.max(1, r.seq || 0);
    for (const ev of r.events || []) {
      if (ev.type === "presence") { presence = ev; showPresence(); }
      else if (ev.type === "draw") {
        const frame = frameForSession(ev.session);
        if (frame) addMark(frame, ev.kind, ev.pts, false);
      }
    }
  }
}

// ------------------------------------------------------------------ admin: View as

function viewAsBar(w) {
  const bar = el("div", { class: "viewas-bar" },
    el("span", { text: `Impersonating ${w.login} (${w.user}). Everything here is theirs; you're ${w.actor}.` }));
  const stop = el("button", { type: "button", text: "Stop impersonating" });
  stop.addEventListener("click", async () => { await api("/api/impersonate/stop", {}); location.href = "/admin"; });
  bar.append(stop);
  document.body.prepend(bar);
}

// ------------------------------------------------------------------ admin: Watch

const watches = new Map();   // tab name -> {id, unix, session, mode, frame, queue, paused}

async function watchPanel(unix) {
  const host = $(".projects");
  const panel = el("section", { class: "card watch-panel" });
  host.insertBefore(panel, $("#projects"));
  const load = async () => {
    panel.replaceChildren(el("p", { class: "muted", text: "Looking at their terminals…" }));
    const r = await api(`/api/admin/watch/sessions?unix=${encodeURIComponent(unix)}`);
    panel.replaceChildren();
    if (!r.ok) { panel.append(el("p", { class: "msg bad", text: r.error })); return; }
    const head = el("div", { class: "watch-head" }, el("h2", { text: `Watch ${r.login}` }));
    const again = el("button", { type: "button", class: "rc-switch", text: "Refresh" });
    again.addEventListener("click", load);
    head.append(again, el("a", { class: "rc-switch button", href: "/", text: "Done" }));
    panel.append(head, el("p", { class: "muted", text: "What they see on this dashboard, and their open terminals (most recently used first). They see a small notice while you watch." }));
    const scr = el("button", { type: "button", class: "watch-session" }, el("b", { text: "Their screen" }),
      el("span", { class: "muted", text: " · the dashboard or setup page they have open, live" }));
    scr.addEventListener("click", () => openMirror(panel, r.account, r.login));
    panel.append(scr);
    if (!r.sessions.length) panel.append(el("p", { class: "muted", text: "No terminals are open." }));
    for (const s of r.sessions) {
      const label = s.name === "home" ? "My terminal" : s.name.startsWith("claude-") ? `Agents · ${s.name.slice(7)}` : s.name.startsWith("shell-") ? `Terminal · ${s.name.slice(6)}` : s.name;
      const b = el("button", { type: "button", class: "watch-session" },
        el("b", { text: label }), el("span", { class: "muted", text: s.attached ? " · open" : " · not open" }));
      b.addEventListener("click", () => openWatch(r.account, r.login, s.name, label));
      panel.append(b);
    }
  };
  load();
}

// Their screen: a live copy of the page they have open (their DOM, scripts removed and
// secret fields masked by their page), at their window's proportions, with their pointer.
async function openMirror(panel, unix, login) {
  if (panel.querySelector(".mirror")) return;
  const r = await api("/api/admin/watch/start", { unix, session: "~page" });
  if (!r.ok) { const e = $("#error"); e.hidden = false; e.textContent = r.error; return; }
  const id = r.id;
  const status = el("span", { class: "muted", text: "Waiting for their page… (they need the dashboard or setup page open)" });
  const stop = el("button", { type: "button", class: "rc-switch", text: "Stop" });
  const frame = el("iframe", { class: "mirror-frame", sandbox: "allow-same-origin", title: `${login}'s screen` });
  const dot = el("div", { class: "mirror-dot", hidden: "" });
  const stage = el("div", { class: "mirror-stage" }, frame, dot);
  const box = el("div", { class: "mirror" }, el("div", { class: "watch-head" }, el("h3", { text: `${login.split("@")[0]}'s screen` }), status, stop), stage);
  panel.append(box);
  let since = 0, htmlSeq = 0, live = true, last = null;
  const beat = setInterval(() => api("/api/admin/watch/beat", { id }).then((x) => {
    if (x && x.ok === false) end("This watch has ended.");
  }), 15000);
  function end(text) {
    if (!live) return;
    live = false; clearInterval(beat);
    api("/api/admin/watch/stop", { id });
    status.textContent = text || "Stopped.";
    stop.remove();
  }
  stop.addEventListener("click", () => { end(); box.remove(); });
  function place(m) {
    const vw = m.vw || 1200, vh = m.vh || 800;
    const scale = Math.min(1, stage.clientWidth / vw);
    frame.style.width = `${vw}px`; frame.style.height = `${vh}px`;
    frame.style.transform = `scale(${scale})`;
    stage.style.height = `${Math.round(vh * scale)}px`;
    try { frame.contentWindow.scrollTo(...(m.scroll || [0, 0])); } catch { /* not loaded yet */ }
    if (m.pointer) {
      dot.hidden = false;
      dot.style.left = `${m.pointer[0] * scale}px`; dot.style.top = `${m.pointer[1] * scale}px`;
    }
    status.textContent = `${m.title || m.path} · ${m.path}`;
  }
  // The snapshot is the other person's page as their browser had it: it may load the
  // dashboard's stylesheet, inline styles and embedded images, and nothing else (no request
  // to any other address on this dashboard, which would run as the viewing admin).
  const mirrorDoc = (html) => {
    const csp = `default-src 'none'; style-src ${location.origin}/style.css 'unsafe-inline'; img-src data:; font-src data:`;
    const meta = `<meta http-equiv="Content-Security-Policy" content="${csp}">`;
    return /^<!doctype html>/i.test(html) ? html.replace(/^<!doctype html>/i, (d) => d + meta) : meta + html;
  };
  frame.addEventListener("load", () => { if (last) place(last); });
  while (live && document.body.contains(box)) {
    const x = await fetch(`/api/admin/watch/page?id=${id}&since=${since}&html=${htmlSeq}`, { cache: "no-store" })
      .then((res) => res.json()).catch(() => null);
    if (!x) { await new Promise((ok) => setTimeout(ok, 2000)); continue; }
    if (x.ok === false) { end(x.error); break; }
    if (x.waiting) continue;
    since = x.seq;
    if (typeof x.html === "string") { htmlSeq = x.html_seq; frame.srcdoc = mirrorDoc(x.html); }
    last = x;
    place(x);
  }
  end();
}

async function openWatch(unix, login, session, label) {
  const name = `~watch:${unix}:${session}`;
  if (open.has(name)) return openTerminal(name, `${login.split("@")[0]} · ${label}`);
  const r = await api("/api/admin/watch/start", { unix, session });
  if (!r.ok) { const e = $("#error"); e.hidden = false; e.textContent = r.error; return; }
  openTerminal(name, `${login.split("@")[0]} · ${label}`);
  const w = { id: r.id, unix, session, mode: "view", frame: open.get(name).frame, queue: "", pausedUntil: 0 };
  watches.set(name, w);
  w.beat = setInterval(() => api("/api/admin/watch/beat", { id: w.id, mode: w.mode }).then((x) => {
    if (x && x.ok === false) { clearInterval(w.beat); setStatus(w, "This watch has ended."); }
  }), 15000);
  hookHelp(w);
  showWatchBar();
}

function setStatus(w, text) { if (w.statusEl) w.statusEl.textContent = text; }

// Help mode: what the admin types in the (read-only) view goes to the person's session,
// unless they've used it in the last 2 seconds.
function hookHelp(w) {
  const tryHook = () => {
    const term = w.frame.contentWindow && w.frame.contentWindow.term;
    if (!term || typeof term.onData !== "function") return setTimeout(tryHook, 400);
    term.onData((d) => {
      if (w.mode !== "help") return;
      if (Date.now() < w.pausedUntil) { setStatus(w, "Paused: they're using it"); return; }
      w.queue += d;
      if (!w.flush) w.flush = setTimeout(() => sendKeys(w), 40);
    });
  };
  tryHook();
}
async function sendKeys(w) {
  const data = w.queue; w.queue = ""; w.flush = null;
  if (!data) return;
  const r = await api("/api/admin/watch/keys", { id: w.id, data });
  if (r.ok && r.paused) { w.pausedUntil = Date.now() + 2000; setStatus(w, "Paused: they're using it"); }
  else if (r.ok) setStatus(w, "Help: your keys go to their terminal");
  else setStatus(w, r.error || "Couldn't send that");
}

// Draw mode: a layer over the view catches the pointer; strokes and clicks become
// fading marks on both screens.
function drawLayer(w) {
  if (w.layer) return w.layer;
  const layer = el("div", { class: "draw-layer", hidden: "" });
  $("#frames").append(layer);
  let stroke = null, sent = 0, moved = false;
  const cell = (e) => {
    const geo = termGeom(w.frame);
    return geo ? [(e.clientX - geo.left) / geo.cw, (e.clientY - geo.top) / geo.ch] : null;
  };
  const send = (kind, pts) => api("/api/admin/watch/draw", { id: w.id, kind, pts });
  layer.addEventListener("pointerdown", (e) => {
    const p = cell(e); if (!p) return;
    layer.setPointerCapture(e.pointerId);
    stroke = [p]; sent = 0; moved = false;
  });
  layer.addEventListener("pointermove", (e) => {
    if (!stroke) return;
    const p = cell(e); if (!p) return;
    stroke.push(p); moved = true;
    if (stroke.length - sent >= 6) {             // send as it's drawn, in short pieces
      const piece = stroke.slice(Math.max(0, sent - 1));
      addMark(w.frame, "stroke", piece, true); send("stroke", piece); sent = stroke.length;
    }
  });
  layer.addEventListener("pointerup", () => {
    if (!stroke) return;
    if (!moved) { addMark(w.frame, "dot", [stroke[0]], true); send("dot", [stroke[0]]); }
    else if (stroke.length > sent) { const piece = stroke.slice(Math.max(0, sent - 1)); addMark(w.frame, "stroke", piece, true); send("stroke", piece); }
    stroke = null;
  });
  w.layer = layer;
  return layer;
}

// Redrawn only when the watch on screen or its mode changed (it is checked every second), so
// its buttons keep their focus.
let watchBarShown = "";
function showWatchBar() {
  let bar = $("#watch-bar");
  const name = [...open.keys()].find((n) => !open.get(n).frame.hidden);
  const w = name && watches.get(name);
  for (const x of watches.values()) if (x.layer) x.layer.hidden = !(x === w && x.mode === "draw");
  if (!w) { if (bar) bar.hidden = true; watchBarShown = ""; return; }
  if (!bar) { bar = el("div", { id: "watch-bar", class: "watch-bar", role: "toolbar", "aria-label": "Watching" }); $("#frames").append(bar); }
  bar.hidden = false;
  if (watchBarShown === `${w.id}:${w.mode}` && bar.childElementCount) return;
  watchBarShown = `${w.id}:${w.mode}`;
  bar.replaceChildren();
  for (const [mode, text, tip] of [["view", "View", "Just watch"], ["draw", "Draw", "Scribble or click: fading marks on their screen"],
    ["help", "Help", "Type into their terminal (pauses while they use it)"]]) {
    const b = el("button", { type: "button", class: `rc-switch${w.mode === mode ? " on" : ""}`, text, title: tip });
    b.addEventListener("click", () => {
      w.mode = mode;
      api("/api/admin/watch/beat", { id: w.id, mode });
      if (mode === "draw") drawLayer(w);
      if (mode === "help") { setTimeout(() => w.frame.focus(), 0); setStatus(w, "Help: your keys go to their terminal"); }
      else setStatus(w, mode === "draw" ? "Draw: they see your marks fade" : "Watching (read-only)");
      showWatchBar();
    });
    bar.append(b);
  }
  w.statusEl = el("span", { class: "watch-status", text: w.mode === "help" ? "Help: your keys go to their terminal" : w.mode === "draw" ? "Draw: they see your marks fade" : "Watching (read-only)" });
  bar.append(w.statusEl);
}

// Closing a watch tab ends the watch (they're told).
function endWatch(name) {
  const w = watches.get(name);
  if (!w) return;
  clearInterval(w.beat);
  if (w.layer) w.layer.remove();
  api("/api/admin/watch/stop", { id: w.id });
  watches.delete(name);
  showWatchBar();
}

// ------------------------------------------------------------------ start

function liveStart(w) {
  if (w.actor) { viewAsBar(w); return; }               // acting as someone: no notices for us
  pollLoop();
  const want = new URLSearchParams(location.search).get("watch");
  if (want && w.role === "admin") watchPanel(want);
  setInterval(() => { if (!document.hidden) showWatchBar(); }, 1000);   // follows tab switches
}
