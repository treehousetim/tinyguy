// The Changes page's working parts that need no page: reading a diff, finding the words that
// changed in a line, syntax colors, and the lines joining commits. changes.js draws them.
"use strict";

// ---------------------------------------------------------------- reading a diff

// parseDiff reads git's diff of one file: {notes, binary, combined, split, hunks: [{head, at, lines:
// [{kind: " " "+" "-", text, at, old, no, end}]}]}. at is a line's place in the whole text, from 0
// (how the account helper is told which lines); old and no are its line numbers; end: false
// marks a last line without a line end. split: the file became another kind (a link, say), and
// the diff is of one file deleted and one made.
function parseDiff(text) {
  const out = { notes: [], binary: false, combined: false, split: false, hunks: [] };
  const lines = String(text || "").split("\n");
  if (lines[lines.length - 1] === "") lines.pop();
  let hunk = null, old = 0, no = 0;
  lines.forEach((l, at) => {
    const m = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@ ?(.*)$/.exec(l);
    if (m) {
      old = +m[1]; no = +m[2];
      hunk = { head: m[3], at, lines: [] };
      out.hunks.push(hunk);
    } else if (/^@@@+ /.test(l)) {          // a merge conflict: compared with both sides at once
      out.combined = true;
      hunk = { head: "", at, lines: [] };
      out.hunks.push(hunk);
    } else if (hunk && !out.combined && l.startsWith("diff --git ")) {
      out.split = true;
      hunk = null;
    } else if (!hunk) {
      if (/^Binary files /.test(l) || l === "GIT binary patch") out.binary = true;
      const mode = /^(old|new) mode (\d+)$/.exec(l);
      if (mode) out.notes.push(`${mode[1] === "old" ? "Mode was" : "Mode is"} ${mode[2]}`);
    } else if (out.combined) {
      const two = l.slice(0, 2);
      hunk.lines.push({ kind: two.includes("+") ? "+" : two.includes("-") ? "-" : " ", text: l.slice(2), at, old: 0, no: 0, end: true });
    } else if (l[0] === "\\") {
      if (hunk.lines.length) hunk.lines[hunk.lines.length - 1].end = false;
    } else {
      const kind = l[0] === "+" || l[0] === "-" ? l[0] : " ";
      hunk.lines.push({ kind, text: l.slice(1), at, old: kind === "+" ? 0 : old, no: kind === "-" ? 0 : no, end: true });
      if (kind !== "+") old++;
      if (kind !== "-") no++;
    }
  });
  return out;
}

// ranges is a list of places as [first, last] pairs.
function ranges(places) {
  const out = [];
  for (const n of [...places].sort((a, b) => a - b)) {
    const last = out[out.length - 1];
    if (last && n <= last[1] + 1) last[1] = n; else out.push([n, n]);
  }
  return out;
}

// ---------------------------------------------------------------- changed words

const words = (s) => s.match(/[\p{L}\p{N}_]+|\s+|[^\p{L}\p{N}_\s]/gu) || [];

// common is the longest run of words both a and b have in order: [[place in a, place in b]].
function common(a, b) {
  let head = 0;
  const out = [];
  while (head < a.length && head < b.length && a[head] === b[head]) { out.push([head, head]); head++; }
  let tail = 0;
  while (tail < a.length - head && tail < b.length - head && a[a.length - 1 - tail] === b[b.length - 1 - tail]) tail++;
  const n = a.length - head - tail, m = b.length - head - tail;
  if (n > 0 && m > 0 && n * m <= 40000) {
    const w = m + 1, t = new Uint16Array((n + 1) * w);
    for (let i = n - 1; i >= 0; i--) {
      for (let j = m - 1; j >= 0; j--) {
        t[i * w + j] = a[head + i] === b[head + j] ? t[(i + 1) * w + j + 1] + 1 : Math.max(t[(i + 1) * w + j], t[i * w + j + 1]);
      }
    }
    for (let i = 0, j = 0; i < n && j < m;) {
      if (a[head + i] === b[head + j]) { out.push([head + i, head + j]); i++; j++; }
      else if (t[(i + 1) * w + j] >= t[i * w + j + 1]) i++; else j++;
    }
  }
  for (let k = tail; k > 0; k--) out.push([a.length - k, b.length - k]);
  return out;
}

