"use strict";
// tinyguy dashboard. Polls /api/state; a copy's (or group's) agent buttons open
// /term/?arg=<project>&arg=<agent> (ttyd → bin/claude-term → the project's tmux session,
// one window per coding agent: Claude, and the others turned on in Settings → Agents).

const REFRESH_MS = 10000;

// Filtered view: ?web=1 (any project's or group's name as a parameter) is the same
// dashboard listing only those cards. A convenience, not access control: the full
// dashboard is one URL away.
const params = new URLSearchParams(location.search);
// (?watch= and ?open= are the dashboard's own, not filters.)
const only = new Set([...params.keys()].map((k) => k.toLowerCase()).filter((k) => !["watch", "open"].includes(k)));
const filtered = only.size > 0;
if (filtered) { const back = document.getElementById("all-projects"); if (back) back.hidden = false; }
// A card is one Claude session: a project, or a workspace of several projects.
const shown = (c) => !filtered || only.has(c.name.toLowerCase())
  || c.members.some((m) => only.has(m.name.toLowerCase()));
const $ = (s, el = document) => el.querySelector(s);
const layout = $("#layout");
const open = new Map(); // project name -> {tab, frame}
let active = null;
// Who's looking, and their own copy of each project (from the account helper; the
// dashboard itself can't read their home folder).
let me = {};
let copies = null;
let claudeReady = true;   // logged in to Claude (needed for Remote Control)
// The coding agents turned on on this machine (/api/agents), Claude first.
let agentsInfo = { agents: [], loaded: false };   // the turned-on coding agents (/api/agents); none is required
const firstAgent = () => (agentsInfo.agents[0] || {}).id || "";
// The turned-on plugins' panels (/api/plugins/panels, plugins.js): agent-terminal ones get a
// button in the agent tab row, card ones a button under each copy's agent buttons.
let pluginPanels = [];
// Whether you are signed in to each agent (/api/agents/status, checked as you): read once
// when the page loads, and again whenever the profile menu's Agents list reads it. Empty
// until it is known; an agent missing from it is treated as signed in.
let agentSignedIn = {};
let agentInstalled = {};     // installed for you (false: not yet)
let agentsInstalling = false; // the agents job (Save on the Agents tab) is running
let lastState = null;
// Clones in progress: project name -> start time. Kept apart from the cards,
// which are redrawn every few seconds, so the indicator stays until it's done.
const cloning = new Map();
const elapsed = (t) => { const s = Math.floor((Date.now() - t) / 1000); return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`; };

const store = {
  get(k, d) { try { return JSON.parse(localStorage.getItem(k)) ?? d; } catch { return d; } },
  set(k, v) { try { localStorage.setItem(k, JSON.stringify(v)); } catch { /* private mode */ } },
};

function fmtBytes(n) {
  const u = ["B", "KB", "MB", "GB", "TB"]; let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return `${n.toFixed(n < 10 && i ? 1 : 0)} ${u[i]}`;
}
function fmtUptime(s) {
  const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
  return d ? `${d}d ${h}h` : h ? `${h}h ${m}m` : `${m}m`;
}
function el(tag, props = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k === "class") e.className = v; else if (k === "text") e.textContent = v;
    else if (k === "style") e.style.cssText = v;      // not the attribute: the page's Content-Security-Policy refuses inline style attributes
    else if (v !== false && v != null) e.setAttribute(k, v === true ? "" : v);   // false / null: left off
  }
  for (const k of kids) if (k != null) e.append(k);
  return e;
}
const dot = (cls) => el("span", { class: `dot ${cls}` });

// JSON helpers (the account pages have the same in accounts.js).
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
// "smooth" unless the person asked for less motion.
const scrollBehavior = () => (matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth");

// ---------------------------------------------------------------- row actions
// On a narrow screen (style.css: .desk-only, .phone-only) a row's secondary buttons move
// into a ⋯ menu, which opens as a sheet at the bottom of the screen; a primary action stays
// a button. items: [{text, title, run(button), primary, disabled, href, cls}], or "-" for a
// line between items. always: the menu is there on a wide screen too.
const ICON_MORE = '<svg class="filled" viewBox="0 0 24 24" aria-hidden="true"><circle cx="5" cy="12" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="19" cy="12" r="2"/></svg>';
function moreMenu(label, items, always = false) {
  const wrap = el("div", { class: `menu-wrap more-wrap${always ? "" : " phone-only"}` });
  const btn = el("button", { type: "button", class: "icon-btn more-btn", title: label, "aria-label": label });
  btn.innerHTML = ICON_MORE;
  const menu = el("div", { class: "who-menu more-menu" });
  for (const it of items) {
    if (it === "-") { menu.append(el("div", { class: "menu-sep", role: "separator" })); continue; }
    const name = el("span", { class: "menu-item-name", text: it.text });
    const cls = `menu-item${it.cls ? ` ${it.cls}` : ""}`;
    const item = it.href
      ? el("a", { role: "menuitem", class: cls, href: it.href, target: it.href.startsWith("/") ? null : "_blank", rel: "noopener", title: it.title || "" }, name)
      : el("button", { type: "button", role: "menuitem", class: cls, title: it.title || "", disabled: !!it.disabled }, name);
    if (it.title) item.append(el("span", { class: "menu-item-desc", text: it.title }));
    if (it.run) item.addEventListener("click", () => it.run(btn));
    menu.append(item);
  }
  wrap.append(btn, menu);
  tgDropMenu(btn, menu);
  return wrap;
}
// A row's actions: each one a button (on a narrow screen only the primary ones), and the
// others in a ⋯ menu there.
function actionRow(label, items) {
  const row = el("span", { class: "row-actions" });
  for (const it of items) {
    const b = el("button", { type: "button", class: `rc-switch${it.primary ? "" : " desk-only"}`, text: it.text, title: it.title || "" });
    if (it.disabled) b.disabled = true;
    b.addEventListener("click", () => it.run(b));
    row.append(" ", b);
  }
  const rest = items.filter((it) => !it.primary);
  if (rest.length) row.append(" ", moreMenu(label, rest));
  return row;
}
// A name, branch or commit cut short to fit (…): a tap or click shows all of it, and it
// stays shown across the list's redraws. The text itself is whole for screen readers.
const shownWhole = new Set();
function trunc(node) {
  node.classList.add("trunc");
  if (shownWhole.has(node.textContent)) node.classList.add("whole");
  return node;
}
$("#projects").addEventListener("click", (e) => {
  const t = e.target.closest(".trunc");
  if (!t || e.target.closest("a, button, input")) return;
  const on = t.classList.toggle("whole");
  if (on) shownWhole.add(t.textContent); else shownWhole.delete(t.textContent);
});
// A button shows that its action is running: its text changes, or (the ⋯ button) a spinner.
function working(button, on, label) {
  if (!button.classList.contains("more-btn")) { busy(button, on, label); return; }
  button.classList.toggle("loading", on);
  button.disabled = on;
  if (on) button.setAttribute("aria-busy", "true"); else button.removeAttribute("aria-busy");
}

function renderHost(h) {
  const box = $("#host"); box.replaceChildren();
  if (!h) return;
  const memUsed = h.mem_total - h.mem_available;
  const items = [
    ["load", `${h.load[0]} / ${h.cpus} CPU`],
    ["memory used", `${fmtBytes(memUsed)} of ${fmtBytes(h.mem_total)}`],
    ["disk free", fmtBytes(h.disk_free)],
    ["up", fmtUptime(h.uptime)],
  ];
  for (const [k, v] of items) box.append(el("span", {}, `${k} `, el("b", { text: v })));
}

// Your own CPU and memory use (your slice): nothing when you have no slice yet.
function renderUsage(u) {
  const box = $("#usage");
  box.hidden = !u;
  renderStopped(u?.stopped);
  if (!u) return;
  box.replaceChildren(
    "You: ",
    el("span", { title: u.cpu_title }, "CPU ", el("b", { text: u.cpu })),
    " · ",
    el("span", { title: u.memory_title, class: u.memory_warn ? "warn" : null }, "Memory ", el("b", { text: u.memory })));
}

// The program Tiny Guy stopped because your account was stuck at its memory limit, until you
// close the notice (in this browser) or a day later.
let stoppedClosed = store.get("memoryStopped", 0);
function stoppedText(s) {
  const at = new Date(s.at * 1000).toLocaleTimeString([], { weekday: "short", hour: "numeric", minute: "2-digit" });
  if (!s.program) {
    return `Your account has used all the memory it may use (${at}), and everything in it is very slow. `
      + "Tiny Guy found no single program to stop. Close terminals or stop sites you aren't using.";
  }
  return `Tiny Guy stopped ${s.program}${s.folder ? ` in ${s.folder}` : ""} (${at}). It was using ${s.size} of memory, `
    + "and your account was too slow to use. If you start it again, watch Memory at the top of this page.";
}
let stoppedShown = 0;
function renderStopped(s) {
  const box = $("#memory-stopped"), at = s && s.at > stoppedClosed ? s.at : 0;
  if (at === stoppedShown) return;
  stoppedShown = at;
  box.hidden = !at;
  if (!at) return;
  const close = el("button", { type: "button", text: "Close" });
  close.addEventListener("click", () => {
    stoppedClosed = at;
    store.set("memoryStopped", at);
    renderStopped(s);
  });
  box.replaceChildren(el("span", { text: stoppedText(s) }), close);
}

// What is left to do after the installation, for admins, until it is done or hidden (in this
// browser). The machine says what is done.
async function loadSetup() {
  if (store.get("setupHidden", false)) return;
  const r = await api("/api/admin/setup");
  if (!r.ok) return;
  const steps = [];
  if (!r.admin) {
    steps.push(["/admin", "Create your own account",
      "You are signed in as the machine's owner, which works only until someone is an admin. Invite yourself as an admin and open the invitation."]);
  }
  if (r.key_expires) {
    const day = new Date(r.key_expires).toLocaleDateString([], { year: "numeric", month: "long", day: "numeric" });
    steps.push(["https://login.tailscale.com/admin/machines", "Turn off key expiry in Tailscale",
      `Otherwise nobody can open this dashboard after ${day}, until someone signs in to Tailscale at the machine. In this machine's ⋯ menu there, choose Disable key expiry.`]);
  }
  if (!r.catalog) {
    steps.push(["/settings#catalog", "Add a repository to the catalog",
      "The catalog is the list of projects people on this machine can add."]);
  }
  if (!r.mail) {
    steps.push(["/settings#mail", "Set up email",
      "This machine can then email you its alerts, and send invitations."]);
  }
  const box = $("#setup-list");
  box.hidden = !steps.length;
  if (!steps.length) return;
  const hide = el("button", { type: "button", text: "Hide", title: "Hide this list in this browser" });
  hide.addEventListener("click", () => { store.set("setupHidden", true); box.hidden = true; });
  box.replaceChildren(
    el("header", {}, el("h2", { id: "setup-title", text: "Finish setting up this machine" }), hide),
    el("ol", {}, ...steps.map(([href, name, why]) => el("li", {},
      el("a", href.startsWith("/") ? { href, text: name } : { href, text: name, target: "_blank", rel: "noopener" }),
      el("p", { text: why })))));
}

// A person's copy (account helper): its git state, for the copy's row.
function copyAsGit(c) {
  if (!c || !c.exists) return { exists: false };
  const [sha, ...rest] = (c.commit || "").split(" ");
  const tail = rest.join(" "), i = tail.lastIndexOf(" · ");
  return { exists: true, ref: c.ref, changed: c.changed,
    commit: sha ? { sha, subject: i < 0 ? tail : tail.slice(0, i), when: i < 0 ? "" : tail.slice(i + 3) } : null };
}

// Redraw the cards only when what they show changed: the dashboard polls every
// few seconds, and rebuilding identical cards made the page jump and closed menus.
let shownKey = "";
let draggingRepo = null, pendingRedraw = false;   // a repository card being dragged: redraws wait
// A redraw also waits while the list is being scrolled, a menu in it is open or something in
// it is being typed into, so nothing moves under the person's finger or cursor.
let lastScroll = 0, redrawTimer = null;
$(".projects").addEventListener("scroll", () => { lastScroll = Date.now(); }, { passive: true });
$(".projects").addEventListener("touchmove", () => { lastScroll = Date.now(); }, { passive: true });
function holdRedraw() {
  const a = document.activeElement;
  return Date.now() - lastScroll < 1200 || !!$("#projects .who-menu:not([hidden])")
    || (a && a.closest("#projects") && /^(INPUT|SELECT|TEXTAREA)$/.test(a.tagName));
}
// What has the keyboard focus in the list, so the redrawn list can give it back.
function focusedInList() {
  const a = document.activeElement;
  if (!a || a === document.body || !a.closest("#projects")) return null;
  return { key: a.closest("[data-key]")?.dataset.key, row: a.closest(".copy-row")?.dataset.name,
    tag: a.tagName, label: a.getAttribute("aria-label") || a.textContent };
}
function refocus(f) {
  if (!f) return;
  const found = [...$("#projects").querySelectorAll(f.tag)].find((x) => x.closest("[data-key]")?.dataset.key === f.key
    && x.closest(".copy-row")?.dataset.name === f.row && (x.getAttribute("aria-label") || x.textContent) === f.label);
  if (found) found.focus({ preventScroll: true });
}
function renderProjects(state, force = false) {
  const key = JSON.stringify([state.sessions, state.projects, state.error, copies, claudeReady, [...cloning.keys()],
    [...updating], [...rowNotes], [...notUpdated], [...conflicts], fetchErrors]);
  if (!force && key === shownKey) return;
  if (draggingRepo) { pendingRedraw = true; return; }      // after the drop
  if (!force && holdRedraw()) {                              // a moment later, with the newest state
    clearTimeout(redrawTimer);
    redrawTimer = setTimeout(() => { if (lastState) renderProjects(lastState); }, 1500);
    return;
  }
  shownKey = key;
  const list = $("#projects");
  const err = $("#error");
  err.hidden = !state.error; err.textContent = state.error || "";
  const scroller = $(".projects"), top = scroller.scrollTop, pageY = window.scrollY;
  const had = focusedInList();
  list.replaceChildren();
  renderRepoGroups(state, list);
  if (scroller.scrollTop !== top) scroller.scrollTop = top;
  if (window.scrollY !== pageY) window.scrollTo(0, pageY);
  refocus(had);
}

// A project that joined a workspace has no terminal of its own any more: a tab
// remembered from before opens the workspace's session (bin/claude-term maps
// the name), so replace it with the workspace's tab instead of keeping two.
function forgetMergedTabs(state) {
  for (const m of state.projects || []) {
    if (m.session === m.name || !open.has(m.name)) continue;
    const c = state.sessions.find((x) => x.name === m.session);
    const wasActive = active === m.name;
    closeTerminal(m.name);
    if (c && (wasActive || !open.has(c.name))) openTerminal(c.name, c.label);
  }
}

async function refresh() {
  try {
    const r = await fetch("/api/state", { cache: "no-store" });
    if (!r.ok) throw new Error(`${r.status} ${r.statusText}`);
    const s = await r.json();
    lastState = s;
    renderHost(s.host);
    renderUsage(s.usage);
    renderProjects(s);
    $("#updated").textContent = `updated ${new Date(s.generated * 1000).toLocaleTimeString()}`;
  } catch (e) {
    const err = $("#error"); err.hidden = false; err.textContent = `Can't reach the dashboard: ${e.message}`;
  }
}

// The terminal button: a menu with My terminal and, for admins, the Admin terminal, each
// with what it is a shell as.
const ICON_TERMINAL = '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4.5" width="18" height="15" rx="2.5"/><path d="M7 9.5l3 2.5-3 2.5M12.5 15h4.5"/></svg>';
function terminalMenu(w) {
  const wrap = el("div", { class: "menu-wrap" });
  const btn = el("button", { type: "button", class: "icon-btn term-menu-btn", title: "Terminals", "aria-label": "Terminals" });
  btn.innerHTML = ICON_TERMINAL;
  const menu = el("div", { class: "who-menu term-menu" });
  const item = (label, desc, name) => {
    const b = el("button", { type: "button", role: "menuitem", class: "menu-item", title: desc },
      el("span", { class: "menu-item-name", text: label }), el("span", { class: "menu-item-desc", text: desc }));
    b.addEventListener("click", () => openTerminal(name, label));
    return b;
  };
  menu.append(item("My terminal", `A shell as ${w.user}: your files, your copies, your tokens.`, "~home"));
  if (w.role === "admin") {
    menu.append(item("Admin terminal", `A shell as ${w.admin_account}, the machine account: Tiny Guy's code, ` +
      "services and sudo for the whole machine.", "~admin"));
  }
  wrap.append(btn, menu);
  tgDropMenu(btn, menu);
  return wrap;
}

async function whoami() {
  let w = {};
  try {
    const r = await fetch("/api/whoami", { cache: "no-store" });
    w = await r.json();
  } catch { return; }
  // Everyone gets their own terminal; admins also the admin account's terminal (for
  // managing the machine). The profile button and the ☰ menu are nav.js's.
  me = w;
  $("#add-project").hidden = false;
  $("#new-group").hidden = false;
  loadCopies();
  fetchCopies();
  if (w.role === "admin") loadSetup();
  const bar = $("#account-buttons");
  bar.replaceChildren();
  bar.append(terminalMenu(w));
  bar.hidden = false;
  const want = new URLSearchParams(location.search).get("open");
  if (want) history.replaceState(null, "", "/");     // before the terminal opens (keybar.js adds a history entry on a phone)
  if (want === "~home") openTerminal("~home", "My terminal");
  const signin = /^~signin:([a-z]{1,20})$/.exec(want || "");
  if (signin) openSignin(signin[1]);
  if (typeof liveStart === "function") liveStart(w);     // live help (live.js)
}

// ---------------------------------------------------------------- projects

async function loadCopies() {
  const r = await api("/api/projects/copies");
  if (r.ok === false) { copies = null; return; }
  copies = r.copies || {};
  claudeReady = r.claude !== false;
  // The server knows now: drop the local "just clicked" marks it has taken over.
  for (const [n, t] of cloning) {
    const cp = copies[n] || {};
    if (cp.exists || (cp.clone && !cp.clone.cloning) || (Date.now() - t > 15000 && !cp.clone)) cloning.delete(n);
    const failed = cp.clone && cp.clone.failed;
    if (failed && !cp.exists) showError(`${n}: ${failed}`);
  }
  if (lastState) renderProjects(lastState);
}

// The clone runs on the server as its own job; the card follows its progress
// (git's phases and percentages), also after a reload or from another device.
function cloneText(st) {
  if (!st || !st.cloning) return "Copying…";
  const phase = { "Receiving objects": "Downloading", "Resolving deltas": "Unpacking", "Updating files": "Writing files",
    "Checking out files": "Writing files", "Counting objects": "Preparing", "Enumerating objects": "Preparing",
    "Compressing objects": "Preparing" }[st.phase] || st.phase || "Copying";
  return st.pct != null ? `${phase} ${st.pct}%` : `${phase}…`;
}
async function getCopies(members) {
  showError("");
  for (const m of members) {
    cloning.set(m.name, Date.now());
    if (lastState) renderProjects(lastState);
    const r = await api("/api/projects/clone", { name: m.name });
    if (!r.ok) { cloning.delete(m.name); showError(`${m.name}: ${r.error}`); if (lastState) renderProjects(lastState); return; }
  }
  await loadCopies();
}
// While anything is cloning, follow it every 2 s.
setInterval(() => {
  const any = cloning.size || (copies && Object.values(copies).some((c) => c.clone && c.clone.cloning));
  if (any && !document.hidden) loadCopies();
}, 2000);

