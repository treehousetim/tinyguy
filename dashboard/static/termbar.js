"use strict";
// Terminals on a phone (needs app.js: $, store, layout, open, activeTerm, termInput,
// TERM_FONT_KEY, termFontSize).
//  - The key bar (#keys): Esc, Tab, Ctrl, the arrows, | ~ / -, Enter and Ctrl-C, the keys a
//    phone keyboard lacks, typed into the active terminal. On a touch screen it is shown above
//    the on-screen keyboard while the keyboard is open (or always, with the compose row's key
//    button pressed). Ctrl applies to the next key, from the key bar or the keyboard.
//  - A− and A+ on the key bar: the terminal's text size, remembered in this browser.
//  - A finger dragged up or down a terminal scrolls its history (tmux's mouse mode: the drag
//    becomes mouse-wheel input, as a mouse wheel would).
//  - The open terminal covers the whole screen on a phone and follows the part of the screen
//    the keyboard leaves free (visualViewport). The back gesture or button closes it.

// ------------------------------------------------------------------ what each key types
// (tests/test_termbar.py runs these in node)
const TERM_KEYS = { esc: "\x1b", tab: "\t", enter: "\r", ctrlc: "\x03", pipe: "|", tilde: "~", slash: "/", dash: "-" };
const TERM_ARROWS = { up: "A", down: "B", right: "C", left: "D" };
// A character typed with Ctrl held: Ctrl-A is 0x01 … Ctrl-Z 0x1a, and the punctuation a
// terminal maps (Ctrl-[ is Esc, Ctrl-/ and Ctrl-- are 0x1f); anything else is unchanged.
const CTRL_PUNCT = { "@": "\x00", " ": "\x00", "2": "\x00", "[": "\x1b", "3": "\x1b", "\\": "\x1c", "4": "\x1c",
  "]": "\x1d", "5": "\x1d", "^": "\x1e", "~": "\x1e", "6": "\x1e", "`": "\x00", "_": "\x1f", "-": "\x1f", "/": "\x1f", "7": "\x1f", "?": "\x7f", "8": "\x7f" };
function ctrlChar(ch) {
  if (typeof ch !== "string" || ch.length !== 1) return ch;
  const c = ch.toLowerCase().charCodeAt(0);
  if (c >= 97 && c <= 122) return String.fromCharCode(c - 96);
  return CTRL_PUNCT[ch] ?? ch;
}
// The bytes a key bar key sends. appCursor: the terminal asked for application cursor keys
// (DECCKM), so the arrows are ESC O A rather than ESC [ A. With ctrl, the arrows are xterm's
// Ctrl+arrow (ESC [ 1 ; 5 A).
function termKeyData(key, { ctrl = false, appCursor = false } = {}) {
  if (TERM_ARROWS[key]) return ctrl ? `\x1b[1;5${TERM_ARROWS[key]}` : `\x1b${appCursor ? "O" : "["}${TERM_ARROWS[key]}`;
  const d = TERM_KEYS[key];
  if (d === undefined) return "";
  return ctrl ? ctrlChar(d) : d;
}

