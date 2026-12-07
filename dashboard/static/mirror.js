"use strict";
// Screen mirror, the person's side (Watch → Their screen): while an admin watches this
// person's screen, this page sends what it shows: a copy of its DOM when it changes (scripts
// removed, secret fields masked, embedded terminals as placeholders), its size, scroll and the
// pointer. The server keeps it only while someone watches; otherwise it's a small heartbeat.
(() => {
  if (new URLSearchParams(location.search).has("watch")) return;   // an admin's own Watch page
  const SECRET = /pass|token|secret|code|key|pat\b/i;
  let watched = false, dirty = true, lastHtml = 0, pointer = null, timer = null, notice = null;

  function snapshot() {
    const doc = document.documentElement.cloneNode(true);
    // what's typed lives on the live elements, not in the HTML: copy it over (masked when secret)
    const live = document.querySelectorAll("input, textarea, select");
    const copies = doc.querySelectorAll("input, textarea, select");
    live.forEach((src, i) => {
      const dst = copies[i];
      if (!dst) return;
      const secret = src.type === "password" || SECRET.test(src.name || "") || SECRET.test(src.id || "")
        || SECRET.test(src.placeholder || "") || SECRET.test(src.autocomplete || "");
      if (src.tagName === "SELECT") {
        [...dst.options].forEach((o, j) => { if (src.options[j] && src.options[j].selected) o.setAttribute("selected", ""); else o.removeAttribute("selected"); });
      } else if (src.type === "checkbox" || src.type === "radio") {
        if (src.checked) dst.setAttribute("checked", ""); else dst.removeAttribute("checked");
      } else {
        const v = secret && src.value ? "•".repeat(Math.min(src.value.length, 12)) : src.value;
        if (src.tagName === "TEXTAREA") dst.textContent = v; else dst.setAttribute("value", v);
      }
      if (src === document.activeElement) dst.setAttribute("data-mirror-focus", "");
    });
    doc.querySelectorAll("script, noscript").forEach((n) => n.remove());
    doc.querySelectorAll("iframe").forEach((f) => {
      const ph = document.createElement("div");
      ph.className = "mirror-placeholder";
      ph.textContent = `[${f.title || "terminal"}: watch it from their terminals]`;
      ph.setAttribute("style", `width:${f.offsetWidth || 300}px;height:${f.offsetHeight || 200}px`);
      f.replaceWith(ph);
    });
    doc.querySelectorAll("#mirror-notice").forEach((n) => n.remove());
    return "<!doctype html>" + doc.outerHTML;
  }

  function view() {
    return { path: location.pathname, title: document.title, vw: innerWidth, vh: innerHeight,
      scroll: [scrollX, scrollY], pointer };
  }

  async function send(withHtml) {
    if (document.hidden) return;     // a tab in the background: the visible one reports (and this one when it is shown again)
    const body = view();
    if (withHtml) { body.html = snapshot(); dirty = false; lastHtml = Date.now(); }
    try {
      const r = await fetch("/api/watch/page", { method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body) });
      const x = await r.json();
      const was = watched;
      watched = !!x.watched;
      showNotice();
      if (watched && !was) { dirty = true; schedule(0); }           // just started: send the page now
    } catch { /* offline: try again on the next beat */ }
  }

  function schedule(ms) {
    if (!watched) return;
    if (timer) return;
    timer = setTimeout(() => { timer = null; send(dirty && Date.now() - lastHtml > 400); }, ms);
  }

  function showNotice() {
    if (watched && !notice) {
      notice = document.createElement("div");
      notice.id = "mirror-notice";
      notice.className = "mirror-notice";
      notice.textContent = "An admin is viewing your screen";
      document.body.append(notice);
    } else if (!watched && notice) { notice.remove(); notice = null; }
  }

  new MutationObserver((list) => {
    if (list.every((m) => notice && (m.target === notice || notice.contains(m.target)))) return;
    dirty = true; schedule(500);
  }).observe(document.documentElement, { subtree: true, childList: true, characterData: true, attributes: true });
  addEventListener("input", () => { dirty = true; schedule(300); }, true);
  addEventListener("change", () => { dirty = true; schedule(300); }, true);
  addEventListener("scroll", () => schedule(200), true);
  addEventListener("resize", () => { dirty = true; schedule(300); });
  document.addEventListener("visibilitychange", () => { if (!document.hidden) { dirty = true; schedule(0); } });
  addEventListener("pointermove", (e) => { pointer = [e.clientX, e.clientY]; schedule(150); }, { passive: true });
  addEventListener("pointerdown", (e) => { pointer = [e.clientX, e.clientY]; dirty = true; schedule(100); }, { passive: true });

  // the heartbeat: how the page learns it's being watched (and stops sending when not)
  send(false);
  setInterval(() => send(watched && (dirty || Date.now() - lastHtml > 10000)), 3000);
})();