// ---------------------------------------------------------------- repositories
// One card per repository on your list; each of your copies of it (web, web-2,
// web-PROJ-116-…) is a row: its note, how it compares with GitHub, its site and its agents,
// and everything else in its ⋯ menu. The card's header: Update all, New copy, and a ⋯ menu
// with the repository's site settings (one recipe per repository, shared by all its copies).
const openRecipes = new Set();   // repositories whose site settings are open
// Your order of the repository cards (drag a card by its title, or Alt+arrow keys on its
// collapse button) and which are collapsed: kept in this browser.
const ORDER_KEY = "tinyguy.repoOrder", COLLAPSED_KEY = "tinyguy.repoCollapsed", MAX_KEY = "tinyguy.repoMaximized";
// Maximized: the card takes the full width, nothing in it cut short.
function setMaximized(card, repo, on) {
  const set = new Set(store.get(MAX_KEY, []));
  on ? set.add(repo) : set.delete(repo);
  store.set(MAX_KEY, [...set]);
  if (on && card.classList.contains("collapsed")) setCollapsed(card, repo, false);
  renderProjects(lastState, true);
  if (on) cardOf(card.dataset.key)?.scrollIntoView({ block: "nearest", behavior: scrollBehavior() });
}
function repoRank(repos) {
  const saved = store.get(ORDER_KEY, []);
  const known = saved.filter((r) => repos.includes(r));
  const rest = repos.filter((r) => !known.includes(r)).sort((a, b) => a.localeCompare(b));
  return [...known, ...rest];                            // new repositories go at the end
}
// Groups (docs/USERS.md#groups): made by dropping one card on the middle of another, or with
// New group; each one is on your list, a folder holding your copies of its repositories, with one
// agent terminal for the group. Cards and groups are ordered by key: a repository, or "group:<name>".
const repoShort = (repo) => repo.split("/").pop();
const keyOf = (elm) => elm.dataset.key;
const projectsOf = (elm) => JSON.parse(elm.dataset.projects || "[]");
let focusGroup = "";          // a group just made: its name field gets the cursor after the redraw
function saveOrderFromPage() {
  const onPage = [...$("#projects").children].map(keyOf).filter(Boolean);
  const saved = store.get(ORDER_KEY, []).filter((r) => !onPage.includes(r));   // keep ones filtered out now
  store.set(ORDER_KEY, [...onPage, ...saved]);
}
async function groupCall(path, body, okText) {
  const r = await api(path, body);
  if (!r.ok) { showError(r.error); return null; }
  showError((r.notes || []).join("; "));
  await refresh();
  return r;
}
// New group: a name, and two or more of your copies that aren't in a group yet.
function newGroupDialog() {
  const free = (lastState && lastState.projects || []).filter((p) => p.session === p.name)
    .sort((a, b) => a.name.localeCompare(b.name));
  const d = el("dialog", { class: "confirm-dialog group-dialog", "aria-labelledby": "ng-title" });
  const name = el("input", { type: "text", maxlength: "60", spellcheck: "false", "aria-label": "Group name",
    placeholder: "Group name", autocomplete: "off" });
  const boxes = free.map((p) => {
    const b = el("input", { type: "checkbox", value: p.name, id: `ng-${p.name}` });
    return el("label", { class: "check", for: `ng-${p.name}` }, b,
      el("span", {}, el("span", { text: p.name }), p.repo ? el("span", { class: "muted ng-repo", text: p.repo }) : null));
  });
  const msg = el("div", { class: "msg bad", hidden: true });
  const make = el("button", { type: "submit", class: "primary", text: "Make the group" });
  const cancel = el("button", { type: "button", text: "Cancel" });
  cancel.addEventListener("click", () => d.close());
  const form = el("form", { method: "dialog" },
    el("h2", { id: "ng-title", text: "New group" }),
    el("p", { class: "muted", text: "Your copies share one folder and one agent terminal: they move into " +
      "the group's folder in your ~/projects. Nobody else's copies change." }),
    name,
    free.length >= 2 ? el("div", { class: "group-pick" }, ...boxes)
      : el("p", { text: "Every copy on your list is already in a group, or you have fewer than two." }),
    msg,
    el("div", { class: "row" }, cancel, make));
  make.disabled = free.length < 2;
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const projects = boxes.map((l) => l.querySelector("input")).filter((b) => b.checked).map((b) => b.value);
    if (projects.length < 2) { msg.textContent = "Pick two or more copies."; msg.hidden = false; return; }
    make.disabled = true; make.textContent = "Making…";
    const r = await api("/api/groups/create", { label: name.value.trim() || `${projects[0]} Group`, projects });
    if (!r.ok) { make.disabled = false; make.textContent = "Make the group"; msg.textContent = r.error; msg.hidden = false; return; }
    d.close();
    showError((r.notes || []).join("; "));
    await refresh();
    focusGroup = r.name; renderProjects(lastState, true);
  });
  d.append(form);
  d.addEventListener("close", () => d.remove());
  document.body.append(d);
  d.showModal();
  name.focus();
}
$("#new-group").addEventListener("click", newGroupDialog);

async function createGroup(target, moving) {
  const label = `${repoShort(target.dataset.repo || keyOf(target))} Group`;
  const r = await groupCall("/api/groups/create", { label, projects: [...projectsOf(target), ...projectsOf(moving)] });
  if (r) { focusGroup = r.name; renderProjects(lastState, true); }
}
// A group's card: its name (edit to rename), Claude and a terminal in its folder, Remote
// Control for its one Claude, Ungroup; its repositories' cards inside.
function groupBox(c) {
  const name = el("input", { class: "group-name", value: c.label, maxlength: "60", "aria-label": "Group name", spellcheck: "false", enterkeyhint: "done",
    title: "Rename (renames its folder in your ~/projects too)" });
  // Saved by itself: 1.5 s after the typing stops, and when the field is left (Enter leaves it;
  // Escape puts the saved name back). A rename moves the group's folder, so a name is saved
  // once the typing pauses, not on every key.
  const saveNote = el("span", { class: "muted group-save", "aria-live": "polite" });
  let saveTimer = null, saving = null, saved = c.label;
  const save = async () => {
    clearTimeout(saveTimer);
    const label = name.value.trim();
    if (!label || label === saved || name.readOnly) return;
    if (saving) { await saving; return save(); }
    saveNote.textContent = "Saving…";
    saving = groupCall("/api/groups/update", { name: c.name, label });
    const r = await saving;
    saving = null;
    if (r) { saved = label; saveNote.textContent = "Saved"; setTimeout(() => { if (saveNote.textContent === "Saved") saveNote.textContent = ""; }, 2500); }
    else saveNote.textContent = "";
  };
  name.addEventListener("input", () => { clearTimeout(saveTimer); saveNote.textContent = ""; saveTimer = setTimeout(save, 1500); });
  name.addEventListener("blur", save);
  name.addEventListener("keydown", (e) => {
    if (e.key === "Enter") name.blur();
    if (e.key === "Escape") { clearTimeout(saveTimer); name.value = saved; saveNote.textContent = ""; name.blur(); }
  });
  const ic = (cls, label, svg, fn) => {
    const b = el("button", { type: "button", class: `icon-btn ${cls}`, title: label, "aria-label": label });
    b.innerHTML = svg; b.addEventListener("click", fn); return b;
  };
  const shell = ic("btn-shell", `A terminal in ~/projects/${c.name}`,
    '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4.5" width="18" height="15" rx="2.5"/><path d="M7 9.5l3 2.5-3 2.5M12.5 15h4.5"/></svg>',
    () => openTerminal(`~sh:${c.name}`, `${c.label} · terminal`));
  const acts = el("div", { class: "card-actions" }, shell);
  acts.append(actionRow(`More for the ${c.label} group`, [{ text: "Ungroup",
    title: "Your copies move back out of the group's folder; its Claude and Remote Control stop",
    run: async () => {
      const yes = await confirmTyped({ title: `Ungroup ${c.label}?`, word: c.label, action: "Ungroup",
        body: `Your copies of its repositories move back out of ~/projects/${c.name}, and the group's Claude and Remote Control stop (its conversation stays saved). The copies themselves are not changed. Type the group's name to confirm.` });
      if (yes) groupCall("/api/groups/remove", { name: c.name });
    } }]));
  const rc = el("div", { class: "rc" });
  renderRc(rc, c, c.members.find((m) => (copies || {})[m.name] && copies[m.name].exists) || c.members[0]);
  const cards = el("div", { class: "repo-group-cards" });
  const head = el("header", {}, el("div", { class: "card-title", title: "Drag to reorder" }, name, saveNote), acts);
  const box = el("section", { class: "repo-group", "data-group": c.name, "data-key": `group:${c.name}` }, head,
    agentButtons(c.name, c.label), rc, cards);
  makeDraggable(box, $(".card-title", head), name, `group:${c.name}`);
  return box;
}
function setCollapsed(card, repo, on) {
  const set = new Set(store.get(COLLAPSED_KEY, []));
  on ? set.add(repo) : set.delete(repo);
  store.set(COLLAPSED_KEY, [...set]);
  card.classList.toggle("collapsed", on);
  const b = $(".collapse", card);
  b.setAttribute("aria-expanded", String(!on));
  b.title = `${on ? "Expand" : "Collapse"} (Alt+arrow keys move the card)`;
}
function makeDraggable(card, handle, keys, key) {
  // the title area is the handle (not the buttons or inputs in it), so they work as usual
  handle.addEventListener("pointerdown", (e) => { if (!e.target.closest("button, input")) card.draggable = true; });
  handle.addEventListener("pointerup", () => { card.draggable = false; });
  card.addEventListener("dragstart", (e) => {
    if (e.target !== card) return;                     // a card inside a group: its own handler
    draggingRepo = key; card.classList.add("dragging");
    e.dataTransfer.effectAllowed = "move";
    try { e.dataTransfer.setData("text/plain", key); } catch { /* old browsers */ }
    e.stopPropagation();
  });
  // Nothing moves while you drag: the edges of a card show where it would land (a bar),
  // its middle offers a group; dropping does what's shown.
  const clearMarks = () => document.querySelectorAll(".drop-group, .drop-before, .drop-after")
    .forEach((c) => c.classList.remove("drop-group", "drop-before", "drop-after"));
  card.addEventListener("dragend", (e) => {
    if (e.target !== card) return;
    card.classList.remove("dragging"); card.draggable = false;
    clearMarks();
    draggingRepo = null;
    if (pendingRedraw) { pendingRedraw = false; renderProjects(lastState, true); }
  });
  card.addEventListener("dragover", (e) => {
    if (!draggingRepo || draggingRepo === key) return;
    const moving = cardOf(draggingRepo);
    if (!moving || moving.contains(card) || (card.classList.contains("repo-group") && card.contains(e.target.closest(".repo-card")))) return;
    e.preventDefault(); e.stopPropagation();
    const r = card.getBoundingClientRect();
    const x = (e.clientX - r.left) / r.width, y = (e.clientY - r.top) / r.height;
    const groupable = card.classList.contains("repo-card") && moving.classList.contains("repo-card");
    const zone = groupable && x > 0.25 && x < 0.75 && y > 0.15 && y < 0.85 ? "drop-group" : x < 0.5 ? "drop-before" : "drop-after";
    if (card.classList.contains(zone)) return;
    clearMarks();
    card.classList.add(zone);
    if (zone === "drop-group") card.dataset.dropHint = card.closest(".repo-group") ? "Drop to add to this group" : "Drop to make a group";
  });
  card.addEventListener("dragleave", (e) => { if (!card.contains(e.relatedTarget)) card.classList.remove("drop-group", "drop-before", "drop-after"); });
  card.addEventListener("drop", async (e) => {
    e.preventDefault(); e.stopPropagation();
    if (!draggingRepo) return;
    const moving = cardOf(draggingRepo);
    const zone = card.classList.contains("drop-group") ? "group" : card.classList.contains("drop-before") ? "before"
      : card.classList.contains("drop-after") ? "after" : "";
    clearMarks();
    if (!moving || !zone) return;
    const targetGroup = card.classList.contains("repo-card") ? card.closest(".repo-group") : null;
    const fromGroup = moving.classList.contains("repo-card") ? moving.closest(".repo-group") : null;
    if (zone === "group") {
      if (targetGroup) {                                 // into an existing group
        for (const pname of projectsOf(moving)) await groupCall("/api/groups/update", { name: targetGroup.dataset.group, add: pname });
      } else createGroup(card, moving);
      return;
    }
    if (fromGroup && fromGroup !== targetGroup) {        // out of its group
      for (const pname of projectsOf(moving)) await groupCall("/api/groups/update", { name: fromGroup.dataset.group, remove: pname });
      return;
    }
    if (zone === "before") card.before(moving); else card.after(moving);
    saveOrderFromPage();
  });
  // without a mouse: Alt+arrow keys on the collapse button (a group: its name) move it
  keys.addEventListener("keydown", (e) => {
    if (!e.altKey) return;
    const back = e.key === "ArrowLeft" || e.key === "ArrowUp", fwd = e.key === "ArrowRight" || e.key === "ArrowDown";
    if (!back && !fwd) return;
    e.preventDefault();
    const sib = back ? card.previousElementSibling : card.nextElementSibling;
    if (!sib || !sib.dataset.key) return;
    card.parentNode.insertBefore(card, back ? sib : sib.nextSibling);
    saveOrderFromPage(); keys.focus();
  });
}
// The card on the page now for a repository (cards are redrawn every few seconds).
const cardOf = (key) => [...document.querySelectorAll("[data-key]")].find((c) => c.dataset.key === key);
function renderRepoGroups(state, list) {
  // One card per repository outside a group, and one per repository in each group (copies of one
  // repository can be in different groups, or one in a group and one outside it).
  const groups = new Map();    // key (the repository, or "in:<group>:<repository>") -> {repo, group, cards}
  for (const c of (state.sessions || []).filter(shown)) {
    for (const m of c.members) {                           // a group: a row per member
      const key = c.workspace ? `in:${c.name}:${m.repo}` : m.repo;
      if (!groups.has(key)) groups.set(key, { repo: m.repo, group: c.workspace ? c.name : "", cards: [] });
      groups.get(key).cards.push({ c, m });
    }
  }
  if (filtered && !groups.size) list.append(el("p", { class: "muted", text: "Nothing matches this link." }));
  const rank = repoRank([...groups.keys()]);
  const built = new Map();     // key -> its card, in your order (laid out after, with groups)
  const collapsed = new Set(store.get(COLLAPSED_KEY, []));
  const maximized = new Set(store.get(MAX_KEY, []));
  for (const [key, { repo, cards }] of [...groups].sort((a, b) => rank.indexOf(a[0]) - rank.indexOf(b[0]))) {
    cards.sort((a, b) => a.m.name.localeCompare(b.m.name, undefined, { numeric: true }));
    const [owner, name] = repo.split("/");
    const fold = el("button", { type: "button", class: "collapse", title: `${collapsed.has(repo) ? "Expand" : "Collapse"} (Alt+arrow keys move the card)`,
      "aria-expanded": String(!collapsed.has(repo)), "aria-label": `Collapse ${repo}` });
    fold.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M7 10l5 5 5-5"/></svg>';
    const count = el("span", { class: "muted copy-count", text: `${cards.length} ${cards.length === 1 ? "copy" : "copies"}` });
    const head = el("header", {},
      el("div", { class: "card-title", title: "Drag to reorder" }, fold, trunc(el("h2", { class: "label repo-label", title: repo, "aria-label": repo },
        // the repository's name is what tells cards apart: the owner shrinks (then hides) first
        el("span", { class: "repo-owner", "aria-hidden": "true", text: `${owner}/` }),
        el("span", { class: "repo-short", "aria-hidden": "true", text: name }))), count),
      el("div", { class: "card-actions" }));
    const add = el("button", { type: "button", class: "small desk-only", text: "New copy", title: `Another copy of ${repo}, on a branch you pick` });
    add.addEventListener("click", () => openAddPanel(repo));
    const big = maximized.has(repo);
    const names = cards.filter(({ m }) => !m.removed_at).map(({ m }) => m.name);
    const behind = names.filter((n) => ((copies || {})[n] || {}).behind > 0);
    let all = null;
    if (names.length > 1 && behind.length) {
      all = el("button", { type: "button", class: "small", text: "Update all", title: `Bring your copies of ${repo} up to date with GitHub` });
      if (behind.every((n) => updating.has(n))) { all.disabled = true; all.classList.add("loading"); all.textContent = "Updating…"; }
      all.addEventListener("click", () => updateCopies(behind));
    }
    const more = moreMenu(`More for ${repo}`, [
      { text: "New copy", title: "On a branch you pick", cls: "phone-only", run: () => openAddPanel(repo) },
      { text: "Open on GitHub", href: `https://github.com/${repo}` },
      { text: "Site settings", title: "How this project's site runs",
        run: () => { openRecipes.has(repo) ? openRecipes.delete(repo) : openRecipes.add(repo); toggleRecipe(card, repo); } },
      { text: big ? "Normal width" : "Full width", cls: "desk-only", run: () => setMaximized(card, repo, !big) },
    ], true);
    $(".card-actions", head).append(...(all ? [all] : []), add, more);
    const rows = el("div", { class: "copies" });
    for (const { c, m } of cards) rows.append(renderCopyRow(c, m));
    const card = el("article", { class: `card repo-card${collapsed.has(repo) ? " collapsed" : ""}${big ? " maximized" : ""}`, "data-repo": repo,
      "data-key": key, "data-projects": JSON.stringify(cards.map((x) => x.m.name)) }, head, rows);
    fold.addEventListener("click", () => setCollapsed(card, repo, !card.classList.contains("collapsed")));
    makeDraggable(card, $(".card-title", head), fold, key);
    if (openRecipes.has(repo) && recipePanels.has(repo)) rows.before(recipePanels.get(repo));   // the same panel, not rebuilt
    built.set(key, card);
  }
  // groups (on your list): each one's card where it's ordered, its repositories' cards inside
  const groupCards = (state.sessions || []).filter((c) => c.workspace && shown(c));
  const visibleGroups = groupCards.filter((g) => [...groups.values()].some((x) => x.group === g.name));
  const items = [...[...built.keys()].filter((k) => !groups.get(k).group), ...visibleGroups.map((g) => `group:${g.name}`)];
  const order = repoRank(items);
  for (const key of order) {
    if (!key.startsWith("group:")) { list.append(built.get(key)); continue; }
    const g = groupCards.find((x) => `group:${x.name}` === key);
    const box = groupBox(g);
    for (const [k, x] of groups) if (x.group === g.name) $(".repo-group-cards", box).append(built.get(k));
    list.append(box);
  }
  if (focusGroup) {
    const inp = $(`.repo-group[data-group="${CSS.escape(focusGroup)}"] .group-name`);
    focusGroup = "";
    if (inp) { inp.focus(); inp.select(); }
  }
  if (!groups.size && !state.error && !filtered) {
    list.append(el("p", { class: "muted empty-list", text: "Nothing on your list. Add project adds one from the catalog or from your GitHub." }));
  }
  forgetMergedTabs(state);
}

// A copy an admin gave you (origin given:<login>), until it is cloned: who gave it, the
// person to ask when its clone fails for want of GitHub access.
function givenBy(m) {
  const origin = String(m.origin || "");
  return origin.startsWith("given:") ? el("span", { class: "muted given-by", text: `Given by ${origin.slice(6)}` }) : null;
}

// A name or a note edited in place, instead of node: Enter saves it (save(text) is the
// server's answer), Escape keeps what it was. onBlur: leaving the field saves too.
function editInPlace(node, { value, max, label, title = "", placeholder = "", empty = false, onBlur = false, save }) {
  const input = el("input", { class: "copy-name-edit", value, maxlength: String(max), placeholder, autocomplete: "off",
    enterkeyhint: "done", "aria-label": label, title });
  const fit = () => { input.size = Math.max(6, (input.value || placeholder).length + 1); };
  let sent = false, gone = false, refused = null;
  // once: taking the field out makes it lose the focus, which asks for this again
  const back = () => { if (!gone && input.isConnected) { gone = true; input.replaceWith(node); } };
  const send = async (leaving) => {
    if (sent || gone) return;
    const to = input.value.trim();
    if ((!to && !empty) || to === value || (leaving && to === refused)) { back(); return; }
    sent = true; input.readOnly = true; input.classList.add("saving");
    const r = await save(to);
    if (!r.ok) {
      sent = false; refused = to; input.readOnly = false; input.classList.remove("saving");
      showError(r.error); input.focus();
      return;
    }
    showError((r.notes || []).join("; "));
    input.blur();
    await refresh();
    if (lastState) renderProjects(lastState, true);
  };
  input.addEventListener("input", fit);
  input.addEventListener("click", (e) => e.stopPropagation());
  input.addEventListener("blur", () => { if (onBlur) send(true); else if (!sent) back(); });
  input.addEventListener("keydown", (e) => { if (e.key === "Escape") back(); else if (e.key === "Enter") send(); });
  node.replaceWith(input);
  fit(); input.focus(); input.select();
}
// A copy's name: its folder, its site's address and its settings follow; its site and Claude restart.
function editCopyName(m, nameB) {
  editInPlace(nameB, { value: m.name, max: 63, label: `New name for ${m.name}`,
    title: "Enter renames it: its folder and its site's address follow, and its site and Claude restart. Escape keeps the name.",
    save: (to) => api("/api/projects/rename-copy", { name: m.name, to }) });
}
// A copy's note, a short line saying what it is for: the title of its row.
function editCopyNote(m, titleB) {
  editInPlace(titleB, { value: m.note || "", max: 80, label: `Note for ${m.name}`, placeholder: "What this copy is for", empty: true, onBlur: true,
    title: "Enter saves it. Empty, the row shows the copy's name.", save: (note) => api("/api/projects/note", { name: m.name, note }) });
}
// node, clicked (or Enter on it), edits in place.
function editable(node, label, edit) {
  node.classList.add("copy-name");
  node.tabIndex = 0;
  node.setAttribute("role", "button");
  node.setAttribute("aria-label", label);
  node.addEventListener("click", (e) => { e.stopPropagation(); edit(); });
  node.addEventListener("keydown", (e) => { if (e.key === "Enter" || e.key === "F2") { e.preventDefault(); edit(); } });
}