// changedWords compares a line with what it became: {same (0 to 1), a, b}: the parts of each
// that differ, as [from, to] in characters. Parts with only a space between them are one part.
function changedWords(from, to) {
  const a = words(from), b = words(to), both = common(a, b);
  const letters = (s) => s.replace(/\s/g, "").length;
  const kept = both.reduce((n, [i]) => n + letters(a[i]), 0);
  const most = Math.max(letters(from), letters(to));
  const marks = (list, side) => {
    const same = new Set(both.map((p) => p[side])), out = [];
    let at = 0;
    list.forEach((w, i) => {
      if (!same.has(i)) {
        const last = out[out.length - 1];
        const gap = last ? (side ? to : from).slice(last[1], at) : "";
        if (last && !gap.trim()) last[1] = at + w.length; else out.push([at, at + w.length]);
      }
      at += w.length;
    });
    return out;
  };
  return { same: most ? kept / most : 1, a: marks(a, 0), b: marks(b, 1) };
}

// pairLines says which removed line became which added line, in order: [[i, j, words]].
function pairLines(dels, adds) {
  if (!dels.length || !adds.length) return [];
  const enough = 0.45;
  if (dels.length * adds.length > 900) {     // a large block: by place
    if (dels.length !== adds.length || dels.length > 400) return [];
    return dels.map((d, i) => [i, i, changedWords(d, adds[i])]).filter((p) => p[2].same >= enough);
  }
  const n = dels.length, m = adds.length;
  const cmp = dels.map((d) => adds.map((a) => changedWords(d, a)));
  const best = Array.from({ length: n + 1 }, () => new Float64Array(m + 1));
  const score = (i, j) => cmp[i][j].same >= enough ? cmp[i][j].same : -1;
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) best[i][j] = Math.max(best[i + 1][j], best[i][j + 1], score(i, j) > 0 ? score(i, j) + best[i + 1][j + 1] : 0);
  }
  const out = [];
  for (let i = 0, j = 0; i < n && j < m;) {
    if (score(i, j) > 0 && best[i][j] === score(i, j) + best[i + 1][j + 1]) { out.push([i, j, cmp[i][j]]); i++; j++; }
    else if (best[i][j] === best[i + 1][j]) i++; else j++;
  }
  return out;
}

// arrange is a hunk's lines as rows: [{left, right}], each a line or null (a line that didn't
// change is on both sides). It sets marks (the changed words) on lines that became another.
function arrange(lines) {
  const rows = [];
  for (let i = 0; i < lines.length;) {
    if (lines[i].kind === " ") { rows.push({ left: lines[i], right: lines[i] }); i++; continue; }
    const dels = [], adds = [];
    while (i < lines.length && lines[i].kind === "-") dels.push(lines[i++]);
    while (i < lines.length && lines[i].kind === "+") adds.push(lines[i++]);
    let d = 0, a = 0;
    const upTo = (di, ai) => {
      while (d < di || a < ai) rows.push({ left: d < di ? dels[d++] : null, right: a < ai ? adds[a++] : null });
    };
    for (const [di, ai, w] of pairLines(dels.map((x) => x.text), adds.map((x) => x.text))) {
      upTo(di, ai);
      dels[di].marks = w.a; adds[ai].marks = w.b;
      rows.push({ left: dels[d++], right: adds[a++] });
    }
    upTo(dels.length, adds.length);
  }
  return rows;
}

// ---------------------------------------------------------------- syntax colors

