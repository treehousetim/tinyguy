// Settings → Personal → SSH keys, and Settings → Machine → SSH for people (needs accounts.js:
// $, el, api, busy, say; sshguide.js: sshGuide). A person's own public keys (/api/ssh/keys), which
// the account helper keeps in /etc/tinyguy/ssh/<account>; for admins, the switch that lets people
// log in with them and everyone's keys (/api/admin/ssh). The machine account's and root's own
// ~/.ssh/authorized_keys aren't listed or changed here.
"use strict";

// A key's type in words: ssh-ed25519 → ed25519, sk-ssh-ed25519@openssh.com → ed25519 security key.
function sshKeyType(type) {
  const t = String(type || "");
  const sk = t.startsWith("sk-");
  const base = t.replace(/^sk-/, "").replace(/@openssh\.com$/, "");
  const name = base === "ssh-ed25519" ? "ed25519"
    : base.startsWith("ecdsa-sha2-nistp") ? `ECDSA P-${base.slice("ecdsa-sha2-nistp".length)}` : t;
  return sk ? `${name} security key` : name;
}

function sshAdded(at) {
  return at ? new Date(at * 1000).toLocaleDateString([], { dateStyle: "medium" }) : "";
}

// A key's row: its comment (the name it was made with) and type, its fingerprint, when it was
// added, and Remove, which asks again in place (the first click arms it, the second removes).
// remove(button) → the API's answer.
function sshKeyRow(k, remove, msg) {
  const row = el("div", { class: "dop-token ssh-key" },
    el("div", { class: "dop-head" },
      k.comment ? el("b", { text: k.comment }) : null,
      el("span", { class: k.comment ? "muted" : "", title: k.type, text: sshKeyType(k.type) })),
    el("code", { class: "ssh-fp", text: `SHA256:${k.id}` }));
  if (k.added) row.append(el("div", { class: "muted", text: `Added ${sshAdded(k.added)}` }));
  const del = el("button", { type: "button", text: "Remove" });
  let timer = null;
  const disarm = () => { clearTimeout(timer); timer = null; del.textContent = "Remove"; del.classList.remove("danger"); };
  del.addEventListener("click", async () => {
    if (!timer) {
      del.textContent = "Really remove?";
      del.classList.add("danger");
      timer = setTimeout(disarm, 4000);
      return;
    }
    disarm();
    busy(del, true, "Removing…");
    const x = await remove();
    busy(del, false);
    if (!x.ok) say(msg, x.error, "bad");
  });
  row.append(el("div", { class: "dop-actions" }, del));
  return row;
}

// What a successful add or remove says: the API's warning (the key was saved or removed, but
// sshd's settings couldn't be rewritten) after it, as a warning.
function sshDone(node, text, x) {
  say(node, x.warning ? `${text} ${x.warning}` : text, x.warning ? "warn" : "ok");
}

// Personal → SSH keys
async function sshKeysSection() {
  const list = $("#ssh-list"), msg = $("#ssh-msg");
  if (!list) return;
  const r = await api("/api/ssh/keys");
  if (r.ok === false) { list.replaceChildren(); say(msg, r.error, "bad"); return; }
  $("#ssh-account").textContent = r.login.account;
  $("#ssh-off").hidden = r.enabled;
  const link = $("#ssh-off-link");
  if (link && !$("#tab-machine")) link.replaceWith(link.textContent);   // a member's page has no Machine tab
  list.replaceChildren();
  if (!r.keys.length) list.append(el("p", { class: "muted", text: "No keys yet." }));
  for (const k of r.keys) {
    list.append(sshKeyRow(k, async () => {
      const x = await api("/api/ssh/keys/remove", { id: k.id });
      if (x.ok) { sshDone(msg, `Removed ${k.comment || `SHA256:${k.id}`}.`, x); sshKeysSection(); sshAdminSection(); }
      return x;
    }, msg));
  }
  const guide = $("#ssh-guide");
  if (!guide.dataset.for && typeof sshGuide === "function") {
    const g = sshGuide({ account: r.login.account, host: r.login.host });
    guide.replaceChildren(...(Array.isArray(g) ? g : [g]));
    guide.dataset.for = r.login.account;
  }
}