// ---------------------------------------------------------------- a copy and GitHub
const updating = new Set();      // copies being updated
const rowNotes = new Map();      // copy -> what its last action came to, on its row
const notUpdated = new Map();    // copy -> why its last Update brought nothing
const conflicts = new Map();     // copy -> the files its last Combine stopped at
let fetchErrors = {};            // copy -> why GitHub couldn't be asked about it
const FETCH_MS = 5 * 60 * 1000;  // (the server asks GitHub about a copy at most every 10 minutes)
let fetching = false;
async function fetchCopies() {
  if (fetching) return;
  fetching = true;
  const r = await api("/api/projects/fetch", { name: "" });
  fetching = false;
  if (r.ok === false) return;
  fetchErrors = r.errors || {};
  loadCopies();
}
function rowNote(name, text, ms = 0) {
  if (text) rowNotes.set(name, text); else rowNotes.delete(name);
  if (ms) setTimeout(() => { if (rowNotes.get(name) === text) rowNote(name, ""); }, ms);
  if (lastState) renderProjects(lastState);
}
// Update: a copy gets GitHub's commits when nothing of its own is in the way; otherwise its
// row says why it was left alone.
async function updateCopies(names) {
  showError("");
  const todo = names.filter((n) => !updating.has(n));
  for (const n of todo) { updating.add(n); notUpdated.delete(n); }
  if (lastState) renderProjects(lastState);
  await Promise.all(todo.map(async (n) => {
    const r = await api("/api/projects/update", { name: n });
    updating.delete(n);
    if (!r.ok) notUpdated.set(n, r.error);
    else if (r.skipped) notUpdated.set(n, r.skipped);
  }));
  await loadCopies();
  if (lastState) renderProjects(lastState);
}
const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;
const notOnGitHub = (copy) => [copy.changed > 0 && plural(copy.changed, "file", "files"), copy.ahead > 0 && plural(copy.ahead, "commit", "commits")]
  .filter(Boolean).join(" and ");
const changesPage = (name) => `/changes?name=${encodeURIComponent(name)}`;
// Asks what changed in the copy, for the commit that run makes; run's refusal is shown in
// the dialog, or on the page once the dialog is closed.
function askMessage(m, copy, { title, text, action, doing, run }) {
  const d = el("dialog", { class: "confirm-dialog send-dialog", "aria-labelledby": "send-title" });
  const input = el("input", { type: "text", maxlength: "200", required: "", autocomplete: "off", enterkeyhint: "send" });
  const msg = el("div", { class: "msg bad", hidden: true });
  const cancel = el("button", { type: "button", text: "Cancel" });
  const ok = el("button", { type: "submit", class: "primary", text: action });
  const form = el("form", { method: "dialog" }, el("h2", { id: "send-title", text: title }),
    el("p", {}, `${text} `, el("a", { href: changesPage(m.name), text: "See the changes" })),
    el("label", {}, "What did you change?", input), msg, el("div", { class: "row" }, cancel, ok));
  cancel.addEventListener("click", () => d.close());
  d.addEventListener("close", () => d.remove());
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const message = input.value.trim();
    if (!message || ok.disabled) return;
    busy(ok, true, doing);
    const r = await run(message);
    busy(ok, false);
    if (r.ok) d.close();
    else if (d.isConnected) say(msg, r.error, "bad");
    else showError(`${m.name}: ${r.error}`);
  });
  d.append(form);
  document.body.append(d);
  d.showModal();
  input.focus();
}
// Send to GitHub: the changed files as one commit with the person's message, then the branch.
// Without changed files there is nothing to describe, and the commits go at once.
async function sendCopy(m, copy, b) {
  showError("");
  notUpdated.delete(m.name);
  if (copy.changed) {
    askMessage(m, copy, { title: "Send to GitHub", text: `${notOnGitHub(copy)} in ${m.name} will be sent to the branch ${copy.ref}.`,
      action: "Send", doing: "Sending…", run: async (message) => {
        const r = await api("/api/projects/send", { name: m.name, message });
        loadCopies();
        return r;
      } });
    return;
  }
  working(b, true, "Sending…");
  const r = await api("/api/projects/push", { name: m.name });
  working(b, false);
  if (!r.ok) showError(`${m.name}: ${r.error}`);
  loadCopies();
}
// Combine: GitHub's commits and the copy's own, merged in the copy. Nothing is sent. When
// both changed the same thing nothing is merged, and the row says in which files.
async function combineCopy(m, copy) {
  showError("");
  const run = async (message) => {
    updating.add(m.name);
    notUpdated.delete(m.name);
    conflicts.delete(m.name);
    rowNote(m.name, "");
    const r = await api("/api/projects/combine", { name: m.name, message });
    updating.delete(m.name);
    if (r.ok && r.skipped) notUpdated.set(m.name, r.skipped);
    if (r.ok && (r.conflicts || []).length) conflicts.set(m.name, r.conflicts);
    await loadCopies();
    rowNote(m.name, r.ok && r.combined ? `${plural(r.commits, "update", "updates")} from GitHub combined with this copy.` : "", 10000);
    return r;
  };
  if (copy.changed) {
    askMessage(m, copy, { title: "Combine with GitHub's version", action: "Combine", doing: "Combining…", run,
      text: `${plural(copy.changed, "changed file", "changed files")} in ${m.name} will be committed, then GitHub's updates are added. Nothing is sent to GitHub.` });
    return;
  }
  const r = await run("");
  if (!r.ok) showError(`${m.name}: ${r.error}`);
}
// Hands the conflicts to the copy's Claude, and opens its terminal to follow it.
async function resolveCopy(m, b) {
  if (agentSignedIn.claude === false) { openSignin("claude"); return; }
  showError("");
  working(b, true, "Asking Claude…");
  const r = await api("/api/projects/resolve", { name: m.name });
  working(b, false);
  if (!r.ok) { showError(`${m.name}: ${r.error}`); return; }
  if (r.sent) { conflicts.delete(m.name); renderProjects(); }
  else showError(`${m.name}: Claude has a question for you first. Answer it in its terminal, then choose Resolve with Claude again.`);
  openAgent(r.session, r.session, "claude");
}
// The files a Combine stopped at.
function conflictNote(m) {
  const files = conflicts.get(m.name), shown = files.slice(0, 3).join(", ") + (files.length > 3 ? ` and ${files.length - 3} more` : "");
  const claude = agentsInfo.agents.some((a) => a.id === "claude") && agentInstalled.claude !== false;
  const b = claude ? el("button", { type: "button", class: "small", text: "Resolve with Claude", title: "Claude combines them and shows you the result; nothing is sent to GitHub" }) : null;
  if (b) b.addEventListener("click", () => resolveCopy(m, b));
  return el("div", { class: "copy-line copy-todo" },
    el("span", { class: "rc-note", role: "status", text: `Not combined: GitHub and this copy changed the same lines in ${shown}.` }), b);
}
// How the copy compares with GitHub: a line per thing to do about it, none when they match.
// An admin viewing as the person can update it; what is in it is only the person's to read or send.
function gitHubLines(m, copy) {
  const lines = [];
  const line = (text, b) => lines.push(el("div", { class: "copy-line copy-todo" }, text, b));
  const mine = notOnGitHub(copy);
  const both = copy.behind > 0 && mine && !me.actor;      // neither Update nor Send works before they are combined
  if (both) {
    const b = el("button", { type: "button", class: "small", text: "Combine", title: `Add GitHub's updates to ${m.name} and keep its own work` });
    if (updating.has(m.name)) { b.textContent = "Combining…"; b.disabled = true; b.classList.add("loading"); }
    b.addEventListener("click", () => combineCopy(m, copy));
    line(el("span", {}, `${plural(copy.behind, "update", "updates")} available, `,
      el("a", { href: changesPage(m.name), text: `${mine} not on GitHub`, title: "See the changes" })), b);
    if (conflicts.has(m.name)) lines.push(conflictNote(m));
  } else if (copy.behind > 0) {
    const b = el("button", { type: "button", class: "small", text: "Update", title: `Get GitHub's newest version into ${m.name}` });
    if (updating.has(m.name)) { b.textContent = "Updating…"; b.disabled = true; b.classList.add("loading"); }
    b.addEventListener("click", () => updateCopies([m.name]));
    line(el("span", { text: `${plural(copy.behind, "update", "updates")} available` }), b);
  }
  if (copy.behind > 0 && notUpdated.has(m.name)) lines.push(el("div", { class: "rc-note", role: "status", text: `${both ? "Not combined" : "Not updated"}: ${notUpdated.get(m.name)}` }));
  if (mine && !both) {
    const text = `${mine} not on GitHub`;
    if (me.actor) line(el("span", { text }), null);
    else {
      const b = el("button", { type: "button", class: "small", text: "Send to GitHub" });
      b.addEventListener("click", () => sendCopy(m, copy, b));
      line(el("a", { href: changesPage(m.name), text, title: "See the changes" }), b);
    }
  }
  if (rowNotes.has(m.name)) lines.push(el("div", { class: "rc-note", role: "status", text: rowNotes.get(m.name) }));
  if (fetchErrors[m.name]) lines.push(trunc(el("div", { class: "rc-note", text: `Can't check GitHub for updates: ${fetchErrors[m.name]}` })));
  return lines;
}
// A day as people write it: the year only when it isn't this one.
function dayText(t) {
  const d = new Date(t * 1000);
  return d.toLocaleDateString([], { month: "short", day: "numeric", ...(d.getFullYear() === new Date().getFullYear() ? {} : { year: "numeric" }) });
}
const onMain = (copy) => (copy.main_branch ? copy.ref === copy.main_branch : ["main", "master"].includes(copy.ref));

function renderCopyRow(c, m = c.members[0]) {
  if (m.removed_at) return renderRemovedRow(m);
  const copy = (copies || {})[m.name] || {};
  const g = copyAsGit(copy);
  const row = el("div", { class: "copy-row", "data-name": m.name });
  const busyNow = cloning.has(m.name) || (copy.clone || {}).cloning;
  const here = g.exists && !busyNow;
  // The title is the copy's note, its name under it; without a note, its name.
  const nameB = el(m.note ? "span" : "b", { text: m.name });
  const titleB = m.note ? el("b", { text: m.note }) : nameB;
  const title = trunc(el("div", { class: "copy-title", title: m.note || m.name }, titleB));
  const actions = el("div", { class: "card-actions" });
  const about = el("div", { class: "copy-line copy-about muted" });
  const fact = (...kids) => { if (about.childElementCount) about.append(el("span", { "aria-hidden": "true", text: "·" })); about.append(...kids); };
  if (m.note) fact(nameB);
  const main = el("div", { class: "copy-main" });        // its site, then the agent buttons
  const sv = el("div", { class: "rc serve" });
  const more = [];
  const renames = here && !c.workspace;
  if (renames) editable(nameB, `${m.name}: rename`, () => editCopyName(m, nameB));
  if (m.note) editable(titleB, `${m.note}: edit the note`, () => editCopyNote(m, titleB));
  const names = [
    { text: m.note ? "Edit note…" : "Add a note…", title: m.note ? "" : "What this copy is for", run: () => editCopyNote(m, titleB) },
    ...(renames ? [{ text: "Rename…", title: "Its folder and its site's address follow", run: () => editCopyName(m, nameB) }] : []),
  ];
  if (busyNow) {
    const b = el("button", { type: "button", class: "primary open-claude loading", text: cloneText(copy.clone) });
    b.disabled = true; b.title = "This continues if you close the page";
    actions.append(b);
    fact(el("span", { text: "Copying from GitHub…" }));
    if (givenBy(m)) fact(givenBy(m));
  } else if (!g.exists) {
    const b = el("button", { type: "button", class: "primary", text: "Get my copy", title: "Copies it from GitHub into your ~/projects" });
    b.addEventListener("click", () => getCopies([m]));
    actions.append(b);
    if (copy.clone && copy.clone.failed) fact(el("span", { text: `The last try failed: ${copy.clone.failed}` }));
    if (givenBy(m)) fact(givenBy(m));
    more.push(...names);
    // nothing in ~/projects yet: it can come off the list
    if (!c.workspace && copies !== null) more.push("-", { text: "Remove from my list…", run: () => removeCopy(m) });
  } else {
    if (!onMain(copy)) fact(trunc(el("code", { class: "ref", text: g.ref || "?", title: `On the branch ${g.ref || "?"}` })));
    if (copy.commit_at) {
      fact(el("span", { text: `changed ${dayText(copy.commit_at)}`, title: g.commit ? `${g.commit.subject} · ${g.commit.when}` : "" }));
    }
    const site = siteActions(row, m, copy);
    if (site.main) main.append(site.main);
    main.append(agentButtons(c.name, c.workspace ? c.label : m.name));
    renderServe(sv, row, m, copy);
    more.push({ text: "Terminal", title: "In this copy's folder", run: () => openTerminal(`~sh:${m.name}`, `${m.name} · terminal`) });
    if (copy.checks && copy.checks.checks.length) more.push({ text: "Checks", title: "This copy's tests and other checks", run: () => toggleChecks(row, m.name) });
    more.push({ text: `Branch: ${g.ref || "?"}${g.commit ? ` (${g.commit.sha})` : ""}`,
      ...(me.actor ? { disabled: true } : { title: "Its commits and changes", href: changesPage(m.name) }) });
    more.push("-", ...names);
    if (site.items.length) more.push("-", ...site.items);
    // (its dialog checks first what would be lost)
    if (!c.workspace) more.push("-", { text: "Remove my copy…", title: "Checks first that all of it is on GitHub", run: () => removeMyCopy(m) });
  }
  if (more.length) actions.append(moreMenu(`More for ${m.name}`, more, true));
  const rc = el("div", { class: "rc" });
  renderRc(rc, c, m, true);
  const ck = el("div", { class: "rc checks-line" });
  renderChecksLine(ck, row, m, copy);
  // Declared secrets with no value (yours, a shared one, or your Doppler token's): set in Settings → Secrets.
  const missing = copy.exists && (copy.missing_secrets || []).length
    ? el("div", { class: "rc-note sec-missing" }, el("a", { href: "/settings#secrets",
      text: `Missing secrets: ${copy.missing_secrets.join(", ")}`, title: "Set them in Settings → Secrets" }))
    : null;
  row.append(...[el("div", { class: "copy-head" }, title, actions), about.childElementCount ? about : null, ...(here ? gitHubLines(m, copy) : []),
    here ? main : null, missing, sv.childElementCount ? sv : null, rc, ck].filter(Boolean));
  if (optionPanels.has(m.name)) row.append(optionPanels.get(m.name));   // the same panel, not rebuilt
  if (checkPanels.has(m.name)) row.append(checkPanels.get(m.name));
  if (errorPanels.has(m.name)) row.append(errorPanels.get(m.name));
  return row;
}

// A copy's named entry points ([links] in its .tinyguy.toml), on its own site.
function siteLinks(site, links) {
  const nav = el("div", { class: "site-links" });
  links.forEach(([path, desc], i) => {
    if (i) nav.append(el("span", { class: "muted", text: " · " }));
    nav.append(el("a", { href: site + path, target: "_blank", rel: "noopener", title: path, text: desc }));
  });
  return nav;
}

