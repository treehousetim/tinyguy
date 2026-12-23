// Settings → Personal (needs accounts.js: $, el, api, busy, say): the name and email for your
// commits, and whether Claude is logged in, from /api/welcome/status (the welcome wizard's
// checks); the settings for a new GitHub token. The GitHub and Doppler tokens are github.js and
// doppler.js; the menu is settings.js.
"use strict";
(() => {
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
