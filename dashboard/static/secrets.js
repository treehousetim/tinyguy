"use strict";
// Settings → Secrets (needs accounts.js: $, el, api, busy, say).
// The secrets each repository's .tinyguy.toml declares ([secrets]): for each, its
// description and whether your copies have a value: your own, a shared one (set by an
// admin for everyone's copies), or one your Doppler token supplies. Values go to the
// account helper and are never shown again: the page shows only that one is set, and when.

function secretWhen(at) {
  if (!at) return "";
  const d = new Date(at * 1000);
  return d.toLocaleString(undefined, { year: "numeric", month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });
}

async function secretsSection() {
  const list = $("#sec-list"), msg = $("#sec-msg");
  if (!list) return;
  const r = await api("/api/secrets/list");
  list.replaceChildren();
  if (r.ok === false) { say(msg, r.error, "bad"); return; }
  if (!r.repos.length) {
    list.append(el("p", { class: "muted", text: "None of this server's repositories declares secrets." }));
    return;
  }
  for (const repo of r.repos) {
    list.append(el("h3", { text: repo.repo }));
    for (const s of repo.secrets) list.append(secretRow(repo.repo, s, r.admin));
  }
}

function secretRow(repo, s, admin) {
  const row = el("div", { class: "dop-token sec-item" });
  const head = el("div", { class: "dop-head" }, el("code", { text: s.name }));
  if (!s.using) head.append(el("span", { class: "badge warn", text: "missing" }));
  row.append(head, el("div", { class: "muted", text: s.description }));
  const lines = el("div", { class: "sec-state" });
  if (s.mine) lines.append(el("div", { text: `Your value, set on ${secretWhen(s.mine.at)}.` }));
  if (s.shared) {
    lines.append(el("div", { text: `Shared value, set by ${s.shared.mine ? "you" : s.shared.by} on ${secretWhen(s.shared.at)}`
      + (s.mine ? ". Your copies use your own value." : ".") }));
  }
  if (!s.mine && !s.shared) {
    lines.append(el("div", { text: s.doppler ? "From Doppler: your Doppler token for this repository supplies it."
      : "No value. Your copies start without it." }));
  }
  row.append(lines);
  const msg = el("div", { class: "msg", hidden: true });
  const actions = el("div", { class: "dop-actions" });
  const call = async (btn, path, body, label) => {
    busy(btn, true, label);
    const x = await api(path, { repo, name: s.name, ...body });
    busy(btn, false);
    if (!x.ok) { say(msg, x.error, "bad"); return; }
    await secretsSection();
    say($("#sec-msg"), `Saved. Restart the sites of your ${repo.split("/")[1]} copies to use it.`, "ok");
  };
  const form = (shared) => {
    const old = row.querySelector(".sec-form");
    if (old) { old.remove(); return; }
    const f = el("form", { class: "sec-form", autocomplete: "off" });
    const id = `sec-${repo.replace(/\W/g, "-")}-${s.name}-${shared ? "shared" : "mine"}`;
    const input = el("input", { id, type: "password", required: true, maxlength: "4096", autocomplete: "off",
      autocapitalize: "off", autocorrect: "off", spellcheck: "false", enterkeyhint: "done" });
    const save = el("button", { type: "submit", class: "primary", text: "Save" });
    f.append(el("label", { for: id, text: shared ? `Shared value of ${s.name}` : `Your value of ${s.name}` }), input, save);
    f.addEventListener("submit", (e) => {
      e.preventDefault();
      const value = input.value;
      input.value = "";
      call(save, "/api/secrets/set", { value, shared }, "Saving…");
    });
    row.insertBefore(f, msg);
    input.focus();
  };
  const button = (text, run, title) => {
    const b = el("button", { type: "button", text, title });
    b.addEventListener("click", () => run(b));
    actions.append(b);
    return b;
  };
  button(s.mine ? "Replace…" : "Set…", () => form(false));
  if (s.mine) {
    button("Remove", (b) => call(b, "/api/secrets/remove", { shared: false }, "Removing…"),
      s.shared ? "Your copies use the shared value" : "Your copies start without it");
    if (admin) button("Share", (b) => call(b, "/api/secrets/share", { shared: true }, "Sharing…"),
      "Everyone's copies use it unless they set their own; anyone with an account here can read it");
  }
  if (admin) {
    button(s.shared ? "Replace shared…" : "Set shared…", () => form(true),
      "Everyone's copies use it unless they set their own; anyone with an account here can read it");
    if (s.shared) {
      button("Remove shared", (b) => call(b, "/api/secrets/remove", { shared: true }, "Removing…"));
      if (s.shared.mine && !s.mine) button("Make mine", (b) => call(b, "/api/secrets/share", { shared: false }, "Saving…"),
        "Only your copies use it");
    }
  }
  row.append(actions, msg);
  return row;
}

secretsSection();