const kw = (s) => new Set(s.split(" "));
const C_WORDS = "break case catch class const continue default do else enum export extends false finally for if import in new null return static super switch this throw true try var void while";
const LANGS = {
  js: { line: ["//"], block: ["/*", "*/"], quotes: "\"'", raw: "`", words: kw(C_WORDS + " async await debugger delete from function get implements instanceof interface let of private protected public readonly set type typeof undefined with yield") },
  go: { line: ["//"], block: ["/*", "*/"], quotes: "\"'", raw: "`", words: kw("any bool break byte case chan const continue default defer else error fallthrough false float64 for func go goto if import int int64 interface iota map nil package range return rune select string struct switch true type uint8 var") },
  c: { line: ["//"], block: ["/*", "*/"], quotes: "\"'", words: kw(C_WORDS + " abstract as auto base bool boolean byte char decimal defer delegate double event extern final float fn foreach fun func goto guard impl implements inline int interface internal is let long loop match mod mut namespace nil object operator out override package private protected pub public readonly ref register sealed self short signed sizeof string struct template throws trait type typedef union unsafe unsigned use using val virtual volatile where") },
  php: { line: ["//", "#"], block: ["/*", "*/"], quotes: "\"'", words: kw(C_WORDS + " abstract and array as bool declare echo elseif endforeach endif extends final float fn foreach function global implements include int interface isset list match mixed namespace or parent php private protected public readonly require require_once self string trait unset use yield") },
  py: { line: ["#"], triple: true, quotes: "\"'", words: kw("False None True and as assert async await break class continue def del elif else except finally for from global if import in is lambda match nonlocal not or pass raise return self try while with yield") },
  rb: { line: ["#"], quotes: "\"'", words: kw("alias and begin break case class def do else elsif end ensure false for if in module next nil not or private protected public redo require rescue retry return self super then true undef unless until when while yield") },
  sh: { line: ["#"], quotes: "\"'", words: kw("case do done echo elif else esac exec exit export fi for function if in local readonly return set shift source then trap unset until while") },
  conf: { line: ["#", ";"], quotes: "\"'", keys: true, words: kw("true false null yes no on off") },
  json: { line: ["//"], block: ["/*", "*/"], quotes: "\"", keys: true, words: kw("true false null") },
  css: { line: [], block: ["/*", "*/"], quotes: "\"'", css: true, words: kw("important media import supports keyframes font-face from to") },
  scss: { line: ["//"], block: ["/*", "*/"], quotes: "\"'", css: true, words: kw("important media import supports keyframes include mixin extend use if else each function return from to") },
  sql: { line: ["--"], block: ["/*", "*/"], quotes: "'\"", upper: true, words: kw("ADD ALTER AND AS ASC BEGIN BETWEEN BY CASE CHECK COLUMN COMMIT CONSTRAINT CREATE DEFAULT DELETE DESC DISTINCT DROP ELSE END EXISTS FALSE FOREIGN FROM FULL GROUP HAVING IF IN INDEX INNER INSERT INTO IS JOIN KEY LEFT LIKE LIMIT NOT NULL OFFSET ON OR ORDER OUTER PRIMARY REFERENCES RIGHT ROLLBACK SELECT SET TABLE THEN TRUE UNION UNIQUE UPDATE VALUES VIEW WHEN WHERE WITH") },
  html: { html: true, block: ["<!--", "-->"] },
  md: { md: true },
};
const EXTS = {
  js: "js mjs cjs jsx ts tsx mts cts", go: "go mod", c: "c h cc cpp cxx hpp m mm java kt kts swift rs cs scala dart groovy gradle proto zig", php: "php",
  py: "py pyi", rb: "rb rake gemspec", sh: "sh bash zsh fish", conf: "yaml yml toml ini cfg conf env properties service timer socket tf hcl",
  json: "json jsonc webmanifest", css: "css", scss: "scss sass less", sql: "sql", html: "html htm xml svg vue svelte xhtml plist", md: "md markdown mdx",
};
const NAMES = { Dockerfile: "sh", Makefile: "sh", Gemfile: "rb", Rakefile: "rb", Caddyfile: "conf", ".gitignore": "conf", ".bashrc": "sh", ".zshrc": "sh", ".env": "conf" };
function languageOf(path) {
  const name = String(path).split("/").pop();
  if (NAMES[name]) return LANGS[NAMES[name]];
  const ext = name.includes(".") ? name.split(".").pop().toLowerCase() : "";
  for (const [lang, list] of Object.entries(EXTS)) if (list.split(" ").includes(ext)) return LANGS[lang];
  return null;
}

