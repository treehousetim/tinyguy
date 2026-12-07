// The header's menus, shared by the dashboard, the welcome page and the admin pages:
// tgDropMenu (a button that opens a role="menu" list) and tgProfile (the round profile
// button with who you are, My setup, Doppler tokens, and the admin pages for admins).
// No dependencies: it builds its own elements.
"use strict";

function tgMake(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "text") n.textContent = v;
    else if (v !== false && v != null) n.setAttribute(k, v === true ? "" : v);
  }
  for (const k of kids) if (k != null) n.append(k);
  return n;
}

const tgMenus = [];      // every menu's set(): opening one closes the others

// <button> opens <menu> (role="menu", its items role="menuitem"). Closes on a click
// outside, on Escape (focus goes back to the button) and after an item is chosen. Arrow
// keys, Home and End move between the items. Returns set(open).
function tgDropMenu(button, menu) {
  button.setAttribute("aria-haspopup", "menu");
  button.setAttribute("aria-expanded", "false");
  menu.setAttribute("role", "menu");
  menu.hidden = true;
  const items = () => [...menu.querySelectorAll('[role="menuitem"]')];
  const set = (on, focusFirst) => {
    if (on) for (const other of tgMenus) if (other !== set) other(false);
    menu.hidden = !on;
    button.setAttribute("aria-expanded", String(on));
    if (on && focusFirst) items()[0]?.focus();
  };
  button.addEventListener("click", (e) => { e.stopPropagation(); set(menu.hidden, e.detail === 0); });
  button.addEventListener("keydown", (e) => {
    if (e.key === "ArrowDown") { e.preventDefault(); set(true, true); }
  });
  menu.addEventListener("click", (e) => {
    e.stopPropagation();
    if (e.target.closest('[role="menuitem"]')) set(false);
  });
  menu.addEventListener("keydown", (e) => {
    const list = items();
    const i = list.indexOf(document.activeElement);
    let next = null;
    if (e.key === "ArrowDown") next = list[(i + 1) % list.length];
    else if (e.key === "ArrowUp") next = list[(i - 1 + list.length) % list.length];
    else if (e.key === "Home") next = list[0];
    else if (e.key === "End") next = list[list.length - 1];
    else if (e.key === "Tab") set(false);
    if (next) { e.preventDefault(); next.focus(); }
  });
  document.addEventListener("click", () => set(false));
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !menu.hidden) { set(false); button.focus(); }
  });
  tgMenus.push(set);
  return set;
}

// The profile button in <who>: a round initial (from the name, else the login) with the
// login as its tooltip. <w> is /api/whoami's answer (login, name, user, device, role, actor).
function tgProfile(who, w) {
  const login = w.login || "";
  const initial = ((w.name || login).trim()[0] || "?").toUpperCase();
  const btn = tgMake("button", { type: "button", class: "avatar-btn", title: login, "aria-label": `Profile: ${login}` },
    tgMake("span", { "aria-hidden": "true", text: initial }));
  const menu = tgMake("div", { class: "who-menu profile-menu" });
  const card = tgMake("div", { class: "who-card", role: "none" });
  if (w.name) card.append(tgMake("div", { class: "who-name", text: w.name }));
  card.append(tgMake("div", { class: "who-login", text: login }));
  const facts = tgMake("dl", { class: "who-facts" });
  const fact = (k, v) => { if (v) facts.append(tgMake("dt", { text: k }), tgMake("dd", { text: v })); };
  fact("Account", w.user);
  fact("Device", w.device);
  fact("Role", w.role);
  if (facts.childElementCount) card.append(facts);
  if (w.actor) card.append(tgMake("div", { class: "who-actor", text: `You are ${w.actor}, impersonating this person.` }));
  const item = (href, text) => tgMake("a", { role: "menuitem", href, text });
  menu.append(card, tgMake("div", { class: "menu-sep", role: "separator" }));
  if (location.pathname !== "/") menu.append(item("/", "Dashboard"));
  menu.append(item("/welcome", "My setup"), item("/welcome#doppler", "Doppler tokens"));
  if (w.role === "admin" && !w.actor) {
    menu.append(tgMake("div", { class: "menu-sep", role: "separator" }),
      tgMake("div", { class: "menu-group", role: "group", "aria-label": "Admin" },
        tgMake("div", { class: "menu-label", role: "none", text: "Admin" }),
        item("/admin", "Manage users…"), item("/admin/system", "System settings…")));
  }
  who.replaceChildren(btn, menu);
  tgDropMenu(btn, menu);
}
