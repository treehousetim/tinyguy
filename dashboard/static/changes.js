// A copy's Changes page (/changes?name=<copy>): its commits, what each one changed, and the
// files changed since the last commit: stage, unstage or discard them whole, by block or by
// line; commit; pull and push. Uses el(), api(), busy() and say() from accounts.js and
// changes-diff.js.
"use strict";
(() => {
  const root = $("#ch-main");
  if (!root) return;
  const name = new URLSearchParams(location.search).get("name") || "";
  const listBox = $("#ch-list"), detail = $("#ch-detail"), msg = $("#ch-msg");
  const WORK = "work";                    // the row of what isn't committed
  const LANE = 14, LANES_MAX = 12, PAGE = 200, OPEN_MAX = 40;
  // ref: the branch picked, as the picker's value; at: the commit it was at when the list was read.
  const S = { state: null, ref: "", at: "", find: "", commits: [], more: false, lanes: [], sel: WORK, log: 0, show: 0, acting: 0, turn: 0 };
  const narrow = () => innerWidth <= 760;
  const rowHeight = () => narrow() ? 40 : 30;   // .ch-row in changes.css

  const keep = {
    get(k) { try { return localStorage.getItem(`tg-changes-${k}`); } catch { return null; } },
    set(k, v) { try { localStorage.setItem(`tg-changes-${k}`, v); } catch { /* a private window */ } },
  };
  let columns = keep.get("columns") === "2" ? 2 : 1;
  let space = false;                      // changes in spaces are left out

  const read = (what, ask = {}) => api("/api/changes/read", { name, what, ask });
  const plural = (n, one, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;
  const short = (hash) => hash.slice(0, 8);
  const svg = (tag, attrs, ...kids) => {
    const n = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
    n.append(...kids);
    return n;
  };
  const button = (text, run, attrs = {}) => el("button", { type: "button", text, onclick: (e) => run(e.currentTarget), ...attrs });
  const tell = (text, kind) => { say(msg, text, kind); msg.classList.add("ch-msg"); };
  function when(sec, long) {
    const d = new Date(sec * 1000), now = new Date();
    if (long) return d.toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
    if (d.toDateString() === now.toDateString()) return d.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
    return d.toLocaleDateString([], d.getFullYear() === now.getFullYear() ? { month: "short", day: "numeric" } : { year: "numeric", month: "short", day: "numeric" });
  }

  // ---------------------------------------------------------------- the toolbar

  const pullBtn = button("Pull", pull, { title: "Bring GitHub's commits into this copy (Shift+U)" });
  const pushBtn = button("Push", push, { title: "Send this copy's commits to GitHub (Shift+P)" });
  const colBtn = button("Two columns", () => setColumns(columns === 2 ? 1 : 2), { title: "Before and after side by side (T)", "aria-pressed": String(columns === 2), class: "ch-wide-only" });
  const spaceBtn = button("Hide space changes", () => setSpace(!space), { title: "Leave out changes in spaces only (W)", "aria-pressed": "false", class: "ch-wide-only" });
  const keysBtn = button("Keys", showKeys, { title: "Keyboard shortcuts (?)", class: "ch-wide-only" });
  $("#ch-tools").append(spaceBtn, colBtn, keysBtn, pullBtn, pushBtn);

  function setColumns(n) {
    columns = n;
    keep.set("columns", String(n));
    colBtn.setAttribute("aria-pressed", String(n === 2));
    for (const p of allPanels()) p.draw();
  }
  function setSpace(on) {
    space = on;
    spaceBtn.setAttribute("aria-pressed", String(on));
    for (const p of allPanels()) p.again();
  }

  async function pull() {
    const s = S.state, both = s && s.ahead && s.behind && !s.changed;     // GitHub's commits are merged with the copy's
    const r = await busily(pullBtn, "Pulling…", () => api(both ? "/api/projects/combine" : "/api/projects/update", { name }));
    if (!r) return;
    if (!r.ok) tell(r.error, "bad");
    else if ((r.conflicts || []).length) tell(`Nothing was pulled: GitHub and this copy changed the same lines in ${r.conflicts.join(", ")}. Combine on the copy's card can hand them to Claude.`, "warn");
    else if (r.skipped) tell(`This copy was left alone: ${r.skipped}.`, "warn");
    else tell(r.updated || r.combined ? `Pulled ${plural(r.commits, "commit")}.` : "GitHub has nothing this copy doesn't have.", "ok");
    await reload();
  }
  async function push() {
    const s = S.state;
    if (s && s.upstream && !s.ahead) { tell("GitHub has all of this copy's commits.", "ok"); return; }
    const r = await busily(pushBtn, "Pushing…", () => api("/api/projects/push", { name }));
    if (!r) return;
    tell(r.ok ? `Pushed to ${r.branch}.` : r.error, r.ok ? "ok" : "bad");
    await reload();
  }
  // One change at a time: a second press while one runs does nothing.
  async function busily(btn, label, run) {
    if (S.acting) return null;
    S.acting++;
    S.turn++;                             // a read begun before this shows what was there before it
    if (btn) busy(btn, true, label);
    try { return await run(); } finally {
      S.acting--;
      S.turn++;                           // and one begun while it ran
      if (btn) busy(btn, false);
      drawTools();
    }
  }

  function drawTools() {
    const s = S.state;
    if (!s || S.acting) return;
    pullBtn.textContent = s.behind ? `Pull ${s.behind}` : "Pull";
    pushBtn.textContent = s.ahead ? `Push ${s.ahead}` : "Push";
    pushBtn.classList.toggle("primary", s.ahead > 0);
    const where = s.branch || (s.head ? `at ${short(s.head)}, on no branch` : "");
    $("#ch-title").replaceChildren(name, el("span", { class: "muted", text: where }));
    document.title = `Changes in ${name} · tinyguy`;
  }

  // ---------------------------------------------------------------- the commits

  const refPick = el("select", { "aria-label": "Branch", onchange: () => {
    const r = refAt(refPick.value);
    if (r && r.kind === "stash") { refPick.value = ""; S.ref = ""; loadLog().then(() => { select(r.hash); root.classList.add("show-detail"); }); return; }
    S.ref = refPick.value;
    loadLog();
  } });
  const refKey = (r) => `${r.kind}:${r.kind === "stash" ? r.hash : r.name}`;
  const refAt = (key) => (S.state ? S.state.refs : []).find((r) => refKey(r) === key);
  let finding = 0;
  const findBox = el("input", { type: "search", placeholder: "Search commit messages", "aria-label": "Search commit messages", oninput: () => {
    clearTimeout(finding);
    finding = setTimeout(() => { S.find = findBox.value.trim(); loadLog(); }, 250);
  } });
  const rows = el("div", { class: "ch-rows", role: "listbox", tabindex: "0", "aria-label": "Commits" });
  listBox.append(el("div", { class: "ch-find" }, refPick, findBox), rows);
  rows.addEventListener("scroll", () => { if (S.more && rows.scrollTop + rows.clientHeight > rows.scrollHeight - 600) moreLog(); });
  rows.addEventListener("click", (e) => {
    const row = e.target.closest(".ch-row");
    if (row) { select(row.dataset.id); root.classList.add("show-detail"); }
  });

  function drawRefs() {
    const refs = S.state.refs || [], groups = { branch: "Branches", remote: "On GitHub", tag: "Tags", stash: "Stashes" };
    refPick.replaceChildren(el("option", { value: "", text: "All branches" }));
    for (const [kind, label] of Object.entries(groups)) {
      const some = refs.filter((r) => r.kind === kind);
      if (!some.length) continue;
      refPick.append(el("optgroup", { label }, ...some.map((r) => el("option", { value: refKey(r),
        text: r.name + (r.ahead ? ` ↑${r.ahead}` : "") + (r.behind ? ` ↓${r.behind}` : "") }))));
    }
    if (S.ref && !refAt(S.ref)) S.ref = "";
    refPick.value = S.ref;
  }

  async function loadLog() {
    const turn = ++S.log;
    S.at = (refAt(S.ref) || { hash: "" }).hash;
    const r = await read("log", { ref: S.at, find: S.find, skip: 0, limit: PAGE });
    if (turn !== S.log) return;
    if (!r.ok) { tell(r.error, "bad"); return; }
    S.commits = r.commits; S.more = r.more; S.lanes = [];
    const top = rows.scrollTop;
    rows.replaceChildren(workRow(), ...commitRows(r.commits));
    if (!r.commits.length) rows.append(el("p", { class: "muted ch-none", text: S.find ? "No commit message has that." : "No commits." }));
    rows.scrollTop = top;
    markRow();
  }
  let loadingMore = 0;
  async function moreLog() {
    const turn = S.log;
    if (loadingMore === turn) return;
    loadingMore = turn;
    const r = await read("log", { ref: S.at, find: S.find, skip: S.commits.length, limit: PAGE });
    if (loadingMore === turn) loadingMore = 0;
    if (turn !== S.log || !r.ok) return;
    S.commits.push(...r.commits); S.more = r.more;
    rows.append(...commitRows(r.commits));
    markRow();
  }

  function workRow() {
    const n = S.state ? S.state.changed : 0;
    return el("div", { class: "ch-row ch-work", role: "option", id: `row-${WORK}`, "data-id": WORK },
      el("span", { class: "ch-subject", text: n ? plural(n, "changed file") : "No changed files" }));
  }

  // The lines joining commits are drawn only when every commit is listed.
  function commitRows(commits) {
    const graph = S.find ? null : graphRows(commits, S.lanes);
    const at = new Map();
    for (const r of S.state ? S.state.refs : []) if (r.kind !== "stash") at.set(r.hash, [...(at.get(r.hash) || []), r]);
    return commits.map((c, i) => {
      const here = at.get(c.hash) || [];
      return el("div", { class: "ch-row", role: "option", id: `row-${c.hash}`, "data-id": c.hash, title: `${c.subject}\n${c.author}, ${when(c.when, true)}` },
        graph && drawGraph(graph[i]),
        ...here.slice(0, 3).map((r) => el("span", { class: `ch-ref ${r.kind}${S.state.branch === r.name && r.kind === "branch" ? " here" : ""}`, text: r.name })),
        here.length > 3 ? el("span", { class: "ch-ref", text: `+${here.length - 3}`, title: here.slice(3).map((r) => r.name).join("\n") }) : null,
        el("span", { class: "ch-subject", text: c.subject }),
        el("span", { class: "ch-author", text: c.author }),
        el("span", { class: "ch-when", text: when(c.when) }));
    });
  }
  function drawGraph(g) {
    const ROW = rowHeight(), x = (i) => 8 + Math.min(i, LANES_MAX) * LANE, mid = ROW / 2;
    const path = ([from, to, half, color]) => {
      const [y0, y1] = half === "top" ? [0, mid] : half === "bottom" ? [mid, ROW] : [0, ROW], m = (y0 + y1) / 2;
      const d = from === to ? `M${x(from)} ${y0}V${y1}` : `M${x(from)} ${y0}C${x(from)} ${m} ${x(to)} ${m} ${x(to)} ${y1}`;
      return svg("path", { d, class: `lane l${color % 6}` });
    };
    const width = 16 + Math.min(g.width - 1, LANES_MAX) * LANE;
    return svg("svg", { width, height: ROW, viewBox: `0 0 ${width} ${ROW}`, "aria-hidden": "true", class: "ch-graph" },
      ...g.lines.map(path), svg("circle", { cx: x(g.col), cy: mid, r: 4, class: `node l${g.color % 6}` }));
  }

  function markRow() {
    for (const r of rows.querySelectorAll('[aria-selected="true"]')) r.setAttribute("aria-selected", "false");
    const row = document.getElementById(`row-${S.sel}`);
    if (!row) { rows.removeAttribute("aria-activedescendant"); return null; }
    row.setAttribute("aria-selected", "true");
    rows.setAttribute("aria-activedescendant", row.id);
    return row;
  }
  function select(id) {
    if (id === S.sel && detail.childElementCount) return;
    S.sel = id;
    const row = markRow();
    if (row) row.scrollIntoView({ block: "nearest" });
    detail.scrollTop = 0;
    if (id === WORK) drawWork(true); else showCommit(id);
  }
  function step(by) {
    const all = [...rows.querySelectorAll(".ch-row")];
    const at = all.findIndex((r) => r.dataset.id === S.sel);
    const row = all[Math.max(0, Math.min(all.length - 1, at + by))];
    if (row) select(row.dataset.id);
  }

  // ---------------------------------------------------------------- a changed file

  const STATUS = { A: "Added", D: "Deleted", R: "Renamed", C: "Copied", T: "Type changed", M: "", "?": "New", U: "Merge conflict" };
  // The diffs load as they are scrolled near.
  const near = new IntersectionObserver((seen) => {
    for (const s of seen) {
      const p = s.target.panel;
      if (p) { p.near = s.isIntersecting; if (p.near && p.open && !p.diff) p.reload(); }
    }
  }, { root: null, rootMargin: "500px 0px" });

  // panel is one file: where is "unstaged", "staged" or a commit's hash.
  function panel(where, file, open) {
    const kind = where === "unstaged" || where === "staged" ? where : "commit";
    const p = { where, kind, path: file.path, file, open, near: false, diff: null, digest: "", context: 3, all: false, picked: new Set(), turn: 0, last: -1,
      repo: file.path.endsWith("/") };       // a repository of its own inside the copy
    const body = el("div", { class: "ch-diff" }), acts = el("span", { class: "ch-acts" });
    const label = el("span", { class: "ch-path" }), state = el("span", { class: "ch-status" });
    const toggle = el("button", { type: "button", class: "ch-toggle ch-stop", onclick: () => p.toggle() }, label, state);
    p.node = el("article", { class: "ch-file" }, el("div", { class: "ch-file-head" }, toggle, acts), body);
    p.node.panel = p;
    near.observe(p.node);

    p.set = (f) => {
      p.file = f;
      const cut = f.path.lastIndexOf("/", f.path.length - 2) + 1, s = f.conflict ? "U" : f.status || (kind === "staged" ? f.x : f.y);
      p.whole = ["A", "D", "?"].includes(s);     // the diff has every line of the file
      label.replaceChildren(el("span", { class: "muted", text: (f.old ? `${f.old} → ` : "") + f.path.slice(0, cut) }), el("b", { text: f.path.slice(cut) }));
      state.textContent = STATUS[s] || "";
      state.className = `ch-status${f.conflict ? " bad" : ""}`;
      if (kind === "commit" && !f.binary) {
        state.append(" ", el("span", { class: "add", text: f.added ? `+${f.added}` : "" }), " ", el("span", { class: "del", text: f.removed ? `−${f.removed}` : "" }));
      }
      p.drawActs();
    };
    // The buttons are for the chosen lines when there are any, else for the whole file.
    p.drawActs = () => {
      const n = p.picked.size;
      if (kind === "commit" || p.repo) { acts.replaceChildren(); return; }
      const what = n ? ` ${plural(n, "line")}` : "";
      const list = kind === "staged" ? [button(`Unstage${what}`, () => p.act("unstage"))]
        : [button(`Discard${what}`, () => p.act("discard"), { class: "danger" }), button(`Stage${what}`, () => p.act("stage"))];
      if (n) list.unshift(button("Clear", () => p.pick([])));
      acts.replaceChildren(...list);
    };
    p.show = (on) => {
      p.open = on;
      toggle.setAttribute("aria-expanded", String(on));
      body.hidden = !on;
    };
    p.toggle = () => {
      p.show(!p.open);
      if (p.open && !p.diff) p.reload();
    };
    // again reads the diff afresh, at once when it is in view and else when it is.
    p.again = () => {
      p.pick([]);
      if (p.open && p.near) { p.reload(); return; }
      p.turn++;
      p.diff = null;
    };
    p.reload = async (quiet) => {
      const turn = ++p.turn, context = p.context;
      if (!quiet) p.digest = "";             // drawn whatever it is, also when a quiet read overtakes it
      if (!p.diff) body.replaceChildren(el("p", { class: "muted ch-note", text: "Loading…" }));
      const r = await read("diff", { kind, ref: kind === "commit" ? where : "", path: p.path, old: p.file.old || "", context, space, all: p.all });
      if (turn !== p.turn || !p.node.isConnected && !p.open) return;
      if (!r.ok) { if (!quiet) { p.diff = null; body.replaceChildren(el("p", { class: "msg bad ch-note", text: r.error })); } return; }
      if (quiet && r.digest === p.digest) return;
      p.digest = r.digest;
      p.shown = { context, digest: r.digest };
      p.size = r.size;
      p.truncated = r.truncated;
      p.diff = parseDiff(r.diff);
      const lang = languageOf(p.path);
      for (const h of p.diff.hunks) {
        h.rows = p.diff.combined ? h.lines.map((l) => ({ left: l, right: l })) : arrange(h.lines);
        colorLines(lang, h.lines);
      }
      p.picked.clear();
      p.last = -1;
      p.drawActs();
      p.draw();
    };
    p.draw = () => {
      if (!p.diff) return;
      const d = p.diff, note = (text) => el("p", { class: "muted ch-note", text }), kids = d.notes.map((t) => note(t));
      if (p.repo) kids.push(note("This folder is a repository of its own: its files aren't part of this copy's commits."));
      else if (d.binary) kids.push(note("This file isn't text, so its changes can't be shown."));
      else if (!d.hunks.length && !d.notes.length) kids.push(note(space ? "Only spaces differ." : "This file is empty."));
      const two = columns === 2 && !d.combined && !narrow();
      d.hunks.forEach((h, i) => kids.push(drawHunk(p, h, i, two)));
      if (p.truncated) kids.push(el("p", { class: "ch-note" }, el("span", { class: "muted", text: "This is the first part of a large diff. " }),
        button("Show all of it", (b) => { busy(b, true, "Loading…"); p.all = true; p.reload(); })));
      body.replaceChildren(...kids);
    };
    p.wider = () => { p.context = p.context < 25 ? 25 : 1000000; p.reload(); };

    // pick chooses lines by their places in the diff.
    p.pick = (places) => {
      p.picked = new Set(places);
      for (const n of body.querySelectorAll("[data-at]")) n.classList.toggle("picked", p.picked.has(+n.dataset.at));
      p.drawActs();
    };
    // act stages, unstages or discards one block's lines (places), the chosen ones, or the file.
    p.act = async (what, places) => {
      const lines = places || (p.picked.size ? [...p.picked] : null);
      const seen = p.shown;                  // the diff the places are in: it may be read again while the person is asked
      if (what === "discard" && !(await sure(lines ? `Discard ${lines === places ? "this block" : plural(lines.length, "line")} in ${p.path}?` : `Discard the changes in ${p.path}?`,
        (p.file.y === "?" || p.file.y === "A") && !lines ? "The file isn't in any commit: it is deleted. This can't be undone." : "This can't be undone."))) return;
      await change(what, lines ? { kind, path: p.path, ...seen, ranges: ranges(lines) } : { paths: [p.path] }, p.path);
    };
    p.show(open);
    p.set(file);
    return p;
  }

  function drawHunk(p, h, i, two) {
    const places = h.lines.filter((l) => l.kind !== " ").map((l) => l.at);
    const can = p.kind !== "commit" && !space && !p.diff.combined && !p.diff.split;
    const head = el("div", { class: "ch-hunk-head ch-stop", tabindex: "-1" },
      el("span", { class: "ch-hunk-name", text: h.head || (h.lines[0] && !p.diff.combined ? `Line ${h.lines[0].no || h.lines[0].old}` : "") }),
      i === 0 && p.context < 1000000 && !p.diff.combined && !p.whole ? button(p.context < 25 ? "More lines" : "Whole file", () => p.wider(), { title: "Show more of the file around the changes (E)" }) : null,
      ...(can ? (p.kind === "staged" ? [button("Unstage block", () => p.act("unstage", places))]
        : [button("Discard block", () => p.act("discard", places), { class: "danger" }), button("Stage block", () => p.act("stage", places))]) : []));
    head.places = places;
    const box = el("div", { class: `ch-lines${two ? " two" : ""}${can ? " can" : ""}` });
    if (two) box.append(...h.rows.map((r) => el("div", { class: "ch-two" }, half(r.left, "old"), half(r.right, "no"))));
    else box.append(...h.lines.map(whole));
    return el("section", { class: "ch-hunk" }, head, box);
  }
  const KINDS = { "+": " add", "-": " del", " ": "" };
  const code = (l) => {
    const n = el("span", { class: "ch-code" });
    for (const [cls, text, changed] of marked(l.parts || [["", l.text]], l.marks)) {
      if (cls || changed) n.append(el("span", { class: `${cls ? `x${cls}` : ""}${changed ? " ch-word" : ""}`, text })); else n.append(text);
    }
    if (!l.end) n.append(el("span", { class: "ch-end", text: "no line end" }));
    return n;
  };
  const whole = (l) => el("div", { class: `ch-line${KINDS[l.kind]}`, "data-at": l.kind === " " ? null : l.at },
    el("span", { class: "ch-no", text: l.old || "" }), el("span", { class: "ch-no", text: l.no || "" }), el("span", { class: "ch-sign", text: l.kind }), code(l));
  const half = (l, no) => l ? el("div", { class: `ch-line${KINDS[l.kind]}`, "data-at": l.kind === " " ? null : l.at },
    el("span", { class: "ch-no", text: l[no] || "" }), el("span", { class: "ch-sign", text: l.kind }), code(l)) : el("div", { class: "ch-line none" });

  // Choosing lines: press on a changed line's number or sign, and drag for more; Shift adds
  // everything from the last one.
  let drag = null;
  detail.addEventListener("pointerdown", (e) => {
    const line = e.target.closest(".ch-lines.can [data-at]");
    if (!line || e.button !== 0 || !e.target.closest(".ch-no, .ch-sign")) return;
    e.preventDefault();
    const p = line.closest(".ch-file").panel, at = +line.dataset.at;
    if (e.shiftKey && p.last >= 0) { p.pick([...p.picked, ...between(p, p.last, at)]); return; }
    drag = { p, from: at, on: !p.picked.has(at), was: [...p.picked] };
    p.last = at;
    dragTo(at);
  });
  detail.addEventListener("pointermove", (e) => {
    if (!drag) return;
    const under = document.elementFromPoint(e.clientX, e.clientY), line = under && under.closest("[data-at]");
    if (line && drag.p.node.contains(line)) dragTo(+line.dataset.at);
  });
  for (const over of ["pointerup", "pointercancel"]) addEventListener(over, () => { drag = null; });
  const between = (p, a, b) => p.diff.hunks.flatMap((h) => h.lines).filter((l) => l.kind !== " " && l.at >= Math.min(a, b) && l.at <= Math.max(a, b)).map((l) => l.at);
  function dragTo(at) {
    const some = between(drag.p, drag.from, at);
    drag.p.pick(drag.on ? [...drag.was, ...some] : drag.was.filter((n) => !some.includes(n)));
  }

  const shownPanels = () => [...detail.querySelectorAll(".ch-file")].map((n) => n.panel);
  const allPanels = () => new Set([...panels.values(), ...shownPanels()]);

  // ---------------------------------------------------------------- what isn't committed

  const panels = new Map();
  const message = el("textarea", { rows: "3", placeholder: "What changed, for the commit", "aria-label": "Commit message", oninput: () => drawCommit() });
  let last = "";                          // the last commit's message, put in the box to add to it
  let adding = "";                        // the last commit when the box was ticked
  const amend = el("input", { type: "checkbox", onchange: async () => {
    if (!amend.checked && last && message.value === last) message.value = "";
    const to = adding = S.state.head;
    drawCommit();
    if (!amend.checked || message.value.trim()) return;
    const r = await read("commit", { ref: to });     // the message it has
    if (r.ok && amend.checked && adding === to && !message.value.trim()) { message.value = last = r.message; drawCommit(); }
  } });
  const commitBtn = button("Commit", commit, { class: "primary", title: "Ctrl+Enter or ⌘Enter in the message" });
  const amendRow = el("label", { class: "ch-amend" }, amend, "Add to the last commit");
  const commitBox = el("div", { class: "ch-commit" }, message, el("div", { class: "ch-commit-row" }, amendRow, commitBtn));
  const headOf = (title, all) => {
    const n = el("h2", {});
    return { title: n, node: el("div", { class: "ch-section" }, n, all) };
  };
  const heads = {
    unstaged: headOf("Not staged", button("Stage all", () => change("stage", { all: true }))),
    staged: headOf("Staged", button("Unstage all", () => change("unstage", { all: true }))),
  };
  const lists = { unstaged: el("div", { class: "ch-files" }), staged: el("div", { class: "ch-files" }) };
  const work = el("div", {}, backButton(), commitBox, heads.staged.node, lists.staged, heads.unstaged.node, lists.unstaged);
  const clean = el("p", { class: "muted ch-clean", text: "Every change in this copy is committed." });
  const cutNote = el("p", { class: "muted ch-note" });
  work.append(clean, cutNote);

  function backButton() { return button("Commits", () => root.classList.remove("show-detail"), { class: "ch-back" }); }

  function drawCommit() {
    const s = S.state, n = s ? s.files.filter((f) => f.x).length : 0;
    amendRow.hidden = !s || !s.head || !s.ahead;
    const newer = !amendRow.hidden && s.head !== adding;
    if (amend.checked && (amendRow.hidden || newer)) {
      if (newer) tell("There is a newer commit: look at it before adding to it.", "warn");
      amend.checked = false;
      if (last && message.value === last) message.value = "";
    }
    if (S.acting) return;
    commitBtn.textContent = n ? `Commit ${plural(n, "file")}` : "Commit";
    commitBtn.disabled = !message.value.trim() || !(n || amend.checked || (s && s.merging));
  }

  function drawWork(fresh) {
    const s = S.state;
    if (!s) return;
    const row = document.getElementById(`row-${WORK}`);
    if (row) { row.replaceWith(workRow()); markRow(); }
    if (S.sel !== WORK) return;
    const want = { unstaged: s.files.filter((f) => f.y || f.conflict), staged: s.files.filter((f) => f.x) };
    const few = want.unstaged.length + want.staged.length <= OPEN_MAX;
    const seen = new Set();
    for (const where of ["staged", "unstaged"]) {
      const nodes = want[where].map((f) => {
        const key = `${where}:${f.path}`;
        seen.add(key);
        let p = panels.get(key);
        if (p) p.set(f); else panels.set(key, p = panel(where, f, few));
        return p.node;
      });
      const has = [...lists[where].children];
      if (has.length !== nodes.length || has.some((n, i) => n !== nodes[i])) lists[where].replaceChildren(...nodes);
      heads[where].node.hidden = !nodes.length;
      heads[where].title.textContent = `${where === "staged" ? "Staged" : "Not staged"} (${nodes.length})`;
    }
    for (const [key, p] of panels) if (!seen.has(key)) { near.unobserve(p.node); panels.delete(key); }
    commitBox.hidden = !s.changed && !s.merging && !s.ahead;
    clean.hidden = s.changed > 0;
    cutNote.textContent = s.changed > s.files.length ? `${s.changed - s.files.length} more changed files aren't listed.` : "";
    drawCommit();
    if (fresh || work.parentNode !== detail) {
      detail.replaceChildren(work);
      for (const p of panels.values()) if (p.diff) p.reload(true);
    }
  }

  // place is where the keyboard is, as a function that goes back there: the same place in the
  // same file, else in the file that took its place in the list.
  function place() {
    const stop = current(), node = stop && stop.closest(".ch-file");
    if (!node) return () => {};
    const list = () => shownPanels().filter((p) => p.where === node.panel.where).map((p) => p.node);
    const own = (n) => stopsNow().filter((s) => n.contains(s));
    const file = list().indexOf(node), at = own(node).indexOf(stop);
    return () => {
      if (document.activeElement === message || document.activeElement === findBox) return;
      const left = list(), n = left.includes(node) ? node : left[Math.min(file, left.length - 1)];
      const stops = n ? own(n) : stopsNow();
      if (stops.length) go(stops[Math.max(0, Math.min(stops.length - 1, n === node ? at : Math.min(at, 1)))]);
    };
  }

  // change runs one change, then shows the state it leaves; the keyboard stays at its place.
  async function change(what, ask, path) {
    const back = place();
    const r = await busily(null, "", () => api("/api/changes/do", { name, do: what, ask }));
    if (!r) return null;
    if (!r.ok) {
      tell(r.error, "bad");
      for (const p of panels.values()) if (p.diff && (!path || p.path === path)) p.reload(true);
      return r;
    }
    say(msg, "");
    S.state = r;
    drawTools();
    drawWork();
    const same = [...panels.values()].filter((p) => (!path || p.path === path) && p.diff);
    for (const p of same) p.pick([]);
    await Promise.all(same.map((p) => p.reload(true)));
    back();
    return r;
  }

  async function commit() {
    if (commitBtn.disabled) return;
    const text = message.value;
    const r = await busily(commitBtn, "Committing…", () => api("/api/changes/do", { name, do: "commit", ask: { message: text, amend: amend.checked, head: amend.checked ? adding : "" } }));
    if (!r) return;
    if (!r.ok) { tell(r.error, "bad"); drawCommit(); return; }
    if (message.value === text) message.value = "";      // (not what was written meanwhile)
    amend.checked = false;
    S.state = r;
    shown = refsOf(r);
    tell("Committed.", "ok");
    drawAll();
    await loadLog();
  }

  function sure(title, text) {
    return new Promise((done) => {
      const box = el("dialog", { class: "confirm-dialog", onclose: () => { box.remove(); done(box.returnValue === "yes"); } },
        el("h2", { text: title }), el("p", { text }),
        el("div", { class: "row" }, button("Cancel", () => box.close("")), button("Discard", () => box.close("yes"), { class: "danger-solid", autofocus: true })));
      document.body.append(box);
      box.showModal();
    });
  }

  // ---------------------------------------------------------------- one commit

  async function showCommit(hash) {
    const turn = ++S.show;
    const r = await read("commit", { ref: hash });
    if (turn !== S.show || S.sel !== hash) return;
    if (!r.ok) { detail.replaceChildren(backButton(), el("p", { class: "msg bad", text: r.error })); return; }
    const cut = r.message.indexOf("\n"), subject = cut < 0 ? r.message : r.message.slice(0, cut), rest = cut < 0 ? "" : r.message.slice(cut).trim();
    const added = r.files.reduce((n, f) => n + f.added, 0), removed = r.files.reduce((n, f) => n + f.removed, 0);
    const few = r.files.length <= OPEN_MAX;
    detail.replaceChildren(backButton(),
      el("header", { class: "ch-about" },
        el("h2", { text: subject }),
        rest ? el("p", { class: "ch-body", text: rest }) : null,
        el("p", { class: "muted" }, `${r.author}, ${when(r.authored, true)}${r.committer !== r.author ? `, committed by ${r.committer}` : ""}`),
        el("p", { class: "muted ch-hashes" }, el("code", { text: r.hash, title: r.hash }),
          ...r.parents.map((h) => button(`${r.parents.length > 1 ? "Parent" : "Before it"} ${short(h)}`, () => select(h), { class: "ch-link" })))),
      el("div", { class: "ch-section" }, el("h2", { text: `${plural(r.count, "file")}` }), el("span", { class: "add", text: `+${added}` }), el("span", { class: "del", text: `−${removed}` })),
      el("div", { class: "ch-files" }, ...r.files.map((f) => panel(hash, f, few).node)),
      r.count > r.files.length ? el("p", { class: "muted ch-note", text: `${r.count - r.files.length} more files aren't listed.` }) : "");
    detail.scrollTop = 0;
  }

  // ---------------------------------------------------------------- the keyboard

  // The stops J and K go through: each file's name and each of its blocks.
  const stopsNow = () => [...detail.querySelectorAll(".ch-stop")].filter((n) => n.getClientRects().length);
  const current = () => detail.querySelector(".ch-stop.cur");
  function go(stop) {
    const was = current();
    if (was) was.classList.remove("cur");
    stop.classList.add("cur");
    stop.focus({ preventScroll: true });
    stop.scrollIntoView({ block: "nearest" });
  }
  // The keyboard's place follows the pointer: the block or name pressed, else that file's name.
  function follow(e) {
    const was = current(), file = e.target.closest(".ch-file");
    const stop = e.target.closest(".ch-stop") || (file && !file.contains(was) && file.querySelector(".ch-stop"));
    if (!stop || stop === was) return;
    if (was) was.classList.remove("cur");
    stop.classList.add("cur");
  }
  for (const on of ["focusin", "pointerdown"]) detail.addEventListener(on, follow);
  function jump(by) {
    const stops = stopsNow(), at = stops.indexOf(current());
    if (!stops.length) return;
    go(stops[at < 0 ? 0 : Math.max(0, Math.min(stops.length - 1, at + by))]);
  }
  // onCurrent acts on the chosen lines, else on the block or file the keyboard is at.
  function onCurrent(what) {
    const stop = current(), file = stop && stop.closest(".ch-file");
    const p = shownPanels().find((x) => x.picked.size) || (file && file.panel);
    if (!p || p.kind === "commit") return;
    if (what === "stage" && p.kind === "staged") what = "unstage";
    if (what === "discard" && p.kind === "staged") return;
    const block = !p.picked.size && stop.places && !(p.diff && (p.diff.combined || p.diff.split));
    if (block && space) { tell("Blocks can't be staged or discarded while space changes are hidden.", "warn"); return; }
    if (block && !p.diff) return;            // it is being read again
    p.act(what, block ? stop.places : undefined);
  }

  const KEYS = [
    ["↑ ↓", "The commit before or after", null], ["J K", "The next or previous file or block", null],
    ["Enter", "Open or close a file", null], ["S", "Stage or unstage the lines, block or file", () => onCurrent("stage")],
    ["Shift+S", "Stage every file", () => S.sel === WORK && change("stage", { all: true })],
    ["X", "Discard the lines, block or file", () => onCurrent("discard")],
    ["E", "More lines around a file's changes", () => { const c = current(), f = c && c.closest(".ch-file"); if (f && !f.panel.whole && f.panel.context < 1000000) f.panel.wider(); }],
    ["C", "Write the commit message", () => { select(WORK); message.focus(); }], ["Ctrl+Enter", "Commit", null],
    ["T", "One or two columns", () => setColumns(columns === 2 ? 1 : 2)], ["W", "Hide or show space changes", () => setSpace(!space)],
    ["0", "The changed files", () => select(WORK)], ["/", "Search commit messages", () => { findBox.focus(); findBox.select(); }],
    ["Shift+U", "Pull", pull], ["Shift+P", "Push", push], ["?", "These keys", showKeys],
  ];
  function showKeys() {
    const box = el("dialog", { class: "confirm-dialog ch-keys", onclose: () => box.remove() }, el("h2", { text: "Keyboard shortcuts" }),
      el("dl", {}, ...KEYS.flatMap(([k, text]) => [el("dt", {}, el("kbd", { text: k })), el("dd", { text })])),
      el("div", { class: "row" }, button("Close", () => box.close())));
    document.body.append(box);
    box.showModal();
  }
  document.addEventListener("keydown", (e) => {
    if (document.querySelector("dialog[open]")) return;
    if ((e.ctrlKey || e.metaKey) && e.key === "Enter" && e.target === message) { e.preventDefault(); commit(); return; }
    if (e.key === "Escape" && (e.target === message || e.target === findBox)) { e.target.blur(); return; }
    if (e.ctrlKey || e.metaKey || e.altKey || e.target.closest("input, textarea, select, #nav-drawer")) return;
    if (e.key === "Escape") { for (const p of shownPanels()) if (p.picked.size) p.pick([]); return; }
    if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); step(e.key === "ArrowDown" ? 1 : -1); return; }
    const key = e.key.length === 1 ? e.key : "";
    const letter = key.toLowerCase() !== key.toUpperCase(), named = (letter && e.shiftKey ? "Shift+" : "") + key.toUpperCase();
    if (named === "J" || named === "K") { e.preventDefault(); jump(named === "J" ? 1 : -1); return; }
    const k = key && KEYS.find((x) => x[2] && x[0] === named);
    if (k) { e.preventDefault(); k[2](); }
  });

  // ---------------------------------------------------------------- keeping up

  function drawAll() { drawTools(); drawRefs(); drawWork(); }
  const refsOf = (s) => JSON.stringify([s.head, s.refs]);
  let shown = "";
  async function refresh(quiet) {
    const turn = ++S.turn, r = await read("state");
    if (S.acting || turn !== S.turn) return true;
    if (!r.ok) { if (!quiet) tell(r.error, "bad"); return false; }
    const refs = refsOf(r), moved = shown !== refs;
    shown = refs;
    S.state = r;
    if (moved) { drawAll(); await loadLog(); } else { drawTools(); drawWork(); }
    return true;
  }
  async function reload() { shown = ""; await refresh(); }
  // An agent may be at work in the copy: look again every few seconds while the page is seen.
  let looking = false;
  async function look() {
    if (document.hidden || S.acting || looking) return;
    looking = true;
    try {
      if (!S.state) {                        // the page couldn't be read when it opened
        await refresh(true);
        if (S.state) { tell(""); first(); }
        return;
      }
      await refresh(true);
      if (S.sel !== WORK) return;
      const open = shownPanels().filter((p) => p.open && p.near && p.diff && !p.picked.size).slice(0, 6);
      await Promise.all(open.map((p) => p.reload(true)));
    } finally { looking = false; }
  }

  // Nothing changed: the page opens with the last commit shown.
  function first() {
    if (S.sel === WORK && !S.state.changed && S.commits.length && !narrow()) select(S.commits[0].hash);
  }
  async function start() {
    if (!name) { tell("Open this page from a copy on the dashboard.", "warn"); return; }
    $("#ch-title").textContent = name;
    await refresh();
    if (S.state) first();
    let was = narrow();
    addEventListener("resize", () => {
      if (was === narrow()) return;
      was = narrow();
      loadLog();
      for (const p of allPanels()) p.draw();
    });
    setInterval(look, 5000);
    addEventListener("focus", look);
    if (!S.state) return;
    const f = await api("/api/projects/fetch", { name });     // for Pull's count; at most every 10 minutes
    const why = f.ok ? (f.errors || {})[name] : f.error;
    if (why) tell(`GitHub couldn't be asked for changes: ${why}`, "warn");
    await refresh(true);
  }
  start();
})();
