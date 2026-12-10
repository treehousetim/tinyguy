// Settings → Personal → API tokens (needs accounts.js: $, el, api, busy, say; sshguide.js: sshCode).
// A person's own tokens for the API and MCP (/api/tokens), which the account helper keeps as
// hashes in /var/lib/tinyguy/api/tokens.json; a token is shown once, when it is made. Above them,
// the last time an admin's token acted as this person (Act-As), and what it did.
"use strict";

function apiWhen(at) {
  return at ? new Date(at * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" }) : "";
}
function apiDay(at) {
  return new Date(at * 1000).toLocaleDateString([], { dateStyle: "medium" });
}

function apiTokenRow(t, msg) {
  const now = Date.now() / 1000;
  const expired = t.expires <= now;
  const head = el("div", { class: "dop-head" }, el("b", { text: t.name }),
    el("span", { class: "muted", text: t.scopes.join(", ") }));
  if (expired) head.append(el("span", { class: "badge warn", text: "expired" }));
  const facts = [`Made ${apiDay(t.created)}`, `${expired ? "expired" : "expires"} ${apiDay(t.expires)}`,
    t.last_used ? `last used ${apiWhen(t.last_used)}` : "never used"];
  const row = el("div", { class: "dop-token" }, head, el("div", { class: "muted", text: facts.join(" · ") }));
  const del = el("button", { type: "button", text: "Revoke" });
  let timer = null;
  const disarm = () => { clearTimeout(timer); timer = null; del.textContent = "Revoke"; del.classList.remove("danger"); };
  del.addEventListener("click", async () => {
    if (!timer) {
      del.textContent = "Really revoke?";
      del.classList.add("danger");
      timer = setTimeout(disarm, 4000);
      return;
    }
    disarm();
    busy(del, true, "Revoking…");
    const x = await api("/api/tokens/revoke", { id: t.id });
    busy(del, false);
    if (!x.ok) { say(msg, x.error, "bad"); return; }
    say(msg, `Revoked ${t.name}. Programs using it get 401 from now on.`, "ok");
    apiTokensSection();
  });
  row.append(el("div", { class: "dop-actions" }, del));
  return row;
}

// The last calls an admin made as this person: the newest in a sentence, the earlier ones listed.
function apiActed(node, acted) {
  if (!acted || !acted.length) { node.hidden = true; return; }
  const [last, ...rest] = acted;
  node.replaceChildren(`An admin last acted as you on ${apiWhen(last.at)}: `, el("b", { text: last.by }),
    ` called `, el("code", { text: last.what }), ` with their API token ${last.token}.`);
  if (rest.length) {
    node.append(el("details", {}, el("summary", { text: `${rest.length} earlier` }),
      el("ul", {}, ...rest.map((a) => el("li", {}, `${apiWhen(a.at)}: ${a.by}, `, el("code", { text: a.what }))))));
  }
  node.hidden = false;
}

async function apiTokensSection() {
  const list = $("#api-list"), msg = $("#api-msg");
  if (!list) return;
  const r = await api("/api/tokens");
  if (r.ok === false) { list.replaceChildren(); say(msg, r.error, "bad"); $("#f-api-add").hidden = true; return; }
  $("#api-admin-scope").hidden = !r.scopes.includes("admin");
  apiActed($("#api-acted"), r.acted);
  list.replaceChildren(...(r.tokens.length ? r.tokens.map((t) => apiTokenRow(t, msg))
    : [el("p", { class: "muted", text: "No tokens yet." })]));
}

(() => {
  const f = $("#f-api-add");
  if (!f) return;
  const msg = $("#api-msg"), shown = $("#api-new");
  f.addEventListener("submit", async (e) => {
    e.preventDefault();
    const scopes = [...f.querySelectorAll("input[name=scope]:checked")].map((x) => x.value);
    const btn = f.querySelector("button.primary");
    busy(btn, true, "Making…");
    const r = await api("/api/tokens/create", { name: f.elements.name.value, scopes, days: Number(f.elements.days.value) });
    busy(btn, false);
    if (!r.ok) { say(msg, r.error, "bad"); return; }
    say(msg, "", "");
    f.elements.name.value = "";
    const done = el("button", { type: "button", text: "Done" });
    done.addEventListener("click", () => { shown.hidden = true; shown.replaceChildren(); });
    shown.replaceChildren(el("h3", { text: `Your token ${r.info.name}` }),
      el("p", { text: "Copy it now: this page shows it once. Tiny Guy keeps only a hash of it." }),
      sshCode(r.token, "the token"), done);
    shown.hidden = false;
    apiTokensSection();
  });
  apiTokensSection();
})();
