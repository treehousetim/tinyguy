// Settings' System tabs, for admins (settings.html loads this file for admins only): the
// machine's names and version, upgrades (check, upgrade, the [upgrade] settings, the last
// upgrade) and alert mail. The DNS and certificates tab is admin-dns.js, the Agents tab
// admin-agents.js, the Plugins tab admin-plugins.js; the Personal tab is personal.js.
"use strict";

// The page's tabs (the WAI-ARIA tabs pattern): one tab per section, each with its own
// address (/settings#personal, #catalog, #machine, #dns, #upgrades, #mail, #agents, #plugins, and
// #plugin-<id> for a plugin's system-tab panel), so the back button goes to the tab before.
// An address naming something inside a tab (/settings#doppler) shows that tab and scrolls to
// it. /admin/system redirects here with ?tab=machine (its first tab), kept only when the
// address has no #tab. Left / Right / Home / End move between the tabs and show each.
// tgAddSystemTab() adds a tab and its section (a plugin's panel; admin-plugins.js).
let tgAddSystemTab = null;
(() => {
  const list = () => [...document.querySelectorAll('#sys-tabs [role="tab"]')];
  if (!list().length) return;
  const panel = (t) => document.getElementById(t.getAttribute("aria-controls"));
  for (const t of list()) {
    const p = panel(t);
    p.setAttribute("role", "tabpanel");
    p.setAttribute("aria-labelledby", t.id);
    p.tabIndex = 0;
  }
  const asked = new URLSearchParams(location.search).get("tab");
  if (location.search) history.replaceState(null, "", `${location.pathname}${location.hash || (asked ? `#${asked}` : "")}`);
  function show(hash, focus) {
    const tabs = list();
    // a tab's own address, else the tab holding the element of that id, else the first tab
    const inside = hash && !tabs.some((t) => t.dataset.hash === hash) ? document.getElementById(hash) : null;
    const tab = tabs.find((t) => t.dataset.hash === hash)
      || (inside && tabs.find((t) => panel(t).contains(inside))) || tabs[0];
    for (const t of tabs) {
      const on = t === tab;
      t.setAttribute("aria-selected", String(on));
      t.tabIndex = on ? 0 : -1;
      panel(t).hidden = !on;
    }
    if (focus) tab.focus();
    tab.scrollIntoView({ block: "nearest", inline: "nearest" });
    if (inside && panel(tab).contains(inside)) inside.scrollIntoView({ block: "start" });
  }
  function go(tab, focus) {
    if (location.hash !== `#${tab.dataset.hash}`) history.pushState(null, "", `#${tab.dataset.hash}`);
    show(tab.dataset.hash, focus);
  }
  for (const t of list()) t.addEventListener("click", () => go(t, false));
  document.getElementById("sys-tabs").addEventListener("keydown", (e) => {
    const tabs = list();
    const i = tabs.indexOf(document.activeElement);
    if (i < 0) return;
    let j = null;
    if (e.key === "ArrowRight") j = (i + 1) % tabs.length;
    else if (e.key === "ArrowLeft") j = (i - 1 + tabs.length) % tabs.length;
    else if (e.key === "Home") j = 0;
    else if (e.key === "End") j = tabs.length - 1;
    if (j === null) return;
    e.preventDefault();
    go(tabs[j], true);
  });
  window.addEventListener("popstate", () => show(location.hash.slice(1), false));
  window.addEventListener("hashchange", () => show(location.hash.slice(1), false));
  show(location.hash.slice(1), false);
  // A tab and its (hidden) section, after the others; returns the section.
  tgAddSystemTab = (hash, label) => {
    const tab = el("button", { type: "button", role: "tab", id: `tab-${hash}`, "aria-controls": `${hash}-card`,
      "aria-selected": "false", tabindex: "-1", "data-hash": hash, text: label });
    const section = el("section", { class: "card", id: `${hash}-card`, role: "tabpanel", "aria-labelledby": `tab-${hash}`,
      tabindex: "0", hidden: true });
    document.getElementById("sys-tabs").append(tab);
    document.querySelector("main").append(section);
    tab.addEventListener("click", () => go(tab, false));
    if (location.hash === `#${hash}`) show(hash, false);
    return section;
  };
})();

(() => {
  const fmtTime = (t) => (t ? new Date(t * 1000).toLocaleString() : "");
  let following = false;

  function facts(box, rows) {
    box.replaceChildren(...rows.filter(Boolean).flatMap(([k, v]) =>
      [el("dt", { text: k }), el("dd", {}, ...(Array.isArray(v) ? v : [v]))]));
  }

  // ---------------------------------------------------------------- Machine
  async function loadMachine() {
    const m = await api("/api/admin/system");
    if (m.ok === false) { say($("#top-msg"), m.error, "bad"); return; }
    const v = versionInfo;
    const shown = v.version ? `${v.version}` + (v.commit ? ` (commit ${v.commit}${v.date ? `, ${v.date}` : ""})` : "") : "unknown";
    facts($("#machine-facts"), [
      ["Domain for dev sites", el("code", { text: m.domain })],
      ["Dashboard's name", el("code", { text: m.dashboard })],
      ["Tailnet name", m.tailnet ? el("code", { text: m.tailnet }) : el("span", { class: "muted", text: "unknown (tailscale didn't answer)" })],
      ["Tiny Guy version", shown],
      ["Config file", el("code", { text: m.config })],
    ]);
    $("#machine-config").textContent = m.config;
    showRcPrefix(m.remote_control);
    showLimits(m.limits);
  }

  // Remote Control names: the machine prefix ([remote_control] prefix); empty is the default.
  function showRcPrefix(rc) {
    if (!rc) return;
    const input = $("#rc-prefix");
    input.value = rc.prefix || "";
    input.placeholder = rc.default || "";
    $("#rc-prefix-help").textContent = rc.default
      ? `Empty: ${rc.default}, from the dashboard's name.` : "Empty: no machine prefix.";
  }
  $("#b-rc-prefix-save").addEventListener("click", async (e) => {
    busy(e.target, true, "Saving…");
    const r = await api("/api/admin/rc-prefix", { prefix: $("#rc-prefix").value.replace(/\s+/g, " ").trim() });
    busy(e.target, false);
    if (!r.ok) { say($("#m-rc-prefix-save"), r.error, "bad"); return; }
    showRcPrefix({ prefix: r.prefix, default: r.default });
    say($("#m-rc-prefix-save"), r.effective ? `Saved: Remote Control names start with ${r.effective}.`
      : "Saved: Remote Control names start with the repository or the group.", "ok");
  });

  // Memory per person ([limits]): each value a percentage of the machine's memory or a size;
  // empty is the default.
  const limitKeys = ["memory_high", "memory_max", "memory_swap_max"];
  const fmtBytes = (n) => {
    const g = n / 2 ** 30;
    return g >= 1 ? `${Math.round(g * 10) / 10}G` : `${Math.round(n / 2 ** 20)}M`;
  };
  let limits = null;
  function showLimits(l) {
    if (!l) return;
    limits = l;
    for (const k of limitKeys) {
      const input = $(`#lim-${k}`);
      input.value = l[k] || "";
      input.placeholder = l.default_bytes && l.default_bytes[k]
        ? `${l.defaults[k]} (${fmtBytes(l.default_bytes[k])})` : l.defaults[k];
    }
    const e = l.effective || {};
    $("#lim-help").textContent = l.ram_total
      ? `This machine has ${fmtBytes(l.ram_total)} of memory. Each person: slowed past ${fmtBytes(e.memory_high)}, ` +
        `stopped at ${fmtBytes(e.memory_max)}, up to ${fmtBytes(e.memory_swap_max)} of swap.`
      : "This machine's memory size couldn't be read.";
    const people = l.people || [];
    const use = $("#lim-use");
    use.hidden = !people.length;
    facts(use, people.map((p) => [p.login, p.memory_current == null
      ? el("span", { class: "muted", text: "nothing running" })
      : `${fmtBytes(p.memory_current)} in use`]));
  }
  $("#b-limits-save").addEventListener("click", async (e) => {
    const body = {};
    for (const k of limitKeys) body[k] = $(`#lim-${k}`).value.trim();
    busy(e.target, true, "Saving…");
    const r = await api("/api/admin/limits", body);
    busy(e.target, false);
    if (!r.ok) { say($("#m-limits-save"), r.error, "bad"); return; }
    if (limits) showLimits({ ...limits, ...r.limits, effective: r.effective });
    if (r.error) { say($("#m-limits-save"), r.error, "bad"); return; }
    say($("#m-limits-save"), `Saved: applied to ${r.accounts} ${r.accounts === 1 ? "account" : "accounts"}.`, "ok");
  });

  // ---------------------------------------------------------------- Upgrades
  async function upgradeState() {
    try { return await (await fetch("/api/upgrade", { cache: "no-store" })).json(); } catch { return null; }
  }

  function showLast(s) {
    const box = $("#upgrade-last");
    if (s.running) {
      box.replaceChildren(el("div", { class: "msg", text: `An upgrade is running (started ${fmtTime(s.started)}). ` +
        "The dashboard restarts during it; this page keeps asking and reloads when it has finished." }));
      return;
    }
    if (!s.finished) { box.replaceChildren(el("span", { class: "muted", text: "No upgrade is recorded on this machine." })); return; }
    const out = el("pre", { class: "upgrade-output", text: stripAnsi(s.output) });
    if (s.error) {
      box.replaceChildren(
        el("div", { class: "msg bad", text: `Failed on ${fmtTime(s.finished)}; the machine went back to the version it was on.` }),
        el("pre", { class: "upgrade-output", text: stripAnsi(s.error) }),
        el("div", { class: "muted", text: "Output:" }), out);
      return;
    }
    out.hidden = true;
    const more = el("button", { type: "button", text: "Output", onclick: () => { out.hidden = !out.hidden; } });
    box.replaceChildren(el("div", { class: "msg ok", text: `Finished on ${fmtTime(s.finished)} without errors.` }),
      s.output ? more : null, out);
  }

  // One release: its name (a link to GitHub), after, and its notes from /api/upgrade/notes' answer.
  function releaseNotes(r, got, text, after) {
    const md = got.ok ? (text || "(no notes)") : `(couldn't read the notes: ${got.error || "no answer"})`;
    return el("div", {}, el("h4", {}, r.url ? el("a", { href: r.url, target: "_blank", rel: "noopener", text: r.name }) : r.name, after),
      typeof tgMarkdown === "function" ? tgMarkdown(md) : el("pre", { text: md }));
  }

  // The last versions installed on this machine, newest first, with their notes. Read again
  // only when the list changes, or when the notes couldn't be read.
  let installedFor = "";
  async function showInstalled(s) {
    const list = s.installed || [];
    $("#upgrade-installed").hidden = !list.length;
    const sig = list.map((r) => `${r.tag} ${r.installed}`).join(" ");
    if (sig === installedFor) return;
    installedFor = sig;
    if (!list.length) return;
    const got = await api(`/api/upgrade/notes?list=installed&count=${list.length}`);
    if (installedFor !== sig) return;                      // a later list is being read
    if (!got.ok) installedFor = "";
    const text = Object.fromEntries((got.releases || []).map((n) => [n.tag, n.notes]));
    $("#upgrade-installed-notes").replaceChildren(...list.map((r) => releaseNotes(r, got, text[r.tag],
      r.installed ? el("span", { class: "muted", text: ` installed ${fmtTime(r.installed)}` }) : null)));
  }

  function showUpgrade(s, version) {
    const avail = s.available || [];
    facts($("#upgrade-facts"), [
      ["This machine", version || s.current || "unknown"],
      ["Newest release", s.latest || el("span", { class: "muted", text: "unknown (not checked yet)" })],
      ["Last checked", s.checked ? [fmtTime(s.checked)] : el("span", { class: "muted", text: "never" })],
      s.check_error ? ["Check failed", el("span", { class: "bad", text: s.check_error })] : null,
      ["Following", s.channel === "main" ? "the main branch" : "releases"],
    ]);
    const go = $("#b-upgrade-go");
    const label = s.channel === "main" ? "Upgrade to the newest commit on main" : (avail.length ? `Upgrade to ${avail[0].tag}` : "");
    go.hidden = !label || !!s.running;
    go.textContent = label;
    go.dataset.label = label;
    const notes = $("#upgrade-notes");
    // the same releases as on the last check: the notes stay as they are (open, and with More's pages)
    const sig = avail.map((r) => r.tag).join(" ");
    if (sig === notesFor) { finishUpgrade(s); return; }
    notesFor = sig;
    notes.replaceChildren();
    if (avail.length) {
      // Read (/api/upgrade/notes) and built when first opened, 5 releases at a time (More adds the next 5).
      const list = el("div", { class: "upgrade-notes", hidden: "" });
      const PAGE = 5;
      let shown = 0;
      const more = el("button", { type: "button", text: "More" });
      const addPage = async () => {
        more.remove();
        const got = await api(`/api/upgrade/notes?start=${shown}&count=${PAGE}`);
        const text = Object.fromEntries((got.releases || []).map((n) => [n.tag, n.notes]));
        for (const r of avail.slice(shown, shown + PAGE)) {
          list.append(releaseNotes(r, got, text[r.tag]));
        }
        shown = Math.min(avail.length, shown + PAGE);
        if (shown < avail.length) { more.textContent = `More (${avail.length - shown})`; list.append(more); }
      };
      more.addEventListener("click", addPage);
      notes.append(el("button", { type: "button", text: `Release notes (${avail.length})`, onclick: () => {
        list.hidden = !list.hidden;
        if (!shown) addPage();
      } }), list);
    }
    finishUpgrade(s);
  }
  let notesFor = null;
  function finishUpgrade(s) {
    $("#up-auto").checked = !!s.auto;
    for (const r of document.querySelectorAll("#f-upgrade [name=channel]")) r.checked = r.value === (s.channel || "release");
    $("#up-main-warn").hidden = s.channel !== "main";
    showLast(s);
    showInstalled(s);
    if (s.running && !following) follow(null);
  }

  let version = "", versionInfo = {};
  async function loadUpgrade() {
    const s = await upgradeState();
    if (!s || s.ok === false) { say($("#m-upgrade"), (s && s.error) || "couldn't read the upgrade state", "bad"); return; }
    showUpgrade(s, version);
  }

  // As upgrade.js: the upgrade restarts the dashboard, so keep asking until the job reports.
  // <before>: when the previous job started (null: any job that has finished counts).
  async function follow(before) {
    following = true;
    showLast({ running: true, started: Math.floor(Date.now() / 1000) });
    if (typeof tgUpgradeStarted === "function") tgUpgradeStarted();     // nav.js covers the page
    $("#b-upgrade-go").hidden = true;
    for (;;) {
      await new Promise((ok) => setTimeout(ok, 4000));
      const s = await upgradeState();
      if (!s || !s.ok || s.running || !s.finished || (before !== null && s.started === before)) continue;
      following = false;
      if (s.error) { showUpgrade(s, version); return; }
      (typeof tgReloadWhenReady === "function" ? tgReloadWhenReady() : location.reload());
      return;
    }
  }

  // The check for new releases: when the Upgrades tab is shown, then every 30 seconds while it
  // is shown and the page is visible (nothing runs in a background tab or a locked phone).
  // GitHub's answer is asked for with its ETag (upgrade.fetch_releases), so an unchanged list
  // isn't counted in its hourly limit.
  const upCard = $("#upgrade-card");
  let lastCheck = 0, checking = false;
  async function checkNow() {
    if (checking || following || upCard.hidden || document.hidden) return;
    checking = true; lastCheck = Date.now();
    const r = await api("/api/admin/upgrade/check", {});
    checking = false;
    if (!r.ok) { say($("#m-upgrade"), r.error, "bad"); return; }
    loadUpgrade();
  }
  const checkIfDue = () => { if (Date.now() - lastCheck >= 30 * 1000) checkNow(); };
  new MutationObserver(() => { if (!upCard.hidden) checkIfDue(); }).observe(upCard, { attributes: true, attributeFilter: ["hidden"] });
  document.addEventListener("visibilitychange", checkIfDue);
  setInterval(checkIfDue, 5 * 1000);

  $("#b-upgrade-go").addEventListener("click", async (e) => {
    const before = ((await upgradeState()) || {}).started || 0;
    busy(e.target, true, "Starting…");
    const r = await api("/api/admin/upgrade", {});
    busy(e.target, false);
    if (!r.ok) { say($("#m-upgrade"), r.error, "bad"); return; }
    say($("#m-upgrade"), "");
    follow(before);
  });

  for (const r of document.querySelectorAll("#f-upgrade [name=channel]")) {
    r.addEventListener("change", () => { $("#up-main-warn").hidden = r.value !== "main" || !r.checked; });
  }

  $("#b-upgrade-save").addEventListener("click", async (e) => {
    const channel = ($("#f-upgrade [name=channel]:checked") || {}).value || "release";
    busy(e.target, true, "Saving…");
    const r = await api("/api/admin/upgrade/settings", { channel, auto: $("#up-auto").checked });
    busy(e.target, false);
    if (!r.ok) { say($("#m-upgrade-save"), r.error, "bad"); return; }
    say($("#m-upgrade-save"), `Saved: follows ${r.channel === "main" ? "the main branch" : "releases"}; new releases are ` +
      (r.auto ? "installed by the daily check." : "installed only when an admin upgrades."), "ok");
    loadUpgrade();
  });

  // ---------------------------------------------------------------- Email
  async function loadMail() {
    const m = await api("/api/admin/mail");
    const box = $("#mail-now");
    if (m.ok === false) { say($("#m-mail"), m.error, "bad"); box.replaceChildren(); return; }
    const to = (m.recipients || []).join(", ");
    if (m.configured) {
      const dl = el("dl", { class: "facts" });
      facts(dl, [
        ["Sending address", m.name ? `${m.name} <${m.from}>` : m.from],
        ["Recipients", [to || el("span", { class: "muted", text: "none" }), el("span", { class: "muted", text: " (ALERTS_TO in /etc/tinyguy/mail.env)" })]],
        (m.system_files || []).length ? ["System files", el("span", { class: "bad", text: `out of date: ${m.system_files.join(", ")} (dev upgrade)` })] : null,
      ]);
      box.replaceChildren(el("div", { class: "msg ok", text: "Alert mail is set up: failed services, disk space, the certificate's expiry, and invitations." }), dl,
        el("p", { class: "muted dns-help" }, "To change the recipients or the key, run ", el("code", { text: "dev mail setup" }),
          " in the Admin terminal (", el("code", { text: "--alerts-to a@x,b@y" }), ", ", el("code", { text: "--new-key" }), ")."));
      $("#mail-actions").hidden = false;
      $("#b-mail-test").textContent = to ? `Send a test to ${to}` : "Send a test";
    } else {
      const dl = el("dl", { class: "facts" });
      facts(dl, [
        ["Sending domain", m.mail_domain ? el("code", { text: m.mail_domain }) : el("span", { class: "muted", text: "not set (mail_domain in the config file)" })],
        ["Recipients", to ? [to, el("span", { class: "muted", text: " (the active admins; setup uses these unless given --alerts-to)" })]
          : el("span", { class: "muted", text: "no admin login is an email address; setup asks for the addresses" })],
      ]);
      box.replaceChildren(el("div", { class: "msg bad", text: "Alert mail isn't set up: this machine sends no alerts, and invitations are copied by hand." }), dl,
        el("p", { class: "muted dns-help" }, "Set it up in the Admin terminal with ", el("code", { text: "dev mail setup" }),
          " (it asks for a Resend API key once), then ", el("code", { text: "dev mail test" }), " sends a test message."));
      $("#mail-actions").hidden = true;
    }
  }

  $("#b-mail-test").addEventListener("click", async (e) => {
    busy(e.target, true, "Sending…");
    const r = await api("/api/admin/mail/test", {});
    busy(e.target, false);
    say($("#m-mail"), r.ok ? `Sent to ${(r.to || []).join(", ")}.` : r.error, r.ok ? "ok" : "bad");
  });

  async function load() {
    versionInfo = await api("/api/version");
    version = versionInfo.version || "";
    loadMachine();
    loadUpgrade();
    loadMail();
  }
  load();
})();
