// Admin → System → Agents: which coding agents are installed, their
// versions and updates ([agents] in /etc/tinyguy/config.toml). Save writes the table and
// starts a background job (lib/tinyguy/agentjob.py) that installs and removes the agents
// and writes each person's plugin files for them; Update records a version
// ([agents] <agent>_version) and starts the same job. This page follows the job until it
// reports its end. The versions come from the daily check (agents-versions.json), or from
// Check now.
"use strict";
(() => {
  let info = null;
  let following = false;
  const WHERE = { machine: "for the whole machine (npm)", person: "in each person's home folder" };
  const fmtTime = (t) => (t ? new Date(t * 1000).toLocaleString() : "");
  const VERSION_RE = /^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(-[0-9A-Za-z][0-9A-Za-z._]{0,39})?$/;

  function canAct() { return !!info && !info.busy && !following; }

  // Each person's version of an agent installed per person (Claude Code, Grok Build, Antigravity CLI).
  function peopleList(people) {
    const rows = Object.entries(people || {});
    if (!rows.length) return el("div", { class: "muted dns-help", text: "No one's version has been read yet (Check now reads them)." });
    return el("ul", { class: "agent-people" }, ...rows.map(([login, v]) =>
      el("li", {}, el("span", { text: login }), el("span", { class: v ? "" : "muted", text: v || "not installed" }))));
  }

  function newestText(v) {
    return v.latest || (v.error ? `couldn't read it (${v.error})` : "not checked yet");
  }

  function versionsBlock(a, v) {
    if (!a.on) return null;
    const box = el("div", { class: "agent-versions" });
    if (a.updates_itself) {
      box.append(el("div", { class: "dns-help", text: `Newest published: ${newestText(v)}. Each person's version:` }),
        peopleList(v.people),
        el("div", { class: "muted dns-help", text: "Claude Code updates itself, for each person, so it has no Update button here." }));
      return box;
    }
    const installed = (a.install === "machine" ? a.installed : "") || v.installed || "";
    const line = el("div", { class: "agent-version-line" },
      el("span", { text: `Installed: ${installed || "not installed"}` }),
      el("span", { class: "muted", text: " · " }),
      el("span", { text: `newest published: ${newestText(v)}` }));
    if (a.chosen) line.append(el("span", { class: "muted", text: ` · chosen here: ${a.chosen}` }));
    if (v.update && v.latest) {
      line.append(" ", el("button", { type: "button", class: "primary", text: `Update to ${v.latest}`, disabled: !canAct(),
        onclick: (e) => update(e.target, a, v.latest, false) }));
    }
    box.append(line);
    if (a.install === "person") box.append(el("div", { class: "muted dns-help", text: "Each person's version:" }), peopleList(v.people));
    if (a.exact === false) {
      box.append(el("div", { class: "muted dns-help", text: `${a.label}'s installer installs only the newest version, so there is no version to choose here: Update installs the newest for each person.` }));
      if (a.own_update_setting) box.append(el("div", { class: "muted dns-help", text: `Its own update check is turned off (${a.own_update_setting}).` }));
      return box;
    }
    const field = el("input", { type: "text", autocomplete: "off", autocapitalize: "off", autocorrect: "off", spellcheck: "false", size: "16", enterkeyhint: "go",
      placeholder: "version, e.g. 1.2.3", "aria-label": `A version of ${a.label} to install` });
    const go = el("button", { type: "button", text: "Install this version", disabled: !canAct() });
    go.addEventListener("click", () => {
      const want = field.value.trim();
      if (!VERSION_RE.test(want)) { say($("#m-agents"), "A version is three numbers, such as 1.2.3 (it may end in -beta.1).", "bad"); return; }
      update(go, a, want, true);
    });
    field.addEventListener("keydown", (e) => { if (e.key === "Enter") { e.preventDefault(); go.click(); } });
    box.append(el("div", { class: "agent-version-pick" }, field, go));
    if (a.own_update_setting) {
      box.append(el("div", { class: "muted dns-help", text: `Its own update check is turned off for each person (${a.own_update_setting}).` }));
    }
    return box;
  }

  function render() {
    const vs = (info.versions && info.versions.agents) || {};
    $("#agents-list").replaceChildren(...info.agents.map((a) => {
      const box = el("input", { type: "checkbox", role: "switch", name: a.id, id: `ag-${a.id}` });
      box.checked = !!a.on;
      const where = `Installed ${WHERE[a.install]}.`;
      return el("div", { class: "agent-setting" },
        el("label", { class: "check", for: `ag-${a.id}` }, box,
          el("b", { text: a.full_label || a.label }),
          a.untested ? el("span", { class: "badge warn", text: "untested on real accounts" }) : null),
        el("div", { class: "muted dns-help", text: `${a.needs} ${where}` }),
        a.id === "claude" && a.on ? el("div", { class: "muted dns-help", text: "Turning it off removes Claude Code from " +
          "each person's home folder and turns Remote Control off for every copy; each person's Claude settings and " +
          "conversations (~/.claude) stay." }) : null,
        versionsBlock(a, vs[a.id] || {}));
    }));
    $("#ag-auto-update").checked = !!info.auto_update;
    $("#ag-guide").checked = !!info.guide;
    $("#ag-guide-text").textContent = info.guide_text || "";
    if (info.guide_foreign) {
      $("#ag-guide-note").textContent = "This machine has its own /etc/claude-code/CLAUDE.md, which Tiny Guy leaves as " +
        "it is. Claude Code reads that file and not this page.";
    }
    if (info.legacy_keys && info.legacy_keys.length) {
      say($("#m-agents"), `The config still uses ${info.legacy_keys.join(" and ")} in [agents], earlier names: gemini = true is read as agy turned on. install.sh renames them at the end of an upgrade (Save does too).`, "");
    }
    const checked = info.versions && info.versions.checked;
    $("#agents-checked").textContent = checked ? `Versions checked ${fmtTime(checked)}.` : "Versions not checked yet.";
    $("#b-agents-save").disabled = !canAct();
    $("#b-agents-check").disabled = !canAct();
    if (info.busy) say($("#m-agents"), "An upgrade or a DNS change is running; changes can be saved after it finishes.", "bad");
  }

  async function load() {
    const r = await api("/api/admin/agents");
    if (r.ok === false) { say($("#m-agents"), r.error, "bad"); $("#agents-list").replaceChildren(); return; }
    info = r;
    render();
    if (r.job && r.job.running && !following) follow(null);
    else if (r.job && r.job.finished && r.job.error) showJob(r.job);
  }

  function showJob(s, text) {
    const box = $("#agents-job");
    box.hidden = false;
    const out = el("pre", { class: "upgrade-output", text: stripAnsi(s.output || "") });
    if (s.running || text) {
      box.replaceChildren(el("div", { class: "msg", text: text || "Installing…" }), out);
    } else if (s.error) {
      box.replaceChildren(el("div", { class: "msg bad", text: `Installing finished with problems: ${s.error}` }), out);
    } else {
      out.hidden = true;
      const more = el("button", { type: "button", text: "Output", onclick: () => { out.hidden = !out.hidden; } });
      const got = Object.entries(s.installed || {}).filter(([, v]) => v).map(([k, v]) => `${k} ${v}`);
      const done = s.kind === "update" || s.kind === "auto"
        ? `Installed for everyone${got.length ? `: ${got.join(", ")}` : ""}.`
        : "The agents are installed as set, for everyone.";
      box.replaceChildren(el("div", { class: "msg ok", text: done }), more, out);
    }
  }

  async function jobState() {
    try {
      const r = await fetch("/api/admin/agents/job", { cache: "no-store" });
      return r.ok ? await r.json() : null;
    } catch { return null; }
  }

  // Asks every 3 seconds until a job other than the one that started at <before> (null:
  // any job) reports its end, showing its output as it goes.
  async function follow(before, text = "Installing and removing agents…") {
    following = true;
    if (info) render();
    showJob({ running: true }, text);
    for (;;) {
      await new Promise((ok) => setTimeout(ok, 3000));
      const s = await jobState();
      if (!s || !s.ok) continue;
      if (s.running || (before !== null && s.started === before) || !s.finished) {
        showJob(s, text);
        continue;
      }
      following = false;
      showJob(s);
      await load();
      return;
    }
  }

  // Update: one agent to <version> (the newest published one, or one typed in).
  async function update(button, a, version, typed) {
    if (!canAct()) return;
    busy(button, true, "Starting…");
    const before = (await jobState() || {}).started ?? 0;
    // An agent whose installer installs only the newest version (exact: false) is sent no
    // version: the helper refuses one and installs the newest it reads itself.
    const r = await api("/api/admin/agents/update", { agent: a.id, version: a.exact === false ? "" : version });
    busy(button, false);
    if (!r.ok) { say($("#m-agents"), r.error, "bad"); return; }
    const notes = (r.notes || []).join(" ");
    say($("#m-agents"), `Installing ${a.label} ${version}${typed ? "" : " (the newest published version)"}.${notes ? ` ${notes}` : ""}`, "ok");
    follow(before, `Installing ${a.label} ${version}…`);
  }

  $("#b-agents-check").addEventListener("click", async (e) => {
    if (!canAct()) return;
    busy(e.target, true, "Checking…");
    const r = await api("/api/admin/agents/check", {});
    busy(e.target, false);
    if (!r.ok) { say($("#m-agents"), r.error, "bad"); return; }
    const n = Object.values(r.agents || {}).filter((x) => x.update).length;
    say($("#m-agents"), n ? `${n} agent update${n === 1 ? "" : "s"} available.` : "Every turned-on agent is at its newest published version.", "ok");
    await load();
  });

  // Turning Claude Code off is asked about first: it removes it for everyone.
  $("#b-agents-save").addEventListener("click", (e) => {
    if (!info) return;
    const claude = info.agents.find((a) => a.id === "claude");
    if (claude && claude.on && !$("#ag-claude").checked) { $("#agents-confirm").hidden = false; return; }
    $("#agents-confirm").hidden = true;
    save(e.target);
  });
  $("#b-agents-back").addEventListener("click", () => { $("#agents-confirm").hidden = true; });
  $("#b-agents-go").addEventListener("click", () => { $("#agents-confirm").hidden = true; save($("#b-agents-save")); });

  async function save(button) {
    const body = { auto_update: $("#ag-auto-update").checked, guide: $("#ag-guide").checked };
    for (const a of info.agents) body[a.id] = $(`#ag-${a.id}`).checked;
    busy(button, true, "Saving…");
    const before = (await jobState() || {}).started ?? 0;
    const r = await api("/api/admin/agents/set", body);
    busy(button, false);
    if (!r.ok) { say($("#m-agents"), r.error, "bad"); return; }
    const on = info.agents.filter((a) => r[a.id]).map((a) => a.label);
    say($("#m-agents"), `Saved: ${on.length ? on.join(", ") : "no coding agents"}; automatic updates ${r.auto_update ? "on" : "off"}.`, "ok");
    follow(before);
  }

  load();
})();
