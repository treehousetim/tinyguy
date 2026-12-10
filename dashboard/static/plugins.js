// Plugins' panels on the dashboard: each is a page of a turned-on plugin, shown in an iframe
// with sandbox="allow-scripts" (no allow-same-origin: the page gets an opaque origin, so it
// can't read this page, its cookies or the dashboard's API). The server sends the page with
// its own CSP (PANEL_CSP in dashboard/server.py: no network, its own scripts only, and the
// `sandbox` directive, so it is sandboxed even when opened on its own).
//
// The page talks to the dashboard only with postMessage, in a fixed set of messages, tg.v1:
//   {tg: "tg.v1", id, type: "call", request: {action, ...}}  -> its plugin's handler, run as the
//                                                              person (POST /api/plugins/call)
//   {tg: "tg.v1", id, type: "context"}                       -> login, role, session, copy, view, agents,
//                                                              theme, plugin
//   {tg: "tg.v1", id, type: "openAgent", agent}              -> show that agent's tab
//   {tg: "tg.v1", id, type: "notify", text}                  -> a short note under the panel
//   {tg: "tg.v1", id, type: "resize", height}                -> the frame's height (card panels)
//   {tg: "tg.v1", id, type: "fullscreen", state?}            -> the same panel over the whole page, its
//                                                              page loaded with #<state> (tgOpenFull)
// Each is answered {tg: "tg.v1", id, type: "reply", ok, value | error}. The dashboard also
// sends {tg: "tg.v1", type: "event", name: "context", value} when the context changes.
// A message counts only when it comes from the panel's own frame (event.source), with the
// opaque origin ("null"), in one of these shapes; anything else is ignored. A panel that
// navigates its frame away from its page is closed. Calls are limited to a burst of 10 and 2
// a second after that, 4 waiting at once; notes to one every 5 seconds, each shown as the
// plugin's ("<plugin name>: <text>").
"use strict";

const TG_PROTOCOL = "tg.v1";
const TG_TYPES = ["call", "context", "openAgent", "notify", "resize", "fullscreen"];
const TG_MAX_STATE = 200;                // characters of a fullscreen message's state
const TG_MAX_MESSAGE = 16384;            // characters of a message, as JSON
const TG_MAX_INFLIGHT = 4;               // calls a panel may have waiting at once
const TG_CALL_BURST = 10, TG_CALL_RATE = 2;   // calls: a burst of 10, then 2 a second
const TG_NOTIFY_GAP = 5000;              // ms between two notes of a panel

// A token bucket: take() is true while the panel is within its rate. <now> for tests.
function tgBucket(burst, rate, now = () => Date.now()) {
  let tokens = burst, at = now();
  return { take() {
    const t = now();
    tokens = Math.min(burst, tokens + ((t - at) / 1000) * rate);
    at = t;
    if (tokens < 1) return false;
    tokens -= 1;
    return true;
  } };
}

// A panel's message, checked: {type, id, ...} with only the fields its type takes, or null.
function tgPanelMessage(data) {
  if (!data || typeof data !== "object" || Array.isArray(data)) return null;
  if (data.tg !== TG_PROTOCOL || !TG_TYPES.includes(data.type)) return null;
  if (!Number.isInteger(data.id) || data.id < 1 || data.id > 2147483647) return null;
  let size;
  try { size = JSON.stringify(data).length; } catch { return null; }
  if (size > TG_MAX_MESSAGE) return null;
  const { type, id } = data;
  if (type === "call") {
    const r = data.request;
    if (!r || typeof r !== "object" || Array.isArray(r)) return null;
    if (typeof r.action !== "string" || !/^[a-z][a-z0-9_-]{0,40}$/.test(r.action)) return null;
    return { type, id, request: r };
  }
  if (type === "context") return { type, id };
  if (type === "openAgent") {
    return typeof data.agent === "string" && /^[a-z]{1,20}$/.test(data.agent) ? { type, id, agent: data.agent } : null;
  }
  if (type === "fullscreen") {
    const st = data.state === undefined || data.state === null ? "" : data.state;
    if (typeof st !== "string" || st.length > TG_MAX_STATE || /[\u0000-\u001f\u007f]/.test(st)) return null;
    return { type, id, state: st };
  }
  if (type === "notify") {
    const text = typeof data.text === "string" ? data.text.replace(/[\u0000-\u001f\u007f]/g, " ").trim() : "";
    return text && text.length <= 200 ? { type, id, text } : null;
  }
  const h = data.height;                 // resize
  return typeof h === "number" && Number.isFinite(h) ? { type, id, height: Math.round(Math.min(2000, Math.max(40, h))) } : null;
}

