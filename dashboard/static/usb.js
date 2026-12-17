// Settings → Machine → USB drives, for admins (internal/usbdrive, through the root helper's
// usb_list / usb_contents / usb_home_start / usb_home_back / usb_home_cancel / usb_disk_erase /
// usb_disk_partition / usb_volume_format): the USB drives plugged in, each with a map of its
// partitions and what they hold, erasing and partitioning a drive, formatting a partition,
// the home drive (a USB drive that holds the home folders of the people an
// admin picks) and the move that puts people on it or back onto the internal disk. The list is read again every 10 seconds
// while this tab shows, every 2 while a copy runs, so a drive shows soon after it is plugged in.
"use strict";
(() => {
  const box = $("#usb-drives");
  if (!box) return;
  const msg = $("#m-usb");
  let state = null, timer = null, dialog = null;
  const open = new Map();      // volume name -> its contents (Show contents), kept while the drive stays

  // Sizes count in thousands (1 GB is 1,000,000,000 bytes), as the label on a drive does.
  const size = (n) => {
    const u = ["bytes", "KB", "MB", "GB", "TB"];
    let i = 0;
    while (n >= 1000 && i < u.length - 1) { n /= 1000; i++; }
    return `${i ? String(+n.toFixed(n < 10 ? 1 : 0)) : n} ${u[i]}`;
  };
  const when = (t) => new Date(t * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
  const list = (xs) => xs.length > 1 ? `${xs.slice(0, -1).join(", ")} and ${xs[xs.length - 1]}` : xs.join("");
  const loginOf = (unix) => ((state.people || []).find((p) => p.unix === unix) || {}).login || unix;
  // File systems as lsblk names them, and the ones a partition can get (state.formats).
  const FS = { ext4: "ext4", exfat: "exFAT", vfat: "FAT", fat32: "FAT32", apfs: "APFS (Mac)", hfsplus: "Mac OS Extended", ntfs: "NTFS",
    swap: "swap", crypto_LUKS: "encrypted (LUKS)", LVM2_member: "LVM" };
  const fsName = (t) => FS[t] || t || "no file system";
  const FORMAT = { ext4: "ext4: Linux", exfat: "exFAT: Mac, Windows and Linux", fat32: "FAT32: most devices, files up to 4 GB", "": "No file system" };
  const TABLE = { gpt: "GPT partition table", dos: "MBR partition table" };
  const GB = 1e9, GAP = 8 * 2 ** 20, MIN = 64 * 2 ** 20, MAX_PARTS = 8;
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
      kids.push(el("p", { class: "muted usb-line", text: `Kept on the internal disk, hidden under the drive's copy and still using space there (an original from before the move, or what a move back copied before it was given up):` }),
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
      kids.push(el("div", { class: "row" }, el("button", { type: "button", text: "Move people to it…", onclick: () => ask(drive, false) }),
        people.length ? el("button", { type: "button", text: "Move people back to the internal disk…", onclick: askBack }) : null));
    }
    return el("div", { class: "usb-block usb-home" }, ...kids);
  }

  // ------------------------------------------------------------- the move
  const STATE = { waiting: "waiting", copying: "copying…", copied: "copied", moved: "moved", failed: "failed",
    held: "waiting for its turn", syncing: "synchronizing…", comparing: "comparing…", deleting: "deleting the original…" };
  const count = (n) => Number(n).toLocaleString();
  const speed = (r) => r ? ` · ${r.replace(/([kKMGT]?B\/s)$/, " $1")}` : "";
  // What a person's part is doing right now, under their name: a bar where there is something to measure.
  function progress(p) {
    const who = loginOf(p.unix);
    const bar = (part, label) => el("div", { class: "usb-meter", role: "progressbar", "aria-valuemin": "0", "aria-valuemax": "100",
      "aria-valuenow": String(Math.round(100 * part)), "aria-label": label }, el("span", { style: `width:${(100 * part).toFixed(1)}%` }));
    if (p.state === "copying") {
      // rsync counts as it goes and can pass the size measured at the start (people keep working), so the bar stops at full
      return el("div", { class: "usb-progress" }, bar(p.bytes ? Math.min(1, p.done / p.bytes) : 0, `Copying ${who}`),
        el("span", { class: "muted", text: p.done
          ? `${size(Math.min(p.done, p.bytes || p.done))}${p.bytes ? ` of ${size(p.bytes)}` : ""} copied${speed(p.rate)}`
          : p.bytes ? "Starting the copy…" : "Measuring the home folder…" }));
    }
    if (p.state === "syncing") {
      return el("div", { class: "usb-progress" }, bar(p.files_total ? Math.min(1, p.files / p.files_total) : 0, `Synchronizing ${who}`),
        el("span", { class: "muted", text: p.files_total
          ? `${count(p.files)} of ${count(p.files_total)} files checked · ${size(p.done)} of changes copied${speed(p.rate)}`
          : "Looking for what changed…" }));
    }
    if (p.state === "comparing") return el("div", { class: "usb-progress" }, el("span", { class: "muted", text: "Reading both again to make sure the copy is the same. This part has no count." }));
    if (p.state === "deleting") return el("div", { class: "usb-progress" }, el("span", { class: "muted", text: state.move.back
      ? "The copy is the same. Deleting the drive's copy." : "The copy is the same. Deleting the original from the internal disk." }));
    return null;
  }
  function movePanel() {
    const m = state.move;
    if (!m.phase) return null;
    const rows = (m.people || []).map((p) => el("li", {}, el("b", { text: loginOf(p.unix) }),
      p.bytes ? el("span", { class: "muted", text: ` ${size(p.bytes)}` }) : null,
      " ", el("span", { class: `badge ${p.state === "failed" ? "warn" : p.state === "moved" ? "ok" : ""}`, text: STATE[p.state] || p.state }),
      progress(p),
      p.error ? el("div", { class: "muted", text: p.error }) : null));
    const lines = (m.output || "").trim().split("\n");
    const step = lines[lines.length - 1];
    const people = rows.length ? el("ul", { class: "plain-list usb-people" }, ...rows) : null;
    const output = m.output ? el("details", { open: m.phase === "error" ? "" : null },
      el("summary", { text: "Output" }), el("pre", { class: "upgrade-output usb-output", text: m.output })) : null;
    const kids = [];
    if (m.phase === "copy" && m.running) {
      kids.push(el("h4", { text: m.back ? "Copying to the internal disk" : "Copying to the home drive" }),
        el("p", { class: "muted", text: `Started ${when(m.started)}${m.actor ? ` by ${m.actor}` : ""}. People can keep working; it carries on when this page is closed.` }),
        step ? el("p", { class: "usb-line" }, el("span", { class: "usb-spin", "aria-hidden": "true" }), el("b", { text: "Now: " }), step) : null,
        people, output);
    } else if (m.phase === "ready") {
      kids.push(el("h4", { text: "Copied: restart to finish" }),
        m.back ? el("div", { class: "msg warn usb-steps" },
          el("p", {}, el("b", { text: "Nobody has moved yet." }), " People can keep working on the drive. The restart synchronizes each copy with every change made during the copy and after it, up to the restart."),
          el("p", { text: "After the restart, for each person being moved:" }),
          el("ol", {},
            el("li", { text: "Their home folder is held from the moment the machine starts: they can't reach it, so nothing in it changes." }),
            el("li", { text: "The machine synchronizes the internal disk's copy with the drive's: files added, changed or deleted during the copy, or after it and before the restart, are added, changed or deleted on the internal disk." }),
            el("li", { text: "It compares the two." }),
            el("li", { text: "A copy that is the same becomes their home folder, on the internal disk. Every path stays the same." }),
            el("li", { text: m.delete
              ? "Then their copy on the drive is deleted."
              : "Their copy stays on the drive, where nothing uses it." })),
          el("p", { text: "A copy that differs changes nothing: that person keeps their home folder on the drive." }),
          el("p", {}, el("b", { text: "The machine comes back up as usual," }), " and this page shows the progress. Everyone who isn't being moved can work. The people being moved wait: minutes for a small home folder, up to an hour or more for one with millions of files."),
          el("p", {}, el("b", { text: "Keep the drive plugged in." }), " Without it at the restart, nobody moves, and the people on it can't reach their home folder until it is back."))
        : el("div", { class: "msg warn usb-steps" },
          el("p", {}, el("b", { text: "Nobody has moved yet." }), " People can keep working. The restart synchronizes each copy with every change made during the copy and after it, up to the restart."),
          el("p", { text: "After the restart, for each person being moved:" }),
          el("ol", {},
            el("li", { text: "Their home folder is held from the moment the machine starts: they can't reach it, so nothing in it changes." }),
            el("li", { text: "The machine synchronizes their copy with the original: files added, changed or deleted during the copy, or after it and before the restart, are added, changed or deleted on the drive." }),
            el("li", { text: "It compares the copy with the original." }),
            el("li", { text: "A copy that is the same takes the place of their home folder. Every path stays the same." }),
            el("li", { text: m.delete
              ? "Then that original is deleted from the internal disk. After that, the drive holds the only copy."
              : "The original stays on the internal disk, hidden under the drive's copy. You can delete it later from this page." })),
          el("p", { text: "A copy that differs changes nothing: that person gets their home folder back on the internal disk, and their original is kept." }),
          el("p", {}, el("b", { text: "The machine comes back up as usual," }), " and this page shows the progress. Everyone who isn't being moved can work. The people being moved wait: minutes for a small home folder, up to an hour or more for one with millions of files."),
          el("p", {}, el("b", { text: "Keep the drive plugged in." }), " Without it at the restart, nobody moves.")),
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
      kids.push(el("h4", { text: "Finishing the move" }),
        el("p", { class: "muted", text: "Everyone else can work. The people below can't reach their home folder until their part ends; then their terminals and sites start again." }),
        step ? el("p", { class: "usb-line" }, el("span", { class: "usb-spin", "aria-hidden": "true" }), el("b", { text: "Now: " }), step) : null,
        people, output);
    } else if (m.phase === "done") {
      const moved = (m.people || []).filter((p) => p.state === "moved").map((p) => loginOf(p.unix));
      const failed = (m.people || []).filter((p) => p.state === "failed");
      kids.push(el("h4", { text: "Last move" }),
        el("div", { class: `msg ${failed.length ? "warn" : "ok"}`, text: moved.length
          ? `${when(m.finished)}: ${list(moved)} ${moved.length > 1 ? "are" : "is"} on ${m.back ? "the internal disk" : "the home drive"}.${failed.length ? ` ${failed.length} didn't move.` : ""}`
          : m.back ? `${when(m.finished)}: nobody moved.` : `${when(m.finished)}: the drive was set up.` }),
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
  // A drive as a row of pieces, in the order they sit on it: each partition (or the one file
  // system over the whole drive), and each stretch no partition uses.
  function pieces(d) {
    const parts = d.volumes.filter((v) => v.name !== d.name)
      .sort((a, b) => a.start - b.start || a.name.localeCompare(b.name, undefined, { numeric: true }));
    if (!parts.length) {
      const whole = d.volumes.find((v) => v.name === d.name);
      return [whole ? { v: whole, size: d.size, i: 0 } : { size: d.size }];
    }
    const known = parts.every((p) => p.start > 0), out = [];
    let at = 0;
    parts.forEach((p, i) => {
      if (known && p.start - at > GAP) out.push({ size: p.start - at });
      out.push({ v: p, size: p.size, i });
      at = known ? p.start + p.size : at + p.size;
    });
    if (d.size - at > GAP) out.push({ size: d.size - at });
    return out;
  }
  // The map: one bar, each piece as wide as its share of the drive.
  function map(ps, total, label) {
    return el("div", { class: "usb-map", role: "img", "aria-label": label },
      ...ps.map((p) => el("span", { class: p.v ? `usb-seg c${p.i % 6}` : "usb-seg free", style: `flex-grow:${Math.max(1, Math.round((1000 * p.size) / total))}`,
        title: `${p.v ? p.v.label || p.v.name : "Not in use"} · ${size(p.size)}`, text: p.v ? p.v.label || p.v.name : "" })));
  }
  function drivePanel(d) {
    const ps = pieces(d), free = !d.home && !d.busy && !moving();
    const used = Object.keys(state.home.people || {}).length > 0;   // the home drive has people on it: no other can take its place
    const rows = ps.map((p) => {
      const v = p.v;
      if (!v) return el("li", {}, el("div", { class: "usb-vol" }, el("span", { class: "muted" }, el("i", { class: "usb-dot free" }), `Not in use · ${size(p.size)}`)));
      return el("li", {},
        el("div", { class: "usb-vol" },
          el("span", {}, el("i", { class: `usb-dot c${p.i % 6}` }), el("b", { text: v.label || v.name }),
            el("span", { class: "muted", text: ` · ${fsName(v.fstype)} · ${size(v.size)}${v.label ? ` · ${v.name}` : ""}` }),
            v.mounts.length ? el("span", { class: "muted", text: ` · mounted at ${v.mounts.join(", ")}` }) : null),
          el("span", { class: "usb-acts" },
            v.fstype && !moving() ? el("button", { type: "button", text: open.has(v.name) ? "Hide contents" : "Show contents",
              "aria-expanded": String(open.has(v.name)), onclick: () => show(v) }) : null,
            free && !used && v.fstype === "ext4" ? el("button", { type: "button", text: "Use for home folders…",
              title: "Nothing on it is erased", onclick: () => ask(d, false, v) }) : null,
            free && v.name !== d.name ? el("button", { type: "button", text: "Format…", onclick: () => askFormat(d, v) }) : null)),
        open.has(v.name) ? contents(open.get(v.name)) : null);
    });
    const layout = d.table ? TABLE[d.table] || `${d.table} partition table`
      : d.volumes.length ? "One file system over the whole drive, no partition table" : "Empty: no partition table and no file system";
    const kids = [
      el("p", { class: "usb-line" }, el("b", { text: d.model || "USB drive" }), ` · ${size(d.size)}`,
        el("span", { class: "muted", text: ` · ${d.name}${d.serial ? ` · serial ${d.serial}` : ""}` }),
        d.home ? el("span", { class: "badge ok", text: "home drive" }) : null),
      map(ps, d.size, `${d.model || d.name}: ${ps.map((p) => `${p.v ? p.v.label || p.v.name : "not in use"} ${size(p.size)}`).join(", ")}`),
      el("p", { class: "muted usb-line", text: layout }),
      el("ul", { class: "usb-vols" }, ...rows),
    ];
    if (d.home) {
      kids.push(el("p", { class: "muted", text: "This is the home drive, so it can't be erased or partitioned here." }));
    } else if (d.busy) {
      kids.push(el("p", { class: "muted", text: `${d.busy}: it can't be changed while it is in use.` }));
    } else if (!moving()) {
      kids.push(el("div", { class: "row" },
        used ? null : el("button", { type: "button", text: "Erase and use for home folders…", onclick: () => ask(d, true) }),
        el("button", { type: "button", text: "Partition…", onclick: () => askPartition(d) }),
        el("button", { type: "button", text: "Erase…", onclick: () => askErase(d) })),
        used ? el("p", { class: "muted", text: "The home drive has people on it, so another drive can't take its place." }) : null);
    }
    return el("div", { class: "usb-block" }, ...kids.filter(Boolean));
  }

  // ------------------------------------------------------------- erase, partition, format
  const holds = (d) => d.volumes.filter((v) => v.fstype).map((v) => `${v.label || v.name} (${fsName(v.fstype)}, ${size(v.size)})`);
  const target = (d) => ({ device: d.name, serial: d.serial, size: d.size });
  const formatSelect = (none, pick) => el("select", {}, ...[...state.formats, ...(none ? [""] : [])]
    .map((f) => el("option", { value: f, text: FORMAT[f] || f, selected: f === pick ? "" : null })));
  const firstFormat = () => state.formats.includes("exfat") ? "exfat" : state.formats[0] || "";
  const labelInput = () => el("input", { type: "text", maxlength: "11", placeholder: "Label (optional)", pattern: "[A-Za-z0-9_-]*", "aria-label": "Label" });

  // A dialog that erases: body, a checkbox that says what is erased, and the button it unlocks.
  // act() sends the request; its answer closes the dialog or shows why not.
  function sheet(title, body, sureText, goText, doneText, act) {
    if (!dialog) {
      dialog = el("dialog", { class: "confirm-dialog usb-dialog", "aria-labelledby": "usb-title" });
      document.body.append(dialog);
    }
    const dmsg = el("div", { class: "msg", hidden: true });
    const sure = el("input", { type: "checkbox" });
    const go = el("button", { type: "button", class: "danger-solid", text: goText, disabled: "" });
    sure.addEventListener("change", () => { go.disabled = !sure.checked; });
    go.addEventListener("click", async () => {
      const send = act(dmsg);
      if (!send) return;
      busy(go, true, "Working…");
      const r = await send;
      busy(go, false);
      if (!r.ok) { say(dmsg, r.error, "bad"); return; }
      dialog.close();
      say(msg, doneText, "ok");
      load();
    });
    dialog.replaceChildren(el("h2", { id: "usb-title", text: title }), ...body.filter(Boolean),
      el("label", { class: "check" }, sure, el("span", { text: sureText })), dmsg,
      el("div", { class: "row" }, el("button", { type: "button", text: "Cancel", onclick: () => dialog.close() }), go));
    if (!dialog.open) dialog.showModal();
  }
  const erased = (d) => el("div", { class: "msg bad", text: holds(d).length
    ? `Everything on this drive is erased: ${holds(d).join(", ")}.` : "Everything on this drive is erased." });

  function askErase(d) {
    sheet(`Erase ${d.model || d.name}`, [erased(d),
      el("p", { text: "Every file system and the partition table are removed, which leaves the drive empty. Partition it after, or use it for home folders." })],
    `Erase ${d.model || d.name} (${size(d.size)})`, "Erase", `Erased ${d.model || d.name}.`,
    () => api("/api/admin/usb/disk/erase", target(d)));
  }

  function askFormat(d, v) {
    const fs = formatSelect(false, firstFormat()), label = labelInput();
    label.value = /^[A-Za-z0-9_-]{0,11}$/.test(v.label || "") ? v.label || "" : "";
    sheet(`Format ${v.label || v.name}`, [
      el("div", { class: "msg bad", text: `Everything on ${v.label || v.name} (${fsName(v.fstype)}, ${size(v.size)}) is erased. The drive's other partitions stay as they are.` }),
      el("div", { class: "usb-part" }, fs, label)],
    `Erase ${v.name} (${size(v.size)})`, "Format", `Formatted ${v.name}.`,
    () => api("/api/admin/usb/volume/format", { ...target(d), volume: v.name, fstype: fs.value, label: label.value.trim() }));
  }

  // Partition…: the partitions the drive gets, in order. Each has a size but the last, which
  // takes the rest of the drive. The bar under them shows the layout as it is typed.
  function askPartition(d) {
    const rows = [];                   // {gb, fs, label}: the inputs of each partition
    const list = el("div", { class: "usb-parts" }), preview = el("div", {}), note = el("p", { class: "muted" });
    const add = el("button", { type: "button", text: "Add a partition" });
    const usable = d.size - 2 * 2 ** 20;
    const bytes = (r) => Math.round((parseFloat(r.gb.value) || 0) * GB);
    // the layout as typed: [sizes in bytes, the last one the rest], or why it can't be made
    function layout() {
      let left = usable;
      const sizes = [];
      for (const [i, r] of rows.entries()) {
        const last = i === rows.length - 1, n = last ? left : bytes(r);
        if (n < MIN) return { why: last ? "The partitions before the last leave it less than 64 MB." : `Partition ${i + 1} needs a size of at least 0.1 GB.` };
        if (n > left) return { why: `Partition ${i + 1} doesn't fit: ${size(left)} is left for it.` };
        sizes.push(n);
        left -= n;
      }
      return { sizes };
    }
    function draw() {
      const l = layout();
      note.textContent = l.why || `The last partition takes the rest: ${size(l.sizes[l.sizes.length - 1])}.`;
      note.className = l.why ? "msg bad" : "muted";
      preview.replaceChildren(l.sizes ? map(l.sizes.map((n, i) => ({ v: { label: rows[i].label.value.trim(), name: `${i + 1}` }, size: n, i })), d.size, "The layout") : "");
      add.disabled = rows.length >= MAX_PARTS;
    }
    function build() {
      list.replaceChildren(...rows.map((r, i) => {
        const last = i === rows.length - 1;
        r.gb.hidden = last;
        return el("div", { class: "usb-part" }, el("span", { class: "usb-part-n" }, el("i", { class: `usb-dot c${i % 6}` }), `${i + 1}`),
          r.gb, last ? el("span", { class: "muted usb-rest", text: "the rest" }) : el("span", { class: "muted", text: "GB" }), r.fs, r.label,
          rows.length > 1 ? el("button", { type: "button", text: "Remove", "aria-label": `Remove partition ${i + 1}`,
            onclick: () => { rows.splice(i, 1); build(); } }) : null);
      }));
      draw();
    }
    function row() {
      const r = { gb: el("input", { type: "number", min: "0.1", step: "any", inputmode: "decimal", "aria-label": "Size in GB" }), fs: formatSelect(true, firstFormat()), label: labelInput() };
      r.gb.addEventListener("input", draw);
      r.label.addEventListener("input", draw);
      return r;
    }
    add.addEventListener("click", () => {
      // the partition that had the rest gets half of it, and the one added takes what is left
      const l = layout(), prev = rows[rows.length - 1];
      const rest = l.sizes ? l.sizes[l.sizes.length - 1] : 0;
      prev.gb.value = String(Math.max(0.1, +(rest / 2 / GB).toFixed(rest > 20 * GB ? 0 : 1)));
      rows.push(row());
      build();
    });
    rows.push(row());
    build();
    sheet(`Partition ${d.model || d.name}`, [erased(d),
      el("p", { text: `The drive (${size(d.size)}) gets a GPT partition table with these partitions, in this order.` }),
      list, el("div", { class: "row" }, add), preview, note],
    `Erase ${d.model || d.name} (${size(d.size)})`, "Erase and partition", `Partitioned ${d.model || d.name}.`,
    (dmsg) => {
      const l = layout();
      if (l.why) { say(dmsg, l.why, "bad"); return null; }
      for (const r of rows) {
        if (!/^[A-Za-z0-9_-]{0,11}$/.test(r.label.value.trim())) { say(dmsg, "A label is up to 11 letters, digits, - and _.", "bad"); return null; }
      }
      return api("/api/admin/usb/disk/partition", { ...target(d), parts: rows.map((r, i) => ({
        size: i === rows.length - 1 ? 0 : l.sizes[i], fstype: r.fs.value, label: r.label.value.trim() })) });
    });
  }

  // ------------------------------------------------------------- the dialog
  // erase: the whole drive is erased and becomes the home drive. vol: that ext4 partition
  // becomes the home drive as it is. Neither: d is the home drive, and people are added.
  function ask(d, erase, vol) {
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
    const go = el("button", { type: "button", class: erase ? "danger-solid" : "primary", text: erase ? "Erase and set up" : vol ? "Use this partition" : "Start copying", disabled: erase ? "" : null });
    if (sure) sure.addEventListener("change", () => { go.disabled = !sure.checked; });
    const had = holds(d);
    go.addEventListener("click", async () => {
      const people = [...dialog.querySelectorAll(".usb-picks input:checked")].map((i) => i.value);
      if (!erase && !vol && !people.length) { say(dmsg, "Pick at least one person.", "bad"); return; }
      busy(go, true, "Starting…");
      const r = await api("/api/admin/usb/home/start", { device: d.name, serial: d.serial, size: d.size, erase, volume: vol ? vol.name : "", delete: del.checked, people });
      busy(go, false);
      if (!r.ok) { say(dmsg, r.error, "bad"); return; }
      dialog.close();
      load();
    });
    dialog.replaceChildren(...[
      el("h2", { id: "usb-title", text: erase ? `Use ${d.model || d.name} for home folders`
        : vol ? `Use ${vol.label || vol.name} for home folders` : "Move people to the home drive" }),
      vol ? el("div", { class: "msg ok", text: `Nothing is erased. ${vol.label || vol.name} (ext4, ${size(vol.size)}) keeps what it holds, and each home folder goes in a folder of its own at the top of it.` }) : null,
      erase ? el("div", { class: "msg bad", text: had.length
        ? `Everything on this drive is erased: ${had.join(", ")}.`
        : "Everything on this drive is erased." }) : null,
      el("p", { text: erase || vol
        ? "The drive becomes this machine's home drive. The people you pick have their home folder on it, in the same place as before. Everyone else, and Tiny Guy itself, stay on the internal disk."
        : `${size(state.free)} free on the drive. A home folder larger than that isn't copied.` }),
      el("h3", { text: erase || vol ? "Whose home folders move to it (you can add people later, one at a time if you like)" : "Whose home folders move to it" }),
      picks.length ? el("div", { class: "usb-picks" }, ...picks) : el("p", { class: "muted", text: "Everyone with an account is on the drive already." }),
      el("ul", { class: "plain-list" },
        el("li", { text: "Copying starts right away and runs while people work." }),
        el("li", { text: "Nobody moves until the machine restarts. After the restart, the machine synchronizes each copy with every change made during the copy or after it, then compares the copy with the original. A copy that is the same takes the place of that person's home folder." }),
        el("li", { text: "The machine comes back up as usual and this page shows the progress. The people being moved can't reach their home folder during that part: minutes for a small one, up to an hour or more for one with millions of files." }),
        el("li", { text: "The original stays on the internal disk, hidden under the drive's copy and still using space there, unless you delete it: with the box below, or later from this page." }),
        el("li", { text: "With the drive unplugged, the people on it can't reach their home folder on it until it is back and the machine has restarted." })),
      picks.length ? el("label", { class: "check" }, del, el("span", { text: "Delete each original from the internal disk once its copy has been compared" })) : null,
      sure ? el("label", { class: "check" }, sure, el("span", { text: `Erase ${d.model || d.name} (${size(d.size)})` })) : null,
      dmsg,
      el("div", { class: "row" }, el("button", { type: "button", text: "Cancel", onclick: () => dialog.close() }), go),
    ].filter(Boolean));
    if (!dialog.open) dialog.showModal();
  }

  // Move people back to the internal disk…: the people on the home drive, picked one or more.
  function askBack() {
    if (!dialog) {
      dialog = el("dialog", { class: "confirm-dialog usb-dialog", "aria-labelledby": "usb-title" });
      document.body.append(dialog);
    }
    const dmsg = el("div", { class: "msg", hidden: true });
    const picks = state.people.filter((p) => p.on_drive).map((p) => {
      const off = state.health.missing.includes(p.unix);
      return el("label", { class: `check${off ? " off" : ""}` }, el("input", { type: "checkbox", value: p.login, disabled: off ? "" : null }),
        el("span", {}, p.login, off ? el("span", { class: "muted", text: " (their home folder isn't mounted from the drive)" }) : null));
    });
    const del = el("input", { type: "checkbox" });
    const go = el("button", { type: "button", class: "primary", text: "Start copying" });
    go.addEventListener("click", async () => {
      const people = [...dialog.querySelectorAll(".usb-picks input:checked")].map((i) => i.value);
      if (!people.length) { say(dmsg, "Pick at least one person.", "bad"); return; }
      busy(go, true, "Starting…");
      const r = await api("/api/admin/usb/home/back", { delete: del.checked, people });
      busy(go, false);
      if (!r.ok) { say(dmsg, r.error, "bad"); return; }
      dialog.close();
      load();
    });
    dialog.replaceChildren(
      el("h2", { id: "usb-title", text: "Move people back to the internal disk" }),
      el("p", { text: `${size(state.internal_free || 0)} free on the internal disk. A home folder that would leave less than 2 GB free there isn't copied.` }),
      el("h3", { text: "Whose home folders move back" }),
      el("div", { class: "usb-picks" }, ...picks),
      el("ul", { class: "plain-list" },
        el("li", { text: "Copying starts right away and runs while people work on the drive." }),
        el("li", { text: "Nobody moves until the machine restarts. After the restart, the machine synchronizes each copy with every change made during the copy or after it, then compares the two. A copy that is the same becomes that person's home folder, on the internal disk." }),
        el("li", { text: "The machine comes back up as usual and this page shows the progress. The people being moved can't reach their home folder during that part: minutes for a small one, up to an hour or more for one with millions of files." }),
        el("li", { text: "An original kept on the internal disk from before someone moved to the drive is replaced by the copy." }),
        el("li", { text: "Their copy stays on the drive, where nothing uses it, unless you delete it with the box below." })),
      el("label", { class: "check" }, del, el("span", { text: "Delete each copy from the drive once the internal disk's copy has been compared" })),
      dmsg,
      el("div", { class: "row" }, el("button", { type: "button", text: "Cancel", onclick: () => dialog.close() }), go));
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
    timer = setTimeout(load, state && ((state.move.phase === "copy" && state.move.running) || state.move.phase === "finish") ? 2000 : 10000);
  }
  document.addEventListener("visibilitychange", () => { if (!document.hidden) load(); });
  window.addEventListener("hashchange", load);
  load();
})();
