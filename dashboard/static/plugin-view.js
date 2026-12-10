"use strict";
// One plugin panel, the whole window: /plugins/view/<id>?copy=<copy>&panel=<index>#<state>
// (plugin-view.html). <index> is the panel's place in the plugin's manifest; the panel's page is
// loaded with #<state>. The panel is hosted by plugins.js as on the dashboard, with view "full".
(async () => {
  const note = document.getElementById("view-note");
  const say = (text, kind = "") => { note.textContent = text; note.className = `msg plugin-note ${kind}`; note.hidden = !text; };
  const id = decodeURIComponent(location.pathname.split("/")[3] || "");
  const q = new URLSearchParams(location.search);
  const copy = q.get("copy") || "";
  const index = Number(q.get("panel") || 0);
  let state = "";
  try { state = decodeURIComponent(location.hash.slice(1)); } catch { state = ""; }
  const read = async (url) => { try { return await (await fetch(url, { cache: "no-store" })).json(); } catch { return {}; } };
  const [who, panels, agents] = await Promise.all([read("/api/whoami"), tgLoadPanels(), read("/api/agents")]);
  const p = panels.find((x) => x.plugin === id && x.index === index);
  if (!p) { say("This panel isn't shown here: its plugin is off or not installed, or the panel is for admins.", "bad"); return; }
  const title = copy ? `${p.label} · ${copy}` : p.label;
  document.getElementById("view-title").textContent = title;
  document.title = `${title} · tinyguy`;
  const list = (agents.agents || []).map((a) => ({ id: a.id, label: a.label }));
  const context = () => ({ login: who.login || "", role: who.role || "", location: p.location,
    session: copy ? { name: copy, label: copy } : null, agents: list });
  tgMountPanel(document.getElementById("view-body"), p, { session: copy, copy, view: "full", state, context,
    notify: (text) => say(text), gone: (why) => say(why, "bad") });
})();