// Is this message event from <frame>'s page, as a sandboxed panel sends it?
function tgFromPanel(event, frame) {
  return !!frame && event.source === frame.contentWindow && event.origin === "null";
}

function tgTheme() {
  return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
}

const tgHosts = new Set();

// Show <panel> ({plugin, name, version, label, src, index}) in <box>. <opts>:
//   session: the copy's or group's name the panel is about ("" for none)
//   copy: the copy's name ("" for none: a group, or a Settings tab)
//   view: "card" | "agent-terminal" | "system-tab" | "full" (the context's view)
//   state: the place to open the page at (its address gets #<state>; "" for none)
//   context(): the rest of the context ({login, role, agents, session: {name, label}, location})
//   openAgent(id) -> true when it opened; notify(text); resize(height); gone(why)
//   fullscreen(state): open the panel full screen (no fullscreen: the panel's message is refused)
// Returns {frame, refresh() (sends the context again), close()}.
function tgMountPanel(box, panel, opts) {
  const frame = document.createElement("iframe");
  frame.setAttribute("sandbox", "allow-scripts");
  // The clipboard's writeText for the panel's Copy (a permission, not access to anything else).
  frame.setAttribute("allow", "clipboard-write");
  frame.setAttribute("referrerpolicy", "no-referrer");
  frame.setAttribute("title", `${panel.label} (the ${panel.name} plugin)`);
  frame.className = "plugin-frame";
  frame.src = panel.src + tgStateHash(opts.state);
  let loads = 0, inflight = 0, closed = false, lastNote = -Infinity;
  const calls = tgBucket(TG_CALL_BURST, TG_CALL_RATE, opts.now);
  const now = opts.now || (() => Date.now());
  const context = () => {
    const c = opts.context();
    return { ...c, copy: opts.copy || null, view: opts.view || c.location || "card", theme: tgTheme(),
      plugin: { id: panel.plugin, version: panel.version } };
  };
  const post = (msg) => { if (!closed && frame.contentWindow) frame.contentWindow.postMessage({ tg: TG_PROTOCOL, ...msg }, "*"); };
  const reply = (id, ok, v) => post(ok ? { id, type: "reply", ok: true, value: v } : { id, type: "reply", ok: false, error: String(v) });

  async function call(id, request) {
    if (inflight >= TG_MAX_INFLIGHT) { reply(id, false, "too many calls at once"); return; }
    if (!calls.take()) { reply(id, false, "too many calls; slow down"); return; }
    inflight++;
    try {
      const r = await fetch("/api/plugins/call", { method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ plugin: panel.plugin, name: opts.session || "", request }) });
      const body = await r.json().catch(() => ({ ok: false, error: "no answer" }));
      if (body.ok) reply(id, true, body.answer); else reply(id, false, body.error || "the call failed");
    } catch { reply(id, false, "the dashboard didn't answer"); } finally { inflight--; }
  }

  const host = {
    frame,
    receive(event) {
      const m = tgPanelMessage(event.data);
      if (!m || closed) return;
      if (m.type === "call") call(m.id, m.request);
      else if (m.type === "context") reply(m.id, true, context());
      else if (m.type === "openAgent") {
        const ok = !!(opts.openAgent && opts.openAgent(m.agent));
        reply(m.id, ok, ok ? null : "that agent isn't turned on here");
      }
      else if (m.type === "notify") {
        if (now() - lastNote < TG_NOTIFY_GAP) { reply(m.id, false, "one note every 5 seconds"); return; }
        lastNote = now();
        if (opts.notify) opts.notify(`${panel.name}: ${m.text}`, panel);
        reply(m.id, true, null);
      }
      else if (m.type === "fullscreen") {
        if (!opts.fullscreen) { reply(m.id, false, "this panel is already full screen"); return; }
        opts.fullscreen(m.state);
        reply(m.id, true, null);
      }
      else { if (opts.resize) opts.resize(m.height); reply(m.id, true, null); }
    },
    refresh() { post({ type: "event", name: "context", value: context() }); },
    close() { closed = true; tgHosts.delete(host); frame.remove(); },
  };
  frame.addEventListener("load", () => {
    loads += 1;
    if (loads > 1) { host.close(); if (opts.gone) opts.gone("the panel left its page, so it was closed"); }
  });
  tgHosts.add(host);
  box.append(frame);
  return host;
}