// The copy's dev site: https://<copy>-<you>.<domain>, run by tinyguy-serve@<copy>.
// Its state: sick is running without an answer (its health path, or any page when it has none).
function siteState(copy) {
  const st = copy.serve || "inactive";
  return { st, running: ["active", "activating", "reloading"].includes(st), sick: st === "active" && copy.health === "bad" };
}
// Its button on the row (Open site, or Start site), and the rest for the row's ⋯ menu.
function siteActions(row, m, copy) {
  if (copy.serve_kind === "none") return { main: null, items: [] };
  const { st, running } = siteState(copy);
  const serve = (on, label) => async (b) => {
    working(b, true, label);
    const r = await api("/api/projects/serve", { name: m.name, on });
    working(b, false);
    if (!r.ok) showError(r.error); else loadCopies();
  };
  let main = null;
  if (st === "active") {
    // the first link (the repository's main entry point), else the site's root
    if (copy.site) {
      main = el("a", { class: "button small", href: copy.site + ((copy.links || [])[0] || ["/"])[0], target: "_blank", rel: "noopener",
        text: "Open site", title: copy.site.replace(/^https:\/\//, "") });
    }
  } else if (running || st === "deactivating") {
    main = el("button", { type: "button", class: "small loading", disabled: true, text: running ? "Starting…" : "Stopping…" });
  } else {
    main = el("button", { type: "button", class: "small", text: "Start site" });
    main.addEventListener("click", () => serve("on", "Starting…")(main));
  }
  const items = [{ text: "Site options", title: "Settings this copy's site starts with", run: () => toggleOptions(row, m.name) }];
  if (running) items.push({ text: "Restart site", run: serve("restart", "Restarting…") }, { text: "Stop site", run: serve("off", "Stopping…") });
  items.push({ text: "Site logs", run: () => openTerminal(`~log:${m.name}`, `${m.name} · site log`) });
  if (copy.errors_declared) items.push({ text: "Site errors", title: "Read from its logs", run: () => toggleErrors(row, m.name) });
  if (running && copy.migrate) {
    items.push({ text: "Run migrations", title: copy.migrate, run: async (b) => {
      working(b, true);
      const r = await api("/api/projects/migrate", { name: m.name });
      working(b, false);
      showError(r.ok ? "" : `${m.name}: ${r.error}`);
      if (r.ok) rowNote(m.name, "Migrations finished", 5000);
    } });
  }
  if (copy.reset) {
    const now = resetting.has(m.name);
    items.push({ text: now ? "Resetting data…" : "Reset data…", disabled: now, title: copy.reset, run: (b) => resetData(b, m, copy, running) });
  }
  return { main, items };
}
// What the row says about the site: its links while it runs, and what is wrong with it.
function renderServe(box, row, m, copy) {
  if (copy.serve_kind === "none") { box.append(el("span", { class: "muted", text: "This project has no site" })); return; }
  const { st, running, sick } = siteState(copy);
  const button = (text, run) => { const b = el("button", { type: "button", class: "errors-link", text }); b.addEventListener("click", run); return b; };
  if (sick || st === "failed") {
    const why = st === "failed" ? "The site stopped with an error" : `The site isn't responding${copy.health_path ? ` (${copy.health_path})` : ""}`;
    box.append(el("div", { class: "rc-state" }, dot(sick ? "warn" : "bad"), `${why} `,
      button("Show the log", () => openTerminal(`~log:${m.name}`, `${m.name} · site log`))));
  }
  if (copy.site && running && (copy.links || []).length) box.append(siteLinks(copy.site, copy.links));
  if (copy.errors > 0) {        // errors since the copy last started; no line when there are none
    box.append(el("div", { class: "errors-line" }, dot("bad"), button(`Errors: ${copy.errors} since it started`, () => toggleErrors(row, m.name))));
  }
  if (copy.serve_note && st !== "active") box.append(el("div", { class: "rc-note", text: copy.serve_note }));
}

// Reset data: the repository's reset command, after an in-page confirmation (lib/tinyguy/serve.py
// reset; a copy that isn't running starts first). The list is redrawn while it runs, so the
// copies being reset are kept here.
const resetting = new Set();
async function resetData(b, m, copy, running) {
  const yes = await confirmTyped({
    title: `Reset ${m.name}'s data?`,
    body: `This copy's data is replaced with the data it had just after seeding (${copy.reset}). `
      + `Changes you made to it since are lost. The code and your other copies aren't changed.`
      + (running ? "" : " The copy's site starts first."),
    word: m.name, action: "Reset data",
  });
  if (!yes) return;
  resetting.add(m.name);
  working(b, true, "Resetting data…");
  const r = await api("/api/projects/reset", { name: m.name });
  resetting.delete(m.name);
  working(b, false);
  if (!r.ok) { showError(`${m.name}: ${r.error}`); loadCopies(); return; }
  showError("");
  loadCopies();
}

// A copy's errors: what its .tinyguy.toml's [errors] names (files in the copy, compose
// services' output), read when this opens, grouped by message, newest first.
const errorPanels = new Map();

async function toggleErrors(row, name) {
  const open = errorPanels.get(name);
  if (open) { open.remove(); errorPanels.delete(name); return; }
  const panel = el("div", { class: "recipe errors" }, el("p", { class: "muted", text: "Reading errors…" }));
  errorPanels.set(name, panel);
  row.append(panel);
  await fillErrors(panel, name);
}

async function fillErrors(panel, name) {
  const r = await api(`/api/projects/errors?name=${encodeURIComponent(name)}`);
  const again = el("button", { type: "button", class: "rc-switch", text: "Read again" });
  again.addEventListener("click", async () => { working(again, true, "Reading…"); await fillErrors(panel, name); });
  panel.replaceChildren(el("div", { class: "errors-head" }, el("h3", { text: "Errors" }), again));
  if (!r.ok) { panel.append(el("p", { class: "msg bad", text: r.error })); return; }
  if (!r.declared) {
    panel.append(el("p", { class: "muted" }, "The repository's .tinyguy.toml doesn't say where its errors appear. ",
      el("a", { href: "/docs/repo-config#errors-where-errors-appear", target: "_blank", rel: "noopener", text: "Declaring [errors]" })));
    for (const n of r.notes || []) panel.append(el("p", { class: "rc-note", text: n }));
    return;
  }
  const mb = Math.round(r.read_bytes / 1048576);
  panel.append(el("p", { class: "muted", text: `From the last ${mb} MB of ${r.sources.join(", ")}, newest first.` }));
  if (!r.groups.length) panel.append(el("p", { text: "No errors." }));
  const list = el("ol", { class: "err-list" });
  for (const g of r.groups) {
    const when = g.last_seen ? new Date(g.last_seen * 1000) : null;
    const seen = when ? el("span", { text: `last ${ago(when.toISOString())}`, title: when.toLocaleString() }) : null;
    const meta = el("div", { class: "muted err-meta" }, `${g.level} · ${g.source} · `, ...(seen ? [seen, " · "] : []),
      g.count === 1 ? "once" : `${g.count} times`);
    const item = el("li", { class: "err" }, el("div", { class: "err-msg", text: g.message }), meta);
    if (g.detail.length) item.append(el("details", {}, el("summary", { text: "Stack trace" }), el("pre", { class: "err-trace", text: g.detail.join("\n") })));
    list.append(item);
  }
  if (r.groups.length) panel.append(list);
  for (const n of r.notes || []) panel.append(el("p", { class: "rc-note", text: n }));
}

// Doppler for this repository: what its scripts read, and which token your copies use
// (tokens are managed under Settings → Doppler tokens).
function renderDoppler(repo, dop) {
  const refs = dop.refs.join(", ");
  const u = dop.using;
  const status = u ? `Your copies use the token "${u.name}" (${u.mine ? "yours" : u.owner}, ${u.shared ? "shared" : "private"}) for ${refs}.`
    : `Its scripts read ${refs}. No token is applied to your copies.`;
  return el("div", { class: "doppler" }, el("h4", { text: "Doppler" }),
    el("p", {}, dot(u ? "ok" : "warn"), status, " ",
      el("a", { href: "/settings#doppler", text: u ? "Doppler tokens" : "Add or apply a token" })));
}

// A copy's checks ([checks] in its .tinyguy.toml: tests, a linter, …). The copy's line
// shows them only while they run, or when a required check failed on its last result
// (passing shows nothing); the Checks panel runs them and shows each one's last result.
const checkPanels = new Map();
const openCheckDetails = new Set();     // "<copy>:<check>": output shown, kept across redraws
const RESULT_TEXT = { passed: "passed", failed: "failed", "timed out": "timed out", "not run": "not run",
  running: "running", waiting: "waiting", stopped: "stopped before it finished" };
const FAILED_RESULTS = ["failed", "timed out", "not run"];

function fmtSeconds(s) {
  if (s == null) return "";
  if (s < 60) return `${Math.round(s * 10) / 10} s`;
  const m = Math.floor(s / 60), r = Math.round(s % 60);
  return m < 60 ? `${m} min${r ? ` ${r} s` : ""}` : `${Math.floor(m / 60)} h${m % 60 ? ` ${m % 60} min` : ""}`;
}

function renderChecksLine(box, row, m, copy) {
  const ck = copy.checks;
  if (!copy.exists || !ck || !ck.checks.length || (!ck.running && !ck.failed_required.length)) { box.hidden = true; return; }
  const show = el("a", { href: `#checks-${m.name}`, text: ck.running ? "Show" : "Result" });
  show.addEventListener("click", (e) => { e.preventDefault(); openChecks(row, m.name); });
  if (ck.running) {
    const names = (ck.run && ck.run.names) || [];
    const i = names.indexOf(ck.current);
    const text = ck.current ? `Checks: running ${ck.current}${names.length > 1 && i >= 0 ? ` (${i + 1} of ${names.length})` : ""}` : "Checks: starting";
    box.append(el("span", { class: "rc-state" }, dot("warn"), text), " ", show);
  } else {
    box.append(el("span", { class: "rc-state" }, dot("bad"), `Required check failed: ${ck.failed_required.join(", ")}`), " ", show);
  }
}

function toggleChecks(row, name) {
  const open = checkPanels.get(name);
  if (open) { open.remove(); checkPanels.delete(name); closeChecksStream(open); clearTimeout(open.pollTimer); return; }
  openChecks(row, name);
}

async function openChecks(row, name) {
  let panel = checkPanels.get(name);
  if (!panel) {
    panel = el("div", { class: "recipe options checks", id: `checks-${name}` }, el("p", { class: "muted", text: "Reading checks…" }));
    checkPanels.set(name, panel);
    // the row on the page now (the list is redrawn every few seconds)
    (document.querySelector(`.copy-row[data-name="${CSS.escape(name)}"]`) || row).append(panel);
    await fillChecks(panel, name);
  }
  panel.scrollIntoView({ behavior: scrollBehavior(), block: "nearest" });
}

// While checks run, the panel follows /api/projects/checks/stream, which sends the
// checks each time they change and ends once they stop; where the stream fails, the
// panel reads /api/projects/checks every 3 s instead.
let checksStreamBroken = !window.EventSource;

function closeChecksStream(panel) {
  if (panel.stream) { panel.stream.close(); panel.stream = null; }
}

function followChecks(panel, name) {
  if (panel.stream) return;
  const poll = () => {
    if (checkPanels.get(name) !== panel) return;
    if (document.hidden) { panel.pollTimer = setTimeout(poll, 3000); return; }
    fillChecks(panel, name);
  };
  if (checksStreamBroken) { panel.pollTimer = setTimeout(poll, 3000); return; }
  const es = new EventSource(`/api/projects/checks/stream?name=${encodeURIComponent(name)}`);
  let fails = 0;
  panel.stream = es;
  es.addEventListener("checks", (e) => {
    fails = 0;
    if (checkPanels.get(name) !== panel) { closeChecksStream(panel); return; }
    let r;
    try { r = JSON.parse(e.data); } catch { return; }
    drawChecks(panel, name, r);
  });
  es.addEventListener("end", () => { if (panel.stream === es) closeChecksStream(panel); });
  es.onerror = () => {
    if (es.readyState !== EventSource.CLOSED && ++fails < 3) return;    // EventSource reconnects
    if (panel.stream === es) closeChecksStream(panel);
    checksStreamBroken = true;
    panel.pollTimer = setTimeout(poll, 3000);
  };
}

// A hidden page closes its streams; shown again, each open panel reads its checks anew.
document.addEventListener("visibilitychange", () => {
  for (const [name, panel] of checkPanels) {
    if (document.hidden) { if (panel.stream) { closeChecksStream(panel); panel.dataset.resume = "1"; } }
    else if (panel.dataset.resume) { panel.dataset.resume = ""; fillChecks(panel, name); }
  }
});

async function fillChecks(panel, name, note, soon = false) {
  const r = await api(`/api/projects/checks?name=${encodeURIComponent(name)}`);
  drawChecks(panel, name, r, note, soon);
}

function drawChecks(panel, name, r, note, soon = false) {
  if (checkPanels.get(name) !== panel) return;           // closed meanwhile
  panel.replaceChildren();
  if (!r.ok) { closeChecksStream(panel); panel.append(el("p", { class: "msg bad", text: r.error })); return; }
  // while they run (or just after Run: the job takes a moment to start), read them again
  clearTimeout(panel.pollTimer);              // one reader per panel
  if (r.running) followChecks(panel, name);
  else {
    closeChecksStream(panel);
    if (soon) panel.pollTimer = setTimeout(() => { if (checkPanels.get(name) === panel) fillChecks(panel, name); }, 1500);
  }
  if (panel.dataset.running === "1" && !r.running) loadCopies();    // the copy's line: the new result
  panel.dataset.running = r.running ? "1" : "";
  const msg = el("div", { class: "msg", hidden: !note, text: note || "" });
  const act = (body, label) => async (b) => {
    working(b, true, label);
    const x = await api("/api/projects/checks", { name, ...body });
    working(b, false);
    if (!x.ok) { say(msg, x.error, "bad"); return; }
    await fillChecks(panel, name, "", body.action === "run");
    loadCopies();
  };
  const head = el("div", { class: "checks-head" }, el("h3", { text: "Checks" }));
  if (r.running) head.append(actionRow(`Checks: ${name}`, [{ text: "Stop", title: "Stop the checks; the one running is stopped with everything it started", primary: true, run: act({ action: "stop" }, "Stopping…") }]));
  else if (r.checks.length) head.append(actionRow(`Checks: ${name}`, [{ text: "Run checks", title: "Every check, in order, one at a time", primary: true, run: act({ action: "run" }, "Starting…") }]));
  panel.append(head);
  const required = r.checks.filter((c) => c.required).map((c) => c.name);
  panel.append(el("p", { class: "muted" }, required.length
    ? `Work in this copy counts as done when ${required.length === 1 ? "the required check passes" : "every required check passes"}. `
    : "No check is required. ",
    el("a", { href: "/docs/repo-config#checks-tests-and-other-checks", target: "_blank", rel: "noopener", text: "Writing checks" })));
  if (r.error) panel.append(el("p", { class: "msg bad", text: `.tinyguy.toml: ${r.error}` }));
  if (!r.running && r.run && r.run.stopped) panel.append(el("p", { class: "muted", text: r.run.stopped_at ? `The last run was stopped during ${r.run.stopped_at}.` : "The last run was stopped." }));
  const list = el("div", { class: "opt-list" });
  for (const c of r.checks) {
    const res = c.result;
    const item = el("div", { class: "opt check" });
    const top = el("div", { class: "opt-name" }, el("b", { text: c.name }), c.required ? el("span", { class: "muted", text: " · required" }) : null);
    if (!r.running) {
      const one = el("button", { type: "button", class: "rc-switch", text: "Run", title: `Run ${c.name} only` });
      one.addEventListener("click", () => act({ action: "run", check: c.name }, "Starting…")(one));
      top.append(" ", one);
    }
    item.append(top, el("div", {}, el("code", { class: "check-run", text: c.run })));
    const facts = [];
    if (c.needs === "site") facts.push("starts the site first and waits for it");
    facts.push(`timeout ${fmtSeconds(c.timeout)}${c.timeout_lowered ? " (this Tiny Guy's limit)" : ""}`);
    if (c.report) facts.push(`report ${c.report}`);
    item.append(el("div", { class: "muted", text: facts.join(" · ") }));
    if (!res) {
      item.append(el("div", { class: "muted", text: "Not run yet." }));
    } else {
      const bad = FAILED_RESULTS.includes(res.status), live = res.status === "running" || res.status === "waiting";
      const parts = [RESULT_TEXT[res.status] || res.status];
      if (res.status === "failed" && res.exit != null) parts[0] += ` (exit ${res.exit})`;
      if (!live && res.duration) parts.push(fmtSeconds(res.duration));
      if (!live && res.finished) parts.push(ago(new Date(res.finished * 1000).toISOString()));
      item.append(el("div", { class: "check-result" }, bad || live ? dot(bad ? "bad" : "warn") : null, parts.join(" · ")));
      if (res.note && res.status !== "waiting") item.append(el("div", { class: bad ? "rc-note" : "muted", text: res.note }));
      else if (res.status === "waiting" && res.note) item.append(el("div", { class: "muted", text: `${res.note[0].toUpperCase()}${res.note.slice(1)}…` }));
      const rep = res.report;
      if (rep) {
        if (rep.note) item.append(el("div", { class: "muted", text: `${rep.path}: ${rep.note}` }));
        else {
          item.append(el("div", { class: "muted", text: `${rep.path}: ${rep.total} ${rep.total === 1 ? "test" : "tests"}, ${rep.failed} failed` }));
          if (rep.cases.length) {
            const ul = el("ul", { class: "check-cases" });
            for (const k of rep.cases) {
              const li = el("li", {}, el("code", { text: k.classname ? `${k.classname} › ${k.name}` : k.name }),
                k.message ? ` ${k.message}` : "");
              if (k.text) li.append(el("details", {}, el("summary", { text: k.kind === "error" ? "Error" : "Failure" }), el("pre", { class: "toml", text: k.text })));
              ul.append(li);
            }
            item.append(ul);
            if (rep.failed > rep.cases.length) item.append(el("div", { class: "muted", text: `and ${rep.failed - rep.cases.length} more` }));
          }
        }
      }
      if (res.tail) {
        const key = `${name}:${c.name}`;
        const d = el("details", { open: openCheckDetails.has(key) }, el("summary", { text: "Output (its last lines)" }), el("pre", { class: "toml check-tail", text: res.tail }));
        d.addEventListener("toggle", () => { if (d.open) openCheckDetails.add(key); else openCheckDetails.delete(key); });
        item.append(d);
      }
    }
    list.append(item);
  }
  panel.append(list, msg);
}

// A copy's options: named settings its site starts with (environment variables). The
// repository's .tinyguy.toml may declare them (label, choices, default); values are set
// here for the whole repository, this branch, or just this copy (the most specific wins),
// kept on this server, never in the repository. See /docs/repo-config#options.
const optionPanels = new Map();

async function toggleOptions(row, name) {
  const open = optionPanels.get(name);
  if (open) { open.remove(); optionPanels.delete(name); return; }
  const panel = el("div", { class: "recipe options" }, el("p", { class: "muted", text: "Reading options…" }));
  optionPanels.set(name, panel);
  row.append(panel);
  await fillOptions(panel, name);
}

async function fillOptions(panel, name, note) {
  const r = await api(`/api/projects/options?name=${encodeURIComponent(name)}`);
  panel.replaceChildren();
  if (!r.ok) { panel.append(el("p", { class: "msg bad", text: r.error })); return; }
  const LEVELS = [["copy", "This copy"], ["branch", r.branch ? `Branch ${r.branch}` : "Branch"], ["repo", "Whole repository"]];
  const whereFrom = (src) => src === "default" ? "the default" : src === "copy" ? "set on this copy"
    : src === "repository" ? "set for the repository" : `set for ${src}`;
  panel.append(el("h3", { text: "Options" }),
    el("p", { class: "muted" }, "Environment variables for this site. The most specific level applies. ",
      el("a", { href: "/docs/repo-config#options-settings-a-copy-starts-with", target: "_blank", rel: "noopener", text: "Declaring options" })));
  if (r.error) panel.append(el("p", { class: "msg bad", text: r.error }));
  const msg = el("div", { class: "msg", hidden: !note, text: note || "" });
  if (note) msg.className = "msg ok";
  const save = async (level, key, value) => {
    const x = await api("/api/projects/option", { name, level, key, value });
    if (!x.ok) { say(msg, x.error, "bad"); return; }
    const restart = x.restart ? `Restart ${x.restart}` : "Restart the site";
    await fillOptions(panel, name, `Saved. ${restart} for it to take effect${level === "copy" ? "" : " (on each copy it applies to)"}.`);
  };
  const control = (o, cur, onPick) => {
    if (o && (o.type === "bool" || o.type === "choice")) {
      const sel = el("select", {}, ...o.choices.map((c) => el("option", { value: c, text: c === "" ? "(empty)" : c, selected: c === cur })));
      sel.addEventListener("change", () => onPick(sel.value));
      const ok = el("button", { type: "button", class: "rc-switch", text: "Save" });
      ok.addEventListener("click", () => onPick(sel.value));
      return el("span", { class: "opt-ctl" }, sel, " ", ok);
    }
    const inp = el("input", { type: "text", value: cur ?? "", spellcheck: "false", autocapitalize: "off", autocomplete: "off", autocorrect: "off", maxlength: "500", enterkeyhint: "done", "aria-label": "Value" });
    inp.addEventListener("keydown", (e) => { if (e.key === "Enter") onPick(inp.value); });
    const ok = el("button", { type: "button", class: "rc-switch", text: "Save" });
    ok.addEventListener("click", () => onPick(inp.value));
    return el("span", { class: "opt-ctl" }, inp, " ", ok);
  };
  const names = [...new Set([...Object.keys(r.declared), ...Object.keys(r.effective)])];
  // one block per option, stacked, so it fits a narrow card: what it is, its value now,
  // then a line per level (most specific first) with its value or "Set…"
  const list = el("div", { class: "opt-list" });
  for (const k of names) {
    const o = r.declared[k], e = r.effective[k] || { value: "", source: "default" };
    const item = el("div", { class: "opt" },
      el("div", { class: "opt-name" }, el("b", { text: o ? o.label : k }), " ", el("code", { text: k })),
      o && o.help ? el("div", { class: "muted", text: o.help }) : null,
      !o ? el("div", { class: "muted", text: "Not declared by the repository." }) : null,
      el("div", { class: "opt-now" }, "Current value: ", el("code", { text: e.value === "" ? "(empty)" : e.value }),
        el("span", { class: "muted", text: ` (${whereFrom(e.source)})` })));
    for (const [lv, label] of LEVELS) {
      if (lv === "branch" && !r.branch) continue;
      const set = Object.prototype.hasOwnProperty.call(r.levels[lv] || {}, k);
      const cell = el("span", { class: "opt-val" });
      if (lv !== "copy" && (!r.may_set_shared || !o)) {
        // Branch and repository values: set by admins, for options the repository declares;
        // they reach copies whose folder is a clone of it. Others see them.
        if (!set) continue;
        cell.append(el("code", { text: r.levels[lv][k] === "" ? "(empty)" : r.levels[lv][k] }));
      } else if (set) {
        const clear = el("button", { type: "button", class: "rc-switch", text: "Clear", title: "Use the value from the next level" });
        clear.addEventListener("click", () => save(lv, k, null));
        cell.append(control(o, r.levels[lv][k], (v) => save(lv, k, v)), " ", clear);
      } else {
        const setBtn = el("button", { type: "button", class: "rc-switch", text: "Set…" });
        setBtn.addEventListener("click", () => cell.replaceChildren(control(o, e.value, (v) => save(lv, k, v))));
        cell.append(setBtn);
      }
      item.append(el("div", { class: "opt-level" }, el("span", { class: "opt-lv", text: label }), cell));
    }
    list.append(item);
  }
  if (names.length) panel.append(list);
  else panel.append(el("p", { class: "muted", text: "This repository declares no options, and none are set." }));
  // a free-form variable (works for any repository; its commands decide what it means)
  const f = el("form", { class: "opt-add" });
  const key = el("input", { name: "key", placeholder: "NAME", spellcheck: "false", autocapitalize: "characters", autocomplete: "off", autocorrect: "off",
    required: true, pattern: "[A-Z][A-Z0-9_]*", size: "18", "aria-label": "Variable name" });
  const val = el("input", { name: "value", placeholder: "value", spellcheck: "false", autocapitalize: "off", autocomplete: "off", autocorrect: "off",
    size: "18", "aria-label": "Variable value", enterkeyhint: "done" });
  // Variables the repository doesn't declare are for this copy only.
  f.append(el("span", { class: "muted", text: "Add a variable to this copy:" }), key, val, el("button", { type: "submit", class: "rc-switch", text: "Add" }));
  f.addEventListener("submit", (e) => { e.preventDefault(); save("copy", key.value.trim(), val.value); });
  panel.append(f, msg);
}

// The repository's site settings: what was worked out, and from what. Read-only;
// a repository pins it down with a .tinyguy.toml (shown, ready to copy).
// Open panels are kept (not rebuilt) across the dashboard's redraws, so what you're
// typing stays put; they're read again only when opened, or after you save.
const recipePanels = new Map();
async function toggleRecipe(card, repo, reload = false) {
  let panel = $(".recipe", card);
  if (panel && !reload) { panel.remove(); recipePanels.delete(repo); return; }
  if (panel) panel.remove();
  panel = el("div", { class: "recipe" }, el("p", { class: "muted", text: "Reading how it runs…" }));
  recipePanels.set(repo, panel);
  $(".copies", card).before(panel);
  const r = await api(`/api/projects/recipe?repo=${encodeURIComponent(repo)}`);
  panel.replaceChildren();
  if (!r.ok) { panel.append(el("p", { class: "msg bad", text: r.error })); return; }
  if (!r.describe) { panel.append(el("p", { class: "muted", text: r.note || "Nothing to show." })); return; }
  const d = r.describe, rc = d.recipe;
  const specLink = () => el("a", { href: "/docs/repo-config", target: "_blank", rel: "noopener", text: "how to write a .tinyguy.toml" });
  // x- names in the file: another host's settings, which this Tiny Guy skips (information, not a warning)
  const otherHosts = () => (d.ignored || []).length ? [el("p", { class: "muted", text: `For other hosts (not used here): ${d.ignored.join(", ")}` })] : [];
  // [checks]: each copy's Checks button runs them
  const checksList = () => {
    if (!(d.checks || []).length) return [];
    const ul = el("ul", { class: "recipe-links" });
    for (const c of d.checks) {
      const facts = [];
      if (c.required) facts.push("required");
      if (c.needs === "site") facts.push("needs the site");
      if (c.report) facts.push(`report ${c.report}`);
      facts.push(c.timeout_written > d.check_timeout.max
        ? `timeout ${c.timeout_written} s, lowered to ${c.timeout} s (this Tiny Guy's limit)`
        : `timeout ${c.timeout} s${c.timeout_written ? "" : " (the default)"}`);
      ul.append(el("li", {}, el("b", { text: c.name }), " ", el("code", { text: c.run }), el("span", { class: "muted", text: ` · ${facts.join(" · ")}` })));
    }
    return [el("p", { class: "muted", text: `Checks (each copy's Checks button runs them, in this order, in ${rc.dir === "." ? "the top-level folder" : rc.dir}):` }), ul];
  };
  if (!d.configured) {
    panel.append(el("h3", { text: "Site settings · not served" }),
      el("p", {}, `${rc.source}. Copies of it work as code (clone, Claude, terminal) without a site. To serve it, the repository commits a `,
        el("code", { text: ".tinyguy.toml" }), " (", specLink(), ")."), ...checksList(), ...otherHosts());
    return;
  }
  const kinds = { scripts: "its own scripts (Docker)", compose: "Docker Compose", command: "a dev server" };
  panel.append(el("h3", { text: `Site settings · ${kinds[rc.kind] || rc.kind}` }),
    el("p", { class: "muted" }, d.from_file ? `From the repository's .tinyguy.toml (in your copy ${r.from}; ` :
      `No .tinyguy.toml, so the built-in ${rc.source} (in your copy ${r.from}; `, specLink(),
      "). Every copy of this repository runs the same way, each on its own ports and address."));
  const dl = el("dl", { class: "recipe-grid" });
  const row = (k, v) => { if (v) dl.append(el("dt", { text: k }), el("dd", {}, el("code", { text: v }))); };
  row("Folder", rc.dir === "." ? "(top level)" : rc.dir);
  if (rc.prepare) row("First", `${rc.prepare}${rc.prepare_when === "images" ? "   (when its images aren't built yet)" : rc.prepare_when.startsWith("missing:") ? `   (when ${rc.prepare_when.slice(8)} is missing)` : ""}`);
  row("Static files", rc.static ? `${rc.static}   (served as plain files)` : "");
  row("Start", rc.static ? "" : (rc.up || rc.command));
  row("Stop", rc.down);
  row("Migrate", rc.migrate ? `${rc.migrate}   (after Start, and the Migrate button)` : "");
  row("Seed", rc.seed ? `${rc.seed}   (a copy's first start, after ${rc.migrate ? "migrate" : "start"})` : "");
  row("Reset", rc.reset ? `${rc.reset}   (Reset data)` : "");
  row("Seed files", (rc.seed_files || []).map(([n]) => n).join(", "));
  const cp = d.compose_project;
  if (cp) row("Compose project", cp.shared ? `${cp.name}   (every copy's: set in ${cp.shared})` : `${cp.name}   (each copy has its own)`);
  row("Settings", Object.entries(rc.env || {}).map(([k, v]) => `${k}=${v}`).join("   "));
  row("Health", rc.health ? `${rc.health}   (must answer 200–399)` : "(none: any answer counts; add health = \"/…\")");
  row("Needs", (rc.needs || []).join(", "));
  row("Errors", (rc.errors || []).map((s) => `${s.file || `service ${s.service}`} (${s.format})`).join("   "));
  panel.append(dl);
  if (cp && cp.warning) panel.append(el("p", { class: "rc-note", text: cp.warning }));
  if (d.project_name_unused) panel.append(el("p", { class: "muted", text: cp && cp.shared
    ? `project_name isn't used: every copy uses the name set in ${cp.shared}`
    : "project_name isn't used: each copy has its own project name" }));
  if (d.ports && d.ports.length) {
    const t = el("table", { class: "users ports" }, el("thead", {}, el("tr", {}, el("th", { text: "Service" }), el("th", { text: "Container port" }), el("th", { text: "Copy's port" }))));
    const tb = el("tbody");
    for (const p of d.ports) {
      tb.append(el("tr", {}, el("td", { text: p.service + (p.service === d.site_service ? "  (the site)" : "") }),
        el("td", { text: String(p.target), "data-label": "Container port" }),
        el("td", { text: p.offset === 0 ? "$PORT" : `$PORT_${p.offset}`, "data-label": "Copy's port" })));
    }
    t.append(tb);
    panel.append(el("p", { class: "muted", text: "Each published port is mapped to the copy's own port on 127.0.0.1 by an override file; the repository is not changed:" }), t);
  }
  const names = Object.entries(d.container_names || {});
  if (names.length) panel.append(el("p", { class: "muted", text: `The override file also resets container_name (${names.map(([s, n]) => `${s}: ${n}`).join(", ")}), so Docker names each copy's containers by its compose project; scripts reach one with docker compose exec <service>.` }));
  if (d.external_networks && d.external_networks.length) panel.append(el("p", { class: "muted", text: `Docker networks it expects (made if missing): ${d.external_networks.join(", ")}` }));
  if (rc.links && rc.links.length) {
    const ul = el("ul", { class: "recipe-links" });
    for (const [path, desc] of rc.links) ul.append(el("li", {}, el("code", { text: path }), ` ${desc}`));
    panel.append(el("p", { class: "muted", text: "Links (shown on each copy):" }), ul);
  }
  const secrets = Object.entries(rc.secrets || {});
  if (secrets.length) {
    const ul = el("ul", { class: "recipe-links" });
    for (const [name, desc] of secrets) ul.append(el("li", {}, el("code", { text: name }), ` ${desc}`));
    panel.append(el("p", { class: "muted" }, "Secrets (each copy gets them as environment variables; values are set in ",
      el("a", { href: "/settings#secrets", text: "Settings → Secrets" }), "):"), ul);
  }
  for (const n of rc.notes || []) panel.append(el("p", { class: "rc-note", text: n }));
  panel.append(...checksList(), ...otherHosts());
  if (r.doppler && r.doppler.refs && r.doppler.refs.length) panel.append(renderDoppler(repo, r.doppler));
  const pre = el("pre", { class: "toml", text: d.toml });
  const details = el("details", {}, el("summary", { text: d.from_file ? "What the Tiny Guy read (.tinyguy.toml)" : "The .tinyguy.toml for this, to commit and change" }));
  if (!d.from_file) details.append(el("p", { class: "muted", text: "Matches what the rule found. Commit it at the repository's top level to fix or change how it's served." }));
  details.append(pre);
  if (!d.from_file) {
    const copyBtn = el("button", { type: "button", class: "rc-switch", text: "Copy" });
    copyBtn.addEventListener("click", async () => { try { await navigator.clipboard.writeText(d.toml); copyBtn.textContent = "Copied"; } catch { /* no clipboard */ } });
    details.append(copyBtn);
  }
  panel.append(details);
}

// Remote Control for your copy (single-project cards): its state, and a switch.
// <member>: a copy's own card. A copy in a group shows only "Remote Control: Grouped", its dot
// the group's state; the group's line (above its cards) has the switch.
function renderRc(box, c, m = c.members.length === 1 ? c.members[0] : null, member = false) {
  box.replaceChildren();
  let copy = m && copies && copies[m.name];
  // Remote Control is Claude Code's: nothing to show while Claude Code is turned off.
  if (!copy || !copy.exists || (agentsInfo.loaded && !agentsInfo.agents.some((a) => a.id === "claude"))) { box.hidden = true; return; }
  box.hidden = false;
  // A workspace member: Remote Control belongs to the workspace's one Claude.
  const rcName = c.workspace ? c.name : m.name;
  if (c.workspace) {
    const ws = (copies || {})[c.name] || {};
    const need = (ws.members || []).filter((n) => !((copies || {})[n] || {}).exists);
    if (need.length) {
      box.append(el("span", { class: "rc-state" }, dot(""), `Claude: the ${c.label} group's (get a copy of ${need.join(" or ")} first)`));
      return;
    }
    copy = { ...ws, exists: true };
  }
  const st = copy.rc || "off";
  const on = st === "active" || st === "inactive";
  const state = dot(st === "active" ? "ok" : st === "inactive" ? "warn" : "");
  if (c.workspace && member) {
    box.append(el("span", { class: "rc-state", title: `Remote Control is the ${c.label} group's: its line above has the switch` },
      state, "Remote Control: Grouped"));
    return;
  }
  const local = st === "active" && copy.rc_local;   // a Claude runs in the window without Remote Control
  const line = el("span", { class: "rc-state" }, local ? dot("warn") : state,
    `Remote Control: ${local ? "on, not connected in this Claude" : st === "active" ? "on" : st === "inactive" ? "on, Claude not running" : "off"}`);
  // The session's name in the Claude app and on claude.ai/code: the one it has running,
  // which its person may have typed in the chat.
  if (on && copy.rc_name) {
    line.append(" · ", trunc(el("span", { class: "rc-session", text: copy.rc_name,
      title: "The session's name in the Claude app and on claude.ai/code" })));
    if (local) {
      line.append(" ", el("span", { class: "muted rc-renamed", text: "(started by hand)",
        title: "This Claude wasn't started with Remote Control, so the Claude app can't reach it. Restart starts it under Remote Control and continues the folder's most recent conversation." }));
    } else if (copy.rc_name_settings) {
      line.append(" ", el("span", { class: "muted rc-renamed", text: "(renamed)",
        title: `The name its settings give: ${copy.rc_name_settings}. Name… keeps the name it has.` }));
    }
  }
  box.append(line);
  box.title = "The same Claude as the Claude tab of Agents, also in the Claude app and on claude.ai/code";
  const rc = (want, label) => async (b) => {
    working(b, true, label);
    const r = await api("/api/projects/rc", { name: rcName, on: want });
    working(b, false);
    if (!r.ok) showError(r.error); else loadCopies();
  };
  const items = on
    ? [{ text: "Turn off", title: "Turn Remote Control off", run: rc("off", "Turning off…") },
      { text: "Restart", title: "Restarts this copy's Claude in the same conversation", run: rc("restart", "Restarting…") }]
    : [{ text: "Turn on", title: claudeReady ? "Turn Remote Control on" : "Log in to Claude first (Settings)", primary: true,
      disabled: !claudeReady, run: rc("on", "Turning on…") }];
  items.push({ text: "Name…", title: "The session's name in the Claude app and on claude.ai/code",
    run: (b) => rcNameDialog(rcName, c.workspace ? c.label : m.name, b) });
  box.append(actionRow(`Remote Control: ${m ? m.name : c.label}`, items));
  if (copy.rc_note && st !== "active") {
    const tip = copy.rc_note.includes("Enable Remote Control?")
      ? "One-time question: in My terminal run  claude remote-control  and answer y, then Ctrl-C. After that, Remote Control starts automatically."
      : copy.rc_note;
    box.append(el("div", { class: "rc-note", text: tip }));
  }
}

// Remote Control's session name (an in-page <dialog>), in one of two modes. Prefixes:
// <machine prefix> · <repository prefix> · <this copy>, or <machine prefix> · <group prefix> for a
// group; an empty field is the default (its placeholder), and the machine prefix is an admin's,
// in Settings → Machine. Whole name: the name itself, as typed, such as one given with /rename
// in the chat.
const RC_SEP = " · ", RC_NAME_MAX = 64, RC_PART_MAX = 40;
const rcPart = (v) => v.replace(/\s+/g, " ").trim();
async function rcNameDialog(name, shown, button) {
  working(button, true, "Loading…");
  const info = await api("/api/projects/rc-names/get", { name });
  working(button, false);
  if (!info.ok) { showError(info.error); return; }
  const group = info.kind === "group";
  const d = el("dialog", { class: "confirm-dialog group-dialog rc-name-dialog", "aria-labelledby": "rn-title" });
  const field = (label, value, placeholder, hint) => {
    const input = el("input", { type: "text", maxlength: String(RC_PART_MAX), spellcheck: "false", autocomplete: "off",
      value: value || "", placeholder: placeholder || "" });
    return [input, el("label", {}, el("span", { text: label }), input, hint ? el("span", { class: "muted rn-hint", text: hint }) : null)];
  };
  const [prefix, prefixLabel] = group
    ? field("Group prefix", info.prefix, info.prefix_default, "Empty: the group's name.")
    : field("Repository prefix", info.prefix, info.prefix_default,
      `Every copy of ${info.repo} on your list uses it. Empty: the repository's name.`);
  const [own, ownLabel] = group ? [null, null]
    : field("This copy", info.copy_name, info.copy_default, "Empty: the checked-out branch.");
  const machine = el("p", { class: "muted" }, "Machine prefix: ",
    info.machine ? el("code", { text: info.machine }) : "none");
  if (me.role === "admin") machine.append(" (", el("a", { href: "/settings#rc-names", text: "Settings → Agents" }), ")");
  else machine.append(" (set by an admin)");
  const whole = el("input", { type: "text", maxlength: String(info.full_max || RC_NAME_MAX), spellcheck: "false",
    autocomplete: "off", value: info.full_name || info.now || info.title || "", placeholder: info.title || "" });
  // A whole name is saved, or the running session has another name than its settings give
  // (renamed in the chat): the name is the whole one.
  const startsWhole = !!info.full_name || (!!info.now && info.now !== info.title);
  const wholeLabel = el("label", {}, el("span", { text: "Name" }), whole,
    el("span", { class: "muted rn-hint", text: "The session's whole name. A session starts under it, and keeps it when it restarts. " +
      "To keep a name you gave it with /rename in the chat, save it here." }));
  const mode = (value, label) => {
    const input = el("input", { type: "radio", name: "rn-mode", value, checked: (value === "whole") === startsWhole });
    return [input, el("label", { class: "rn-mode" }, input, el("span", { text: label }))];
  };
  const [byParts, byPartsLabel] = mode("parts", "Prefixes");
  const [byWhole, byWholeLabel] = mode("whole", "Whole name");
  const preview = el("code", { class: "rn-preview" });
  const show = () => {
    const parts = [info.machine || "", rcPart(prefix.value) || info.prefix_default || "",
      ...(group ? [] : [rcPart(own.value) || info.copy_default || ""])];
    preview.textContent = parts.filter(Boolean).join(RC_SEP).slice(0, RC_NAME_MAX);
  };
  for (const i of [prefix, own]) if (i) i.addEventListener("input", show);
  show();
  const partsBox = el("div", {}, machine, prefixLabel, ownLabel,
    el("p", { class: "rn-full" }, el("span", { class: "muted", text: "Name: " }), preview),
    el("p", { class: "muted", text: "When another of your sessions has the same name, the copy's or group's own name is added to both." }));
  const wholeMode = () => byWhole.checked;
  const showMode = () => { partsBox.hidden = wholeMode(); wholeLabel.hidden = !wholeMode(); };
  for (const r of [byParts, byWhole]) r.addEventListener("change", showMode);
  showMode();
  const msg = el("div", { class: "msg bad", hidden: true });
  const save = el("button", { type: "submit", class: "primary", text: "Save" });
  const cancel = el("button", { type: "button", text: "Cancel" });
  cancel.addEventListener("click", () => d.close());
  const form = el("form", { method: "dialog" },
    el("h2", { id: "rn-title", text: `Remote Control name: ${shown}` }),
    el("div", { class: "rn-modes", role: "radiogroup", "aria-label": "How the name is made" }, byPartsLabel, byWholeLabel),
    partsBox, wholeLabel,
    el("p", { class: "muted", text: "The name applies to a session when it starts." }),
    msg,
    el("div", { class: "row" }, cancel, save));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    save.disabled = true; save.textContent = "Saving…";
    const full = rcPart(whole.value);
    if (wholeMode() && !full) { save.disabled = false; save.textContent = "Save"; msg.textContent = "Type the session's name."; msg.hidden = false; return; }
    const body = wholeMode() ? { name, full_name: full }
      : group ? { name, group_prefix: rcPart(prefix.value), full_name: "" }
        : { name, repo_prefix: rcPart(prefix.value), copy_name: rcPart(own.value), full_name: "" };
    const r = await api("/api/projects/rc-names", body);
    if (!r.ok) { save.disabled = false; save.textContent = "Save"; msg.textContent = r.error; msg.hidden = false; return; }
    d.close();
    loadCopies();
  });
  d.append(form);
  d.addEventListener("close", () => d.remove());
  document.body.append(d);
  d.showModal();
  (wholeMode() ? whole : prefix).focus();
}

// Type-the-name confirmation (an in-page <dialog>, never a browser popup).
function confirmTyped({ title, body, word, action = "Remove" }) {
  const d = $("#confirm-dialog"), input = $("#cd-input"), ok = $("#cd-ok");
  $("#cd-title").textContent = title; $("#cd-body").textContent = body;
  $("#cd-word").textContent = word; ok.textContent = action;
  input.value = ""; ok.disabled = true;
  return new Promise((resolve) => {
    const check = () => { ok.disabled = input.value.trim() !== word; };
    const done = (yes) => {
      input.removeEventListener("input", check);
      $("#cd-form").onsubmit = null; $("#cd-cancel").onclick = null; d.oncancel = null;
      if (d.open) d.close();
      resolve(yes);
    };
    input.addEventListener("input", check);
    $("#cd-form").onsubmit = (e) => { e.preventDefault(); if (!ok.disabled) done(true); };
    $("#cd-cancel").onclick = () => done(false);
    d.oncancel = (e) => { e.preventDefault(); done(false); };     // Esc
    d.showModal();
    input.focus();
  });
}

async function removeCopy(m) {
  const yes = await confirmTyped({
    title: `Remove ${m.name} from your list?`,
    body: `It isn't cloned, so nothing in your ~/projects changes. You can add ${m.repo} again with Add project.`,
    word: m.name,
  });
  if (!yes) return;
  const r = await api("/api/projects/remove", { name: m.name });
  if (!r.ok) showError(r.error); else refresh();
}

// ---------------------------------------------------------------- Remove my copy
// A date the server gives as YYYY-MM-DD (the machine's day), shown as a date.
function machineDay(s) {
  const d = /^(\d{4})-(\d\d)-(\d\d)$/.exec(s || "");
  return d ? new Date(+d[1], +d[2] - 1, +d[3]).toLocaleDateString([], { dateStyle: "medium" }) : "";
}
// A removed copy: its site is stopped and cleanup deletes it on delete_day; Keep brings it back.
function renderRemovedRow(m) {
  const keep = el("button", { type: "button", class: "keep-copy", text: "Keep", title: `Keep ${m.name}: it stays on your list and in your ~/projects` });
  keep.addEventListener("click", async () => {
    busy(keep, true, "Keeping…");
    const r = await api("/api/projects/keep", { name: m.name });
    busy(keep, false);
    if (!r.ok) showError(r.error); else refresh();
  });
  const text = m.delete_day ? `Removed, deleted on ${machineDay(m.delete_day)}`
    : "Removed. Cleanup is off on this machine, so it stays until an admin turns cleanup on.";
  return el("div", { class: "copy-row removed", "data-name": m.name },
    el("div", { class: "copy-head" }, trunc(el("div", { class: "copy-title" }, el("b", { text: m.name }))),
      el("div", { class: "card-actions" }, keep)),
    el("div", { class: "copy-line" }, el("span", { class: "muted", text })));
}

const shortDate = (t) => (t ? new Date(t * 1000).toLocaleDateString([], { dateStyle: "medium" }) : "");
function changeText(f) {
  if (f.binary) return "binary";
  return f.added == null ? "" : `+${f.added} −${f.removed}`;
}
// One file: its status, path and lines; opened, its diff (read when first opened).
function rmFile(name, kind, ref, f) {
  const det = el("details", { class: "rm-file" });
  const sum = el("summary", {},
    el("span", { class: `rm-status rm-${f.status}`, text: f.status }),
    el("code", { class: "rm-path", text: f.path }),
    el("span", { class: "muted rm-lines", text: changeText(f) }));
  const out = el("div", { class: "rm-diff" }, el("span", { class: "muted", text: "Loading…" }));
  det.append(sum, out);
  det.addEventListener("toggle", async () => {
    if (!det.open || det.dataset.loaded) return;
    det.dataset.loaded = "1";
    const q = new URLSearchParams({ name, kind, ref, path: f.path });
    const r = await api(`/api/projects/remove-diff?${q}`);
    if (!r.ok) { out.replaceChildren(el("span", { class: "bad", text: r.error })); delete det.dataset.loaded; return; }
    if (r.binary) { out.replaceChildren(el("span", { class: "muted", text: `Binary file${r.size != null ? `, ${fmtBytes(r.size)}` : ""}.` })); return; }
    const pre = el("pre", { class: "diff" });
    (r.diff || "").replace(/\n$/, "").split("\n").forEach((line, i) => {
      const cls = line.startsWith("+") && !line.startsWith("+++") ? "add" : line.startsWith("-") && !line.startsWith("---") ? "del"
        : line.startsWith("@@") ? "hunk" : "";
      pre.append(...(i ? ["\n"] : []), el("span", { class: cls, text: line }));
    });
    out.replaceChildren(pre, ...(r.truncated ? [el("p", { class: "muted", text: "The diff is longer: this is its first 200 KB. Open the terminal to see all of it." })] : []));
  });
  return det;
}
function rmFiles(name, kind, ref, files, count, truncated) {
  const box = el("div", { class: "rm-files" }, ...files.map((f) => rmFile(name, kind, ref, f)));
  if (truncated) box.append(el("p", { class: "muted", text: `And ${count - files.length} more files.` }));
  return box;
}
// A commit or stash entry: opened, its files (read when first opened).
function rmEntry(name, kind, ref, head) {
  const det = el("details", { class: "rm-entry" });
  const out = el("div", {}, el("span", { class: "muted", text: "Loading…" }));
  det.append(el("summary", {}, ...head), out);
  det.addEventListener("toggle", async () => {
    if (!det.open || det.dataset.loaded) return;
    det.dataset.loaded = "1";
    const r = await api(`/api/projects/remove-files?${new URLSearchParams({ name, kind, ref })}`);
    if (!r.ok) { out.replaceChildren(el("span", { class: "bad", text: r.error })); delete det.dataset.loaded; return; }
    out.replaceChildren(r.files.length ? rmFiles(name, kind, ref, r.files, r.count, r.truncated)
      : el("p", { class: "muted", text: "No file changes." }));
  });
  return det;
}
// What removing the copy would lose: by working folder, each branch, the stash.
function rmCopyBox(x) {
  const box = el("section", { class: "rm-copy" }, el("h3", {}, x.name, el("span", { class: "muted", text: ` ${x.repo}` })));
  if (x.error) box.append(el("p", { class: "bad", text: x.error }));
  if (x.exists && !x.git) box.append(el("p", { text: `~/projects/${x.name} isn't a git repository, so nothing can tell what would be lost. Move what you want to keep out of it, or remove it in the terminal.` }));
  const group = (title, count, kids) => {
    const det = el("details", { class: "rm-group", open: true },
      el("summary", {}, el("b", { text: title }), el("span", { class: "muted", text: ` · ${count}` })), ...kids);
    box.append(det);
  };
  const w = x.working || {};
  if (w.count) group("Working folder", plural(w.count, "file", "files"), [rmFiles(x.name, "working", "", w.files, w.count, w.truncated)]);
  for (const b of x.branches || []) {
    const commits = b.commits.map((c) => rmEntry(x.name, "commit", c.hash, [el("code", { text: c.short }), " ",
      el("span", { class: "rm-subject", text: c.subject }), el("span", { class: "muted", text: ` · ${shortDate(c.date)}` })]));
    if (b.truncated) commits.push(el("p", { class: "muted", text: `And ${b.count - b.commits.length} older commits.` }));
    group(b.name === "HEAD (detached)" ? "Detached HEAD" : `Branch ${b.name}`, `${plural(b.count, "commit", "commits")}, ${b.note}`, commits);
  }
  if ((x.stash || []).length) {
    group("Stash", plural(x.stash.length, "entry", "entries"), x.stash.map((s) => rmEntry(x.name, "stash", s.ref,
      [el("code", { text: s.ref }), " ", el("span", { class: "rm-subject", text: s.subject }), el("span", { class: "muted", text: ` · ${shortDate(s.date)}` })])));
  }
  // a git worktree has its own changed files, and commits that may be on no branch
  for (const t of x.worktrees || []) {
    const files = t.files || [];
    const kids = files.length ? [el("div", { class: "rm-files" }, ...files.map((f) => el("div", { class: "rm-file rm-plain" },
      el("span", { class: `rm-status rm-${f.status}`, text: f.status }), el("code", { class: "rm-path", text: f.path }),
      el("span", { class: "muted rm-lines", text: changeText(f) }))))] : [];
    if (t.working > files.length) kids.push(el("p", { class: "muted", text: `And ${t.working - files.length} more files.` }));
    const counts = [t.working && plural(t.working, "file", "files"), t.commits && `${plural(t.commits, "commit", "commits")} on no branch`];
    group(`Worktree ${t.path}`, counts.filter(Boolean).join(", "), kids);
  }
  return box;
}
async function removeMyCopy(m) {
  const d = el("dialog", { class: "confirm-dialog remove-dialog", "aria-labelledby": "rm-title" });
  const title = el("h2", { id: "rm-title" });
  const body = el("div", { class: "rm-body" });
  const msg = el("div", { class: "msg bad", hidden: true });
  const row = el("div", { class: "row" });
  d.append(el("form", { method: "dialog" }, title, body, msg, row));
  d.addEventListener("close", () => d.remove());
  const button = (text, run, cls = "") => {
    const b = el("button", { type: "button", class: cls, text });
    b.addEventListener("click", () => run(b));
    return b;
  };
  const close = () => d.close();
  const claude = agentsInfo.agents.find((a) => a.id === "claude") || agentsInfo.agents[0];
  async function check() {
    title.textContent = `Remove your copy ${m.name}?`;
    body.replaceChildren(el("p", { class: "muted", text: "Checking what is in it…" }));
    msg.hidden = true;
    row.replaceChildren(button("Cancel", close));
    const r = await api(`/api/projects/remove-check?name=${encodeURIComponent(m.name)}`);
    if (!r.ok) { say(msg, r.error, "bad"); return; }
    const x = r.copies[0];
    if (x.group) {
      title.textContent = `${m.name} is in the group ${x.group}`;
      body.replaceChildren(el("p", { text: "Take it out of the group first (the group's card), then remove it." }));
      row.replaceChildren(button("Close", close));
      return;
    }
    if (r.blocked) {
      title.textContent = `${m.name} has work that isn't on GitHub`;
      body.replaceChildren(el("p", { class: "muted", text: "Removing it would lose what is listed here. Commit and push what you want " +
        "to keep, or delete it, then check again. Open an item to see its files, and a file to see its changes." }),
        ...r.copies.map(rmCopyBox));
      row.replaceChildren(
        button("Open terminal", () => { close(); openTerminal(`~sh:${m.name}`, `${m.name} · terminal`); }),
        ...(claude ? [button(claude.id === "claude" ? "Open Claude" : `Open ${claude.label}`,
          () => { close(); openAgent(m.name, m.name, claude.id); })] : []),
        button("Check again", check, "primary"),
        button("Close", close));
      return;
    }
    const c = r.cleanup || {};
    title.textContent = `Remove your copy ${m.name}?`;
    body.replaceChildren(
      el("p", { text: `Nothing in it is lost: every commit is on GitHub, and nothing is changed or stashed. Remove stops its site.` }),
      el("p", { text: c.on ? `Cleanup deletes ~/projects/${m.name}, its containers and their data on ${machineDay(c.delete_day)}, ` +
        "after checking it again. Until then, Keep on its card brings it back."
        : `Cleanup is off on this machine, so ~/projects/${m.name} stays until an admin turns it on. Until then, Keep on its card brings it back.` }));
    row.replaceChildren(button("Cancel", close), button("Remove", async (b) => {
      busy(b, true, "Removing…");
      const res = await api("/api/projects/remove-copy", { name: m.name });
      busy(b, false);
      if (res.blocked) { check(); return; }
      if (!res.ok) { say(msg, res.error, "bad"); return; }
      close();
      refresh();
    }, "danger-solid"));
  }
  document.body.append(d);
  d.showModal();
  check();
}

function showError(text) { const e = $("#error"); e.hidden = !text; e.textContent = text || ""; }

let repoList = [];
let addSession = 0;    // reopening the panel abandons the previous round of checks
let shownRepos = [];   // what the list shows right now (after the search)
let activeIdx = -1;    // keyboard position in shownRepos
let addSource = "catalog";   // Add project's source: "catalog", "github" or "new" (made on GitHub)

// The repository picker: a search box over a list of rows (name, label or description, private,
// and the names of your copies of it). Type to filter, ↑ ↓ to move, Enter or a click to pick.
function fillRepos() {
  const q = $("#ap-filter").value.trim().toLowerCase();
  const picked = $("#ap-repo").value;
  const list = $("#ap-list");
  shownRepos = repoList.filter((r) => !q || `${r.repo} ${r.description}`.toLowerCase().includes(q));
  list.replaceChildren();
  shownRepos.forEach((r, i) => {
    const [owner, name] = r.repo.split("/");
    const li = el("li", { role: "option", id: `ap-opt-${i}`, class: "repo-opt" },
      el("span", { class: "repo-name" }, el("span", { class: "owner", text: `${owner}/` }), el("b", { text: name })));
    if (r.private) li.append(el("span", { class: "badge", text: "private" }));
    if (r.onList.length) li.append(el("span", { class: "on-list", text: `on your list: ${r.onList.join(", ")}` }));
    if (r.description) li.append(el("span", { class: "desc", text: r.description }));
    li.setAttribute("aria-selected", String(r.repo === picked));
    if (r.onList.length) li.title = `On your list as ${r.onList.join(", ")}; adding it again gives you another copy`;
    li.addEventListener("mousedown", (e) => e.preventDefault());       // keep focus in the search box
    li.addEventListener("click", () => pickRepo(r));
    list.append(li);
  });
  if (!shownRepos.length && repoList.length) list.append(el("li", { class: "repo-empty muted", text: "Nothing matches." }));
  activeIdx = Math.min(activeIdx, shownRepos.length - 1);
  markActive();
}
function markActive() {
  const f = $("#ap-filter");
  document.querySelectorAll("#ap-list .repo-opt").forEach((li, i) => li.classList.toggle("active", i === activeIdx));
  const cur = activeIdx >= 0 && $(`#ap-opt-${activeIdx}`);
  if (cur) { cur.scrollIntoView({ block: "nearest" }); f.setAttribute("aria-activedescendant", cur.id); }
  else f.removeAttribute("aria-activedescendant");
}
// owner/name from what was typed in the address field (a GitHub address or owner/name), or "".
function repoFromText(text) {
  const t = text.trim();
  if (/^[A-Za-z0-9-]{1,39}\/[A-Za-z0-9._-]{1,100}$/.test(t)) return t;
  const m = /^(?:https?:\/\/)?(?:www\.)?github\.com\/([A-Za-z0-9-]{1,39})\/([A-Za-z0-9._-]{1,100}?)(?:\.git)?\/?(?:[/?#].*)?$/.exec(t)
    || /^git@github\.com:([A-Za-z0-9-]{1,39})\/([A-Za-z0-9._-]{1,100}?)(?:\.git)?$/.exec(t);
  return m ? `${m[1]}/${m[2]}` : "";
}
// The repository being added: the picked one, else (From GitHub) the address typed.
const addRepo = () => $("#ap-repo").value || (addSource === "github" ? repoFromText($("#ap-url").value) : "");
// The branch a new copy starts on when Branch is left empty: the catalog entry's, else the default.
const entryBranch = () => (repoList.find((r) => r.repo === $("#ap-repo").value) || {}).branch || "";
// The name the server will make: repo, or repo-branch (feature/x -> repo-feature-x).
function suggestName() {
  if (addSource === "new" && !addFor) { $("#ap-name").placeholder = $("#ap-new-name").value.trim() || "(the repository's name)"; return; }
  const typed = $("#ap-branch").value.trim();
  const repo = addRepo(), branch = typed === entryBranch() ? "" : typed;   // the catalog's own branch: not in the name
  $("#ap-branch").placeholder = entryBranch() ? `(${entryBranch()}, from the catalog)` : "(its default branch)";
  if (!repo) { $("#ap-name").placeholder = "(from the repository and branch)"; return; }
  let n = repo.split("/")[1];
  if (branch) n += "-" + branch.replace(/[^A-Za-z0-9._-]+/g, "-").replace(/^[-.]+|[-.]+$/g, "");
  $("#ap-name").placeholder = n.slice(0, 63);
}
// Branches of the picked repository, newest commit first. Typing in Branch filters
// them; a name that isn't there is a new branch (made from the default branch).
let branchList = [], branchRepo = "";
function ago(iso) {
  const s = (Date.now() - Date.parse(iso)) / 1000;
  if (!isFinite(s)) return "";
  for (const [n, u] of [[86400 * 365, "y"], [86400 * 30, "mo"], [86400, "d"], [3600, "h"], [60, "m"]]) if (s >= n) return `${Math.floor(s / n)}${u} ago`;
  return "less than a minute ago";
}
function fillBranches() {
  const ul = $("#ap-branches");
  const q = $("#ap-branch").value.trim().toLowerCase();
  ul.replaceChildren();
  const shown = branchList.filter((b) => !q || b.name.toLowerCase().includes(q)).slice(0, 30);
  for (const b of shown) {
    const li = el("li", { role: "option", class: "repo-opt" }, el("span", { class: "repo-name" }, el("b", { text: b.name })));
    if (b.default) li.append(el("span", { class: "badge", text: "default" }));
    if (b.project) li.append(el("span", { class: "on-list", text: `your copy: ${b.project}` }));
    li.append(el("span", { class: "desc", text: [ago(b.date), b.author].filter(Boolean).join(" · ") }));
    li.setAttribute("aria-selected", String(b.name === $("#ap-branch").value.trim()));
    li.addEventListener("mousedown", (e) => e.preventDefault());
    li.addEventListener("click", () => {
      $("#ap-branch").value = b.default && !entryBranch() ? "" : b.name;     // the default branch: leave Branch empty
      suggestName(); fillBranches();
    });
    ul.append(li);
  }
  const typed = $("#ap-branch").value.trim();
  if (typed && !branchList.some((b) => b.name === typed)) {
    ul.prepend(el("li", { class: "repo-empty muted", text: `New branch "${typed}": made from ${branchList.find((b) => b.default)?.name || "the default branch"} in your copy.` }));
  }
  ul.hidden = !branchList.length && !typed;
}
async function loadBranches(repo) {
  branchRepo = repo; branchList = []; fillBranches();
  const ul = $("#ap-branches");
  ul.hidden = false; ul.replaceChildren(el("li", { class: "repo-empty muted", text: "Loading branches…" }));
  const r = await api(`/api/projects/branches?repo=${encodeURIComponent(repo)}`);
  if (branchRepo !== repo) return;            // picked another repo meanwhile
  if (!r.ok) { ul.replaceChildren(el("li", { class: "repo-empty muted", text: r.error })); return; }
  branchList = r.branches || [];
  fillBranches();
}
function pickRepo(r) {
  if (!r) return;
  const changed = $("#ap-repo").value !== r.repo;
  $("#ap-repo").value = r.repo;
  $("#ap-url").value = "";
  if (changed) { $("#ap-branch").value = ""; loadBranches(r.repo); }
  suggestName();
  if (r.onList.length) $("#ap-branch").focus();
  say($("#ap-msg"), "");
  fillRepos();
}
$("#ap-filter").addEventListener("input", () => { activeIdx = 0; fillRepos(); });
$("#ap-branch").addEventListener("input", () => { suggestName(); fillBranches(); });
$("#ap-url").addEventListener("input", () => {
  if ($("#ap-repo").value) { $("#ap-repo").value = ""; fillRepos(); }    // an address typed: the list's pick goes
  branchList = []; branchRepo = ""; $("#ap-branches").hidden = true;
  suggestName();
});
$("#ap-url").addEventListener("change", () => { const repo = repoFromText($("#ap-url").value); if (repo) loadBranches(repo); });
$("#ap-filter").addEventListener("keydown", (e) => {
  if (e.key === "ArrowDown" || e.key === "ArrowUp") {
    e.preventDefault();
    if (!shownRepos.length) return;
    activeIdx = (activeIdx + (e.key === "ArrowDown" ? 1 : -1) + shownRepos.length) % shownRepos.length;
    markActive();
  } else if (e.key === "Enter" && activeIdx >= 0 && shownRepos[activeIdx]) {
    e.preventDefault();               // pick, don't submit
    pickRepo(shownRepos[activeIdx]);
  } else if (e.key === "Escape" && e.target.value) {
    e.preventDefault(); e.target.value = ""; activeIdx = -1; fillRepos();
  }
});
let addFor = "";       // "": Add project; "owner/repo": New copy of that repository
function openAddPanel(repo) {
  addFor = repo;
  addSession += 1;
  const panel = $("#add-panel");
  $("h2", panel).textContent = `New copy of ${repo}`;
  $("#ap-sources").hidden = true;
  $(".picker", panel).hidden = true;
  showNewFields(false);
  $("#ap-intro").hidden = true;
  repoList = [];
  $("#ap-repo").value = repo; $("#ap-url").value = "";
  $("#ap-branch").value = ""; $("#ap-name").value = "";
  suggestName();
  say($("#ap-msg"), "");
  panel.hidden = false;
  panel.scrollIntoView({ block: "nearest", behavior: scrollBehavior() });
  loadBranches(repo);
  $("#ap-branch").focus();
}
const INTRO = {
  catalog: "Repositories an admin added to this server's catalog. You get your own copy, cloned with your own GitHub access.",
  github: "Repositories your GitHub tokens can push to, or any repository your GitHub access can read: type its address. " +
    "Only you see repositories added from GitHub.",
  new: "Makes a repository in your own GitHub account, with a README as its first commit, and adds your copy of it. " +
    "Your GitHub token needs the Administration permission (read and write) on all repositories. Only you see it here.",
};
// New repository's fields in place of the picker and Branch (a repository made here starts on its default branch).
function showNewFields(on) {
  $("#ap-new").hidden = !on;
  $("#ap-branch-row").hidden = on;
  $("#ap-copy-note").hidden = on;
  $("#ap-new-name").required = on;
  $("#ap-submit").textContent = on ? "Create" : "Add";
}
$("#ap-new-name").addEventListener("input", suggestName);
// Add project's source: the catalog (from /api/catalog), or your GitHub (the repositories your
// token was given, the public ones checked one by one as /api/projects/repo-check answers).
async function showSource(source, focus) {
  addSource = source;
  const session = (addSession += 1);
  for (const t of document.querySelectorAll("#ap-sources [role=tab]")) {
    const on = t.dataset.source === source;
    t.setAttribute("aria-selected", String(on));
    t.tabIndex = on ? 0 : -1;
    if (on) { if (source !== "new") $("#ap-picker").setAttribute("aria-labelledby", t.id); if (focus) t.focus(); }
  }
  $("#ap-picker").hidden = source === "new";
  showNewFields(source === "new");
  $("#ap-intro").textContent = INTRO[source];
  $("#ap-filter").placeholder = source === "catalog" ? "Search the catalog…" : "Search your repositories…";
  $("#ap-url-row").hidden = source !== "github";
  repoList = []; activeIdx = -1; $("#ap-repo").value = ""; $("#ap-url").value = ""; $("#ap-filter").value = "";
  branchList = []; branchRepo = ""; $("#ap-branches").hidden = true;
  suggestName(); fillRepos();
  if (source === "new") { say($("#ap-msg"), ""); if (!focus) $("#ap-new-name").focus(); return; }
  if (source === "catalog") {
    say($("#ap-msg"), "");
    $("#ap-list").replaceChildren(el("li", { class: "repo-empty muted", text: "Loading the catalog…" }));
    const r = await api("/api/catalog");
    if (session !== addSession) return;
    if (!r.ok) { say($("#ap-msg"), r.error, "bad"); return; }
    repoList = (r.entries || []).map((e) => ({ repo: e.repo, description: e.label !== e.repo.split("/")[1] ? e.label : "",
      onList: e.on_list || [], branch: e.branch || "" }));
    fillRepos();
    if (!repoList.length) {
      $("#ap-list").replaceChildren(el("li", { class: "repo-empty muted",
        text: "The catalog is empty. An admin adds repositories in Settings → Catalog; From GitHub adds one of yours." }));
    }
    $("#ap-filter").focus();
    return;
  }
  say($("#ap-msg"), "Asking GitHub which repositories your token was given…");
  const r = await api("/api/projects/repos");
  if (session !== addSession) return;
  if (!r.ok) { say($("#ap-msg"), r.error, "bad"); return; }
  // Private repositories are listed at once (the token only sees them if it was
  // given them). Public ones are checked one by one and appear as they pass.
  const mark = (x) => ({ ...x, onList: x.on_list || [] });
  repoList = (r.repos || []).map(mark);
  fillRepos();
  $("#ap-filter").focus();
  const queue = [...(r.check || [])];
  const total = queue.length;
  let done = 0;
  const status = () => say($("#ap-msg"), done < total
    ? `Checking public repositories: ${done} of ${total}…`
    : (repoList.length ? "" : "Your token wasn't given any repositories. Type a repository's address below."), "");
  status();
  async function worker() {
    while (queue.length && session === addSession) {
      const x = queue.shift();
      const c = await api("/api/projects/repo-check", { repo: x.repo });
      if (session !== addSession) return;
      done += 1;
      if (c.ok && c.granted) {
        repoList.push(mark(x));
        repoList.sort((a, b) => a.repo.toLowerCase().localeCompare(b.repo.toLowerCase()));
        fillRepos();
      }
      status();
    }
  }
  await Promise.all(Array.from({ length: Math.min(6, total) }, worker));
}
for (const t of document.querySelectorAll("#ap-sources [role=tab]")) t.addEventListener("click", () => showSource(t.dataset.source));
$("#ap-sources").addEventListener("keydown", (e) => {
  if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(e.key)) return;
  e.preventDefault();
  const order = ["catalog", "github", "new"], at = order.indexOf(addSource);
  const to = e.key === "Home" ? 0 : e.key === "End" ? order.length - 1 : (at + (e.key === "ArrowRight" ? 1 : -1) + order.length) % order.length;
  showSource(order[to], true);
});
$("#add-project").addEventListener("click", () => {
  const panel = $("#add-panel");
  if (!panel.hidden && !addFor) { panel.hidden = true; addSession += 1; return; }
  addFor = "";
  $("h2", panel).textContent = "Add a project";
  $("#ap-sources").hidden = false;
  $("#ap-intro").hidden = false;
  $("#ap-new-name").value = ""; $("#ap-new-desc").value = ""; $("#ap-new-private").checked = true;
  $("#ap-branch").value = ""; $("#ap-name").value = "";
  panel.hidden = false;
  showSource("catalog");
});
$("#ap-cancel").addEventListener("click", () => { $("#add-panel").hidden = true; addSession += 1; });
$("#add-panel").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = new FormData(e.target);
  const making = addSource === "new" && !addFor;
  const repo = addFor || addRepo();
  if (!repo && !making) {
    say($("#ap-msg"), addSource === "github" && $("#ap-url").value.trim()
      ? "That isn't a GitHub repository's address (https://github.com/owner/name) or owner/name."
      : "Pick a repository from the list.", "bad");
    (addSource === "github" && $("#ap-url").value.trim() ? $("#ap-url") : $("#ap-filter")).focus();
    return;
  }
  const btn = e.target.querySelector("button.primary");
  busy(btn, true, making ? "Creating…" : "Adding…");
  const r = making
    ? await api("/api/projects/new", { repo_name: f.get("repo_name").trim(), description: f.get("description"), private: $("#ap-new-private").checked, name: f.get("name") })
    : await api("/api/projects/add", { from: addFor ? "list" : addSource, repo, branch: f.get("branch"), name: f.get("name") });
  busy(btn, false);
  if (!r.ok) { say($("#ap-msg"), r.error, "bad"); return; }
  e.target.reset(); $("#ap-repo").value = ""; e.target.hidden = true; addSession += 1;
  await refresh();
  getCopies([{ name: r.name }]);        // your copy of it, right away
});

