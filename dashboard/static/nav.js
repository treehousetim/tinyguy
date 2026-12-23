// Navigation on every page: the ☰ button (#nav-btn, in the page's header) opens a drawer
// from the left with the pages each person can use, listed once in NAV below. Also the
// header's menus: tgDropMenu (a button that opens a role="menu" list, used by the profile
// button and the dashboard's terminal menu) and tgProfile (the round profile button).
// No dependencies: it builds its own elements. Who is asking comes from /api/whoami.
"use strict";

// ------------------------------------------------------------------ the stylesheet
// A page loaded while the dashboard restarts (an upgrade, installing agents) can get its HTML
// but not style.css, and then shows unstyled (huge icons) until it is reloaded. Each page
// checks that its stylesheet applied (style.css sets --accent) and, when it didn't, loads it
// again: after 1, 2, 4, 8 and 16 s, then every 30 s while the page is open.
function tgStylesheetOk() {
  return getComputedStyle(document.documentElement).getPropertyValue("--accent").trim() !== "";
}
(() => {
  let tries = 0;
  function check() {
    if (tgStylesheetOk()) return;
    const old = document.querySelector('link[rel="stylesheet"][href*="style.css"]');
    const link = document.createElement("link");
    link.rel = "stylesheet";
    link.href = `/style.css?r=${Date.now()}`;
    link.addEventListener("load", () => { if (old && old !== link) old.remove(); });
    document.head.append(link);
    tries += 1;
    setTimeout(check, Math.min(1000 * 2 ** tries, 30000));
  }
  if (document.readyState === "complete") setTimeout(check, 300);
  else window.addEventListener("load", () => setTimeout(check, 300));
})();

