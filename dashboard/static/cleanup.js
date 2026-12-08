// Settings → Machine → Cleanup, for admins (lib/tinyguy/cleanup.py, through the account
// helper's cleanup_get / cleanup_settings / cleanup_run): on or off, the grace period, the
// copies waiting to be deleted, Run cleanup now, and what the last run did.
"use strict";
(() => {
  const form = $("#f-cleanup");
  if (!form) return;
  const when = (t) => (t ? new Date(t * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" }) : "");
  // A date the helper gives as YYYY-MM-DD (the machine's day), shown as a date.
  const day = (s) => {
    const m = /^(\d{4})-(\d\d)-(\d\d)$/.exec(s || "");
    return m ? new Date(+m[1], +m[2] - 1, +m[3]).toLocaleDateString([], { dateStyle: "medium" }) : "";
  };
  const muted = (text) => el("span", { class: "muted", text });
  const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;
  let state = null;

  function waiting(s) {
    const box = $("#cleanup-waiting");
    if (!s.waiting.length) { box.replaceChildren(muted("No removed copies are waiting.")); return; }
    const t = el("table", { class: "mini" });
    for (const w of s.waiting) {
      t.append(el("tr", {},
        el("td", {}, el("b", { text: w.copy }), muted(` ${w.account}`)),
        el("td", {}, el("code", { text: w.repo })),
        el("td", { text: s.on ? `deleted on ${day(w.delete_day)}` : "kept while cleanup is off" })));
    }
    box.replaceChildren(t);
  }

  // What one run did: each copy deleted, kept or left waiting, the leftovers and catalog
  // entries cleaned, and the problems.
  function report(r) {
    if (!r || !r.started) return [muted("Cleanup hasn't run on this machine.")];
    const who = r.scheduled ? "the daily run" : r.by;
    const head = el("p", {}, `${when(r.finished || r.started)}, by ${who}`,
      r.off ? muted(": cleanup was off, so nothing was done.") : "");
    if (r.off) return [head];
    const rows = [];
    const add = (label, items, text) => {
      if (!items || !items.length) return;
      rows.push(el("dt", { text: label }), el("dd", {}, el("ul", { class: "plain-list" },
        ...items.map((x) => el("li", { text: text(x) })))));
    };
    add("Deleted", r.removed, (x) => `${x.copy} (${x.account}, ${x.repo}): ${(x.done || []).join("; ")}`);
    add("Kept", r.kept, (x) => `${x.copy} (${x.account}): ${x.reason}`);
    add("Leftovers cleaned", r.leftovers, (x) => `${x.copy} (${x.account}; had ${(x.had || []).join(", ")}): ${(x.done || []).join("; ")}`);
    add("Catalog entries", r.catalog, (x) => `${x.repo}: ${(x.done || []).join("; ")}`);
    add("Waiting", r.waiting, (x) => `${x.copy} (${x.account}): deleted on ${day(x.delete_day)}`);
    add("Problems", r.errors, (x) => `${x.copy ? `${x.copy} (${x.account})` : x.account || "cleanup"}: ${x.error}`);
    if (!rows.length) return [head, muted("Nothing to delete.")];
    return [head, el("dl", { class: "facts cleanup-report" }, ...rows)];
  }

  function show(s) {
    state = s;
    $("#cl-on").checked = s.on;
    const days = $("#cl-days");
    days.value = s.grace_days;
    days.max = s.max_grace_days;
    waiting(s);
    $("#cleanup-last").replaceChildren(...report(s.last));
  }

  async function load() {
    const s = await api("/api/admin/cleanup");
    if (s.ok === false) { say($("#m-cleanup-save"), s.error, "bad"); return; }
    show(s);
  }

  $("#b-cleanup-save").addEventListener("click", async (e) => {
    const n = Number($("#cl-days").value);
    if (!Number.isInteger(n) || n < 1 || n > (state ? state.max_grace_days : 365)) {
      say($("#m-cleanup-save"), `The grace period is 1 to ${state ? state.max_grace_days : 365} days.`, "bad");
      return;
    }
    busy(e.target, true, "Saving…");
    const r = await api("/api/admin/cleanup/settings", { on: $("#cl-on").checked, grace_days: n });
    busy(e.target, false);
    say($("#m-cleanup-save"), r.ok ? (r.on ? `Saved: removed copies are deleted ${plural(r.grace_days, "day", "days")} after they're removed.`
      : "Saved: cleanup is off. Removed copies stay until it is on.") : r.error, r.ok ? "ok" : "bad");
    load();
  });

  // Run cleanup now asks again in place: the first click arms it, the second runs it.
  let armTimer = null;
  const runButton = $("#b-cleanup-run");
  const disarm = () => { clearTimeout(armTimer); runButton.classList.remove("danger"); runButton.textContent = "Run cleanup now"; };
  runButton.addEventListener("click", async (e) => {
    if (!runButton.classList.contains("danger")) {
      const due = state ? state.waiting.filter((w) => w.delete_on * 1000 <= Date.now()).length : 0;
      runButton.classList.add("danger");
      runButton.textContent = due ? `Delete ${plural(due, "copy", "copies")} past the grace period?` : "Run cleanup?";
      armTimer = setTimeout(disarm, 5000);
      return;
    }
    disarm();
    busy(e.target, true, "Running…");
    say($("#m-cleanup-run"), "");
    const r = await api("/api/admin/cleanup/run", {});
    busy(e.target, false);
    if (!r.ok) { say($("#m-cleanup-run"), r.error, "bad"); return; }
    const x = r.report || {};
    const n = (k) => (x[k] || []).length;
    say($("#m-cleanup-run"), `Done: ${plural(n("removed"), "copy", "copies")} deleted, ${n("kept")} kept, ` +
      `${n("leftovers")} leftovers and ${plural(n("catalog"), "catalog entry", "catalog entries")} cleaned` +
      `${n("errors") ? `, ${plural(n("errors"), "problem", "problems")}` : ""}. Last run, below, lists them.`,
      n("errors") ? "bad" : "ok");
    load();
  });
  load();
})();