// ---------------------------------------------------------------- terminals

// "~admin": a shell as the machine's admin account (admins only, /term-admin);
// "~home": a shell in your own home folder; "~signin:<agent>": signing in to an agent, in
// a window of your home folder's terminal; anything else: that project's agent terminal,
// on <agent>'s window.
function termUrl(name, agent) {
  return termAddress(name, agent) + termFontParam();
}
function termAddress(name, agent) {
  if (name === "~admin") return "/term-admin/?arg=~home";
  if (name.startsWith("~watch:")) {                 // an admin watching someone (live.js)
    const [, unix, ...rest] = name.split(":");
    return `/term-watch/?u=${encodeURIComponent(unix)}&arg=${encodeURIComponent(`~watch:${rest.join(":")}`)}`;
  }
  const base = `/term/?arg=${encodeURIComponent(name)}`;
  return isAgentTerm(name) ? `${base}&arg=${encodeURIComponent(agent || agentFor(name))}` : base;
}
// A phone's terminal text size (the key bar's A− and A+, keybar.js), remembered in this
// browser. ttyd sets xterm.js options from the address's query (fontSize=12) after its own.
const TERM_FONT_KEY = "tinyguy.termFont";
const isPhone = () => matchMedia("(pointer: coarse)").matches && Math.min(screen.width, screen.height) < 600;
function termFontSize() { return isPhone() ? store.get(TERM_FONT_KEY, 12) : null; }
function termFontParam() { const n = termFontSize(); return n ? `&fontSize=${n}` : ""; }
const isAgentTerm = (name) => !name.startsWith("~");