// ------------------------------------------------------------------ release notes
// Markdown from a GitHub release, as page elements: headings (#), paragraphs, lists (- or 1.),
// **bold**, `code`, and [links](https://...). Built with createElement and text nodes only, so
// nothing in the notes runs as HTML; a link opens only when it is https.
function tgMarkdown(src) {
  const box = document.createElement("div");
  box.className = "md";
  const inline = (parent, text) => {
    const re = /\*\*([^*]+)\*\*|`([^`]+)`|\[([^\]]+)\]\((https:\/\/[^\s)]+)\)/g;
    let at = 0, m;
    while ((m = re.exec(text))) {
      if (m.index > at) parent.append(text.slice(at, m.index));
      let node;
      if (m[1] !== undefined) { node = document.createElement("strong"); node.textContent = m[1]; }
      else if (m[2] !== undefined) { node = document.createElement("code"); node.textContent = m[2]; }
      else { node = document.createElement("a"); node.textContent = m[3]; node.href = m[4]; node.target = "_blank"; node.rel = "noopener"; }
      parent.append(node);
      at = re.lastIndex;
    }
    if (at < text.length) parent.append(text.slice(at));
  };
  let list = null, para = null, item = null;
  const end = () => { list = null; para = null; item = null; };
  for (const raw of String(src || "").replace(/\r/g, "").split("\n")) {
    const line = raw.trimEnd();
    let m;
    if (!line.trim()) { end(); continue; }
    if ((m = line.match(/^(#{1,4})\s+(.*)$/))) {
      end();
      const h = document.createElement(`h${Math.min(6, m[1].length + 3)}`);
      inline(h, m[2]); box.append(h); continue;
    }
    if ((m = line.match(/^\s*([-*]|\d+\.)\s+(.*)$/))) {
      const tag = /\d/.test(m[1]) ? "ol" : "ul";
      if (!list || list.tagName.toLowerCase() !== tag) { para = null; list = document.createElement(tag); box.append(list); }
      item = document.createElement("li"); inline(item, m[2]); list.append(item); continue;
    }
    if (item && /^\s+\S/.test(raw)) { item.append(" "); inline(item, line.trim()); continue; }   // a list item's next line
    if (!para) { list = null; item = null; para = document.createElement("p"); box.append(para); } else para.append(" ");
    inline(para, line.trim());
  }
  return box;
}

// ------------------------------------------------------------------ an upgrade running
// While Tiny Guy upgrades (lib/tinyguy/upgrade.py), every page is covered: what is happening,
// how long it has run, and about how long is left (the average of the last few upgrades,
// /api/upgrade/progress). The dashboard restarts meanwhile; the page reloads when it's done.
(() => {
  let cover = null, covering = false, timer = null, last = null, tick = null;
  const mins = (s) => { const m = Math.round(s / 60); return m < 1 ? "less than a minute" : `${m} minute${m === 1 ? "" : "s"}`; };
  function build() {
    const box = document.createElement("div");
    box.className = "upgrade-cover";
    box.setAttribute("role", "alertdialog");
    box.setAttribute("aria-modal", "true");
    box.setAttribute("aria-labelledby", "upgrade-cover-title");
    box.innerHTML = '<div class="upgrade-cover-panel"><div class="spinner" aria-hidden="true"></div>' +
      '<h2 id="upgrade-cover-title"></h2><div class="upgrade-cover-bar" aria-hidden="true"><span></span></div>' +
      '<p class="upgrade-cover-time"></p><p class="muted upgrade-cover-note"></p></div>';
    document.body.append(box);
    return box;
  }
  function paint(offline) {
    if (!cover) cover = build();
    const p = last || {};
    const title = cover.querySelector("h2"), time = cover.querySelector(".upgrade-cover-time");
    const note = cover.querySelector(".upgrade-cover-note"), bar = cover.querySelector(".upgrade-cover-bar span");
    title.textContent = `Upgrading Tiny Guy${p.target ? ` to ${p.target}` : ""}`;
    const ran = p.started ? Math.max(0, Date.now() / 1000 - p.started) : 0;
    const est = p.estimate || 0;
    let line = p.started && ran >= 60 ? `Running for ${mins(ran)}.` : "";
    if (est) {
      const left = est - ran;
      const usual = est < 60 ? "under a minute" : `about ${mins(est)}`;
      line += left > 30 ? ` About ${mins(left)} left (upgrades here take ${usual}).`
        : ran < est + 60 ? " Almost done."
          : ` Taking longer than usual: upgrades here take ${usual}.`;
    }
    time.textContent = line.trim();
    bar.parentElement.hidden = !est;
    bar.style.width = `${Math.round(Math.min(0.97, est ? ran / est : 0) * 100)}%`;
    note.textContent = offline ? "The dashboard is restarting. This page reloads by itself when it's back." : "";
    note.hidden = !offline;
    cover.hidden = false;
    document.documentElement.classList.add("upgrade-covered");
  }
  function uncover() {
    covering = false;
    clearInterval(tick);
    if (cover) cover.hidden = true;
    document.documentElement.classList.remove("upgrade-covered");
  }
  async function check() {
    clearTimeout(timer);
    let p = null;
    try {
      const r = await fetch("/api/upgrade/progress", { cache: "no-store" });
      if (r.ok && (r.headers.get("content-type") || "").includes("json")) p = await r.json();
    } catch { /* the dashboard is restarting */ }
    if (p && p.ok) {
      if (p.running) {
        last = p;
        if (!covering) { covering = true; clearInterval(tick); tick = setInterval(() => paint(false), 5000); }
        paint(false);
      } else if (covering) {
        uncover();
        if (p.failed) document.dispatchEvent(new CustomEvent("tg-upgrade-finished", { detail: p }));
        else { tgReloadWhenReady(); return; }
      }
    } else if (covering) {
      paint(true);
    }
    timer = setTimeout(check, covering ? 3000 : (document.hidden ? 120000 : 30000));
  }
  // The Upgrade button: cover at once, before the job has written its first state.
  window.tgUpgradeStarted = () => { last = { ...(last || {}), started: Date.now() / 1000 }; covering = true; paint(false); check(); };
  document.addEventListener("visibilitychange", () => { if (!document.hidden) check(); });
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", () => check());
  else check();
})();

// Reload the page once the dashboard answers with its stylesheet (after an upgrade or a
// restart, when it may still be starting): reloading earlier can leave the page unstyled.
async function tgReloadWhenReady(limitMs = 120000) {
  const end = Date.now() + limitMs;
  while (Date.now() < end) {
    try {
      const r = await fetch(`/style.css?r=${Date.now()}`, { cache: "no-store" });
      if (r.ok && (r.headers.get("content-type") || "").includes("css")) break;
    } catch { /* still starting */ }
    await new Promise((ok) => setTimeout(ok, 2000));
  }
  location.reload();
}

function tgMake(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "text") n.textContent = v;
    else if (v !== false && v != null) n.setAttribute(k, v === true ? "" : v);
  }
  for (const k of kids) if (k != null) n.append(k);
  return n;
}

// ------------------------------------------------------------------ dropdown menus
// Every menu on the page: {set, menu, button}. Opening one closes the others. Menus of
// redrawn cards leave the page; they are dropped from the list when it is next walked.
const tgMenus = [];
// On a phone a menu opens as a sheet at the bottom of the screen, over a shade; a tap on
// the shade closes it (and reaches nothing under it).
let tgShade = null;
function tgCloseMenus(except) {
  for (let i = tgMenus.length - 1; i >= 0; i--) {
    const m = tgMenus[i];
    if (!m.menu.isConnected) { tgMenus.splice(i, 1); continue; }
    if (m.set !== except && !m.menu.hidden) m.set(false);
  }
}
function tgShowShade() {
  if (!tgShade) {
    tgShade = tgMake("div", { class: "menu-shade", "aria-hidden": "true", hidden: true });
    tgShade.addEventListener("click", (e) => { e.stopPropagation(); tgCloseMenus(); });
    document.body.append(tgShade);
  }
  tgShade.hidden = !tgMenus.some((m) => m.menu.isConnected && !m.menu.hidden);
}
document.addEventListener("click", () => tgCloseMenus());
document.addEventListener("keydown", (e) => {
  if (e.key !== "Escape") return;
  const m = tgMenus.find((x) => x.menu.isConnected && !x.menu.hidden);
  if (m) { m.set(false); m.button.focus(); }
});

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
    if (on) tgCloseMenus(set);
    menu.hidden = !on;
    button.setAttribute("aria-expanded", String(on));
    if (on) menu.scrollIntoView({ block: "nearest" });     // one low in a list goes past the window
    if (on && focusFirst) items()[0]?.focus();
    tgShowShade();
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
  tgMenus.push({ set, menu, button });
  return set;
}

// The profile button in <who>: a round initial (from the name, else the login) with the
// login as its tooltip. Its menu: who you are, then Settings and Doppler tokens (My setup,
// the welcome steps, for someone invited who has no account yet), then Agents: each coding
// agent turned on here, signed in or not, with a Sign in button that opens its sign-in
// command in your home folder's terminal (on the dashboard).
// <w> is /api/whoami's answer (login, name, user, device, role, actor).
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
  const setUp = ["admin", "member"].includes(w.role);
  menu.append(card, tgMake("div", { class: "menu-sep", role: "separator" }),
    ...(setUp ? [item("/settings", "Settings"), item("/settings#doppler", "Doppler tokens")]
      : [item("/welcome", "My setup")]));
  if (setUp) {
    const box = tgMake("div", { class: "agents-menu", role: "none" });
    menu.append(tgMake("div", { class: "menu-sep", role: "separator" }),
      tgMake("div", { class: "menu-heading", role: "none", id: "agents-menu-h", text: "Agents" }), box);
  }
  who.replaceChildren(btn, menu);
  tgDropMenu(btn, menu);
  const box = menu.querySelector(".agents-menu");
  if (box) {
    const opened = () => { if (!menu.hidden) tgAgentsMenu(box); };
    btn.addEventListener("click", opened);
    btn.addEventListener("keydown", (e) => { if (e.key === "ArrowDown") opened(); });
  }
}

// The profile menu's Agents rows, read each time the menu opens (/api/agents/status:
// checked as you, in your home folder).
async function tgAgentsMenu(box) {
  if (!box.childElementCount) box.append(tgMake("div", { class: "menu-note", role: "none", text: "Loading…" }));
  let r;
  try { r = await (await fetch("/api/agents/status", { cache: "no-store" })).json(); } catch { r = { ok: false }; }
  if (r.ok === false || !Array.isArray(r.agents)) {
    box.replaceChildren(tgMake("div", { class: "menu-note", role: "none", text: (r && r.error) || "The agents didn't load." }));
    return;
  }
  // The dashboard's agent buttons show the same signed-in state (app.js).
  document.dispatchEvent(new CustomEvent("tg-agents-status", { detail: r }));
  const focused = document.activeElement && box.contains(document.activeElement) ? document.activeElement.dataset.agent : null;
  box.replaceChildren(...r.agents.map((a) => {
    const signin = tgMake("button", { type: "button", role: "menuitem", class: "agent-signin", "data-agent": a.id,
      "aria-label": `Sign in to ${a.label}`, title: a.needs || "", text: "Sign in" });
    signin.addEventListener("click", () => {
      if (typeof window.tgOpenSignin === "function") window.tgOpenSignin(a.id);
      else location.href = `/?open=${encodeURIComponent(`~signin:${a.id}`)}`;
    });
    return tgMake("div", { class: "agent-row", role: "none" },
      tgMake("span", { class: "agent-name", text: a.label }),
      tgMake("span", { class: `agent-state ${a.installed !== false && a.signed_in ? "ok" : "bad"}`,
        text: a.installed === false ? (r.installing ? "being installed" : "not installed")
          : a.signed_in ? "signed in" : "not signed in" }),
      signin);
  }));
  if (focused) box.querySelector(`[data-agent="${focused}"]`)?.focus();
}

// ------------------------------------------------------------------ the navigation drawer
// One entry per destination. roles: who sees it ("invited" is someone who hasn't finished
// the welcome steps). href: a page; action: a function run when chosen; rows: entries made
// from data when the drawer opens. badge: a note the item shows when something there needs
// an admin. impersonating: shown only while an admin acts as someone.
const NAV = [
  { group: "", label: "Dashboard", href: "/", roles: ["admin", "member"] },
  { group: "", label: "Stop impersonating", action: "stopImpersonating", roles: ["admin", "member"], impersonating: true },
  { group: "", label: "Printers", href: "/printers", roles: ["admin", "member"] },
  { group: "", label: "Settings", href: "/settings", roles: ["admin", "member"], badge: "upgrade" },
  { group: "", label: "Documentation", href: "/docs", roles: ["admin", "member", "invited"] },
  { group: "", label: "Reload this page", action: "reload", roles: ["admin", "member", "invited"] },
  { group: "People", rows: "people", roles: ["admin"] },
  { group: "People", label: "Manage users", href: "/admin", roles: ["admin"] },
];

// Which entry is the page being shown: /admin/users is Manage users, /docs/<name> is Documentation.
function tgNavCurrent(href) {
  const p = location.pathname.replace(/\/+$/, "") || "/";
  if (href === "/") return p === "/";
  if (href === "/admin") return p === "/admin" || p === "/admin/users";
  return p === href || (href === "/docs" && p.startsWith("/docs/"));
}

(() => {
  const opener = document.getElementById("nav-btn");
  if (!opener) return;
  const json = (path, body) => fetch(path, body === undefined ? { cache: "no-store" }
    : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) })
    .then((r) => r.json()).catch(() => ({ ok: false }));

  let me = { role: "invited" };
  const badges = {};               // badge name -> text ("v0.18.0 available · 2 agent updates")
  let settingsTab = "";            // Settings opens on this page: the one its badge (admins) is about
  const ACTIONS = {
    async stopImpersonating() { await json("/api/impersonate/stop", {}); location.href = "/"; },
    reload() { tgReloadWhenReady(); },
  };

  const backdrop = tgMake("div", { class: "nav-backdrop", hidden: true });
  const nav = tgMake("nav", { class: "nav-list", "aria-label": "Pages" });
  const foot = tgMake("div", { class: "nav-foot" });
  const drawer = tgMake("div", { class: "nav-drawer", id: "nav-drawer", role: "dialog", "aria-modal": "true",
    "aria-label": "Navigation", tabindex: "-1" }, nav, foot);
  document.body.append(backdrop, drawer);
  opener.setAttribute("aria-label", "Menu");
  opener.setAttribute("aria-controls", "nav-drawer");
  opener.setAttribute("aria-expanded", "false");
  const dotNote = tgMake("span", { class: "visually-hidden", id: "nav-btn-note", text: "update available" });
  const dot = tgMake("span", { class: "nav-dot", "aria-hidden": "true" });

  function visible(entry) {
    const role = ["admin", "member"].includes(me.role) ? me.role : "invited";
    return entry.roles.includes(role) && (!entry.impersonating || !!me.actor);
  }

  function link(entry) {
    const current = entry.href && tgNavCurrent(entry.href);
    const kids = [tgMake("span", { class: "nav-label", text: entry.label })];
    if (entry.badge && badges[entry.badge]) {
      kids.push(tgMake("span", { class: "nav-badge" }, tgMake("span", { class: "nav-dot", "aria-hidden": "true" }),
        badges[entry.badge]));
    }
    // Settings opens on the page its badge is about: Upgrades, or Agents or Plugins when only
    // theirs are waiting; on its first page (a phone: its menu) when nothing is.
    const href = entry.href === "/settings" && settingsTab ? `/settings#${settingsTab}` : entry.href;
    const a = entry.href
      ? tgMake("a", { class: "nav-item", href, "aria-current": current ? "page" : null }, ...kids)
      : tgMake("button", { type: "button", class: entry.action === "stopImpersonating" ? "nav-item nav-action" : "nav-item" }, ...kids);
    a.addEventListener("click", (e) => {
      if (entry.action) { e.preventDefault(); setOpen(false); ACTIONS[entry.action](); }
      else { if (current && href === entry.href && !location.hash) e.preventDefault(); setOpen(false); }
    });
    return a;
  }

  // People: a row per active person other than you, with Watch and Impersonate.
  function peopleRows(box) {
    box.replaceChildren(tgMake("li", { class: "nav-note", text: "Loading…" }));
    json("/api/admin/users").then((r) => {
      const self = [me.login, me.actor].filter(Boolean).map((x) => x.toLowerCase());
      const people = (r.users || []).filter((u) => u.status === "active" && !self.includes(u.login.toLowerCase()))
        .sort((a, b) => a.login.localeCompare(b.login));
      box.replaceChildren();
      if (!people.length) box.append(tgMake("li", { class: "nav-note", text: r.ok === false ? (r.error || "The list didn't load.") : "No other people on this server." }));
      for (const u of people) {
        const watch = tgMake("a", { class: "nav-mini", href: `/?watch=${encodeURIComponent(u.unix)}`, text: "Watch",
          title: `Follow ${u.login}'s terminals live, point things out, or help (they're told; logged)` });
        watch.addEventListener("click", () => setOpen(false));
        const imp = tgMake("button", { type: "button", class: "nav-mini", text: "Impersonate",
          title: `See and use tinyguy as ${u.login} (they're told; logged)` });
        imp.addEventListener("click", async () => {
          imp.disabled = true;
          const x = await json("/api/impersonate/start", { login: u.login });
          if (x.ok) { location.href = "/"; return; }
          imp.disabled = false;
          imp.textContent = "Impersonate (failed)";
          imp.title = x.error || "it didn't start";
        });
        box.append(tgMake("li", { class: "nav-person" },
          tgMake("span", { class: "nav-person-login", text: u.login, title: `${u.login} (${u.unix}, ${u.role})` }), watch, imp));
      }
    });
  }

  function render() {
    nav.replaceChildren();
    const groups = new Map();
    for (const entry of NAV.filter(visible)) {
      if (!groups.has(entry.group)) {
        const list = tgMake("ul", { class: "nav-group" });
        const section = entry.group
          ? tgMake("section", { class: "nav-section", "aria-label": entry.group }, tgMake("h2", { class: "nav-heading", text: entry.group }), list)
          : list;
        nav.append(section);
        groups.set(entry.group, list);
      }
      const list = groups.get(entry.group);
      if (entry.rows === "people") {
        const box = tgMake("li", { class: "nav-rows" }, tgMake("ul", { class: "nav-people" }));
        list.append(box);
        peopleRows(box.firstChild);
      } else {
        list.append(tgMake("li", {}, link(entry)));
      }
    }
  }

  const focusables = () => [...drawer.querySelectorAll("a[href], button:not([disabled])")];
  let isOpen = false;
  function setOpen(on) {
    if (on === isOpen) return;
    isOpen = on;
    opener.setAttribute("aria-expanded", String(on));
    drawer.classList.toggle("open", on);
    backdrop.hidden = !on;
    document.documentElement.classList.toggle("nav-open", on);
    if (on) {
      // under the page's header, so the ☰ button stays in reach and closes it again
      const head = opener.closest("header") || opener;
      document.documentElement.style.setProperty("--nav-top", `${Math.max(0, Math.round(head.getBoundingClientRect().bottom))}px`);
      tgCloseMenus();
      render();
      const here = nav.querySelector('[aria-current="page"]') || nav.querySelector(".nav-item") || drawer;
      here.focus();
    } else {
      opener.focus();
    }
  }

  opener.addEventListener("click", (e) => { e.stopPropagation(); setOpen(!isOpen); });
  backdrop.addEventListener("click", () => setOpen(false));
  drawer.addEventListener("keydown", (e) => {
    if (e.key === "Escape") { e.preventDefault(); setOpen(false); return; }
    if (e.key !== "Tab") return;
    const list = focusables();
    if (!list.length) return;
    const first = list[0], last = list[list.length - 1];
    if (e.shiftKey && (document.activeElement === first || !drawer.contains(document.activeElement))) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  });
  // Focus that leaves the open drawer (a click on the page behind is caught by the backdrop) comes back.
  document.addEventListener("focusin", (e) => {
    if (isOpen && !drawer.contains(e.target) && e.target !== opener) (focusables()[0] || drawer).focus();
  });

  async function start() {
    const w = await json("/api/whoami");
    if (w && w.role) me = w;
    const who = document.getElementById("who");
    if (who && me.login) tgProfile(who, me);
    if (me.role === "admin") {
      const s = await json("/api/upgrade");
      const avail = (s && !s.running && s.available) || [];
      const agents = (s && s.agent_updates) || [];
      const plugins = (s && s.plugin_updates) || [];
      const requested = (s && s.plugin_requested) || [];
      const parts = [];
      if (avail.length) parts.push(`${avail[0].tag} available`);
      if (agents.length) parts.push(agents.length === 1 ? `${agents[0]} update` : `${agents.length} agent updates`);
      if (plugins.length) parts.push(plugins.length === 1 ? `${plugins[0]} plugin update` : `${plugins.length} plugin updates`);
      if (requested.length) parts.push(requested.length === 1 ? `${requested[0]} to install` : `${requested.length} plugins to install`);
      if (parts.length) {
        badges.upgrade = parts.join(" · ");
        settingsTab = avail.length ? "upgrades" : agents.length && !requested.length ? "agents" : "plugins";
        dotNote.textContent = badges.upgrade;
        if (typeof tgSettingsMark === "function") {
          if (avail.length) tgSettingsMark("upgrades", `${avail[0].tag} available`);
          if (agents.length) tgSettingsMark("agents", agents.length === 1 ? "1 update" : `${agents.length} updates`);
          if (plugins.length + requested.length) tgSettingsMark("plugins", `${plugins.length + requested.length} waiting`);
        }
        opener.append(dot, dotNote);
        opener.setAttribute("aria-describedby", "nav-btn-note");
      }
    }
    const v = await json("/api/version");
    foot.textContent = v && v.version ? `Tiny Guy ${v.version}` : "";
    if (v && v.version) {
      foot.title = [v.commit && `commit ${v.commit}`, v.date, v.ahead ? `${v.ahead} commit(s) after ${v.tag}` : "",
        v.modified ? "files changed on this machine" : ""].filter(Boolean).join(" · ");
    }
    if (isOpen) render();
  }
  start();
})();
