// Admin → System → Plugins: the plugin sources ([plugins] sources), the plugins they offer
// and their versions (from the last check, plugins-index.json), what is installed and on,
// each installed plugin's settings, and requested installs. Install, Turn on / off, Update,
// Settings and Remove ask the root helper (plugins_* operations), which starts a background
// job (lib/tinyguy/pluginjob.py); this page follows the job until it reports its end. Before
// Install, the version's extension points (what it does on this machine) are shown.
// Plugins' system-tab panels get a tab of their own on this page (plugins.js hosts them).
"use strict";
(() => {
  let info = null;
  let following = false;
  let jobFor = "";                 // the plugin whose card shows the running job ("" for the tab's foot)
  let quiet = false;               // a check started by the tab itself (checkQuietly) is running
  const fmtTime = (t) => (t ? new Date(t * 1000).toLocaleString() : "");
  const short = (c) => (c || "").slice(0, 12);
  const canAct = () => !!info && !info.busy && !following && !quiet && !(info.job && info.job.running);

  function points(list) {
    return el("ul", { class: "plugin-points" }, ...(list || []).map((p) => el("li", { text: p })));
  }

  // ---------------------------------------------------------------- installed
  function settingField(pid, s, value) {
    const id = `ps-${pid}-${s.key}`;
    if (s.type === "bool") {
      const box = el("input", { type: "checkbox", role: "switch", id, "data-key": s.key });
      box.checked = !!value;
      return el("label", { class: "check", for: id }, box, ` ${s.label}`);
    }
    if (s.type === "choice") {
      const sel = el("select", { id, "data-key": s.key }, ...s.choices.map((c) => el("option", { value: c, text: c })));
      sel.value = value;
      return el("label", { for: id }, `${s.label} `, sel);
    }
    const input = el("input", { type: "text", id, "data-key": s.key, maxlength: "200", autocomplete: "off", spellcheck: "false",
      "aria-describedby": `${id}-note` });
    input.value = value ?? "";
    return el("div", {}, el("label", { for: id }, `${s.label} `, input),
      el("div", { class: "muted dns-help", id: `${id}-note`,
        text: "Everyone with an account on this machine can read this value: never put a password, token or other secret here." }));
  }

  function settingsForm(pid, p) {
    const schema = (p.manifest && p.manifest.settings) || [];
    if (!schema.length) return null;
    const form = el("form", { class: "form sys-settings plugin-settings", autocomplete: "off" },
      el("fieldset", {}, el("legend", { text: "Settings" }), ...schema.map((s) => settingField(pid, s, (p.settings || {})[s.key]))));
    const save = el("button", { type: "submit", class: "primary", text: "Save settings", disabled: true });
    form.append(el("div", { class: "dns-actions" }, save));
    const changed = () => schema.some((s) => {
      const f = form.querySelector(`[data-key="${s.key}"]`);
      return (s.type === "bool" ? f.checked : f.value) !== (p.settings || {})[s.key];
    });
    form.addEventListener("input", () => { save.disabled = !canAct() || !changed(); });
    form.addEventListener("change", () => { save.disabled = !canAct() || !changed(); });
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!canAct()) return;
      const values = {};
      for (const s of schema) {
        const f = form.querySelector(`[data-key="${s.key}"]`);
        values[s.key] = s.type === "bool" ? f.checked : f.value;
      }
      busy(save, true, "Saving…");
      const before = (await jobState() || {}).started ?? 0;
      const r = await api("/api/admin/plugins/settings", { id: pid, values });
      busy(save, false);
      if (!r.ok) { say($("#m-plugins"), r.error, "bad"); return; }
      say($("#m-plugins"), `Saved ${p.manifest.name}'s settings.`, "ok");
      if (p.on) { jobFor = pid; follow(before, `Writing everyone's ${p.manifest.name} files again…`); } else load();
    });
    return form;
  }

  function installedCard(pid, p) {
    const m = p.manifest || { name: pid, points: [] };
    const update = (info.updates || []).find((u) => u.id === pid);
    const head = el("header", { class: "plugin-card-head" },
      el("b", { text: m.name }), el("span", { class: "plugin-card-version", text: p.version }),
      el("span", { class: p.on ? "badge ok" : "badge", text: p.on ? "on" : "off" }));
    const acts = el("div", { class: "dns-actions" });
    if (update) {      // an update: only that, until it is installed
      const up = el("button", { type: "button", class: "primary", text: `Update to ${update.newest}`, disabled: !canAct(),
        title: `commit ${short(update.commit)}` });
      up.addEventListener("click", () => act(up, "/api/admin/plugins/update", { id: pid, version: update.newest, commit: update.commit },
        `Updating ${m.name} to ${update.newest}…`, pid));
      acts.append(up);
    } else {
      const toggle = el("button", { type: "button", class: p.on ? "" : "primary", text: p.on ? "Turn off" : "Turn on", disabled: !canAct() });
      toggle.addEventListener("click", () => act(toggle, "/api/admin/plugins/on", { id: pid, on: !p.on },
        p.on ? `Turning ${m.name} off for everyone…` : `Turning ${m.name} on for everyone…`, pid));
      const rm = el("button", { type: "button", class: "danger", text: "Remove", disabled: !canAct() });
      rm.addEventListener("click", () => {
        if (!rm.dataset.armed) { rm.dataset.armed = "1"; rm.textContent = "Remove? Click again"; setTimeout(() => render(), 4000); return; }
        act(rm, "/api/admin/plugins/remove", { id: pid }, `Removing ${m.name}…`, pid);
      });
      acts.append(toggle, rm);
    }
    const blocked = (info.blocked || {})[pid] || [];
    return el("div", { class: "plugin-card" }, head,
      el("div", { class: "plugin-card-acts" }, acts, el("div", { id: `plugin-job-${pid}`, hidden: true })),
      el("div", { class: "plugin-card-body" },
      el("div", { class: "muted plugin-origin", text: `Commit ${short(p.commit)} · from ${p.source}` +
        (p.installed ? ` · installed ${fmtTime(p.installed)}${p.by ? ` by ${p.by}` : ""}` : "") }),
      blocked.length ? el("div", { class: "msg bad", text: `Unlinked because a program of that name is on root's PATH: ${blocked.join(", ")}.` }) : null,
      el("div", { class: "muted dns-help", text: m.description || "" }),
      p.error ? el("div", { class: "msg bad", text: p.error }) : null,
      p.compatible === false ? el("div", { class: "msg bad", text: `It needs Tiny Guy ${m.requires} or newer.` }) : null,
      p.previous ? el("div", { class: "muted dns-help", text: `The previous version, ${p.previous}, is kept until this one is turned on without a failure.` }) : null,
      el("div", { class: "dns-help", text: "When it is on, it:" }), points(m.points), settingsForm(pid, p)));
  }

  // ---------------------------------------------------------------- available
  function versionLabel(v) {
    const why = v.moved ? " (moved since this machine first saw it: refused)" : v.error ? " (invalid)" : !v.compatible ? ` (needs Tiny Guy ${(v.manifest || {}).requires})` : "";
    return `${v.version}${why}`;
  }

  function availableCard(source, p) {
    const usable = p.versions.filter((v) => v.compatible && !v.moved && !v.error);
    const have = (info.installed || {})[p.id];
    const newest = (usable[0] || p.versions[0] || {}).version;
    const box = el("div", { class: "plugin-card" },
      el("header", { class: "plugin-card-head" }, el("b", { text: p.name }),
        newest ? el("span", { class: "plugin-card-version", text: newest }) : null,
        have ? el("span", { class: "badge", text: `installed: ${have.version}` }) : null));
    const body = el("div", { class: "plugin-card-body" }, el("div", { class: "muted dns-help", text: `${p.description} (${p.id})` }));
    if (!p.versions.length) {
      body.append(el("div", { class: "muted dns-help", text: "No release yet (no tag such as " + `${p.path}/v1.0.0).` }));
      box.append(body);
      return box;
    }
    const id = `pv-${p.id}-${Math.abs(hash(source.url))}`;
    const sel = el("select", { id }, ...p.versions.map((v) => el("option", { value: v.version, text: versionLabel(v),
      disabled: v.moved || !!v.error || !v.compatible })));
    sel.value = (usable[0] || p.versions[0]).version;
    const detail = el("div", {});
    const go = el("button", { type: "button", class: "primary", text: "Install", disabled: true });
    const show = () => {
      const v = p.versions.find((x) => x.version === sel.value);
      const ok = !!v && v.compatible && !v.moved && !v.error && canAct() && !(have && have.version === v.version);
      go.disabled = !ok;
      go.textContent = have ? (have.version === (v || {}).version ? "Installed" : `Install ${sel.value} in place of ${have.version}`) : `Install ${sel.value}`;
      // the version that's installed is described in its card above: no second copy here
      const installed = !!(have && v && have.version === v.version);
      detail.replaceChildren(!v ? null : v.error ? el("div", { class: "msg bad", text: v.error })
        : installed ? el("div", { class: "dns-help", text: `${sel.value}: commit ${short(v.commit)}. Installed (described above).` })
        : el("div", {}, el("div", { class: "dns-help", text: `${sel.value}: commit ${short(v.commit)}. When it is on, it:` }),
          points((v.manifest || {}).points)));
    };
    sel.addEventListener("change", show);
    go.addEventListener("click", () => {
      const v = p.versions.find((x) => x.version === sel.value);
      act(go, "/api/admin/plugins/install", { id: p.id, source: source.url, version: sel.value, commit: v.commit },
        `Installing ${p.name} ${sel.value}…`, `avail-${p.id}`);
    });
    if (p.path_moved) body.append(el("div", { class: "msg bad", text: `Its folder in the source changed (from ${p.pinned_path}/ to ${p.path}/) since this machine first saw it: refused.` }));
    body.append(detail);
    box.append(el("div", { class: "plugin-card-acts" },
      el("div", { class: "dns-actions" }, el("label", { for: id }, "Version ", sel), go),
      el("div", { id: `plugin-job-avail-${p.id}`, hidden: true })), body);
    show();
    return box;
  }

  // A requested plugin (migration 0001, the installer's --agent-messaging): what installing it
  // would install, with Install; or why it can't be installed yet; or that the request expired.
  function requestCard(r) {
    const box = el("div", { class: r.expired ? "msg bad plugin-request" : "msg plugin-request" });
    const who = `${r.by || "?"}, ${fmtTime(r.since)}`;
    if (r.expired) {
      box.append(`Requested: ${r.name} (${who}). The request expired after ${info.request_days} days; install it from Available if it is still wanted.`);
      return box;
    }
    if (!r.version) {
      box.append(`Requested: ${r.name} (${who}). `, el("code", { text: r.source }),
        " has no release of it that this Tiny Guy can run yet; Check now looks again (the daily check does too).");
      return box;
    }
    const go = el("button", { type: "button", class: "primary", text: `Install ${r.name} ${r.version}`, disabled: !canAct() });
    go.addEventListener("click", () => act(go, "/api/admin/plugins/install", { id: r.id, source: r.source, version: r.version, commit: r.commit },
      `Installing ${r.name} ${r.version}…`, `req-${r.id}`));
    box.append(el("div", {}, el("b", { text: `Requested: install ${r.name} ${r.version}` }),
      el("span", { class: "plugin-origin", text: ` (commit ${short(r.commit)}, from ${r.source}; ${who})` })),
      el("div", { class: "dns-help", text: r.on ? "Installing it also turns it on for everyone." : "" }),
      el("div", { class: "dns-actions" }, go), el("div", { id: `plugin-job-req-${r.id}`, hidden: true }));
    return box;
  }

  function hash(text) { let h = 0; for (const ch of text) h = (h * 31 + ch.charCodeAt(0)) | 0; return h; }

  // ---------------------------------------------------------------- sources
  function sourcesList() {
    const used = new Set([...Object.values(info.installed || {}).map((p) => p.source), ...Object.values(info.pending || {}).map((p) => p.source)]);
    return info.sources.map((url) => {
      const builtin = url === info.builtin;
      const rm = el("button", { type: "button", text: "Remove", disabled: !canAct() || used.has(url),
        title: used.has(url) ? "A plugin installed or requested from it: remove that plugin first" : "" });
      const note = el("span", { class: "muted dns-help", hidden: true,
        text: " Tiny Guy's own plugins (agent messaging among them) come from this source. Click again to remove it." });
      rm.addEventListener("click", () => {
        if (builtin && !rm.dataset.armed) {
          rm.dataset.armed = "1"; rm.textContent = "Remove the built-in source?"; note.hidden = false;
          setTimeout(() => render(), 6000);
          return;
        }
        act(rm, "/api/admin/plugins/sources", { sources: info.sources.filter((s) => s !== url) }, "Checking the sources…");
      });
      return el("li", {}, el("code", { text: url }), builtin ? el("span", { class: "muted", text: " (built in)" }) : null, " ", rm, note);
    });
  }

  function render() {
    const installed = Object.entries(info.installed || {});
    $("#plugins-installed").replaceChildren(...(installed.length ? installed.map(([pid, p]) => installedCard(pid, p))
      : [el("span", { class: "muted", text: "No plugin is installed." })]));
    $("#plugins-requested").replaceChildren(...(info.requests || []).map(requestCard));
    const sources = (info.index && info.index.sources) || [];
    $("#plugins-available").replaceChildren(...(sources.length ? sources.flatMap((s) => [
      el("h4", { class: "plugin-grid-head" }, el("code", { text: s.url })),
      s.error ? el("div", { class: "msg bad", text: s.error }) : null,
      ...(s.plugins || []).map((p) => availableCard(s, p))]).filter(Boolean)
      : [el("span", { class: "muted", text: "Not checked yet: Check now fetches the sources." })]));
    $("#plugins-checked").textContent = info.index && info.index.checked
      ? `Checked ${fmtTime(info.index.checked)} (Tiny Guy ${info.tinyguy}, plugin API ${info.api}).` : "";
    $("#plugins-sources").replaceChildren(...sourcesList());
    $("#b-plugins-check").disabled = !canAct();
    $("#b-plugin-source-add").disabled = !canAct();
    if (info.busy) say($("#m-plugins"), "An upgrade or a DNS change is running; plugins can be changed after it finishes.", "bad");
  }

  // A Tiny Guy release waiting: said at the top (Check now here checks plugins, not Tiny Guy;
  // a plugin can need the newer release).
  async function upgradeNote() {
    const u = await api("/api/upgrade");
    const box = $("#plugins-upgrade");
    const avail = (u && u.ok && !u.running && u.available) || [];
    if (!avail.length) { box.hidden = true; return; }
    box.replaceChildren(`Tiny Guy ${avail[0].tag} is available (this machine: ${u.current}). Upgrade first: `,
      el("a", { href: "#upgrades", text: "Upgrades" }), ".");
    box.hidden = false;
  }

  async function load() {
    upgradeNote();
    const r = await api("/api/admin/plugins");
    if (r.ok === false) { say($("#m-plugins"), r.error, "bad"); $("#plugins-installed").replaceChildren(); return; }
    info = r;
    render();
    if (r.job && r.job.running && !following) follow(null);
    else if (r.job && r.job.finished && r.job.error) showJob(r.job);
  }

  // ---------------------------------------------------------------- the job
  function showJob(s, text) {
    const box = (jobFor && document.getElementById(`plugin-job-${jobFor}`)) || $("#plugins-job");
    box.hidden = false;
    const out = el("pre", { class: "upgrade-output", text: stripAnsi(s.output || "") });
    if (s.running || text) box.replaceChildren(el("div", { class: "msg", text: text || "Working…" }), out);
    else if (s.error) box.replaceChildren(el("div", { class: "msg bad", text: `It didn't finish cleanly: ${s.error}` }), out);
    else {
      out.hidden = true;
      box.replaceChildren(el("div", { class: "msg ok", text: `Done (${s.kind}${s.id ? ` ${s.id}` : ""}).` }),
        el("button", { type: "button", text: "Output", onclick: () => { out.hidden = !out.hidden; } }), out);
    }
  }

  async function jobState() {
    try {
      const r = await fetch("/api/admin/plugins/job", { cache: "no-store" });
      return r.ok ? await r.json() : null;
    } catch { return null; }
  }

  async function follow(before, text) {
    following = true;
    if (info) render();
    showJob({ running: true }, text);
    for (;;) {
      await new Promise((ok) => setTimeout(ok, 2000));
      const s = await jobState();
      if (!s || !s.ok) continue;
      if (s.running || (before !== null && s.started === before) || !s.finished) { showJob(s, text); continue; }
      following = false;
      // A plugin installed, updated, turned on or off, or removed changes the dashboard's
      // buttons, panels and tabs: the page is loaded again to show them (a failure stays shown).
      if (!s.error && s.kind !== "check") { location.reload(); return; }
      await load();
      showJob(s);
      return;
    }
  }

  async function act(button, path, body, text, where = "") {
    if (!canAct()) return;
    jobFor = where;
    busy(button, true, "Starting…");
    const before = (await jobState() || {}).started ?? 0;
    const r = await api(path, body);
    busy(button, false);
    if (!r.ok) { say($("#m-plugins"), r.error, "bad"); return; }
    say($("#m-plugins"), "");
    follow(before, text);
  }

  // The sources are fetched when the tab is shown (when the last check is over a minute old),
  // then every 5 minutes while it is shown and the page is visible, without the job's box:
  // the list is replaced, and only a failure is said.
  const card = $("#plugins-card");
  async function checkQuietly(age) {
    if (!info || card.hidden || document.hidden || !canAct()) return;
    if (Date.now() / 1000 - ((info.index && info.index.checked) || 0) < age) return;
    quiet = true;
    render();
    const before = (await jobState() || {}).started ?? 0;
    const r = await api("/api/admin/plugins/check", {});
    if (r.ok) {
      for (;;) {
        await new Promise((ok) => setTimeout(ok, 2000));
        const s = await jobState();
        if (!s || !s.ok || s.running || s.started === before || !s.finished) continue;
        if (s.error) showJob(s);
        break;
      }
    }
    quiet = false;
    await load();
  }
  new MutationObserver(() => checkQuietly(60)).observe(card, { attributes: true, attributeFilter: ["hidden"] });
  document.addEventListener("visibilitychange", () => checkQuietly(5 * 60));
  setInterval(() => checkQuietly(5 * 60), 30 * 1000);

  $("#b-plugins-check").addEventListener("click", (e) => act(e.target, "/api/admin/plugins/check", {}, "Fetching the sources…"));
  $("#f-plugin-source").addEventListener("submit", (e) => {
    e.preventDefault();
    const url = $("#plugin-source").value.trim();
    if (!/^(https:\/\/|file:\/\/\/)\S+$/.test(url)) { say($("#m-plugins"), "A source is an https:// or file:/// address of a git repository.", "bad"); return; }
    act($("#b-plugin-source-add"), "/api/admin/plugins/sources", { sources: [...info.sources, url] }, "Checking the sources…");
  });

  // ---------------------------------------------------------------- system-tab panels
  async function systemPanels() {
    const me = await api("/api/whoami");
    for (const p of (await tgLoadPanels()).filter((x) => x.location === "system-tab")) {
      if (!tgAddSystemTab) return;
      const section = tgAddSystemTab(`plugin-${p.plugin}`, p.label);
      const note = el("div", { class: "msg", hidden: true, "aria-live": "polite" });
      section.append(el("h2", { text: p.label }), el("p", { class: "muted", text: `The ${p.name} plugin's page.` }));
      const context = () => ({ login: me.login || "", role: me.role || "", location: "system-tab", session: null, agents: [] });
      const host = tgMountPanel(section, p, { session: "", view: "system-tab", context,
        notify: (text) => say(note, text), resize: (h) => { host.frame.style.height = `${h}px`; },
        gone: (why) => say(note, why, "bad"),
        fullscreen: (state) => tgOpenFull(p, "", state, { session: "", context }) });
      host.frame.classList.add("sys-plugin-frame");
      section.append(note);
    }
  }

  load().then(() => checkQuietly(60));
  systemPanels();
})();