// The agent last used in a copy's (or group's) agent terminal, remembered per copy in this
// browser; the first turned-on agent when none is, or when that agent has been turned off.
const AGENT_KEY = (name) => `tinyguy.agent.${name}`;
function agentFor(name) {
  const want = store.get(AGENT_KEY(name), "");
  return agentsInfo.agents.some((a) => a.id === want) ? want : firstAgent();
}

function openTerminal(name, label) {
  if (isAgentTerm(name) && agentsInfo.loaded && !agentsInfo.agents.length) {
    showError("No coding agent is turned on on this machine (an admin turns one on in Settings → Agents). " +
      "The card's terminal button opens a shell in the copy's folder.");
    return;
  }
  if (!open.has(name)) {
    const agentTerm = isAgentTerm(name);
    const tab = el("button", { class: "tab", role: "tab", type: "button", "aria-selected": "false" });
    const close = el("span", { class: "close", role: "button", "aria-label": `Close ${label}`,
      title: agentTerm ? "Close tab (the agents keep running)" : "Close tab (it keeps running)", text: "×" });
    tab.append(el("span", { class: "tab-label", text: label }), close);
    tab.addEventListener("click", (e) => { if (e.target === close) closeTerminal(name); else activate(name); });
    const agent = agentTerm ? agentFor(name) : null;
    const frame = el("iframe", { title: agentTerm ? `Agents: ${label}` : label, src: termUrl(name, agent),
      allow: "clipboard-read; clipboard-write", id: `term-frame-${open.size}-${Date.now()}` });
    $("#tabs").append(tab); $("#frames").append(frame);
    open.set(name, { tab, frame, label, agent });
  }
  activate(name);
  save();
}

