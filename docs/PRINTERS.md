# Printers and scanners

A Tiny Guy can print to and scan from the printers on its local network, and share
them with everyone on its tailnet. Printers and scanners that support AirPrint / IPP
Everywhere or eSCL (most models from about the last ten years) work without drivers. Older
laser printers that take PCL work with a driver that comes with CUPS. The packages (CUPS,
Avahi, SANE with sane-airscan) come with `dev upgrade`.

## The Printers page

The ☰ menu at the top left of every page → **Printers** (`/printers`; admins and members).

| | Who |
|---|---|
| **Print queues**: state, default, the address to print to | everyone |
| **Jobs**: what's printing and recently printed; Cancel | everyone sees them; you cancel your own, admins any |
| **Find printers**: what's on the network, and **Add** | admins add; anyone can look |
| **Test page**, **Make default**, **Remove** | admins |
| **Turn on AirPrint**: phones and computers on the local network can print to it | admins; everyone sees where it is on |
| **Scan**: scanner, color or gray, resolution, PDF / JPEG / PNG | everyone; the file downloads to your device |
| **Recent scans**: time, format, size, **Download**, **Delete** | your own; admins see everyone's, with who scanned each |

The machine keeps the last 5 scans of each person, for the person who scanned (an admin
viewing the dashboard as someone scans as themselves). Only that person and admins can see,
download and delete them. Revoking a person deletes their kept scans.

**Add** sets up a driverless queue (`lpadmin -m everywhere`), shared on the tailnet. When CUPS
can't, and the printer announces that it takes PCL and none of the driverless formats, Add uses
CUPS's *Generic PCL Laser Printer* driver, which prints in black and white, and sends to the
printer's raw port (usually 9100). If neither works, Add says why and leaves no queue behind.

The firewall accepts connections only from the tailnet, so the queue is reachable only there,
unless an admin turns on AirPrint for it.

## AirPrint on the local network

An admin can turn on AirPrint for any print queue, including one whose printer has no AirPrint
of its own. The printer then appears in the print dialog of iPhones, iPads and Macs on the
machine's local network. It is off until an admin turns it on.

The name it appears under is *printer @ machine* unless you type another when you turn it on.
**Rename on AirPrint** changes it later. The name is kept while AirPrint is off, and removed
with the queue. A phone or computer that already added the printer may keep the earlier name.

**Anyone on that network can then print to it, without signing in to Tiny Guy or being on
the tailnet.** That includes guests on the same Wi-Fi. The Printers page says so before you
turn it on, and shows it to everyone on each printer it is on for. Documents travel over the
local network without encryption.

- The phone must be on the same network as the machine. Printers aren't announced over
  Tailscale. Many guest networks keep devices apart; the printer doesn't appear there.
- Jobs show who sent them as `airprint-` and the name the device gives.
- A small service, `tinyguy-airprint`, listens on port 8631 and passes print requests to
  CUPS, only for the printers AirPrint is on for. While it is on for at least one printer,
  the firewall accepts that port from private addresses. Turning the last one off stops the
  service and closes the port.
- Removing a queue turns AirPrint off for it.
- If a printer doesn't appear or a job is refused: `journalctl -u tinyguy-airprint`.

## Printing from your devices

- **Laptops on the tailnet**: add a printer at `ipp://<machine>:631/printers/<queue>`, e.g.
  `ipp://tinyguy:631/printers/Office` (macOS: System Settings → Printers → +, IP,
  protocol IPP, queue `printers/<queue>`).
- **iPhone, on the same network as the machine**: turn on AirPrint for the printer (above).
- **iPhone, anywhere else**: iPhones can't discover printers across Tailscale, so a machine can offer a
  **print account** that a Shortcut sends a document to over SSH:
  - a `print` account whose only command is `/usr/local/bin/ssh-print` (`setup/ssh-print`,
    installed by `dev upgrade` when the account exists): it prints one PDF, JPEG, PNG or
    text file (up to 50 MB, 1–20 copies) on the default printer, and logs it;
  - SSH rules: `Match User print` → `ForceCommand /usr/local/bin/ssh-print`, no forwarding, no
    TTY; password login for `print` only from the tailnet (`100.64.0.0/10`,
    `fd7a:115c:a1e0::/48`); `print` in `AllowUsers` if the machine has one;
  - the Shortcut: *Run script over SSH* to the machine as `print`, input = the shared file,
    script = the number of copies.
  The account and its password are created by hand, because the account can log in.

## Command line

```sh
dev printers                 # queues        (also: jobs, discover, scanners)
sudo dev printers add Office ipp://192.0.2.20/ipp/print --default
dev printers test Office     # one test page (root)
dev printers remove Office
sudo dev printers airprint Office on "Den printer"   # turn AirPrint on, or rename it; the name is optional
sudo dev printers airprint Office off
dev printers airprint        # the queues AirPrint is on for
dev printers scan 'airscan:e0:Office' --format pdf > scan.pdf
```

The code: `internal/printers`; the page's `dashboard/static/printers.html` and `printers.js`.