// colorLine is a line's parts [[class, text]] ("" for plain) and the state the next line starts
// in ("" or what the open comment or string ends with).
function colorLine(lang, line, state) {
  const out = [];
  const put = (cls, text) => {
    if (!text) return;
    const last = out[out.length - 1];
    if (last && last[0] === cls) last[1] += text; else out.push([cls, text]);
  };
  if (!lang || line.length > 2000) return { parts: [["", line]], state: "" };
  if (lang.md) {
    put(/^#{1,6} /.test(line) ? "k" : /^\s*(```|>)/.test(line) ? "c" : "", line);
    return { parts: out, state: "" };
  }
  let i = 0;
  // until reads on to end: inside a comment or a string that may go over lines
  const until = (cls, end, from) => {
    let j = from;
    for (;;) {
      j = line.indexOf(end, j);
      if (j > 0 && cls === "s" && line[j - 1] === "\\" && line[j - 2] !== "\\") { j++; continue; }
      break;
    }
    const stop = j < 0 ? line.length : j + end.length;
    put(cls, line.slice(i, stop));
    i = stop;
    return j < 0 ? cls + end : "";
  };
  if (state === "tag") { /* an HTML tag goes on */ } else if (state) {
    state = until(state[0], state.slice(1), 0);
    if (state) return { parts: out, state };
  }
  let tag = state === "tag";
  while (i < line.length) {
    const rest = line.slice(i);
    if (lang.block && rest.startsWith(lang.block[0])) {
      state = until("c", lang.block[1], i + lang.block[0].length);
      if (state) return { parts: out, state };
      continue;
    }
    if (lang.html) {
      let m;
      if (!tag && (m = /^<\/?[A-Za-z][\w:.-]*/.exec(rest))) { put("k", m[0]); i += m[0].length; tag = true; continue; }
      if (tag && (m = /^\/?>/.exec(rest))) { put("k", m[0]); i += m[0].length; tag = false; continue; }
      if (tag && (m = /^("[^"]*"?|'[^']*'?)/.exec(rest))) { put("s", m[0]); i += m[0].length; continue; }
      if (tag && (m = /^[^\s=>"'/]+/.exec(rest))) { put("f", m[0]); i += m[0].length; continue; }
      if (!tag && (m = /^[^<]+/.exec(rest))) { put("", m[0]); i += m[0].length; continue; }
      put("", line[i++]);
      continue;
    }
    // "#" and ";" begin a comment at the start of a word only
    if (lang.line.some((c) => rest.startsWith(c) && (c.length > 1 || i === 0 || /\s/.test(line[i - 1])))) { put("c", rest); break; }
    if (lang.triple && (rest.startsWith('"""') || rest.startsWith("'''"))) {
      state = until("s", rest.slice(0, 3), i + 3);
      if (state) return { parts: out, state };
      continue;
    }
    if (lang.raw === line[i]) {
      state = until("s", lang.raw, i + 1);
      if (state) return { parts: out, state };
      continue;
    }
    if (lang.quotes.includes(line[i])) {
      const q = line[i];
      const m = new RegExp(`^${q}(?:\\\\.|[^${q}\\\\])*${q}`).exec(rest);
      if (m) {
        put(lang.keys && /^\s*:/.test(line.slice(i + m[0].length)) ? "f" : "s", m[0]);
        i += m[0].length;
      } else { put("", q); i++; }
      continue;
    }
    let m = /^(?:0[xX][\da-fA-F_]+|\d[\d_]*(?:\.\d+)?(?:[eE][+-]?\d+)?)[a-zA-Z%]*/.exec(rest);
    if (m) { put("n", m[0]); i += m[0].length; continue; }
    m = (lang.css || lang.keys ? /^[$@#.]?[\p{L}_][\p{L}\p{N}_-]*/u : /^[$@]?[\p{L}_$][\p{L}\p{N}_$]*/u).exec(rest);
    if (m) {
      const w = m[0], after = line.slice(i + w.length), bare = w.replace(/^[@$]/, "");
      const key = lang.upper ? w.toUpperCase() : bare;
      if (lang.keys && /^\s*[:=]/.test(after) && !out.some((p) => p[0] !== "" && p[0] !== "f")) put("f", w);
      else if (lang.words.has(key) && (w === bare || lang.css)) put("k", w);
      else if (/^\s*\(/.test(after) || (lang.css && /^\s*:/.test(after))) put("f", w);
      else put("", w);
      i += w.length;
      continue;
    }
    put("", line[i++]);
  }
  return { parts: out, state: tag ? "tag" : "" };
}

// colorLines sets parts on a hunk's lines. The old and the new side are read separately: a
// comment opened in a removed line isn't open in the added ones.
function colorLines(lang, lines) {
  const side = (skip) => {
    let state = "";
    if (lang && lang.block) {       // a hunk that starts inside a comment closes it first
      const all = lines.filter((l) => l.kind !== skip).map((l) => l.text).join("\n");
      const shut = all.indexOf(lang.block[1]), open = all.indexOf(lang.block[0]);
      if (shut >= 0 && (open < 0 || shut < open)) state = "c" + lang.block[1];
    }
    for (const l of lines) {
      if (l.kind === skip) continue;
      const r = colorLine(lang, l.text, state);
      state = r.state;
      l.parts = r.parts;
    }
  };
  side("+");
  side("-");
}

// marked cuts parts at marks: [[class, text, whether it changed]].
function marked(parts, marks) {
  if (!marks || !marks.length) return parts.map(([c, t]) => [c, t, false]);
  const out = [];
  let at = 0;
  for (const [cls, text] of parts) {
    let from = at;
    const end = at + text.length;
    for (const [a, b] of marks) {
      if (b <= from || a >= end) continue;
      if (a > from) out.push([cls, text.slice(from - at, a - at), false]);
      const x = Math.max(a, from), y = Math.min(b, end);
      out.push([cls, text.slice(x - at, y - at), true]);
      from = y;
    }
    if (from < end) out.push([cls, text.slice(from - at), false]);
    at = end;
  }
  return out;
}

// ---------------------------------------------------------------- the lines joining commits

// graphRows gives each commit its column and the lines through its row: {col, width, lines:
// [[from, to, half, color]]}, half "top" (from the row's top to the commit), "bottom" (from
// the commit to the row's bottom) or "through". lanes is kept by the caller, so more commits go
// on where the last ones ended.
function graphRows(commits, lanes) {
  return commits.map((c) => {
    const lines = [];
    let col = lanes.findIndex((l) => l && l.hash === c.hash);
    const started = col < 0;
    if (started) {
      col = lanes.findIndex((l) => !l);
      if (col < 0) col = lanes.length;
      lanes[col] = { hash: c.hash, color: col };
    }
    const color = lanes[col].color;
    let width = lanes.length;
    lanes.forEach((l, i) => {
      if (!l) return;
      if (l.hash !== c.hash) lines.push([i, i, "through", l.color]);
      else {
        if (!(started && i === col)) lines.push([i, col, "top", l.color]);
        lanes[i] = null;
      }
    });
    (c.parents || []).forEach((p, n) => {
      // the first parent stays in this column, so a branch is one straight line
      let to = n === 0 ? -1 : lanes.findIndex((l) => l && l.hash === p);
      if (to < 0) {
        to = n === 0 ? col : lanes.findIndex((l) => !l);
        if (to < 0) to = lanes.length;
        lanes[to] = { hash: p, color: n === 0 ? color : to };
      }
      lines.push([col, to, "bottom", n === 0 ? color : lanes[to].color]);
    });
    while (lanes.length && !lanes[lanes.length - 1]) lanes.pop();
    width = Math.max(width, lanes.length);
    return { col, color, width, lines };
  });
}