// The agent buttons under a copy's (or group's) name: one per turned-on agent, Claude
// first. Each opens that copy's agent terminal on that agent's window (and is remembered
// as the copy's agent); for an agent you aren't signed in to, it opens its sign-in instead.
// Each agent's mark (constant SVG): the Claude sparkle Tiny Guy uses for Claude; the OpenAI
// logo for Codex (Bootstrap Icons, MIT), the Grok mark (from grok.com's icon) and the
// Antigravity mark (the arch from antigravity.google's icon, favicon.svg, in one color). The
// logos are their owners' trademarks, shown to identify each tool.
const AGENT_ICON = {
  claude: '<svg class="stroke" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 2.5v6.2M12 15.3v6.2M2.5 12h6.2M15.3 12h6.2M5.3 5.3l4.4 4.4M14.3 14.3l4.4 4.4M18.7 5.3l-4.4 4.4M9.7 14.3l-4.4 4.4"/></svg>',
  codex: '<svg class="fill" viewBox="0 0 16 16" aria-hidden="true"><path d="M14.949 6.547a3.94 3.94 0 0 0-.348-3.273 4.11 4.11 0 0 0-4.4-1.934A4.1 4.1 0 0 0 8.423.2 4.15 4.15 0 0 0 6.305.086a4.1 4.1 0 0 0-1.891.948 4.04 4.04 0 0 0-1.158 1.753 4.1 4.1 0 0 0-1.563.679A4 4 0 0 0 .554 4.72a3.99 3.99 0 0 0 .502 4.731 3.94 3.94 0 0 0 .346 3.274 4.11 4.11 0 0 0 4.402 1.933c.382.425.852.764 1.377.995.526.231 1.095.35 1.67.346 1.78.002 3.358-1.132 3.901-2.804a4.1 4.1 0 0 0 1.563-.68 4 4 0 0 0 1.14-1.253 3.99 3.99 0 0 0-.506-4.716m-6.097 8.406a3.05 3.05 0 0 1-1.945-.694l.096-.054 3.23-1.838a.53.53 0 0 0 .265-.455v-4.49l1.366.778q.02.011.025.035v3.722c-.003 1.653-1.361 2.992-3.037 2.996m-6.53-2.75a2.95 2.95 0 0 1-.36-2.01l.095.057L5.29 12.09a.53.53 0 0 0 .527 0l3.949-2.246v1.555a.05.05 0 0 1-.022.041L6.473 13.3c-1.454.826-3.311.335-4.15-1.098m-.85-6.94A3.02 3.02 0 0 1 3.07 3.949v3.785a.51.51 0 0 0 .262.451l3.93 2.237-1.366.779a.05.05 0 0 1-.048 0L2.585 9.342a2.98 2.98 0 0 1-1.113-4.094zm11.216 2.571L8.747 5.576l1.362-.776a.05.05 0 0 1 .048 0l3.265 1.86a3 3 0 0 1 1.173 1.207 2.96 2.96 0 0 1-.27 3.2 3.05 3.05 0 0 1-1.36.997V8.279a.52.52 0 0 0-.276-.445m1.36-2.015-.097-.057-3.226-1.855a.53.53 0 0 0-.53 0L6.249 6.153V4.598a.04.04 0 0 1 .019-.04L9.533 2.7a3.07 3.07 0 0 1 3.257.139c.474.325.843.778 1.066 1.303.223.526.289 1.103.191 1.664zM5.503 8.575 4.139 7.8a.05.05 0 0 1-.026-.037V4.049c0-.57.166-1.127.476-1.607s.752-.864 1.275-1.105a3.08 3.08 0 0 1 3.234.41l-.096.054-3.23 1.838a.53.53 0 0 0-.265.455zm.742-1.577 1.758-1 1.762 1v2l-1.755 1-1.762-1z"/></svg>',
  grok: '<svg class="fill" viewBox="44 44 424 424" aria-hidden="true"><path d="M210.484 312.759L343.465 210.383C349.984 205.364 359.302 207.322 362.408 215.117C378.758 256.231 371.454 305.64 338.925 339.563C306.397 373.487 261.137 380.927 219.768 363.983L174.577 385.803C239.394 432.008 318.104 420.581 367.289 369.251C406.303 328.564 418.386 273.104 407.088 223.091L407.19 223.198C390.807 149.726 411.218 120.359 453.03 60.3072C454.02 58.8833 455.01 57.4595 456 56L400.978 113.382V113.204L210.45 312.794"/><path d="M183.042 337.641C136.519 291.294 144.54 219.567 184.236 178.203C213.59 147.59 261.683 135.096 303.666 153.464L348.755 131.75C340.632 125.627 330.221 119.042 318.275 114.414C264.277 91.2407 199.63 102.774 155.735 148.516C113.513 192.549 100.236 260.254 123.036 318.027C140.069 361.206 112.148 391.748 84.0229 422.575C74.0561 433.503 64.0553 444.431 56 456L183.007 337.677"/></svg>',
  agy: '<svg class="fill" viewBox="12.9 14.2 86 86" aria-hidden="true"><path d="M89.6992 93.695C94.3659 97.195 101.366 94.8617 94.9492 88.445C75.6992 69.7783 79.7825 18.445 55.8659 18.445C31.9492 18.445 36.0325 69.7783 16.7825 88.445C9.78251 95.445 17.3658 97.195 22.0325 93.695C40.1159 81.445 38.9492 59.8617 55.8659 59.8617C72.7825 59.8617 71.6159 81.445 89.6992 93.695Z"/></svg>',
};
function agentButtons(name, label) {
  const box = el("div", { class: "agent-btns", role: "group", "aria-label": `Agents in ${label}` });
  for (const a of agentsInfo.agents) {
    const missing = agentInstalled[a.id] === false;
    const out = !missing && agentSignedIn[a.id] === false;
    const text = missing
      ? `${a.label}: ${agentsInstalling ? "being installed for you" : "not installed for you (an admin's Save on Settings → Agents installs it)"}`
      : `${a.label} in ${label}${out ? " (not signed in: opens its sign-in)" : ""}`;
    const mark = el("span", { "aria-hidden": "true", text: AGENT_ICON[a.id] ? "" : a.label.slice(0, 2) });
    if (AGENT_ICON[a.id]) mark.innerHTML = AGENT_ICON[a.id];   // constant SVG, not data
    const b = el("button", { type: "button", class: `agent-btn agent-${a.id}${out ? " signed-out" : ""}${missing ? " installing" : ""}${missing && agentsInstalling ? " busy" : ""}`,
      title: text, "aria-label": text, "data-agent": a.id, "aria-disabled": missing ? "true" : null }, mark);
    b.addEventListener("click", () => { if (!missing) (out ? openSignin(a.id) : openAgent(name, label, a.id)); });
    box.append(b);
  }
  for (const p of pluginPanels.filter((x) => x.location === "card")) {
    const b = el("button", { type: "button", class: "plugin-card-btn", text: p.label,
      title: `${p.label} for ${label} (the ${p.name} plugin)`, "aria-haspopup": "dialog" });
    b.addEventListener("click", () => openCardPanel(p, name, label, b));
    box.append(b);
  }
  box.hidden = !box.childElementCount;     // no agent turned on and no card panel: no empty row
  return box;
}

// ---------------------------------------------------------------- plugins' panels
// A card panel opens in a dialog over the page; an agent-terminal panel beside the agent
// terminal (the whole screen on a phone). plugins.js hosts the sandboxed frame.
// A note under a panel (its notify message, or why it closed).
function panelNote(node, text, kind = "") { say(node, text, kind); node.classList.add("plugin-note"); }

function panelContext(name, label, location) {
  return { login: me.login || "", role: me.role || "", location,
    session: name ? { name, label } : null, agents: agentsInfo.agents.map((a) => ({ id: a.id, label: a.label })) };
}

// The copy a panel is about: <name> when it is a copy on your list ("" for a group).
const panelCopy = (name) => ((lastState && lastState.projects) || []).some((x) => x.name === name) ? name : "";

function openCardPanel(p, name, label, opener) {
  const box = el("div", { class: "plugin-dialog-body" });
  const note = el("div", { class: "msg plugin-note", hidden: true, "aria-live": "polite" });
  const close = el("button", { type: "button", class: "icon-btn", "aria-label": `Close ${p.label}`, text: "✕" });
  const dlg = el("div", { class: "plugin-dialog", role: "dialog", "aria-modal": "true", "aria-label": `${p.label}: ${label}` },
    el("header", {}, el("h2", { text: `${p.label} · ${label}` }), close), box, note);
  const back = el("div", { class: "nav-backdrop plugin-backdrop" });
  let host = null;
  const done = () => { if (host) host.close(); dlg.remove(); back.remove(); document.removeEventListener("keydown", esc); opener.focus(); };
  const esc = (e) => { if (e.key === "Escape") done(); };
  close.addEventListener("click", done);
  back.addEventListener("click", done);
  document.addEventListener("keydown", esc);
  document.body.append(back, dlg);
  const copy = panelCopy(name);
  const openIt = (id) => { if (!agentsInfo.agents.some((a) => a.id === id)) return false; done(); openAgent(name, label, id); return true; };
  host = tgMountPanel(box, p, { session: name, copy, view: "card", context: () => panelContext(name, label, "card"),
    openAgent: openIt,
    notify: (text) => panelNote(note, text), resize: (h) => { host.frame.style.height = `${h}px`; },
    gone: (why) => panelNote(note, why, "bad"),
    fullscreen: (state) => tgOpenFull(p, label, state, { session: name, copy, context: () => panelContext(name, label, "card"),
      openAgent: openIt }) });
  close.focus();
}

const PANEL_ICON = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 5h16v11H9l-5 4z"/></svg>';
// The side panel of the active agent terminal: {panel, name, host} while one is open.
let side = null;
const narrow = () => matchMedia("(max-width: 760px)").matches;
function closeSidePanel(focusBack) {
  if (!side) return;
  side.host.close();
  const plugin = side.panel.plugin;
  side = null;
  $("#plugin-side").hidden = true;
  $("#frames").classList.remove("side-open");
  $("#terminals").classList.remove("side-open");
  renderAgentTabs();
  // renderAgentTabs made the toggle again: focus the new one
  if (focusBack) $(`#agent-tabs [data-panel="${plugin}"]`)?.focus();
}
// Escape closes the side panel from its header, its ✕ and its toggle (keys typed inside the
// panel's own frame stay with the panel's page).
const sideEscape = (e) => { if (e.key === "Escape" && side) { e.preventDefault(); closeSidePanel(true); } };
$("#plugin-side").addEventListener("keydown", sideEscape);
function openSidePanel(p, name) {
  if (side) closeSidePanel(false);
  const t = open.get(name);
  const aside = $("#plugin-side");
  const body = el("div", { class: "plugin-side-body" });
  const note = el("div", { class: "msg plugin-note", hidden: true, "aria-live": "polite" });
  const close = el("button", { type: "button", class: "icon-btn", "aria-label": `Close ${p.label}`, text: "✕" });
  close.addEventListener("click", () => closeSidePanel(true));
  const heading = el("h2", { text: p.label, tabindex: "-1" });
  aside.replaceChildren(el("header", {}, heading, close), body, note);
  aside.setAttribute("aria-label", `${p.label}: ${t ? t.label : name}`);
  aside.hidden = false;
  $("#frames").classList.add("side-open");
  $("#terminals").classList.add("side-open");       // the compose row and key bar type into the terminal: hidden
  const label = t ? t.label : name;
  const copy = panelCopy(name);
  const openIt = (id) => {
    if (!agentsInfo.agents.some((a) => a.id === id) || !open.has(name)) return false;
    activate(name); selectAgent(name, id);
    if (narrow()) closeSidePanel(false);
    return true;
  };
  const host = tgMountPanel(body, p, { session: name, copy, view: "agent-terminal",
    context: () => panelContext(name, label, "agent-terminal"), openAgent: openIt,
    notify: (text) => panelNote(note, text), gone: (why) => { side = null; panelNote(note, why, "bad"); },
    fullscreen: (state) => tgOpenFull(p, label, state, { session: name, copy,
      context: () => panelContext(name, label, "agent-terminal"), openAgent: openIt }) });
  side = { panel: p, name, host };
  renderAgentTabs();
  heading.focus();
}

