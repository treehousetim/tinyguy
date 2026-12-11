package mail

import (
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/treehousetim/tinyguy/internal/config"
)

// ---------------------------------------------------------------- system side

func msmtprc(env map[string]string) string {
	return Mark + fmt.Sprintf(`# Every program's mail (sendmail, mail, smartd, unattended-upgrades, the alerts)
# goes out through Resend. The key is read from %s at send time.
defaults
auth on
tls on
tls_trust_file /etc/ssl/certs/ca-certificates.crt
syslog LOG_MAIL
aliases %s

account resend
host smtp.resend.com
port 465
tls_starttls off
user resend
passwordeval sed -n 's/^RESEND_API_KEY=//p' %s
from %s
set_from_header on

account default : resend
`, MailEnv, Aliases, MailEnv, env["MAIL_FROM"])
}

func aliases(env map[string]string) string {
	to := strings.Join(Recipients(env), ", ")
	return Mark + "# Mail for local accounts (root, cron, smartd) goes to the machine's admins.\nroot: " + to +
		"\ndefault: " + to + "\n"
}

func aptConf(env map[string]string) string {
	return strings.ReplaceAll(Mark, "# ", "// ") + `Unattended-Upgrade::Mail "root";
Unattended-Upgrade::MailReport "only-on-error";
Unattended-Upgrade::Sender "` + env["MAIL_FROM"] + `";
`
}

// tinyguyBin is the installed binary the units run.
func tinyguyBin() string { return filepath.Join(config.RepoRoot, "bin", "tinyguy") }

func alertUnit() string {
	return Mark + `[Unit]
Description=tinyguy: email the admins that %i failed
# OnFailure= of the watched services points here (see ` + DropinName + ` drop-ins).

[Service]
Type=oneshot
ExecStart=` + tinyguyBin() + ` mail alert %i
`
}

func dailyUnits() [][2]string {
	return [][2]string{
		{DailyUnit + ".service", Mark + `[Unit]
Description=tinyguy: daily check (certificate expiry, disk space); emails the admins

[Service]
Type=oneshot
ExecStart=` + tinyguyBin() + ` mail daily
`},
		{DailyUnit + ".timer", Mark + `[Unit]
Description=tinyguy: daily check

[Timer]
OnCalendar=*-*-* 08:00
RandomizedDelaySec=15m
Persistent=true

[Install]
WantedBy=timers.target
`},
	}
}

// Dropin is each watched service's drop-in.
const Dropin = Mark + "[Unit]\nOnFailure=tinyguy-alert@%n.service\n"

// SystemFile is one file of the system side: its path, text and mode.
type SystemFile struct {
	Path string
	Text string
	Mode os.FileMode
}

// SystemFiles is the system side for mail.env's settings: msmtp's config, /etc/aliases,
// unattended-upgrades' mail settings, the alert and daily units and the drop-ins.
func SystemFiles(env map[string]string) []SystemFile {
	files := []SystemFile{
		{MSMTPRC, msmtprc(env), 0o600},
		{Aliases, aliases(env), 0o644},
		{AptConf, aptConf(env), 0o644},
		{filepath.Join(UnitDir, AlertUnit), alertUnit(), 0o644},
	}
	for _, u := range dailyUnits() {
		files = append(files, SystemFile{filepath.Join(UnitDir, u[0]), u[1], 0o644})
	}
	for _, unit := range Watched {
		files = append(files, SystemFile{filepath.Join(UnitDir, unit+".d", DropinName), Dropin, 0o644})
	}
	return files
}

// Stale are the system files that are missing or differ from their text.
func Stale(env map[string]string) []string {
	out := []string{}
	for _, f := range SystemFiles(env) {
		b, err := os.ReadFile(f.Path)
		if err != nil || string(b) != f.Text {
			out = append(out, f.Path)
		}
	}
	return out
}

func systemctl(args ...string) int {
	code, _, _, err := Command(0, nil, "systemctl", args...)
	if err != nil {
		return -1
	}
	return code
}

// ApplySystem brings the system side in line with mail.env. It returns true if it
// changed something.
func ApplySystem(check bool, out func(string)) bool {
	env := ReadEnv("")
	if !Configured(env) {
		out("  • mail not set up (dev mail setup): no alerts are emailed")
		return false
	}
	changed, unitsChanged := false, false
	for _, f := range SystemFiles(env) {
		same := false
		if b, err := os.ReadFile(f.Path); err == nil {
			if fi, err := os.Stat(f.Path); err == nil {
				same = string(b) == f.Text && fi.Mode().Perm() == f.Mode
			}
		}
		if same {
			continue
		}
		if check {
			out("  • would write " + f.Path)
			continue
		}
		if err := writeFile(f); err != nil {
			out(fmt.Sprintf("  ✗ couldn't write %s: %s", f.Path, err))
			continue
		}
		out("  ✓ wrote " + f.Path)
		changed = true
		if strings.HasPrefix(f.Path, UnitDir) {
			unitsChanged = true
		}
	}
	if unitsChanged {
		systemctl("daemon-reload")
	}
	if !check {
		if systemctl("is-enabled", "-q", DailyUnit+".timer") != 0 {
			systemctl("enable", "--now", "-q", DailyUnit+".timer")
			out("  ✓ enabled " + DailyUnit + ".timer")
			changed = true
		}
	}
	if !changed && !check {
		out(fmt.Sprintf("  ✓ mail: %s → %s (msmtp, aliases, alerts on %d services)", env["MAIL_FROM"], env["ALERTS_TO"], len(Watched)))
	}
	return changed
}

