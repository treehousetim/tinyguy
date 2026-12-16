// The dashboard's alarm for a home drive that was set up and isn't there (internal/usbdrive
// Check, in /api/system as home_drive): a large banner above everything, for everyone, until
// the drive is back and the machine has restarted. Asked at load and every minute.
"use strict";
(() => {
  const box = document.getElementById("home-alarm");
  if (!box) return;
  const list = (xs) => xs.length > 1 ? `${xs.slice(0, -1).join(", ")} and ${xs[xs.length - 1]}` : xs.join("");
  let shown = "", timer = null;
  async function check() {
    clearTimeout(timer);
    if (!document.hidden) {
      const d = await fetch("/api/system", { cache: "no-store" }).then((r) => r.ok ? r.json() : null).catch(() => null);
      const hd = d && d.home_drive;
      if (hd) {
        const missing = hd.missing || [], bad = hd.drive && (!hd.mounted || missing.length > 0);
        const key = JSON.stringify([bad, hd.mounted, missing]);
        if (key !== shown) {
          shown = key;
          box.replaceChildren();
          if (bad) {
            const h = document.createElement("h2"), p = document.createElement("p"), fix = document.createElement("p");
            h.textContent = hd.mounted ? "Home folders aren't on the home drive" : "The home drive is missing";
            p.textContent = missing.length
              ? `${list(missing)} ${missing.length > 1 ? "have their home folders" : "has their home folder"} on a USB drive that this machine ${hd.mounted ? "hasn't put in place" : "can't find"}. Until it is back, ${missing.length > 1 ? "they see" : "that account sees"} an old copy from before the move, or an empty folder. Work saved there doesn't reach the drive and is hidden when the drive is back.`
              : "This machine has a home drive set up, and can't find it.";
            fix.textContent = hd.mounted ? "Restart the machine with the drive plugged in." : "Plug the drive in, then restart the machine.";
            box.append(h, p, fix);
            if (typeof me !== "undefined" && me && me.role === "admin") {
              const a = document.createElement("a");
              a.href = "/settings?tab=machine#usb";
              a.textContent = "USB drives in Settings";
              const q = document.createElement("p");
              q.append(a);
              box.append(q);
            }
          }
          box.hidden = !bad;
        }
      }
    }
    timer = setTimeout(check, 60000);
  }
  document.addEventListener("visibilitychange", () => { if (!document.hidden) check(); });
  check();
})();
