// System → DNS and certificates: the DNS provider, which of its credentials are set (names
// only; values are never sent back), the certificate; change the provider or its
// credentials (Check, then Save and apply); create the records.
// Applying runs install.sh as a background job. It rebuilds the web server, so this page's
// own requests fail for a while: it keeps asking until the job reports that it finished.
"use strict";
(() => {
  const card = document.getElementById("dns-card");
  if (!card) return;
  let info = null;
  let following = false;

  const note = (p) => (p.records === "api" ? "certificates and records" : "certificates; records by hand");
  const fmtDate = (t) => new Date(t * 1000).toLocaleDateString();
  const HELP = {
    cloudflare: "An API token (My Profile → API Tokens → Create Token, the \"Edit zone DNS\" template) with " +
      "Zone → DNS → Edit and Zone → Zone → Read, Zone Resources limited to this domain's zone",
    digitalocean: "An API token (API → Generate New Token) with the domain scope (create, read, update, delete), " +
      "in the team that holds the domain",
  };

  function certText(c) {
    if (!c) return "Certificate: unknown.";
    if (!c.found) return `No certificate for ${c.name} yet.`;
    if (!c.expires) return `Certificate for ${c.name}: present.`;
    return c.valid ? `Certificate for ${c.name}: valid until ${fmtDate(c.expires)}.`
      : `Certificate for ${c.name}: expired on ${fmtDate(c.expires)}.`;
  }

  function renderNow() {
    const box = $("#dns-now");
    const vars = el("ul", { class: "dns-vars" }, ...info.variables.map((v) => el("li", {},
      el("span", { class: v.set ? "ok" : "bad", text: v.set ? "✓" : "✗" }), " ", el("code", { text: v.name }),
      v.set ? " set" : " not set")));
    box.replaceChildren(
      el("div", {}, el("b", { text: "Provider: " }), info.label,
        el("span", { class: "muted", text: info.custom ? " (a custom Caddy module, set in the config file)"
          : ` (${note(info)})` })),
      vars,
      el("div", { text: certText(info.certificate) }));
    $("#b-dns-records").textContent = info.records === "api" ? "Create records" : "List records to create";
  }

  function renderFields() {
    const name = $("#dns-provider").value;
    const p = info.providers.find((x) => x.name === name);
    const same = name === info.provider && !info.custom;
    $("#dns-help").textContent = `${p.label}: ${HELP[name] || p.credentials}.`;
    $("#dns-fields").replaceChildren(...p.env.map((v) => {
      const saved = same && (info.variables.find((x) => x.name === v) || {}).set;
      return el("label", {}, v, el("input", { type: "password", name: v, autocomplete: "new-password", autocapitalize: "off", autocorrect: "off", spellcheck: "false",
        placeholder: saved ? "saved; leave empty to keep it" : "" }));
    }));
    say($("#m-dns"), "");
  }

  function values() {
    const out = {};
    for (const i of $("#dns-fields").querySelectorAll("input")) out[i.name] = i.value;
    return out;
  }

  async function load() {
    const r = await api("/api/admin/dns");
    if (r.ok === false) { say($("#m-dns"), r.error, "bad"); return; }
    info = r;
    renderNow();
    const sel = $("#dns-provider");
    sel.replaceChildren(...info.providers.map((p) => el("option", { value: p.name, text: `${p.label}: ${note(p)}` })));
    sel.value = info.providers.some((p) => p.name === info.provider) ? info.provider : "digitalocean";
    renderFields();
    $("#b-dns-save").disabled = !!info.upgrading;
    if (info.upgrading) say($("#m-dns"), "An upgrade is running; changes can be saved after it finishes.", "bad");
    if (info.job && info.job.running && !following) follow(null);
    else if (info.job && info.job.finished && info.job.error) showJob(info.job);
  }

  function showJob(s, text) {
    const box = $("#dns-job");
    box.hidden = false;
    const out = el("pre", { class: "upgrade-output", text: stripAnsi(s.output) });
    if (s.running || text) {
      box.replaceChildren(el("div", { class: "msg", text: text || "Applying the DNS change…" }), out);
    } else if (s.error) {
      box.replaceChildren(el("div", { class: "msg bad", text: `Applying the DNS change failed: ${s.error}` }), out);
    } else {
      out.hidden = true;
      const more = el("button", { type: "button", text: "Output", onclick: () => { out.hidden = !out.hidden; } });
      box.replaceChildren(el("div", { class: "msg ok", text: "The DNS change is applied: the web server runs with the " +
        "new module and the certificate check passed. Next: Create records." }), more, out);
    }
  }

  async function jobState() {
    try {
      const r = await fetch("/api/admin/dns/job", { cache: "no-store" });
      return r.ok ? await r.json() : null;
    } catch { return null; }
  }

  // Polls until a job other than the one that started at <before> (null: any job) reports
  // its end. While the web server rebuilds, the requests fail; that's expected, so it keeps asking.
  async function follow(before) {
    following = true;
    const label = $("#dns-provider").selectedOptions[0]?.textContent.split(":")[0] || "the provider";
    showJob({ running: true }, `Applying: the web server is being rebuilt with ${label}'s module. HTTPS stops ` +
      "for every site for about a minute. This page keeps asking until it has finished.");
    for (;;) {
      await new Promise((ok) => setTimeout(ok, 4000));
      const s = await jobState();
      if (!s || !s.ok) continue;
      if (s.running || (before !== null && s.started === before) || !s.finished) { if (s.output) showJob(s, "Applying the DNS change…"); continue; }
      following = false;
      showJob(s);
      await load();
      return;
    }
  }

  $("#b-dns-change").addEventListener("click", () => {
    $("#f-dns").hidden = !$("#f-dns").hidden;
    if (!$("#f-dns").hidden && info) renderFields();
  });
  $("#dns-provider").addEventListener("change", renderFields);
  $("#b-dns-cancel").addEventListener("click", () => { $("#f-dns").hidden = true; $("#dns-confirm").hidden = true; renderFields(); });

  $("#b-dns-check").addEventListener("click", async (e) => {
    busy(e.target, true, "Checking…");
    const r = await api("/api/admin/dns/check", { provider: $("#dns-provider").value, values: values() });
    busy(e.target, false);
    if (!r.ok) { say($("#m-dns"), r.error, "bad"); return; }
    say($("#m-dns"), r.result === null ? `Not checked: ${r.message}.` : r.message, r.result === false ? "bad" : "ok");
  });

  $("#b-dns-save").addEventListener("click", () => { $("#dns-confirm").hidden = false; });
  $("#b-dns-back").addEventListener("click", () => { $("#dns-confirm").hidden = true; });

  $("#b-dns-go").addEventListener("click", async (e) => {
    busy(e.target, true, "Saving…");
    const before = (await jobState() || {}).started ?? 0;
    const r = await api("/api/admin/dns/set", { provider: $("#dns-provider").value, values: values() });
    if (!r.ok) { busy(e.target, false); say($("#m-dns"), r.error, "bad"); return; }
    const a = await api("/api/admin/dns/apply", {});
    busy(e.target, false);
    $("#dns-confirm").hidden = true;
    if (!a.ok) { say($("#m-dns"), `Saved, but applying didn't start: ${a.error}`, "bad"); return; }
    for (const i of $("#dns-fields").querySelectorAll("input")) i.value = "";
    $("#f-dns").hidden = true;
    say($("#m-dns"), `Saved: ${r.label}.`, "ok");
    follow(before);
  });

  $("#b-dns-records").addEventListener("click", async (e) => {
    busy(e.target, true, "Working…");
    const r = await api("/api/admin/dns/records", {});
    busy(e.target, false);
    const out = $("#dns-records-out");
    if (!r.ok) { say($("#m-dns"), r.error, "bad"); out.hidden = true; return; }
    out.textContent = (r.lines || []).join("\n");
    out.hidden = !out.textContent;
    say($("#m-dns"), r.records === "manual" ? "Create these records in the provider's control panel."
      : (r.problems ? "Some records need attention; see below." : "The records are in place."), r.problems ? "bad" : "ok");
  });

  load();
})();