// Each agent-terminal panel's badge (its handler's count, such as asks waiting), read every
// 15 seconds for the terminal on screen while the page is visible.
const panelBadges = new Map();     // `${plugin}\n${terminal}` -> count
async function readBadges() {
  const name = active;
  if (!name || !isAgentTerm(name) || document.hidden) return;
  for (const p of pluginPanels.filter((x) => x.location === "agent-terminal" && x.badge)) {
    const n = await tgPanelBadge(p, name);
    const key = `${p.plugin}\n${name}`;
    if (n !== panelBadges.get(key)) { panelBadges.set(key, n); if (active === name) renderAgentTabs(); }
  }
}
setInterval(readBadges, 15000);

// A copy's (or group's) agent terminal, on <id>'s window.
function openAgent(name, label, id) {
  store.set(AGENT_KEY(name), id);
  if (open.has(name)) { activate(name); selectAgent(name, id); save(); return; }
  openTerminal(name, label);
}

let statusTimer = null;
function setSignedIn(r) {
  if (!r || r.ok === false || !Array.isArray(r.agents)) return;
  const next = Object.fromEntries(r.agents.map((a) => [a.id, !!a.signed_in]));
  const inst = Object.fromEntries(r.agents.map((a) => [a.id, a.installed !== false]));
  const busy = !!r.installing;
  // Asked again every 5 s while the agents job runs, and every 30 s while an agent isn't installed.
  clearTimeout(statusTimer);
  if (busy || Object.values(inst).includes(false)) {
    statusTimer = setTimeout(async () => setSignedIn(await api("/api/agents/status")), busy ? 5000 : 30000);
  }
  if (JSON.stringify([next, inst, busy]) === JSON.stringify([agentSignedIn, agentInstalled, agentsInstalling])) return;
  agentSignedIn = next; agentInstalled = inst; agentsInstalling = busy;
  if (lastState) renderProjects(lastState, true);
}
// The profile menu's Agents list (nav.js) tells the page what it read.
document.addEventListener("tg-agents-status", (e) => setSignedIn(e.detail));

// Signing in to an agent: its sign-in command in a window of your home folder's terminal.
function openSignin(id) {
  const a = agentsInfo.agents.find((x) => x.id === id);
  openTerminal(`~signin:${id}`, `Sign in: ${a ? a.label : id}`);
}
window.tgOpenSignin = openSignin;

// ---------------------------------------------------------------- agent tabs
// Above an agent terminal: a tab per turned-on agent (Claude first), the current one
// selected. Choosing one switches the terminal to that agent's tmux window, starting it
// the first time. After them, a button for each turned-on plugin's agent-terminal panel.
async function loadAgents() {
  const [r, s, panels] = await Promise.all([api("/api/agents"), api("/api/agents/status"), tgLoadPanels()]);
  pluginPanels = panels;
  if (r.ok === false || !Array.isArray(r.agents)) return;
  agentsInfo = { agents: r.agents, loaded: true };
  setSignedIn(s);
  renderAgentTabs();
  if (lastState) renderProjects(lastState, true);
}

const runningState = new Map();  // terminal name -> Set of agent ids whose windows run, as last read
async function readRunning(name) {
  const r = await api(`/api/agents/session?name=${encodeURIComponent(name)}`);
  if (r.ok !== false) {
    runningState.set(name, new Set(r.running || []));
    if (active === name) renderAgentTabs();
  }
}

// End one agent's window in this terminal (two clicks: the first asks).
async function closeAgent(name, id, label, btn) {
  if (!btn.dataset.armed) {
    btn.dataset.armed = "1"; btn.classList.add("armed"); btn.textContent = "Close?";
    btn.setAttribute("aria-label", `Click again to close ${label}`);
    setTimeout(() => { if (btn.isConnected) renderAgentTabs(); }, 4000);
    return;
  }
  btn.disabled = true;
  const r = await api("/api/agents/close", { name, agent: id });
  if (r.ok === false) { btn.disabled = false; btn.textContent = "×"; btn.title = r.error; say($("#error"), r.error, "bad"); return; }
  const t = open.get(name);
  runningState.get(name)?.delete(id);
  if (t && t.agent === id) {                    // it was on screen: show another running agent, else Claude
    const left = [...(runningState.get(name) || [])].find((a) => a !== id);
    t.agent = null;
    selectAgent(name, left || firstAgent());
  } else renderAgentTabs();
  setTimeout(() => readRunning(name), 1500);
}

function selectAgent(name, id) {
  const t = open.get(name);
  if (!t || t.agent === id) { renderAgentTabs(); return; }
  t.agent = id;
  store.set(AGENT_KEY(name), id);
  t.frame.src = termUrl(name, id);
  renderAgentTabs();
  t.frame.focus();
}

// A sign-in tab, and My terminal while it shows a sign-in window: the sign-in link the agent
// prints, read from its window and joined again where the terminal wrapped it, offered whole
// with Open and Copy (a wrapped link can't be clicked or selected whole in the terminal).
// Read every 2 seconds until there is a link, then every 5, while that tab is shown.
const signinLinks = new Map();   // terminal name -> { agent, link }, as last read
let signinPoll = null, signinFor = null;
// The agent a terminal signs in to: its own for a sign-in tab, "" (whichever sign-in window
// it shows) for My terminal, null for any other terminal.
function signinAgentOf(name) {
  const m = /^~signin:([a-z]{1,20})$/.exec(name || "");
  return m ? m[1] : name === "~home" ? "" : null;
}
function watchSignin(name) {
  if (signinFor === name) return;
  clearTimeout(signinPoll);
  signinFor = name;
  if (name) readSigninLink(name);
}
async function readSigninLink(name) {
  const want = signinAgentOf(name);
  const r = document.hidden ? null : await api(`/api/agents/signin-link?agent=${encodeURIComponent(want)}`);
  if (signinFor !== name) return;                  // another tab since
  if (r) {
    const ok = r.ok !== false;
    const link = ok && /^https:\/\/[^\s]+$/.test(r.link || "") ? r.link : "";
    const agent = want || (ok && /^[a-z]{1,20}$/.test(r.agent || "") ? r.agent : "");
    const was = signinLinks.get(name) || { agent: "", link: "" };
    if (link !== was.link || agent !== was.agent) { signinLinks.set(name, { agent, link }); renderAgentTabs(); }
  }
  clearTimeout(signinPoll);
  signinPoll = setTimeout(() => { if (signinFor === name) readSigninLink(name); }, (signinLinks.get(name) || {}).link ? 5000 : 2000);
}
// The terminal, focused, so the code the sign-in page gives can be pasted straight in.
function focusTerminal(name) {
  const t = open.get(name);
  if (!t) return;
  t.frame.focus();
  try { t.frame.contentWindow.term?.focus(); } catch { /* not loaded yet */ }
}
// When a sign-in link is found: a dialog over the terminal offering it, once per link (Open,
// Copy link, Close or Escape put it away and give the terminal the focus, for the code the
// page gives). The bar above the terminal keeps offering the link.
const signinDismissed = new Set();   // "terminal name\nlink" put away (in this page only)
let signinPop = null;                // { key, node }
function closeSigninPop(focus) {
  if (!signinPop) return;
  const { key, node } = signinPop;
  signinDismissed.add(key);
  signinPop = null;
  node.remove();
  if (focus) focusTerminal(key.split("\n")[0]);
}
function showSigninPop(name, label, link) {
  const key = `${name}\n${link}`;
  if (signinPop && signinPop.key === key) return;
  if (signinPop) { signinPop.node.remove(); signinPop = null; }
  if (!link || signinDismissed.has(key)) return;
  const id = `signin-pop-${Date.now()}`;
  const node = el("div", { class: "signin-pop", role: "dialog", "aria-modal": "false", "aria-labelledby": `${id}-h`, "aria-describedby": `${id}-p` });
  const msg = el("p", { class: "muted signin-note", "aria-live": "polite", text: "" });
  const go = el("a", { class: "button primary signin-open", href: link, target: "_blank", rel: "noopener noreferrer", text: "Open the sign-in page" });
  go.addEventListener("click", () => setTimeout(() => closeSigninPop(true), 0));
  const copy = el("button", { type: "button", text: "Copy link" });
  copy.addEventListener("click", async () => {
    try { await navigator.clipboard.writeText(link); msg.textContent = "Copied."; }
    catch { msg.textContent = "Copy didn't work here: use Open instead."; }
  });
  const close = el("button", { type: "button", text: "Close" });
  close.addEventListener("click", () => closeSigninPop(true));
  node.addEventListener("keydown", (e) => { if (e.key === "Escape") { e.preventDefault(); closeSigninPop(true); } });
  const coarse = matchMedia("(pointer: coarse)").matches;      // the compose box (style.css)
  node.append(el("h2", { id: `${id}-h`, text: `Sign in to ${label}` }),
    el("p", { id: `${id}-p`, text: coarse
      ? "Open the sign-in page and sign in. If the page then shows a code, copy it, come back here, paste it in the box below the terminal and Send."
      : "Open the sign-in page and sign in. If the page then shows a code, copy it, come back here and paste it into the terminal." }),
    el("div", { class: "row" }, go, copy, close), msg);
  $("#frames").append(node);
  signinPop = { key, node };
  go.focus();
}

function signinBar(row, name) {
  const { agent, link } = signinLinks.get(name) || { agent: signinAgentOf(name), link: "" };
  if (!agent) { row.classList.remove("on"); showSigninPop(name, "", ""); return; }     // My terminal, on another window
  const a = agentsInfo.agents.find((x) => x.id === agent);
  const label = a ? a.label : agent;
  row.classList.add("on", "signin");
  if (!link) {
    row.append(el("span", { class: "muted signin-wait", text: `Waiting for the ${label} sign-in link…` }));
    showSigninPop(name, label, "");
    return;
  }
  const msg = el("span", { class: "muted signin-note", text: "" });
  const go = el("a", { class: "button primary signin-open", href: link, target: "_blank", rel: "noopener noreferrer", text: "Open" });
  go.addEventListener("click", () => setTimeout(() => { closeSigninPop(false); focusTerminal(name); }, 0));
  const copy = el("button", { type: "button", class: "rc-switch", text: "Copy link" });
  copy.addEventListener("click", async () => {
    try { await navigator.clipboard.writeText(link); msg.textContent = "Copied."; }
    catch { msg.textContent = "Copy didn't work here: Open the link instead."; }
    focusTerminal(name);
  });
  row.append(el("span", { class: "signin-label", text: `${label} sign-in link:` }), go, copy, msg,
    el("span", { class: "muted signin-hint", text: matchMedia("(pointer: coarse)").matches     // the compose box (style.css)
      ? "If the page gives you a code, paste it in the box below the terminal and Send."
      : "If the page gives you a code, paste it into the terminal below." }));
  showSigninPop(name, label, link);
}

function renderAgentTabs() {
  const row = $("#agent-tabs");
  if (!row) return;
  const t = active && open.get(active);
  row.replaceChildren();
  row.classList.remove("signin");
  const signing = t && signinAgentOf(active) !== null ? active : null;
  watchSignin(signing);
  if (signing) { signinBar(row, signing); return; }
  if (signinPop) { signinPop.node.remove(); signinPop = null; }     // not dismissed: shown again on that tab
  if (!t || !isAgentTerm(active)) { row.classList.remove("on"); return; }
  row.classList.add("on");
  const name = active;
  const list = el("div", { class: "agent-tablist", role: "tablist", "aria-label": `Agents in ${t.label}` });
  const tabs = agentsInfo.agents.map((a) => {
    const on = a.id === t.agent;
    const b = el("button", { type: "button", role: "tab", class: "agent-tab", "aria-selected": String(on),
      "aria-controls": t.frame.id, tabindex: on ? "0" : "-1", "data-agent": a.id,
      title: a.untested ? `${a.label} (untested on real accounts)` : a.label, text: a.label });
    b.addEventListener("click", () => { selectAgent(name, a.id); setTimeout(() => readRunning(name), 2500); });
    return b;
  });
  const running = runningState.get(name) || new Set();
  // Left / Right / Home / End move between the tabs; Enter or Space (or a click) chooses.
  list.addEventListener("keydown", (e) => {
    const i = tabs.indexOf(document.activeElement);
    if (i < 0) return;
    let j = null;
    if (e.key === "ArrowRight") j = (i + 1) % tabs.length;
    else if (e.key === "ArrowLeft") j = (i - 1 + tabs.length) % tabs.length;
    else if (e.key === "Home") j = 0;
    else if (e.key === "End") j = tabs.length - 1;
    if (j === null) return;
    e.preventDefault();
    tabs.forEach((b, k) => b.setAttribute("tabindex", k === j ? "0" : "-1"));
    tabs[j].focus();
  });
  // each tab, and beside it a close button while that agent's window runs
  tabs.forEach((b, k) => {
    const a = agentsInfo.agents[k];
    const wrap = el("span", { class: "agent-tabwrap", role: "presentation" }, b);
    if (running.has(a.id)) {
      const x = el("button", { type: "button", class: "agent-close", text: "×",
        title: a.id === "claude" ? `Close ${a.label} here (its conversation stays saved)` : `Close ${a.label} here (its conversation ends)`,
        "aria-label": `Close ${a.label}` });
      x.addEventListener("click", () => closeAgent(name, a.id, a.label, x));
      wrap.append(x);
    }
    list.append(wrap);
  });
  row.append(list);
  const current = tabs.find((b) => b.getAttribute("aria-selected") === "true");
  if (current) list.scrollLeft = Math.max(0, current.offsetLeft - list.offsetLeft - 8);    // in view on a phone
  for (const p of pluginPanels.filter((x) => x.location === "agent-terminal")) {
    const shown = !!side && side.panel.plugin === p.plugin && side.name === name;
    const n = panelBadges.get(`${p.plugin}\n${name}`);
    // a speech bubble, and the label (hidden on a narrow screen, where it is the button's name)
    const b = el("button", { type: "button", class: "agent-panel-btn", "data-panel": p.plugin, "aria-expanded": String(shown),
      "aria-controls": "plugin-side", "aria-label": n ? `${p.label}, ${n} waiting` : p.label,
      title: `${p.label} (the ${p.name} plugin)` });
    b.innerHTML = PANEL_ICON;                       // constant SVG, not data
    b.append(el("span", { class: "panel-label", text: p.label }));
    if (n) b.append(el("span", { class: "panel-badge", "aria-hidden": "true", text: String(n) }));
    b.addEventListener("click", () => (shown ? closeSidePanel(true) : openSidePanel(p, name)));
    b.addEventListener("keydown", sideEscape);
    row.append(b);
  }
  if (!runningState.has(name)) readRunning(name);
}

function activate(name) {
  if (side && side.name !== name) closeSidePanel(false);
  active = name;
  layout.classList.remove("list-view");
  for (const [n, t] of open) {
    const on = n === name;
    t.tab.setAttribute("aria-selected", String(on));
    t.frame.hidden = !on;
    if (on) t.frame.focus();
  }
  $("#terminals").hidden = open.size === 0;
  layout.classList.toggle("term-open", open.size > 0);
  renderAgentTabs();
  setTimeout(readBadges, 300);
  save();
}

function closeTerminal(name) {
  const t = open.get(name); if (!t) return;
  if (side && side.name === name) closeSidePanel(false);
  if (name.startsWith("~watch:") && typeof endWatch === "function") endWatch(name);
  t.tab.remove(); t.frame.remove(); open.delete(name);
  if (active === name) active = open.size ? [...open.keys()].at(-1) : null;
  if (active) activate(active);
  else { $("#terminals").hidden = true; layout.classList.remove("term-open", "term-max"); renderAgentTabs(); }
  save();
}

function save() {
  // A watch or a sign-in is never reopened by itself.
  const once = (n) => n.startsWith("~watch:") || n.startsWith("~signin:");
  const keep = [...open].filter(([n]) => !once(n));
  store.set(TABS_KEY, { open: keep.map(([n, t]) => [n, t.label]), active: active && once(active) ? null : active });
}

$("#term-popout").addEventListener("click", () => {
  if (active) window.open(termUrl(active, (open.get(active) || {}).agent), "_blank", "noopener");
});
$("#term-max").addEventListener("click", () => {
  const on = layout.classList.toggle("term-max");
  $("#term-max").textContent = on ? "Show projects" : "Expand";
});

// Input for the active terminal, as if typed there (the compose box below, and the phone's
// key bar in keybar.js). The iframe is same-origin, and ttyd exposes its xterm.js instance
// as window.term: term.input() (xterm.js 5) raises the terminal's onData, which ttyd sends on.
function activeTerm() {
  const t = active && open.get(active);
  return t && t.frame.contentWindow && t.frame.contentWindow.term;
}
function termInput(data) {
  const term = activeTerm();
  if (!term) return false;
  if (typeof term.input === "function") term.input(data, true);
  else term._core?.coreService?.triggerDataEvent(data, true);
  return true;
}

// Compose box: iOS dictation typed straight into xterm.js arrives twice, so on
// phones you dictate into a normal text box and Send it as one paste (bracketed
// paste, so Claude takes newlines as text), followed by Enter.
const composeText = $("#compose-text");
function deliver(withEnter) {
  const term = activeTerm();
  const text = composeText.value.replace(/\s+$/, "");
  if (!term || !text) return;
  term.paste(text);
  if (withEnter) setTimeout(() => termInput("\r"), 60);
  composeText.value = "";
  autosize();
}
// (empty: back to its one row; a long placeholder would otherwise count as text)
function autosize() { composeText.style.height = "auto"; if (composeText.value) composeText.style.height = `${composeText.scrollHeight}px`; }
composeText.addEventListener("input", autosize);
composeText.addEventListener("keydown", (e) => {
  // Return sends (as the keyboard's "send" key says); Shift+Return adds a line.
  if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); deliver(true); }
});
$("#compose").addEventListener("submit", (e) => { e.preventDefault(); deliver(true); });
$("#compose-insert").addEventListener("click", () => deliver(false));

// On a phone the terminal covers the list; "Projects" goes back to it, tabs stay open.
$("#term-back").addEventListener("click", () => layout.classList.add("list-view"));

const TABS_KEY = filtered ? `tinyguy.tabs?${[...only].sort().join(",")}` : "tinyguy.tabs";
const saved = store.get(TABS_KEY, { open: [], active: null });
// The agent list first, so a reopened agent terminal starts on the agent last used there.
loadAgents().finally(() => {
  for (const [n, label] of saved.open || []) if (!n.startsWith("~watch:") && !n.startsWith("~signin:")) openTerminal(n, label);
  if (saved.active && open.has(saved.active)) activate(saved.active);
});
// Home-screen web apps have no browser reload; this is it. Terminal tabs come
// back (they're remembered), and tmux keeps Claude running meanwhile.
$("#reload")?.addEventListener("click", () => location.reload());   // the ☰ menu's Reload on other layouts

whoami();
refresh();
setInterval(() => { if (!document.hidden) refresh(); }, REFRESH_MS);
setInterval(() => { if (!document.hidden && me.login) loadCopies(); }, 3 * REFRESH_MS);
setInterval(() => { if (!document.hidden && me.login) fetchCopies(); }, FETCH_MS);
document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
