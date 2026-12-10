"use strict";
// Settings → Personal → SSH keys: how to make a key on each kind of device, and how to log in
// with it (needs accounts.js: el). sshGuide({account, host}) returns the guide's DOM; account is
// the person's Linux account, host the machine's tailnet name (/api/ssh/keys' login).
// Its styles are style.css's .ssh-guide and .ssh-cmd.

// A command or file in a block that scrolls sideways on its own, with a Copy button.
function sshCode(text, what) {
  const pre = el("pre", {}, el("code", { text }));
  const btn = el("button", { type: "button", class: "icon", text: "Copy", "aria-label": `Copy ${what}` });
  btn.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(text);
      btn.textContent = "Copied";
      setTimeout(() => { btn.textContent = "Copy"; }, 2000);
    } catch {
      // No clipboard (a page that isn't https): select the text, for the keyboard's copy.
      const range = document.createRange();
      range.selectNodeContents(pre);
      const sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
    }
  });
  return el("div", { class: "ssh-cmd" }, pre, btn);
}

function sshGuide({ account, host }) {
  const code = (text) => el("code", { text });
  const b = (text) => el("b", { text });
  const li = (...kids) => el("li", {}, ...kids);
  const device = (name, ...kids) => el("details", {}, el("summary", { text: name }), ...kids);
  const pasteIt = li("Paste it in Add a key, above, and select Add. Paste the ", b(".pub"), " file, the one line that starts with ",
    code("ssh-ed25519"), ". Never paste the file without ", code(".pub"), ": it is your private key, and it stays on this device.");
  const passphrase = li("Type a passphrase, twice. It is recommended: someone who copies the key file off this device "
    + "can't use it without the passphrase.");
  const shortName = String(host).split(".")[0] || host;
  const config = `Host ${shortName}\n  HostName ${host}\n  User ${account}\n  IdentityFile ~/.ssh/id_ed25519\n`;

  return el("div", { class: "ssh-guide" },
    el("h3", { text: "Make a key" }),
    el("p", { class: "muted", text: "Make one key on each device you log in from, and add each one here." }),
    device("Mac or Linux",
      el("ol", { class: "howto" },
        li("Open Terminal and run this. Put your email or this device's name in the quotes: your list shows it, "
          + "so you can tell your keys apart.", sshCode('ssh-keygen -t ed25519 -C "my laptop"', "the ssh-keygen command")),
        li("Press Enter to keep the file it offers, ", code("~/.ssh/id_ed25519"), ". If it asks to overwrite, "
          + "you already have a key there: answer ", code("n"), " and use that one."),
        passphrase,
        li("Copy the public key. On a Mac:", sshCode("pbcopy < ~/.ssh/id_ed25519.pub", "the Mac copy command"),
          "On Linux, show it and copy the line it prints:", sshCode("cat ~/.ssh/id_ed25519.pub", "the Linux command")),
        pasteIt)),
    device("Windows",
      el("ol", { class: "howto" },
        li("Open PowerShell (Windows 10 and 11 include OpenSSH) and run:", sshCode("ssh-keygen -t ed25519", "the ssh-keygen command"),
          "If PowerShell doesn't find ", code("ssh-keygen"), ", add OpenSSH Client in Settings, under Optional features."),
        li("Press Enter to keep the file it offers, ", code("C:\\Users\\<you>\\.ssh\\id_ed25519"), "."),
        passphrase.cloneNode(true),
        li("Copy the public key:", sshCode("Get-Content $env:USERPROFILE\\.ssh\\id_ed25519.pub | Set-Clipboard", "the PowerShell copy command")),
        pasteIt.cloneNode(true))),
    device("iPhone or iPad",
      el("ol", { class: "howto" },
        li("Install an SSH app that makes keys, such as Termius or Blink Shell."),
        li("In the app, make a new key of type ", b("Ed25519"), ", with a passphrase if the app offers one."),
        li("Copy the key's public key (the line that starts with ", code("ssh-ed25519"), ") and paste it in Add a key, above."),
        li("Log in from the same app: a host with ", code(host), " as its address, ", code(account),
          " as the user, and that key."))),
    device("Android",
      el("ol", { class: "howto" },
        li("With Termius: make a new Ed25519 key in the app, copy its public key and paste it in Add a key, above. "
          + "Log in from Termius with ", code(host), " as the address, ", code(account), " as the user, and that key."),
        li("Or with Termux: install OpenSSH, then follow the Linux steps.", sshCode("pkg install openssh", "the Termux command")))),
    el("p", { class: "muted" }, "With a hardware security key (YubiKey and similar), make the key with ",
      code("ssh-keygen -t ed25519-sk"), " instead, and paste ", code("~/.ssh/id_ed25519_sk.pub"),
      ": each login then needs the security key plugged in and touched."),

    el("h3", { text: "Log in" }),
    el("p", {}, "Your device has to be on the tailnet: Tailscale running and signed in, as for this dashboard. Then run:"),
    sshCode(`ssh ${account}@${host}`, "the ssh command"),
    el("p", {}, "The first time, ssh asks whether to trust the machine: ",
      code("The authenticity of host '…' can't be established."), " … ",
      code("Are you sure you want to continue connecting (yes/no/[fingerprint])?"),
      " Answer ", code("yes"), ". ssh saves the machine's key in ", code("~/.ssh/known_hosts"),
      " and doesn't ask again. If it later warns that the remote host identification has changed, don't connect: ask an admin."),
    el("p", {}, "To log in with ", code(`ssh ${shortName}`), ", add this to ", code("~/.ssh/config"),
      " (on Windows, ", code("%USERPROFILE%\\.ssh\\config"), "):"),
    sshCode(config, "the ssh config"),
    el("p", { class: "muted" }, code("Permission denied (publickey)"),
      " means the machine accepted none of the keys your device offered: check that the key is on your list above, "
      + "that an admin has turned SSH on, and that ", code("IdentityFile"), " names the key's file (without ", code(".pub"), ")."));
}
