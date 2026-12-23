// Admin → Users: invite (copyable invitation), list, make admin / member, revoke.
// Destructive buttons ask for a second click instead of a browser dialog.
"use strict";

let canMail = false;
let me = {};

function fmtTime(t) { return t ? new Date(t * 1000).toLocaleString() : ""; }

function confirmButton(label, armedLabel, run) {
  const b = el("button", { type: "button", text: label });
  let armed = false, timer;
  b.addEventListener("click", async () => {
    if (!armed) { armed = true; b.textContent = armedLabel; b.classList.add("danger"); timer = setTimeout(() => { armed = false; b.textContent = label; b.classList.remove("danger"); }, 4000); return; }
    clearTimeout(timer); busy(b, true); await run(); busy(b, false);
  });
  return b;
}

async function load() {
  const w = me = await api("/api/whoami");
  const r = await api("/api/admin/users");
  if (r.ok === false) { say($("#top-msg"), r.error, "bad"); return; }
  canMail = !!r.mail; $("#l-email").hidden = !canMail;
  const body = $("#t-users tbody"); body.replaceChildren();
  const users = (r.users || []).sort((a, b) => (a.status !== "active") - (b.status !== "active") || a.login.localeCompare(b.login));
  if (!users.length) body.append(el("tr", {}, el("td", { colspan: "5", class: "muted", text: "The list is empty. Invite yourself first, as an admin: your login is filled in above." })));
  const login = $("#f-invite [name=login]");
  if (!users.length && w.login && !login.value) { login.value = w.login; $("#f-invite [name=admin]").checked = true; }
  for (const u of users) {
    const status = u.status === "invited" ? `invited, until ${fmtTime(u.invite_expires)}` : u.status;
    const actions = el("td", { class: "actions" });
    if (u.status !== "revoked") {
      const other = u.role === "admin" ? "member" : "admin";
      actions.append(confirmButton(`Make ${other}`, `Make ${other}?`, async () => {
        const x = await api("/api/admin/role", { login: u.login, role: other });
        if (!x.ok) say($("#top-msg"), x.error, "bad"); load();
      }));
      actions.append(confirmButton("Revoke", "Really revoke?", async () => {
        const x = await api("/api/admin/revoke", { login: u.login });
        say($("#top-msg"), x.ok ? x.note : x.error, x.ok ? "ok" : "bad"); load();
      }));
    }
    if (u.status === "active" && u.login.toLowerCase() !== (w.login || "").toLowerCase()) {
      const viewAs = el("button", { type: "button", text: "Impersonate", title: `See and use tinyguy as ${u.login} (they're told; logged)` });
      viewAs.addEventListener("click", async () => {
        const x = await api("/api/impersonate/start", { login: u.login });
        if (!x.ok) say($("#top-msg"), x.error, "bad"); else location.href = "/";
      });
      actions.append(viewAs, el("a", { class: "button", href: `/?watch=${encodeURIComponent(u.unix)}`, text: "Watch",
        title: `Follow ${u.login}'s terminals live, point things out, or help (they're told; logged)` }));
    }
    if (u.status !== "active") {
      actions.append(el("button", { type: "button", text: "New invitation", onclick: () => invite(u.login, u.role === "admin", u.unix, canMail && $("#f-invite [name=email]").checked) }));
    }
    body.append(el("tr", { class: u.status }, el("td", { text: u.login }), el("td", { "data-label": "Account" }, el("code", { text: u.unix })),
      el("td", { text: u.role, "data-label": "Role" }), el("td", { text: status, "data-label": "Status" }), actions));
  }
}

async function invite(login, admin, email) {
  const r = await api("/api/admin/invite", { login, admin, email: !!email });
  if (!r.ok) { say($("#m-invite"), r.error, "bad"); $("#invitation").hidden = true; return; }
  const sent = r.mailed ? ` Emailed to ${r.login}.` : (r.mail_error ? ` Not emailed: ${r.mail_error}.` : "");
  say($("#m-invite"), `Invitation for ${r.login} (account ${r.account}, ${r.role}). Valid until ${fmtTime(r.expires)}.${sent}`,
      r.mail_error ? "bad" : "ok");
  $("#inv-text").value = r.invitation;
  // Your own invitation: a link to open here, instead of a text to send.
  const url = /https:\/\/\S+\/welcome\?code=\S+/.exec(r.invitation);
  const mine = !!url && r.login.toLowerCase() === (me.login || "").toLowerCase();
  $("#inv-mine").hidden = !mine; $("#inv-send").hidden = mine;
  if (mine) $("#inv-open").href = url[0];
  $("#invitation").hidden = false;
  if (mine) { $("#inv-open").focus(); load(); return; }
  $("#inv-text").focus(); $("#inv-text").select();
  load();
}

$("#f-invite").addEventListener("submit", (e) => {
  e.preventDefault();
  const f = new FormData(e.target);
  invite(f.get("login"), f.get("admin") === "on", canMail && f.get("email") === "on");
  e.target.reset();
});

$("#b-copy").addEventListener("click", async () => {
  try { await navigator.clipboard.writeText($("#inv-text").value); $("#b-copy").textContent = "Copied"; }
  catch { $("#inv-text").select(); document.execCommand("copy"); $("#b-copy").textContent = "Copied"; }
  setTimeout(() => { $("#b-copy").textContent = "Copy invitation"; }, 2000);
});

load();