window.addEventListener("message", (event) => {
  for (const host of tgHosts) if (tgFromPanel(event, host.frame)) { host.receive(event); return; }
});
if (window.matchMedia) {
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener?.("change", () => { for (const h of tgHosts) h.refresh(); });
}

// The turned-on plugins' panels (GET /api/plugins/panels), [] when it can't be read.
async function tgLoadPanels() {
  try {
    const r = await (await fetch("/api/plugins/panels", { cache: "no-store" })).json();
    return r.ok && Array.isArray(r.panels) ? r.panels : [];
  } catch { return []; }
}

// A panel's badge: its handler's answer to the panel's badge action ({count}), or null.
async function tgPanelBadge(panel, session) {
  if (!panel.badge) return null;
  try {
    const r = await (await fetch("/api/plugins/call", { method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ plugin: panel.plugin, name: session, request: { action: panel.badge } }) })).json();
    const n = r.ok && r.answer ? r.answer.count : null;
    return Number.isInteger(n) && n >= 0 ? Math.min(n, 999) : null;
  } catch { return null; }
}

// "#<state>" for a panel's address ("" for none): the characters a fragment can't hold escaped
// (a page reads it with decodeURIComponent(location.hash.slice(1))).
function tgStateHash(state) {
  return state ? `#${encodeURI(state).replace(/#/g, "%23")}` : "";
}

// The address of a panel on a page of its own: /plugins/view/<id>?copy=&panel=<index>#<state>.
function tgViewUrl(panel, copy, state) {
  const q = new URLSearchParams({ copy: copy || "", panel: String(panel.index || 0) });
  return `/plugins/view/${encodeURIComponent(panel.plugin)}?${q}${tgStateHash(state)}`;
}

// A panel full screen, in this tab over the whole page (a fullscreen message): <opts> as
// tgMountPanel's (session, copy, context, openAgent), with <label> (what it is about: the copy's
// or group's name) and <state>. Esc, the ✕ and, on a phone, the back gesture close it. Returns
// {close()}.
function tgOpenFull(panel, label, state, opts) {
  const mk = (tag, attrs = {}, text = "") => {
    const e = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
    if (text) e.textContent = text;
    return e;
  };
  const opener = document.activeElement;
  const title = label ? `${panel.label} · ${label}` : panel.label;
  const dlg = mk("div", { class: "plugin-full", role: "dialog", "aria-modal": "true", "aria-label": title });
  const close = mk("button", { type: "button", class: "icon-btn", "aria-label": `Close ${panel.label}` }, "✕");
  const tab = mk("a", { href: tgViewUrl(panel, opts.copy, state), target: "_blank", rel: "noopener",
    class: "plugin-full-tab" }, "Open in a new tab");
  const head = mk("header");
  const tools = mk("div", { class: "plugin-full-tools" });
  tools.append(tab, close);
  head.append(mk("h2", {}, title), tools);
  const body = mk("div", { class: "plugin-full-body" });
  const note = mk("div", { class: "msg plugin-note", "aria-live": "polite" });
  note.hidden = true;
  dlg.append(head, body, note);
  let host = null, done = false, pushed = false;
  const say = (text, kind = "") => { note.textContent = text; note.className = `msg plugin-note ${kind}`; note.hidden = !text; };
  function finish(fromHistory) {
    if (done) return;
    done = true;
    if (host) host.close();
    dlg.remove();
    window.removeEventListener("keydown", esc, true);
    window.removeEventListener("popstate", pop);
    if (pushed && !fromHistory && history.state && history.state.tgPanelFull) history.back();
    if (opener && opener.focus) opener.focus();
  }
  // Esc closes only this (captured before the card dialog under it sees it).
  const esc = (e) => { if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); finish(false); } };
  const pop = () => { if (pushed) finish(true); };
  close.addEventListener("click", () => finish(false));
  window.addEventListener("keydown", esc, true);
  document.body.append(dlg);
  // A history entry, so the back gesture or button closes it as it does the full-screen terminal.
  history.pushState({ tgPanelFull: true }, "");
  pushed = true;
  window.addEventListener("popstate", pop);
  host = tgMountPanel(body, panel, { ...opts, view: "full", state, fullscreen: null, resize: null,
    openAgent: opts.openAgent ? (id) => { const ok = opts.openAgent(id); if (ok) finish(false); return ok; } : null,
    notify: (text) => say(text), gone: (why) => say(why, "bad") });
  close.focus();
  return { close: () => finish(false) };
}
