// A small stand-in for a browser's document, enough for a page's script to run in node.
"use strict";
class Node_ {
  constructor(tag) { this.tag = tag; this.attrs = {}; this.kids = []; this.parentNode = null; this.on = {}; this.style = {}; this.value = ""; this.disabled = false; this.checked = false; this.scrollTop = 0; this.clientHeight = 500; this.scrollHeight = 500; this.selectedIndex = 0; this.own = ""; }
  get className() { return this.attrs.class || ""; } set className(v) { this.attrs.class = v; }
  get id() { return this.attrs.id || ""; }
  get hidden() { return "hidden" in this.attrs; } set hidden(v) { if (v) this.attrs.hidden = ""; else delete this.attrs.hidden; }
  get classList() {
    const all = () => this.className.split(/\s+/).filter(Boolean), put = (l) => { this.className = l.join(" "); };
    return { add: (c) => put([...new Set([...all(), c])]), remove: (c) => put(all().filter((x) => x !== c)), contains: (c) => all().includes(c),
      toggle: (c, on = !all().includes(c)) => put(on ? [...new Set([...all(), c])] : all().filter((x) => x !== c)) };
  }
  get dataset() { return new Proxy({}, { get: (_, k) => this.attrs["data-" + k], set: (_, k, v) => { this.attrs["data-" + k] = String(v); return true; } }); }
  setAttribute(k, v) { this.attrs[k] = String(v); if (k === "value") this.value = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  removeAttribute(k) { delete this.attrs[k]; }
  get textContent() { return this.own + this.kids.map((k) => typeof k === "string" ? k : k.textContent).join(""); }
  set textContent(v) { this.kids = []; this.own = String(v); }
  get children() { return this.kids.filter((k) => typeof k !== "string"); }
  get childElementCount() { return this.children.length; }
  get isConnected() { let n = this; while (n.parentNode) n = n.parentNode; return n === document.body; }
  append(...kids) { for (const k of kids) { if (typeof k === "object") { k.remove(); k.parentNode = this; this.kids.push(k); } else this.kids.push(String(k)); } }
  replaceChildren(...kids) { for (const k of this.children) k.parentNode = null; this.kids = []; this.own = ""; this.append(...kids); }
  replaceWith(n) { const p = this.parentNode, i = p.kids.indexOf(this); n.parentNode = p; p.kids[i] = n; this.parentNode = null; }
  remove() { if (this.parentNode) { this.parentNode.kids = this.parentNode.kids.filter((k) => k !== this); this.parentNode = null; } }
  contains(n) { for (; n; n = n.parentNode) if (n === this) return true; return false; }
  one(sel) {
    const parts = sel.match(/#[\w-]+|\.[\w-]+|\[[^\]]+\]|^[\w-]+/g) || [];
    return parts.join("") === sel && parts.every((p) => p[0] === "#" ? this.id === p.slice(1) : p[0] === "." ? this.classList.contains(p.slice(1))
      : p[0] === "[" ? (([k, v]) => k in this.attrs && (v === undefined || this.attrs[k] === v.slice(1, -1)))(p.slice(1, -1).split("=")) : this.tag === p);
  }
  matches(sel) {
    return sel.split(",").some((s) => {
      const steps = s.trim().split(/\s+/);
      if (!this.one(steps.pop())) return false;
      let n = this.parentNode;
      while (steps.length) { const want = steps.pop(); while (n && !n.one(want)) n = n.parentNode; if (!n) return false; n = n.parentNode; }
      return true;
    });
  }
  closest(sel) { for (let n = this; n; n = n.parentNode) if (n.matches(sel)) return n; return null; }
  querySelectorAll(sel) { return this.children.flatMap((k) => [...(k.matches(sel) ? [k] : []), ...k.querySelectorAll(sel)]); }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  addEventListener(e, f) { (this.on[e] = this.on[e] || []).push(f); }
  fire(e, more = {}) {
    const ev = { target: this, currentTarget: this, button: 0, preventDefault() {}, stopPropagation() {}, ...more };
    for (let n = this; n; n = n.parentNode) { ev.currentTarget = n; for (const f of n.on[e] || []) f(ev); }
    for (const f of document.on[e] || []) f(ev);
  }
  click() { if (!this.disabled) this.fire("click"); }
  focus() { document.activeElement = this; this.fire("focusin"); }
  blur() {} select() {} scrollIntoView() {}
  getClientRects() { for (let n = this; n; n = n.parentNode) if (n.hidden) return []; return [1]; }
  showModal() { this.setAttribute("open", ""); }
  close(v) { this.returnValue = v || ""; this.removeAttribute("open"); this.fire("close"); }
}
const document = { on: {}, body: new Node_("body"), hidden: false, title: "", activeElement: null,
  createElement: (t) => new Node_(t), createElementNS: (_, t) => new Node_(t), getElementById: (id) => document.body.querySelector("#" + id),
  querySelector: (s) => document.body.querySelector(s), querySelectorAll: (s) => document.body.querySelectorAll(s),
  elementFromPoint: () => document.under, addEventListener(e, f) { (this.on[e] = this.on[e] || []).push(f); } };
const innerWidth = 1400, localStorage = { getItem: () => null, setItem() {} };
const intervals = [], addEventListener = () => {}, setInterval = (f) => intervals.push(f);
class IntersectionObserver { constructor(f) { this.f = f; } observe(n) { setImmediate(() => this.f([{ target: n, isIntersecting: true }])); } unobserve() {} }
const settle = async () => { for (let i = 0; i < 30; i++) await new Promise((r) => setImmediate(r)); };
