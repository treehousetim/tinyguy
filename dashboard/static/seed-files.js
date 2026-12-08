// Settings → Machine → Seed files, for admins: the files each repository's .tinyguy.toml lists
// under [seed_files], kept on this machine for every copy of the repository ($SEED_DIR). The
// list is the helper's seed_list; an upload streams the file to /api/admin/seed/upload (the
// dashboard passes it on to the helper as it arrives); Remove is the helper's seed_remove.
"use strict";
(() => {
  const box = $("#seed-files");
  if (!box) return;
  const msg = $("#m-seed");
  let max = 5 * 1024 ** 3;
  let uploading = null;        // {xhr, repo, name}: one upload at a time

  const size = (n) => {
    const u = ["bytes", "KB", "MB", "GB"];
    let i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return `${i ? String(+n.toFixed(n < 10 ? 1 : 0)) : n} ${u[i]}`;
  };
  const when = (t) => new Date(t * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
  function say(text, ok) {
    msg.hidden = !text;
    msg.textContent = text || "";
    msg.className = `msg ${ok ? "ok" : "bad"}`;
  }

  // A button that asks again in place: the first click arms it, the second does it.
  function armed(label, armedLabel, run) {
    const b = el("button", { type: "button", text: label });
    let timer = null;
    b.addEventListener("click", () => {
      if (b.classList.contains("danger")) { clearTimeout(timer); run(b); return; }
      b.classList.add("danger");
      b.textContent = armedLabel;
      timer = setTimeout(() => { b.classList.remove("danger"); b.textContent = label; }, 5000);
    });
    return b;
  }

  function upload(repo, f, file) {
    if (uploading) { say("Another seed file is uploading. Wait for it to finish."); return; }
    if (file.size === 0) { say(`${file.name} is empty.`); return; }
    if (file.size > max) { say(`${file.name} is ${size(file.size)}; a seed file can be up to ${size(max)}.`); return; }
    say("");
    const xhr = new XMLHttpRequest();
    uploading = { xhr, repo, name: f.name };
    const params = new URLSearchParams({ repo, name: f.name });
    xhr.open("POST", `/api/admin/seed/upload?${params}`);
    xhr.setRequestHeader("Content-Type", "application/octet-stream");
    xhr.responseType = "json";
    xhr.upload.addEventListener("progress", (e) => {
      const bar = $(`progress[data-key="${CSS.escape(`${repo}/${f.name}`)}"]`);
      const pct = $(`span[data-key="${CSS.escape(`${repo}/${f.name}`)}"]`);
      if (bar && e.lengthComputable) bar.value = e.loaded / e.total;
      if (pct && e.lengthComputable) pct.textContent = `${size(e.loaded)} of ${size(e.total)}`;
    });
    const done = (text, ok) => { uploading = null; say(text, ok); load(); };
    xhr.addEventListener("load", () => {
      const r = xhr.response || {};
      if (r.ok) done(`Saved ${f.name} for ${repo} (${size(file.size)}).`, true);
      else done(r.error || `The upload failed (the server answered ${xhr.status}).`);
    });
    xhr.addEventListener("error", () => done("The upload stopped: the connection closed."));
    xhr.addEventListener("abort", () => done(`Canceled the upload of ${f.name}. The file on this machine is as it was.`));
    xhr.send(file);
    render(last);
  }

  function fileRow(repo, f) {
    const key = `${repo}/${f.name}`;
    const busy = uploading && uploading.repo === repo && uploading.name === f.name;
    const name = el("td", {}, el("code", { text: f.name }),
      f.description ? el("div", { class: "muted", text: f.description }) : null);
    let state;
    if (busy) {
      state = el("td", { "data-label": "On this machine" }, el("progress", { "data-key": key, max: "1", value: "0" }), " ",
        el("span", { class: "muted", "data-key": key, text: "Starting…" }));
    } else if (f.present) {
      state = el("td", { "data-label": "On this machine", text: `${size(f.size)}, ${when(f.mtime)}` });
    } else {
      state = el("td", { class: "bad", "data-label": "On this machine", text: "missing" });
    }
    const actions = el("td", { class: "seed-actions" });
    if (busy) {
      actions.append(el("button", { type: "button", text: "Cancel", onclick: () => uploading.xhr.abort() }));
    } else {
      if (f.declared) {
        const input = el("input", { type: "file", hidden: true });
        input.addEventListener("change", () => { if (input.files[0]) upload(repo, f, input.files[0]); });
        actions.append(input, el("button", { type: "button", text: f.present ? "Replace…" : "Upload…",
          disabled: Boolean(uploading), onclick: () => input.click() }));
      }
      if (f.present) {
        actions.append(armed("Remove", `Remove ${f.name}?`, async (b) => {
          b.disabled = true;
          const r = await api("/api/admin/seed/remove", { repo, name: f.name });
          if (!r.ok) say(r.error); else say(`Removed ${f.name} for ${repo}.`, true);
          load();
        }));
      }
    }
    return el("tr", {}, name, state, actions);
  }

  let last = null;
  function render(r) {
    last = r;
    if (!r.repos.length) {
      box.replaceChildren(el("p", { class: "muted", text: "No repository on this server's list has [seed_files] in its "
        + ".tinyguy.toml (in anyone's copy of it)." }));
      return;
    }
    box.replaceChildren(...r.repos.flatMap((x) => {
      const head = el("h4", { text: x.repo });
      const note = x.files.some((f) => !f.declared)
        ? el("p", { class: "muted", text: "Files without a description aren't in the repository's [seed_files] any more." }) : null;
      const t = el("table", { class: "users seed-table" },
        el("thead", {}, el("tr", {}, el("th", { text: "File" }), el("th", { text: "On this machine" }), el("th"))),
        el("tbody", {}, ...x.files.map((f) => fileRow(x.repo, f))));
      return [head, t, note].filter(Boolean);
    }));
  }

  async function load() {
    const r = await api("/api/admin/seed");
    if (!r.ok) { box.replaceChildren(el("p", { class: "msg bad", text: r.error || "Couldn't read the seed files." })); return; }
    max = r.max || max;
    $("#seed-max").textContent = size(max);
    render(r);
  }
  window.addEventListener("beforeunload", (e) => { if (uploading) e.preventDefault(); });
  load();
})();
