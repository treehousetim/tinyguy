// Shared by welcome.html and admin.html: tiny DOM and API helpers. No dependencies.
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

// The name at the top right opens a small menu (as on the dashboard).
function profileMenu(who) {
  const btn = el("button", { type: "button", class: "who-btn", "aria-haspopup": "menu", "aria-expanded": "false", text: who.textContent });
  const menu = el("div", { class: "who-menu", role: "menu", hidden: true },
    el("a", { role: "menuitem", href: "/", text: "Dashboard" }),
    el("a", { role: "menuitem", href: "/welcome", text: "My setup" }),
    el("a", { role: "menuitem", href: "/welcome#doppler", text: "Doppler tokens" }));
  who.replaceChildren(btn, menu);
  const set = (on) => { menu.hidden = !on; btn.setAttribute("aria-expanded", String(on)); };
  btn.addEventListener("click", (e) => { e.stopPropagation(); set(menu.hidden); });
  document.addEventListener("click", () => set(false));
}
const whoObserver = new MutationObserver(() => {
  const who = document.getElementById("who");
  if (who && who.textContent && !who.querySelector(".who-btn")) profileMenu(who);
});
document.addEventListener("DOMContentLoaded", () => {
  const who = document.getElementById("who");
  if (who) whoObserver.observe(who, { childList: true, characterData: true, subtree: true });
});
