// The Settings page (needs accounts.js: el): its menu and pages. Each page has its own address
// (/settings#github, #catalog, #upgrades, and #plugin-<id> for a plugin's system-tab panel), so
// the back button goes to the page before. An address naming something inside a page
// (/settings#doppler) shows that page and scrolls to it. On a wide screen the menu stays beside
// the page. On a phone /settings is the menu alone, and a page has a link back to it.
// /admin/system redirects here with ?tab=machine, kept only when the address has no #page.
"use strict";

// tgAddSystemTab adds a page and its menu entry (a plugin's panel; admin-plugins.js) and
// returns the page's section; tgSettingsMark says beside a menu entry what is waiting there
// (nav.js).
let tgAddSystemTab = null;
let tgSettingsMark = null;
(() => {
  const main = document.querySelector("main.settings");
  if (!main) return;
  const nav = document.getElementById("settings-nav");
  const host = document.getElementById("settings-pages");
  const links = () => [...nav.querySelectorAll("a")];
  const pages = () => [...host.querySelectorAll(":scope > .settings-page")];
  const hashOf = (a) => a.getAttribute("href").slice(1);
  const wide = matchMedia("(min-width: 761px)");
  const asked = new URLSearchParams(location.search).get("tab");
  if (location.search) history.replaceState(null, "", `${location.pathname}${location.hash || (asked ? `#${asked}` : "")}`);

  function show() {
    const hash = location.hash.slice(1);
    const all = pages();
    const named = all.find((p) => p.dataset.page === hash);
    const inside = hash && !named ? document.getElementById(hash) : null;
    const holder = inside && all.find((p) => p.contains(inside));
    const page = named || holder || all[0];
    const atIndex = !named && !holder;
    main.classList.toggle("at-index", atIndex);
    for (const p of all) p.hidden = p !== page || (atIndex && !wide.matches);
    for (const a of links()) {
      if (hashOf(a) === page.dataset.page && !(atIndex && !wide.matches)) a.setAttribute("aria-current", "page");
      else a.removeAttribute("aria-current");
    }
    document.title = atIndex ? "Settings · tinyguy" : `${page.dataset.label} · Settings · tinyguy`;
    if (holder) inside.scrollIntoView({ block: "start" });
    return page;
  }

  // The reader's place follows a page opened from the menu on a phone, where the menu goes away.
  nav.addEventListener("click", (e) => {
    const a = e.target.closest("a");
    if (!a || wide.matches) return;
    setTimeout(() => { const p = pages().find((x) => x.dataset.page === hashOf(a)); if (p) p.focus({ preventScroll: true }); });
  });
  window.addEventListener("hashchange", () => {
    const page = show();
    if (page.dataset.page === location.hash.slice(1) || !location.hash) window.scrollTo(0, 0);
  });
  wide.addEventListener("change", show);
  for (const p of pages()) p.tabIndex = -1;
  show();

  tgAddSystemTab = (hash, label) => {
    const section = el("section", { class: "card" });
    document.getElementById("settings-nav-machine").append(el("a", { href: `#${hash}`, text: label }));
    host.append(el("div", { class: "settings-page", id: `${hash}-card`, "data-page": hash, "data-label": label,
      tabindex: "-1", hidden: true }, section));
    if (location.hash === `#${hash}`) show();
    return section;
  };
  tgSettingsMark = (hash, text) => {
    const a = links().find((x) => hashOf(x) === hash);
    if (a) a.append(" ", el("span", { class: "settings-mark", text }));
  };
})();