// ------------------------------------------------------------------ the page
(() => {
  const bar = document.getElementById("keys");
  if (!bar) return;
  const root = document.documentElement;
  const coarse = matchMedia("(pointer: coarse)");
  const narrow = matchMedia("(max-width: 760px)");
  const ctrlBtn = bar.querySelector('[data-key="ctrl"]');
  const compose = document.getElementById("compose-text");
  const pin = document.getElementById("keys-pin");
  let ctrl = false, termFocus = false, composeFocus = false;

  // Safari on an iPhone, iOS 26 and later (not another browser, not a page on the Home
  // Screen): its toolbar floats over the bottom of the page, and no measure the page can read
  // says how much it covers. style.css keeps the last row of a full-screen terminal clear of it.
  const ua = navigator.userAgent, safari = /Version\/(\d+)/.exec(ua);
  if (/iPhone|iPod/.test(ua) && safari && +safari[1] >= 26 && !/CriOS|FxiOS|EdgiOS/.test(ua) && !navigator.standalone) {
    root.classList.add("tg-ios-bar");
  }

  function setCtrl(on) {
    ctrl = on;
    ctrlBtn.setAttribute("aria-pressed", String(on));
  }
  function press(key) {
    if (key === "ctrl") { setCtrl(!ctrl); return; }
    if (key === "hide") { hideKeyboard(); return; }
    const term = activeTerm();
    const data = termKeyData(key, { ctrl, appCursor: !!(term && term.modes && term.modes.applicationCursorKeysMode) });
    setCtrl(false);
    if (data) termInput(data);
  }
  function hideKeyboard() {
    try { activeTerm()?.blur(); } catch { /* not loaded */ }
    if (document.activeElement && document.activeElement !== document.body) document.activeElement.blur();
  }

  // A tap on a key doesn't take the focus (so the keyboard stays open); the key is sent on
  // click, so a sideways swipe along the bar scrolls it instead of typing.
  let hadTermFocus = false;
  bar.addEventListener("pointerdown", (e) => {
    if (!e.target.closest("button")) return;
    hadTermFocus = termFocus;
    e.preventDefault();
  });
  bar.addEventListener("click", (e) => {
    const b = e.target.closest("button");
    if (!b) return;
    if (b.dataset.font) setFont(Number(b.dataset.font));
    else press(b.dataset.key);
    if (hadTermFocus && !termFocus && b.dataset.key !== "hide") activeTerm()?.focus();
  });

  // ---------------------------------------------------------------- text size
  function applyFont(frame, n) {
    try {
      const win = frame.contentWindow, term = win && win.term;
      if (!term || !n) return;
      if (term.options.fontSize !== n) {
        term.options.fontSize = n;
        if (typeof term.fit === "function") term.fit();          // ttyd's: new rows and columns for tmux
      }
      // ttyd applies the address's options again when it reconnects: the size goes there too
      const u = new URL(win.location.href);
      if (u.searchParams.get("fontSize") !== String(n)) {
        u.searchParams.set("fontSize", String(n));
        win.history.replaceState(win.history.state, "", u.pathname + u.search + u.hash);
      }
    } catch { /* not loaded yet */ }
  }
  function fontLabels() {
    const n = termFontSize() || activeTerm()?.options?.fontSize || 14;
    for (const b of bar.querySelectorAll("[data-font]")) {
      b.setAttribute("aria-label", `${Number(b.dataset.font) < 0 ? "Smaller" : "Larger"} text (now ${n})`);
    }
  }
  function setFont(step) {
    const now = termFontSize() || activeTerm()?.options?.fontSize || 14;
    const n = Math.max(8, Math.min(24, now + step));
    store.set(TERM_FONT_KEY, n);
    for (const t of open.values()) applyFont(t.frame, n);
    fontLabels();
  }

  // ---------------------------------------------------------------- each terminal
  // Once its xterm.js is there: Ctrl for typed keys, focus, the drag to scroll, the text size.
  const WHEEL_ROWS = 3;            // finger travel, in rows, per wheel step (tmux scrolls 5 lines a step)
  function hookTouch(win, doc, term) {
    let startY = null, lastY = 0, acc = 0, moving = false;
    doc.addEventListener("touchstart", (e) => {
      if (e.touches.length !== 1) { startY = null; return; }
      startY = lastY = e.touches[0].clientY; acc = 0; moving = false;
    }, { capture: true, passive: true });
    doc.addEventListener("touchmove", (e) => {
      // Without mouse reporting xterm.js scrolls its own history; with it (tmux), nothing
      // does, so the drag is turned into wheel input on the terminal.
      if (startY === null || !term.modes || term.modes.mouseTrackingMode === "none") return;
      const t = e.touches[0];
      if (!moving && Math.abs(t.clientY - startY) < 10) return;     // a tap, so far
      moving = true;
      e.preventDefault();
      const screen = doc.querySelector(".xterm-screen");
      if (!screen) return;
      const step = (screen.getBoundingClientRect().height / term.rows || 16) * WHEEL_ROWS;
      acc += t.clientY - lastY;
      lastY = t.clientY;
      while (Math.abs(acc) >= step) {
        const back = acc > 0;                                       // finger down: back in history
        acc += back ? -step : step;
        screen.dispatchEvent(new win.WheelEvent("wheel", { deltaY: back ? -1 : 1, deltaMode: 1,
          clientX: t.clientX, clientY: t.clientY, bubbles: true, cancelable: true }));
      }
    }, { capture: true, passive: false });
    doc.addEventListener("touchend", () => { startY = null; }, { capture: true, passive: true });
  }
  function hook(frame) {
    let win, term, doc;
    try { win = frame.contentWindow; term = win && win.term; doc = frame.contentDocument; } catch { return true; }
    if (!term || !doc) return false;
    if (win.tgHooked) return true;
    win.tgHooked = true;
    // Ctrl, then a key on the keyboard: everything typed reaches ttyd through xterm.js's
    // coreService.triggerDataEvent (onData), so a single character is changed there.
    const core = term._core && term._core.coreService;
    if (core && typeof core.triggerDataEvent === "function") {
      const send = core.triggerDataEvent.bind(core);
      core.triggerDataEvent = (data, user) => {
        if (ctrl && user && typeof data === "string" && data.length === 1) { data = ctrlChar(data); setCtrl(false); }
        return send(data, user);
      };
    }
    doc.addEventListener("focusin", () => { termFocus = true; state(); });
    doc.addEventListener("focusout", () => { termFocus = false; state(); });
    hookTouch(win, doc, term);
    applyFont(frame, termFontSize());
    return true;
  }
  function whenReady(frame, tries = 40) {
    if (hook(frame) || tries <= 0) return;
    setTimeout(() => whenReady(frame, tries - 1), 250);
  }
  // (load doesn't bubble, but it passes #frames on its way to the iframe; a plugin's panel isn't a terminal)
  document.getElementById("frames").addEventListener("load", (e) => {
    if (e.target.tagName === "IFRAME" && !e.target.classList.contains("plugin-frame")) { termFocus = false; whenReady(e.target); }
  }, true);

  // ---------------------------------------------------------------- the screen
  // --vvh / --vvtop: the part of the screen the on-screen keyboard leaves (style.css places the
  // full-screen terminal there); --kb: the keyboard's height over the page (iOS); tg-kbd: the
  // keyboard is open (the visible height is well under the tallest seen at this width).
  const vv = window.visualViewport;
  let tallest = 0, width = 0;
  function state() {
    const h = vv ? vv.height : innerHeight, top = vv ? vv.offsetTop : 0;
    if (innerWidth !== width) { width = innerWidth; tallest = 0; }
    tallest = Math.max(tallest, h);
    root.style.setProperty("--vvh", `${Math.round(h)}px`);
    root.style.setProperty("--vvtop", `${Math.round(top)}px`);
    root.style.setProperty("--kb", `${Math.max(0, Math.round(innerHeight - h - top))}px`);
    root.classList.toggle("tg-kbd", coarse.matches && (vv ? tallest - h > 120 : termFocus || composeFocus));
    root.classList.toggle("tg-term-focus", termFocus);
    root.classList.toggle("tg-compose-focus", composeFocus);
  }
  if (vv) { vv.addEventListener("resize", state); vv.addEventListener("scroll", state); }
  addEventListener("resize", state);
  compose.addEventListener("focus", () => { composeFocus = true; state(); });
  compose.addEventListener("blur", () => { composeFocus = false; state(); });
  state();

  // The key bar with the keyboard closed too (the compose row's key button), remembered.
  // On to start with: a phone's keyboard has no arrows, Esc or Tab, and the key button alone
  // didn't say that it shows them. (A name of its own, so "off" from before this isn't kept.)
  const PIN_KEY = "tinyguy.keyBar";
  function setPinned(on) {
    root.classList.toggle("tg-keys-pinned", on);
    pin.setAttribute("aria-pressed", String(on));
    store.set(PIN_KEY, on);
  }
  pin.addEventListener("click", () => setPinned(!root.classList.contains("tg-keys-pinned")));
  setPinned(!!store.get(PIN_KEY, true));
  fontLabels();

  // The full-screen terminal (a phone): a history entry, so the back gesture or button returns
  // to the project list as the ← button does.
  let pushed = false;
  function fullScreen() {
    const on = narrow.matches && layout.classList.contains("term-open") && !layout.classList.contains("list-view");
    root.classList.toggle("tg-term-full", on);
    if (on && !pushed) { history.pushState({ tgTerminal: true }, ""); pushed = true; }
    else if (!on && pushed) { pushed = false; if (history.state && history.state.tgTerminal) history.back(); }
  }
  // (Back from a full-screen plugin panel over the terminal lands on the terminal's own entry: it stays.)
  addEventListener("popstate", () => {
    if (pushed && !(history.state && history.state.tgTerminal)) { pushed = false; layout.classList.add("list-view"); fullScreen(); }
  });
  new MutationObserver(fullScreen).observe(layout, { attributes: true, attributeFilter: ["class"] });
  narrow.addEventListener("change", fullScreen);
  fullScreen();
})();
