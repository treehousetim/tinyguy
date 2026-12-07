// Admin → System → Agents: which coding agents are installed besides Claude Code, and
// messaging between them ([agents] in /etc/tinyguy/config.toml). Save writes the table and
// starts a background job (lib/tinyguy/agentjob.py) that installs and removes the agents
// and each person's messaging files; this page follows it until it reports its end.
"use strict";
(() => {
  let info = null;
  let following = false;
  const WHERE = { machine: "for the whole machine (npm)", person: "in each person's home folder" };

  function render() {
    const list = $("#agents-list");
    list.replaceChildren(...info.agents.map((a) => {
      const box = el("input", { type: "checkbox", role: "switch", name: a.id, id: `ag-${a.id}` });
      box.checked = !!a.on;
      if (a.always) { box.checked = true; box.disabled = true; }
      const ver = a.install === "machine"
        ? (a.installed ? `installed: ${a.installed}` : "not installed") + (a.on && a.installed !== a.version ? ` (pinned: ${a.version})` : "")
        : a.always ? "installed in each person's home folder; it updates itself"
          : `version ${a.version}, ${WHERE.person}`;
      return el("div", { class: "agent-setting" },
        el("label", { class: "check", for: `ag-${a.id}` }, box,
          el("b", { text: a.label }), a.always ? el("span", { class: "muted", text: " (always on)" }) : null,
          a.untested ? el("span", { class: "badge warn", text: "untested on real accounts" }) : null),
        el("div", { class: "muted dns-help" }, `${a.needs} `, el("span", { text: a.install === "machine" ? `Installed ${WHERE.machine}; ${ver}.` : `${ver[0].toUpperCase()}${ver.slice(1)}.` })));
    }));
    $("#ag-messaging").checked = !!info.messaging;
    $("#b-agents-save").disabled = !!info.busy || following;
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
      box.replaceChildren(el("div", { class: "msg ok", text: "The agents are installed as set, for everyone." }), more, out);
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
  async function follow(before) {
    following = true;
    $("#b-agents-save").disabled = true;
    showJob({ running: true }, "Installing and removing agents…");
    for (;;) {
      await new Promise((ok) => setTimeout(ok, 3000));
      const s = await jobState();
      if (!s || !s.ok) continue;
      if (s.running || (before !== null && s.started === before) || !s.finished) {
        showJob(s, "Installing and removing agents…");
        continue;
      }
      following = false;
      showJob(s);
      await load();
      return;
    }
  }

  $("#b-agents-save").addEventListener("click", async (e) => {
    if (!info) return;
    const body = { messaging: $("#ag-messaging").checked };
    for (const a of info.agents) if (!a.always) body[a.id] = $(`#ag-${a.id}`).checked;
    busy(e.target, true, "Saving…");
    const before = (await jobState() || {}).started ?? 0;
    const r = await api("/api/admin/agents/set", body);
    busy(e.target, false);
    if (!r.ok) { say($("#m-agents"), r.error, "bad"); return; }
    const on = info.agents.filter((a) => a.always || r[a.id]).map((a) => a.label);
    say($("#m-agents"), `Saved: ${on.join(", ")}; messaging between agents ${r.messaging ? "on" : "off"}.`, "ok");
    follow(before);
  });

  load();
})();
