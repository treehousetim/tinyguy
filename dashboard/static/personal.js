// Settings → Personal (needs accounts.js: $, el, api, busy, say): its sections in tabs; the name and email for your
// commits, and whether Claude is logged in, from /api/welcome/status (the welcome wizard's
// checks); the settings for a new GitHub token. The GitHub and Doppler tokens are github.js and
// doppler.js.
"use strict";
(() => {
  // The sections in groups, one group shown at a time (the WAI-ARIA tabs pattern, the same
  // markup and styles as the System tabs). The address is #<group>, or #<section id> for a
  // section inside a group, which shows its group and scrolls to it; a hash that names
  // neither (#machine) leaves the group as it is. Left / Right / Home / End move between them.
  const groups = [...document.querySelectorAll(".settings-personal > .ptab")];
  if (groups.length) {
    const hashOf = (g) => g.id.replace(/^ptab-/, "");
    const bar = el("div", { class: "sys-tabs ptabs", role: "tablist", "aria-label": "Your settings" });
    const btns = groups.map((g) => {
      const h = hashOf(g);
      const b = el("button", { type: "button", role: "tab", id: `ptabbtn-${h}`, "aria-controls": g.id,
        "aria-selected": "false", tabindex: "-1", text: g.dataset.label });
      g.setAttribute("role", "tabpanel");
      g.setAttribute("aria-labelledby", b.id);
      g.tabIndex = 0;
      g.hidden = true;
      b.addEventListener("click", () => go(h));
      return b;
    });
    bar.append(...btns);
    groups[0].parentNode.insertBefore(bar, groups[0]);
    const select = (g, focus) => {
      groups.forEach((x, i) => {
        const on = x === g;
        x.hidden = !on;
        btns[i].setAttribute("aria-selected", on ? "true" : "false");
        btns[i].tabIndex = on ? 0 : -1;
      });
      const b = btns[groups.indexOf(g)];
      if (focus) b.focus();
      b.scrollIntoView({ block: "nearest", inline: "nearest" });
    };
    const show = (hash, focus) => {
      const g = groups.find((x) => hashOf(x) === hash);
      if (g) { select(g, focus); return; }
      const inside = hash ? document.getElementById(hash) : null;
      const holder = inside && groups.find((x) => x.contains(inside));
      if (holder) { select(holder, false); inside.scrollIntoView({ block: "start" }); }
    };
    const go = (hash) => {
      if (location.hash !== `#${hash}`) history.pushState(null, "", `#${hash}`);
      show(hash, true);
    };
    bar.addEventListener("keydown", (e) => {
      const i = btns.indexOf(document.activeElement);
      if (i < 0) return;
      let j = i;
      if (e.key === "ArrowRight") j = (i + 1) % btns.length;
      else if (e.key === "ArrowLeft") j = (i - 1 + btns.length) % btns.length;
      else if (e.key === "Home") j = 0;
      else if (e.key === "End") j = btns.length - 1;
      else return;
      e.preventDefault();
      go(hashOf(groups[j]));
    });
    select(groups[0], false);
    show(location.hash.slice(1), false);
    window.addEventListener("popstate", () => show(location.hash.slice(1), false));
    window.addEventListener("hashchange", () => show(location.hash.slice(1), false));
  }

  const form = $("#f-git");
  if (!form) return;

  // fill: the form too (not after a Check of Claude, which would undo what you typed)
  async function load(fill) {
    const s = await api("/api/welcome/status");
    if (s.ok === false) { say($("#top-msg"), s.error, "bad"); return; }
    const howto = $("#gh-howto");
    howto.querySelector("ol")?.remove();
    howto.append(ghHowto(s));
    howto.hidden = false;
    // The form starts from what git has now (or, before that, from your GitHub account).
    if (fill) {
      form.elements.name.value = s.git_name || s.github_name || s.github_login || "";
      form.elements.email.value = s.git_email || s.github_noreply || "";
    }
    const claudeOn = "claude" in s.steps;
    $("#claude").hidden = !claudeOn;
    if (claudeOn) {
      say($("#m-claude"), s.steps.claude ? "Claude is logged in." : "Claude isn't logged in.", s.steps.claude ? "ok" : "bad");
    }
  }

  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const btn = form.querySelector("button");
    busy(btn, true, "Saving…");
    const r = await api("/api/welcome/git", { name: form.elements.name.value, email: form.elements.email.value });
    busy(btn, false);
    say($("#m-git"), r.ok ? "Saved." : r.error, r.ok ? "ok" : "bad");
  });

  $("#b-check").addEventListener("click", async (e) => {
    busy(e.target, true, "Checking…");
    await load(false);
    busy(e.target, false);
  });

  load(true);
})();