(() => {
  const f = $("#f-ssh-add");
  if (!f) return;
  const msg = $("#ssh-msg");
  f.addEventListener("submit", async (e) => {
    e.preventDefault();
    const btn = f.querySelector("button.primary");
    busy(btn, true, "Adding…");
    const r = await api("/api/ssh/keys/add", { key: f.elements.key.value });
    busy(btn, false);
    if (!r.ok) { say(msg, r.error, "bad"); return; }
    f.reset();
    sshDone(msg, `Added ${r.key.comment || "the key"} (SHA256:${r.key.id}).`, r);
    sshKeysSection();
    sshAdminSection();
  });
  sshKeysSection();
})();

// Machine → SSH for people (admins only: the page has these parts only for them)
async function sshAdminSection() {
  const box = $("#ssh-people"), msg = $("#m-ssh-people");
  if (!box) return;
  const r = await api("/api/admin/ssh");
  if (r.ok === false) { box.replaceChildren(); say(msg, r.error, "bad"); return; }
  $("#ssh-on").checked = r.enabled;
  const when = r.changed_at ? new Date(r.changed_at * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" }) : "";
  $("#ssh-changed").textContent = r.changed_by
    ? `Turned ${r.enabled ? "on" : "off"} by ${r.changed_by}${when ? ` on ${when}` : ""}.` : "";
  say($("#m-ssh-problem"), r.problem || "", "bad");
  const people = r.people.filter((p) => p.keys.length);
  const keyless = r.people.filter((p) => !p.keys.length && p.status === "active").map((p) => p.account);
  const rows = people.map((p) => {
    const head = el("div", { class: "dop-head" }, el("b", { text: p.login }), el("span", { class: "muted", text: p.account }));
    // Only while the switch is on: when it's off, nobody is let in, and that's what the switch says.
    if (r.enabled && !p.allowed) {
      head.append(el("span", { class: "badge warn", text: p.status && p.status !== "active" ? `${p.status}: not allowed` : "not allowed" }));
    }
    return el("div", { class: "ssh-person" }, head,
      ...p.keys.map((k) => sshKeyRow(k, async () => {
        const x = await api("/api/admin/ssh/remove", { account: p.account, id: k.id });
        if (x.ok) { sshDone(msg, `Removed ${p.account}'s key ${k.comment || `SHA256:${k.id}`}.`, x); sshAdminSection(); sshKeysSection(); }
        return x;
      }, msg)));
  });
  if (!rows.length) rows.push(el("p", { class: "muted", text: "Nobody has added a key." }));
  if (keyless.length) rows.push(el("p", { class: "muted", text: `No keys: ${keyless.join(", ")}` }));
  box.replaceChildren(...rows);
}

(() => {
  const save = $("#b-ssh-save");
  if (!save) return;
  const sw = $("#ssh-on");
  save.addEventListener("click", async () => {
    const enabled = sw.checked;
    busy(save, true, "Saving…");
    const r = await api("/api/admin/ssh/settings", { enabled });
    busy(save, false);
    if (!r.ok) {
      sw.checked = !enabled;          // refused: the switch goes back to where it was
      say($("#m-ssh-save"), r.error, "bad");
    } else {
      const n = (r.allowed || []).length;
      sshDone($("#m-ssh-save"), r.enabled ? `Saved: ${n === 1 ? "1 person" : `${n} people`} can log in over SSH with their keys.`
        : "Saved: SSH for people is off. People's keys are kept.", r);
    }
    sshAdminSection();
    sshKeysSection();
  });
  sshAdminSection();
})();
