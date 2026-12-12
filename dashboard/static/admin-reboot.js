// Admin → System → Machine: the kernel, restarts and their schedule (lib/tinyguy/reboot.py,
// through the root helper's reboot_get / reboot_settings / reboot_cancel). Reboot now's
// dialog is reboot.js's.
"use strict";
(() => {
  const when = (t) => (t ? new Date(t * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" }) : "");
  const dayNames = { any: "every day", mon: "on Mondays", tue: "on Tuesdays", wed: "on Wednesdays", thu: "on Thursdays",
    fri: "on Fridays", sat: "on Saturdays", sun: "on Sundays" };
  const usec = (v) => (!v || v === "0" || v === "infinity" ? "off" : v);
  const RESULT = { kept: "kept", reverted: "went back", failed: "restarted, with problems", "not started": "not started",
    unknown: "no result" };
  let state = null;

  function facts(box, rows) {
    box.replaceChildren(...rows.filter(Boolean).flatMap(([k, v]) =>
      [el("dt", { text: k }), el("dd", {}, ...(Array.isArray(v) ? v : [v]))]));
  }
  const muted = (text) => el("span", { class: "muted", text });
  const bad = (text) => el("span", { class: "bad", text });
  const list = (items) => el("ul", { class: "plain-list" }, ...items.map((t) => el("li", { text: t })));

  function watchdogText(w) {
    if (!w.device) {
      return bad("no hardware watchdog on this machine (no /dev/watchdog0): a machine that hangs needs someone at it. " +
        "A kernel panic still restarts it, and every restart is checked afterwards.");
    }
    if (usec(w.runtime) === "off") {
      return bad(`found, not in use yet (RuntimeWatchdogSec is off${w.ours ? "; it is set for the next start" : "; dev upgrade sets it"})`);
    }
    return `on: the machine restarts by itself when it stops responding for ${w.runtime}; a restart that hangs is forced after ${usec(w.reboot)}`;
  }
  function panicText(p) {
    const n = Number(p.sysctl);
    const now = n > 0 ? `restarts ${n} s after a kernel panic (kernel.panic = ${n})` : "a kernel panic stops the machine (kernel.panic = 0)";
    return [n > 0 ? now : bad(now), muted(p.cmdline ? "; panic= is on the kernel command line, for a panic early in a start"
      : "; panic= isn't on this start's kernel command line yet (the next start has it)")];
  }
  function lastText(h) {
    if (!h) return muted("none recorded on this machine");
    const who = h.kind === "schedule" ? "the schedule" : h.actor;
    const kernel = h.kernel && h.kernel !== h.previous ? `kernel ${h.kernel} (from ${h.previous})` : `kernel ${h.kernel}`;
    const line = `${RESULT[h.result] || h.result}: ${kernel}, ${when(h.finished || h.started)}, started by ${who}`;
    return [h.result === "kept" ? line : bad(line), (h.reasons || []).length ? list(h.reasons) : null];
  }

  function updatesText(u) {
    if (!u.length) return "none: every package is up to date";
    const sec = u.filter((x) => x.security).length;
    const t = el("table", { class: "updates-table" }, el("tr", {}, ...["Package", "Installed", "New", ""].map((h) => el("th", { text: h }))),
      ...u.map((x) => el("tr", {}, el("td", {}, el("code", { text: x.name })), el("td", { class: "muted", text: x.current }),
        el("td", { text: x.version }), el("td", {}, x.security ? el("span", { class: "badge", text: "security" }) : ""))));
    return [`${u.length} package${u.length === 1 ? "" : "s"}${sec ? ` (${sec} security)` : ""}`,
      muted(". Debian's automatic updates install the security updates; Install updates installs all of them. " +
        "A kernel among them is used after a restart."), t,
      typeof tgUpdates !== "undefined" ? el("button", { type: "button", text: "Install updates…", onclick: () => tgUpdates.open() }) : null];
  }

  function show(s) {
    state = s;
    const g = s.grub || {};
    const pending = s.pending;
    facts($("#reboot-facts"), [
      ["Running kernel", el("code", { text: s.running })],
      ["Waiting kernel", s.waiting ? [el("code", { text: s.waiting }), muted(" (installed; used after a restart)")]
        : muted("none: the running kernel is the newest installed")],
      ["Restart needed", s.needed ? [el("b", { text: "yes" }),
        muted(s.reboot_required ? ` (Debian${(s.reboot_pkgs || []).length ? `: ${s.reboot_pkgs.join(", ")}` : ""})` : " (a newer kernel)")]
        : "no"],
      ["Boot loader", (g.problems || []).length ? [bad("GRUB isn't ready to try a kernel once:"), list(g.problems)]
        : [`GRUB, starting the saved entry${g.saved_kernel ? `: kernel ${g.saved_kernel}` : ""}`,
          muted(" (a new kernel is tried for one start, and kept only when the check after the restart passes)")]],
      ["Secure Boot", g.secure_boot ? "on (a kernel must be signed)" : "off"],
      ["Hardware watchdog", watchdogText(s.watchdog || {})],
      ["Kernel panic", panicText(s.panic || {})],
      ["Checks before a restart", (s.checks || []).length ? [bad("a restart is refused now:"), list(s.checks)] : "all pass"],
      s.attempt ? ["In progress", `${s.attempt.stage === "reverting" ? "going back to" : "trying"} kernel ` +
        `${s.attempt.stage === "reverting" ? s.attempt.previous : s.attempt.kernel}, started ${when(s.attempt.started)}`] : null,
      pending ? ["Counting down", `restarts at ${when(pending.at)}, started by ${pending.actor}`] : null,
      ["Last restart", lastText((s.history || [])[0])],
      ["Pending updates", updatesText(s.updates || [])],
    ]);

    const r = s.settings;
    $("#rb-auto").checked = r.auto;
    $("#rb-day").value = r.day;
    $("#rb-time").value = r.time;
    const tz = s.timezone ? ` (${s.timezone})` : "";
    const sched = $("#rb-schedule");
    if (!r.auto) sched.textContent = `Automatic restarts are off. Set: ${dayNames[r.day]} at ${r.time}${tz}.`;
    else if (s.skip) {
      sched.replaceChildren(`Restarts ${dayNames[r.day]} at ${r.time}${tz}, when needed. The restart on ${s.skip} is canceled. `,
        el("button", { type: "button", text: "Undo", onclick: () => cancel(true) }));
    } else {
      sched.textContent = `Restarts ${dayNames[r.day]} at ${r.time}${tz}, when needed. Next: ${when(s.next_run)}` +
        (s.needed && s.waiting && s.reboot_required ? `, to use kernel ${s.waiting}.` : " (nothing to restart for now).");
    }
    const c = $("#b-reboot-cancel");
    c.hidden = !(r.auto && !s.skip && !pending);
    c.textContent = s.next_date ? `Cancel the restart on ${s.next_date}` : "Cancel the next scheduled restart";

    const hist = s.history || [];
    const box = $("#reboot-history");
    if (!hist.length) { box.replaceChildren(muted("None recorded on this machine.")); return; }
    const t = el("table", { class: "mini" });
    for (const h of hist) {
      t.append(el("tr", {},
        el("td", { text: when(h.finished || h.started) }),
        el("td", { text: h.kind === "schedule" ? "schedule" : h.actor }),
        el("td", { text: h.kernel }),
        el("td", { class: h.result === "kept" ? "ok" : "bad", text: RESULT[h.result] || h.result }),
        el("td", { text: (h.reasons || []).join("; ") })));
    }
    box.replaceChildren(t);
  }

  async function load() {
    const s = await api("/api/admin/reboot");
    if (s.ok === false) { say($("#m-reboot"), s.error, "bad"); return; }
    show(s);
  }

  async function cancel(undo) {
    const r = await api("/api/admin/reboot/cancel", { undo: !!undo });
    say($("#m-reboot"), r.ok ? r.note : r.error, r.ok ? "ok" : "bad");
    load();
    if (typeof tgReboot !== "undefined") tgReboot.load();
  }

  $("#b-reboot-now").addEventListener("click", () => tgReboot.open());
  $("#b-reboot-cancel").addEventListener("click", (e) => { busy(e.target, true); cancel(false).finally(() => busy(e.target, false)); });
  $("#b-reboot-save").addEventListener("click", async (e) => {
    const time = $("#rb-time").value;
    if (!/^\d\d:\d\d$/.test(time)) { say($("#m-reboot-save"), "Set a time (24-hour, such as 04:00).", "bad"); return; }
    busy(e.target, true, "Saving…");
    const r = await api("/api/admin/reboot/settings", { auto: $("#rb-auto").checked, day: $("#rb-day").value, time });
    busy(e.target, false);
    say($("#m-reboot-save"), r.ok ? (r.auto ? `Saved: restarts ${dayNames[r.day]} at ${r.time}, when needed.`
      : "Saved: automatic restarts are off.") : r.error, r.ok ? "ok" : "bad");
    load();
    if (typeof tgReboot !== "undefined") tgReboot.load();
  });
  document.addEventListener("tg-reboot-changed", load);
  document.addEventListener("tg-updates-changed", load);
  load();
})();
