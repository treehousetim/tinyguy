// Shared by welcome.html, admin.html and system.html: tiny DOM and API helpers. No dependencies.
"use strict";
const $ = (sel, root = document) => root.querySelector(sel);
function el(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "text") n.textContent = v;
    else if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else if (v !== false && v != null) n.setAttribute(k, v === true ? "" : v);
  }
  n.append(...kids.filter((k) => k != null));
  return n;
}
async function api(path, body) {
  const opts = body === undefined ? { cache: "no-store" }
    : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) };
  let r;
  try { r = await fetch(path, opts); } catch (e) { return { ok: false, error: `couldn't reach the server (${e.message})` }; }
  let data = {};
  try { data = await r.json(); } catch { data = { ok: false, error: `the server answered ${r.status}` }; }
  if (!r.ok && data.ok === undefined) data.ok = false;
  return data;
}
function busy(button, on, label) {
  if (on) { button.dataset.label = button.textContent; button.textContent = label || "Working…"; button.disabled = true; }
  else { button.textContent = button.dataset.label || button.textContent; button.disabled = false; }
}
function say(node, text, kind = "") { node.textContent = text; node.className = `msg ${kind}`; node.hidden = !text; }
// Program output without terminal colour codes (ESC[32m and the like), as lib/tinyguy/upgrade.py's strip_ansi.
const ANSI_RE = /\x1b\[[0-?]*[ -\/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()*+][0-9A-Za-z]|\x1b[@-Z\\-_]/g;
function stripAnsi(text) { return String(text || "").replace(ANSI_RE, ""); }

// The page puts the login in #who; it becomes the profile button (profile.js), with the
// details from /api/whoami. Without profile.js the login stays as plain text.
let whoamiOnce = null;
async function attachProfile(who) {
  if (typeof tgProfile !== "function" || who.dataset.profilePending) return;
  who.dataset.profilePending = "1";
  const login = who.textContent;
  whoamiOnce = whoamiOnce || fetch("/api/whoami", { cache: "no-store" }).then((r) => (r.ok ? r.json() : {})).catch(() => ({}));
  const w = { ...(await whoamiOnce) };
  if (!w.login) w.login = login;
  delete who.dataset.profilePending;
  if (!who.querySelector(".avatar-btn")) tgProfile(who, w);
}
const whoObserver = new MutationObserver(() => {
  const who = document.getElementById("who");
  if (who && who.textContent && !who.querySelector(".avatar-btn")) attachProfile(who);
});
document.addEventListener("DOMContentLoaded", () => {
  const who = document.getElementById("who");
  if (who) whoObserver.observe(who, { childList: true, characterData: true, subtree: true });
});
