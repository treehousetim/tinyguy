// Settings → Machine → USB drives, for admins (internal/usbdrive, through the root helper's
// usb_list / usb_contents / usb_home_start / usb_home_cancel): the USB drives plugged in and
// what each holds, the home drive (a USB drive that holds the home folders of the people an
// admin picks) and the move that puts people on it. The list is read again every 10 seconds
// while this tab shows, every 2 while a copy runs, so a drive shows soon after it is plugged in.
"use strict";
(() => {
  const box = $("#usb-drives");
  if (!box) return;
  const msg = $("#m-usb");
  let state = null, timer = null, dialog = null;
  const open = new Map();      // volume name -> its contents (Show contents), kept while the drive stays

  const size = (n) => {
    const u = ["bytes", "KB", "MB", "GB", "TB"];
    let i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return `${i ? String(+n.toFixed(n < 10 ? 1 : 0)) : n} ${u[i]}`;
  };
  const when = (t) => new Date(t * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
  const list = (xs) => xs.length > 1 ? `${xs.slice(0, -1).join(", ")} and ${xs[xs.length - 1]}` : xs.join("");
  const loginOf = (unix) => ((state.people || []).find((p) => p.unix === unix) || {}).login || unix;
  const moving = () => ["copy", "ready", "finish"].includes(state.move.phase) && (state.move.phase !== "copy" || state.move.running);

  // ------------------------------------------------------------- the home drive
  function homePanel() {
    const h = state.home, health = state.health;
    if (!h.uuid) return null;
    const people = Object.keys(h.people || {}).sort();
    const kids = [el("h4", { text: "Home drive" }),
      el("p", { class: "usb-line" }, el("b", { text: h.model || "USB drive" }), ` · ${size(h.size)}`,
        el("span", { class: "muted", text: ` · set up ${when(h.set)}${h.by ? ` by ${h.by}` : ""}` }))];
    if (!health.mounted) {
      kids.push(el("div", { class: "msg bad", text: people.length
        ? `The home drive isn't plugged in, so ${list(people.map(loginOf))} can't reach the home folder on it. Someone whose original was kept sees that original, as it was before the move, and work done there doesn't reach the drive; someone whose original was deleted has an empty home folder. Plug the drive in, then restart the machine.`
        : "The home drive isn't plugged in." }));
    } else {
      const total = h.size || 1, used = Math.max(total - state.free, 0);
      kids.push(el("div", { class: "usb-meter", role: "img", "aria-label": `${size(state.free)} free of ${size(total)}` },
        el("span", { style: `width:${Math.min(100, (100 * used) / total).toFixed(1)}%` })),
        el("p", { class: "muted usb-line", text: `${size(state.free)} free of ${size(total)}, mounted at ${state.mount}` }));
      if (health.missing.length) {
        kids.push(el("div", { class: "msg bad", text: `${list(health.missing.map(loginOf))}: the home folder isn't mounted from the drive. Restart the machine with the drive plugged in.` }));
      }
    }
    kids.push(el("p", { class: "usb-line" }, people.length ? "On it: " : "Nobody's home folder is on it yet.",
      ...people.map((u) => el("span", { class: "badge", text: loginOf(u), title: `Moved ${when(h.people[u])}` }))));
    const kept = (h.originals || []).filter((u) => u in (h.people || {}));
    if (kept.length) {
      kids.push(el("p", { class: "muted usb-line", text: `${kept.length > 1 ? "Originals" : "Original"} kept on the internal disk, hidden under the drive's copy and still using space there:` }),
        el("ul", { class: "usb-vols" }, ...kept.map((u) => el("li", { class: "usb-vol" }, el("span", { text: loginOf(u) }),
          health.mounted && !health.missing.includes(u) && !moving()
            ? armed("Delete the original", `Delete ${loginOf(u)}'s original for good`, async (b) => {
              busy(b, true, "Deleting…");
              const r = await api("/api/admin/usb/original/delete", { login: loginOf(u) });
              busy(b, false);
              say(msg, r.ok ? `Deleted ${loginOf(u)}'s original from the internal disk.` : r.error, r.ok ? "ok" : "bad");
              load();
            }) : null))));
    }
    const drive = state.drives.find((d) => d.home);
    if (drive && health.mounted && !moving()) {
      kids.push(el("div", { class: "row" }, el("button", { type: "button", text: "Move people to it…", onclick: () => ask(drive, false) })));
    }
    return el("div", { class: "usb-block usb-home" }, ...kids);
  }

  // ------------------------------------------------------------- the move
  const STATE = { waiting: "waiting", copying: "copying…", copied: "copied", moved: "moved", failed: "failed" };
  function movePanel() {
    const m = state.move;
    if (!m.phase) return null;
    const rows = (m.people || []).map((p) => el("li", {}, el("b", { text: loginOf(p.unix) }),
      p.bytes ? el("span", { class: "muted", text: ` ${size(p.bytes)}` }) : null,
      " ", el("span", { class: `badge ${p.state === "failed" ? "warn" : p.state === "moved" ? "ok" : ""}`, text: STATE[p.state] || p.state }),
      p.error ? el("div", { class: "muted", text: p.error }) : null));
    const people = rows.length ? el("ul", { class: "plain-list usb-people" }, ...rows) : null;
    const output = m.output ? el("details", { open: m.phase === "copy" || m.phase === "error" ? "" : null },
      el("summary", { text: "Output" }), el("pre", { class: "upgrade-output usb-output", text: m.output })) : null;
    const kids = [];
    if (m.phase === "copy" && m.running) {
      kids.push(el("h4", { text: "Copying to the home drive" }),
        el("p", { class: "muted", text: `Started ${when(m.started)}${m.actor ? ` by ${m.actor}` : ""}. People can keep working; it carries on when this page is closed.` }),
        people, output);
    } else if (m.phase === "ready") {
      kids.push(el("h4", { text: "Copied: restart to finish" }),
        el("div", { class: "msg warn" }, "The move finishes at the next restart, before anyone's work starts. Each copy is brought up to date and " +
          "compared with the original. For each one that is the same, the drive's copy takes its place. " +
          (m.delete ? "Then that original is deleted from the internal disk. " : "The original stays on the internal disk, under it. ") +
          "The dashboard is away for that time: minutes for small home folders, longer for large ones. Keep the drive plugged in."),
        people,
        el("div", { class: "row" },
          typeof tgReboot !== "undefined" ? el("button", { type: "button", class: "primary", text: "Restart…", onclick: () => tgReboot.open() }) : null,
          armed("Cancel the move", "Cancel it: nothing is moved", async (b) => {
            busy(b, true, "Canceling…");
            const r = await api("/api/admin/usb/home/cancel", {});
            busy(b, false);
            if (!r.ok) say(msg, r.error, "bad");
            load();
          })), output);
    } else if (m.phase === "finish") {
      kids.push(el("h4", { text: "Finishing the move" }), people, output);
    } else if (m.phase === "done") {
      const moved = (m.people || []).filter((p) => p.state === "moved").map((p) => loginOf(p.unix));
      const failed = (m.people || []).filter((p) => p.state === "failed");
      kids.push(el("h4", { text: "Last move" }),
        el("div", { class: `msg ${failed.length ? "warn" : "ok"}`, text: moved.length
          ? `${when(m.finished)}: ${list(moved)} ${moved.length > 1 ? "are" : "is"} on the home drive.${failed.length ? ` ${failed.length} didn't move.` : ""}`
          : `${when(m.finished)}: the drive was set up.` }),
        failed.length ? people : null, output);
    } else {
      kids.push(el("h4", { text: "Last move" }),
        el("div", { class: "msg bad", text: `${m.finished ? `${when(m.finished)}: ` : ""}${m.error || "it didn't finish"}` }), people, output);
    }
    return el("div", { class: "usb-block" }, ...kids.filter(Boolean));
  }

  // A button that asks again in place: the first click arms it, the second does it.
  function armed(label, armedLabel, run) {
    const b = el("button", { type: "button", text: label });
    let t = null;
    b.addEventListener("click", () => {
      if (b.classList.contains("danger")) { clearTimeout(t); run(b); return; }
      b.classList.add("danger");
      b.textContent = armedLabel;
      t = setTimeout(() => { b.classList.remove("danger"); b.textContent = label; }, 5000);
    });
    return b;
  }

  // ------------------------------------------------------------- the drives plugged in
  function contents(c) {
    if (c.error) return el("div", { class: "msg bad", text: c.error });
    if (c.loading) return el("p", { class: "muted", text: "Reading…" });
    const rows = c.entries.map((e) => el("tr", {},
      el("td", { class: e.dir ? "usb-dir" : "", text: e.dir ? `${e.name}/` : e.name }),
      el("td", { class: "num muted", text: e.dir ? "" : size(e.size) }),
      el("td", { class: "muted", text: e.mtime ? when(e.mtime) : "" })));
    return el("div", { class: "usb-contents" },
      el("p", { class: "muted", text: `${size(c.used)} used of ${size(c.total)}. The top folder:` }),
      rows.length ? el("table", { class: "usb-files" }, el("tbody", {}, ...rows)) : el("p", { class: "muted", text: "It is empty." }),
      c.more ? el("p", { class: "muted", text: `and ${c.more} more` }) : null);
  }
  async function show(v) {
    if (open.has(v.name)) { open.delete(v.name); render(); return; }
    open.set(v.name, { loading: true }); render();
    const r = await api("/api/admin/usb/contents", { volume: v.name });
    if (!open.has(v.name)) return;
    open.set(v.name, r.ok ? r.contents : { error: r.error });
    render();
  }
  function drivePanel(d) {
    const vols = d.volumes.map((v) => el("li", {},
      el("div", { class: "usb-vol" },
        el("span", {}, el("b", { text: v.label || v.name }), el("span", { class: "muted", text: ` · ${v.fstype || "no file system"} · ${size(v.size)}${v.label ? ` · ${v.name}` : ""}` }),
          v.mounts.length ? el("span", { class: "muted", text: ` · mounted at ${v.mounts.join(", ")}` }) : null),
        v.fstype && !moving() ? el("button", { type: "button", text: open.has(v.name) ? "Hide contents" : "Show contents",
          "aria-expanded": String(open.has(v.name)), onclick: () => show(v) }) : null),
      open.has(v.name) ? contents(open.get(v.name)) : null));
    const used = Object.keys(state.home.people || {}).length > 0;
    const kids = [
      el("p", { class: "usb-line" }, el("b", { text: d.model || "USB drive" }), ` · ${size(d.size)}`,
        el("span", { class: "muted", text: ` · ${d.name}${d.serial ? ` · serial ${d.serial}` : ""}` }),
        d.home ? el("span", { class: "badge ok", text: "home drive" }) : null),
      vols.length ? el("ul", { class: "usb-vols" }, ...vols) : el("p", { class: "muted", text: "It has no file system this machine recognizes." }),
    ];
    if (!d.home && !moving()) {
      kids.push(el("div", { class: "row" },
        used ? el("span", { class: "muted", text: "The home drive has people on it, so another drive can't take its place." })
          : d.busy ? el("span", { class: "muted", text: `${d.busy}: it can't be set up while it is in use.` })
            : el("button", { type: "button", text: "Use for home folders…", onclick: () => ask(d, true) })));
    }
    return el("div", { class: "usb-block" }, ...kids);
  }

  // ------------------------------------------------------------- the dialog
  function ask(d, erase) {
    if (!dialog) {
      dialog = el("dialog", { class: "confirm-dialog usb-dialog", "aria-labelledby": "usb-title" });
      document.body.append(dialog);
    }
    const dmsg = el("div", { class: "msg", hidden: true });
    const picks = state.people.filter((p) => !p.on_drive).map((p) => {
      const cb = el("input", { type: "checkbox", value: p.login, disabled: p.why ? "" : null });
      return el("label", { class: `check${p.why ? " off" : ""}` }, cb, el("span", {}, p.login,
        p.why ? el("span", { class: "muted", text: ` (${p.why})` }) : null));
    });
    const del = el("input", { type: "checkbox" });
    const sure = erase ? el("input", { type: "checkbox" }) : null;
    const go = el("button", { type: "button", class: erase ? "danger-solid" : "primary", text: erase ? "Erase and set up" : "Start copying", disabled: erase ? "" : null });
    if (sure) sure.addEventListener("change", () => { go.disabled = !sure.checked; });
    const holds = d.volumes.filter((v) => v.fstype).map((v) => `${v.label || v.name} (${v.fstype}, ${size(v.size)})`);
    go.addEventListener("click", async () => {
      const people = [...dialog.querySelectorAll(".usb-picks input:checked")].map((i) => i.value);
      if (!erase && !people.length) { say(dmsg, "Pick at least one person.", "bad"); return; }
      busy(go, true, "Starting…");
      const r = await api("/api/admin/usb/home/start", { device: d.name, serial: d.serial, size: d.size, erase, delete: del.checked, people });
      busy(go, false);
      if (!r.ok) { say(dmsg, r.error, "bad"); return; }
      dialog.close();
      load();
    });
    dialog.replaceChildren(...[
      el("h2", { id: "usb-title", text: erase ? `Use ${d.model || d.name} for home folders` : "Move people to the home drive" }),
      erase ? el("div", { class: "msg bad", text: holds.length
        ? `Everything on this drive is erased: ${holds.join(", ")}.`
        : "Everything on this drive is erased." }) : null,
      el("p", { text: erase
        ? "The drive becomes this machine's home drive. The people you pick have their home folder on it, in the same place as before. Everyone else, and Tiny Guy itself, stay on the internal disk."
        : `${size(state.free)} free on the drive. A home folder larger than that isn't copied.` }),
      el("h3", { text: erase ? "Whose home folders move to it (you can add people later)" : "Whose home folders move to it" }),
      picks.length ? el("div", { class: "usb-picks" }, ...picks) : el("p", { class: "muted", text: "Everyone with an account is on the drive already." }),
      el("ul", { class: "plain-list" },
        el("li", { text: "Copying starts right away and runs while people work." }),
        el("li", { text: "A restart finishes it: each copy is compared with the original, and one that is the same takes its place." }),
        el("li", { text: "The original stays on the internal disk, hidden under the drive's copy and still using space there, unless you delete it: with the box below, or later from this page." }),
        el("li", { text: "With the drive unplugged, the people on it can't reach their home folder on it until it is back and the machine has restarted." })),
      picks.length ? el("label", { class: "check" }, del, el("span", { text: "Delete each original from the internal disk once its copy has been compared" })) : null,
      sure ? el("label", { class: "check" }, sure, el("span", { text: `Erase ${d.model || d.name} (${size(d.size)})` })) : null,
      dmsg,
      el("div", { class: "row" }, el("button", { type: "button", text: "Cancel", onclick: () => dialog.close() }), go),
    ].filter(Boolean));
    if (!dialog.open) dialog.showModal();
  }

  // ------------------------------------------------------------- reading it
  function render() {
    if (!state) return;
    for (const name of open.keys()) {
      if (!state.drives.some((d) => d.volumes.some((v) => v.name === name))) open.delete(name);
    }
    const kids = [homePanel(), movePanel(), ...state.drives.map(drivePanel)].filter(Boolean);
    if (!state.drives.length) kids.push(el("p", { class: "muted", text: "No USB drive is plugged in. One shows here a few seconds after it is plugged in." }));
    box.replaceChildren(...kids);
  }
  let shown = "";
  async function load() {
    clearTimeout(timer);
    const visible = !document.hidden && box.offsetParent !== null;
    if (visible && !(dialog && dialog.open)) {
      const r = await fetch("/api/admin/usb", { cache: "no-store" }).then((x) => x.json()).catch(() => null);
      if (r && r.ok) {
        const text = JSON.stringify(r);
        state = r;
        if (text !== shown) { shown = text; render(); }   // an unchanged answer leaves the page (and an open Output) alone
      } else if (!state) {
        box.replaceChildren(el("p", { class: "muted", text: (r && r.error) || "The drives can't be read right now." }));
      }
    }
    timer = setTimeout(load, state && state.move.phase === "copy" && state.move.running ? 2000 : 10000);
  }
  document.addEventListener("visibilitychange", () => { if (!document.hidden) load(); });
  window.addEventListener("hashchange", load);
  load();
})();