func writeFile(f SystemFile) error {
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(f.Path), filepath.Base(f.Path)+".tinyguy-tmp")
	if err := os.WriteFile(tmp, []byte(f.Text), f.Mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, f.Mode); err != nil {
		return err
	}
	return os.Rename(tmp, f.Path)
}

// ---------------------------------------------------------------- alerts

// Alert emails the admins that unit failed, at most once an hour per unit.
func Alert(unit string, now time.Time) error {
	if err := os.MkdirAll(StampDir, 0o755); err != nil {
		return err
	}
	stamp := filepath.Join(StampDir, strings.ReplaceAll(unit, "/", "_"))
	if fi, err := os.Stat(stamp); err == nil && now.Sub(fi.ModTime()) < AlertEvery {
		return nil // already told them about this one within the hour
	}
	if f, err := os.OpenFile(stamp, os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		f.Close()
	}
	t := time.Now()
	os.Chtimes(stamp, t, t)
	host := FQDN()
	_, status, _, _ := Command(0, nil, "systemctl", "status", "--no-pager", "-l", "-n", "0", unit)
	_, log, _, _ := Command(0, nil, "journalctl", "-u", unit, "-n", "40", "--no-pager", "-o", "short-iso")
	body := fmt.Sprintf("%s failed on %s at %s.\n"+
		"systemd restarts it if its unit says so; this is a heads-up, sent at most once an hour per service.\n\n"+
		"%s\nLast log lines:\n%s", unit, host, now.Local().Format("2006-01-02 15:04:05 MST"), status, log)
	env := ReadEnv("")
	return Send(Recipients(env), fmt.Sprintf("[%s] %s failed", host, unit), body, env)
}

// CertDaysLeft is how many days the certificate host serves (on port) has left.
var CertDaysLeft = func(host string, port int) (float64, error) {
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", net.JoinHostPort(host, fmt.Sprint(port)),
		&tls.Config{ServerName: host})
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return 0, fmt.Errorf("no certificate")
	}
	return time.Until(certs[0].NotAfter).Hours() / 24, nil
}

// isMount is os.path.ismount.
func isMount(path string) bool {
	var st, parent syscall.Stat_t
	if syscall.Lstat(path, &st) != nil || st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
		return false
	}
	if syscall.Lstat(filepath.Join(path, ".."), &parent) != nil {
		return false
	}
	return st.Dev != parent.Dev || st.Ino == parent.Ino
}

// DiskUsage is shutil.disk_usage: total, used and free bytes (tests: a fake).
var DiskUsage = func(path string) (total, used, free uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, 0, err
	}
	// The fragment size is the block size on the file systems a machine uses (ext4); macOS
	// has only the block size.
	bs := uint64(st.Bsize)
	return st.Blocks * bs, (st.Blocks - st.Bfree) * bs, st.Bavail * bs, nil
}

// DailyProblems are the daily check's findings: the dashboard's certificate expiring
// soon, a full disk, failed services.
func DailyProblems(c *config.Config) []string {
	problems := []string{}
	fqdn := c.DashboardFQDN()
	if days, err := CertDaysLeft(fqdn, 443); err != nil {
		problems = append(problems, fmt.Sprintf("Couldn't check the certificate for %s: %s", fqdn, err))
	} else if days < CertWarnDays {
		problems = append(problems, fmt.Sprintf("The HTTPS certificate for %s expires in %.0f days. "+
			"Caddy renews at 30 days left, so renewal is failing: "+
			"sudo docker compose -f %s/edge/compose.yml logs caddy | grep -i error", fqdn, days, config.RepoRoot))
	}
	for _, mount := range []string{"/", "/home", "/var/lib/docker"} {
		if mount != "/" && !isMount(mount) {
			continue
		}
		total, used, free, err := DiskUsage(mount)
		if err != nil || total == 0 {
			continue
		}
		pct := 100 * float64(used) / float64(total)
		if pct >= DiskWarnPct {
			problems = append(problems, fmt.Sprintf("%s is %.0f%% full (%.1f GB free). "+
				"Try: docker system prune, and du -xh --max-depth=2 / | sort -h | tail", mount, pct, float64(free)/(1<<30)))
		}
	}
	_, out, _, _ := Command(0, nil, "systemctl", "list-units", "--failed", "--plain", "--no-legend", "--no-pager")
	if failed := strings.TrimSpace(string(out)); failed != "" {
		var lines []string
		for _, l := range strings.Split(failed, "\n") {
			if f := strings.Fields(l); len(f) > 0 {
				lines = append(lines, "  "+f[0])
			}
		}
		problems = append(problems, "Failed services:\n"+strings.Join(lines, "\n"))
	}
	return problems
}
