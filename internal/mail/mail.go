package mail

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"mime"
	"mime/quotedprintable"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// The files this package reads and writes (variables, so tests can point them elsewhere).
var (
	// MailEnv holds the sending key, MAIL_FROM, MAIL_NAME and ALERTS_TO (root, 600).
	MailEnv  = "/etc/tinyguy/mail.env"
	MSMTPRC  = "/etc/msmtprc"
	Aliases  = "/etc/aliases"
	AptConf  = "/etc/apt/apt.conf.d/52tinyguy-mail"
	UnitDir  = "/etc/systemd/system"
	StampDir = "/run/tinyguy-alert"
)

const (
	AlertUnit = "tinyguy-alert@.service"
	DailyUnit = "tinyguy-mail-daily"
	Sendmail  = "/usr/sbin/sendmail"
	API       = "https://api.resend.com"
	UA        = "tinyguy/1"
	// Mark heads every file this package writes.
	Mark = "# Written by Tiny Guy (internal/mail): edit that, not this file.\n"

	DropinName   = "50-tinyguy-alert.conf"
	AlertEvery   = 3600 * time.Second // between alerts for the same unit
	CertWarnDays = 14
	DiskWarnPct  = 90
)

// Watched are the services whose failure emails the admins. Templates cover every
// instance.
var Watched = []string{
	"ifup@.service", // Wi-Fi / Ethernet
	"tailscaled.service", "ssh.service", "docker.service", "smartmontools.service",
	"tinyguy-dashboard.service", "tinyguy-term.service", "tinyguy-term@.service",
	"tinyguy-provision.service",
}

// Error is MailError: a message that couldn't be sent, or Resend refused a call; its
// text is for the person.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// TypeName is the Python's exception class name.
func (e *Error) TypeName() string { return "MailError" }

func mailErr(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// IsError reports whether err is an *Error.
func IsError(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

// Command runs a program (tests: a fake): its exit status and output. err: it couldn't be
// started, or ran past timeout (0: no limit).
var Command = func(timeout time.Duration, stdin []byte, name string, args ...string) (int, []byte, []byte, error) {
	cmd := exec.Command(name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		return -1, nil, nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var timer <-chan time.Time
	if timeout > 0 {
		timer = time.After(timeout)
	}
	select {
	case <-done:
	case <-timer:
		cmd.Process.Kill()
		<-done
		return -1, out.Bytes(), errb.Bytes(), fmt.Errorf("Command '%s' timed out after %v seconds", name, timeout.Seconds())
	}
	return cmd.ProcessState.ExitCode(), out.Bytes(), errb.Bytes(), nil
}

// ---------------------------------------------------------------- settings

// ReadEnv is mail.env's settings (path "" = MailEnv); {} when it can't be read.
func ReadEnv(path string) map[string]string {
	if path == "" {
		path = MailEnv
	}
	out := map[string]string{}
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range pystr.SplitLines(string(b), false) {
		if strings.Contains(line, "=") && !strings.HasPrefix(pystr.LStrip(line), "#") {
			k, v, _ := strings.Cut(line, "=")
			out[pystr.Strip(k)] = strings.Trim(pystr.Strip(v), `"`)
		}
	}
	return out
}

// Configured: RESEND_API_KEY, MAIL_FROM and ALERTS_TO are all set. env nil reads mail.env.
func Configured(env map[string]string) bool {
	if env == nil {
		env = ReadEnv("")
	}
	return env["RESEND_API_KEY"] != "" && env["MAIL_FROM"] != "" && env["ALERTS_TO"] != ""
}

// WriteEnv writes mail.env (path "" = MailEnv), mode 600, in one step.
func WriteEnv(env map[string]string, path string) error {
	if path == "" {
		path = MailEnv
	}
	var b strings.Builder
	b.WriteString(Mark)
	for _, k := range []string{"RESEND_API_KEY", "MAIL_FROM", "MAIL_NAME", "ALERTS_TO"} {
		if env[k] != "" {
			b.WriteString(k + "=" + env[k] + "\n")
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := strings.TrimSuffix(path, filepath.Ext(path)) + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(b.String())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Recipients are ALERTS_TO's addresses.
func Recipients(env map[string]string) []string {
	out := []string{}
	for _, a := range strings.Split(env["ALERTS_TO"], ",") {
		if a = pystr.Strip(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// ---------------------------------------------------------------- sending

// Message is an email: its headers in order, and its body (with its transfer encoding
// applied).
type Message struct {
	Headers [][2]string
	Body    string
}

// Get is a header's value ("" when it has none).
func (m *Message) Get(name string) string {
	for _, h := range m.Headers {
		if strings.EqualFold(h[0], name) {
			return h[1]
		}
	}
	return ""
}

// Bytes is the message as sendmail takes it.
func (m *Message) Bytes() []byte {
	var b strings.Builder
	for _, h := range m.Headers {
		b.WriteString(h[0] + ": " + h[1] + "\n")
	}
	b.WriteString("\n" + m.Body)
	return []byte(b.String())
}

// formatAddr is email.utils.formataddr: the name quoted when it has special characters,
// encoded (RFC 2047) when it isn't ASCII.
func formatAddr(name, addr string) string {
	if name == "" {
		return addr
	}
	if !isASCII(name) {
		return mime.BEncoding.Encode("utf-8", name) + " <" + addr + ">"
	}
	if strings.ContainsAny(name, `[]\()<>@,:;".`) {
		name = `"` + strings.ReplaceAll(strings.ReplaceAll(name, `\`, `\\`), `"`, `\"`) + `"`
	}
	return name + " <" + addr + ">"
}

func msgID(domain string) string {
	n, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	var pid [4]byte
	binary.BigEndian.PutUint32(pid[:], uint32(os.Getpid()))
	return fmt.Sprintf("<%d.%d.%d@%s>", time.Now().UnixNano()/1e7, binary.BigEndian.Uint32(pid[:]), n, domain)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// Build is the message: From MAIL_NAME <MAIL_FROM>, marked auto-generated, plain text.
func Build(env map[string]string, to []string, subject, body string) *Message {
	name, ok := env["MAIL_NAME"]
	if !ok {
		name = "tinyguy"
	}
	_, domain, _ := strings.Cut(env["MAIL_FROM"], "@")
	m := &Message{Headers: [][2]string{
		{"From", formatAddr(name, env["MAIL_FROM"])},
		{"To", strings.Join(to, ", ")},
		{"Subject", mime.QEncoding.Encode("utf-8", subject)},
		{"Date", time.Now().Format(time.RFC1123Z)},
		{"Message-ID", msgID(domain)},
		{"Auto-Submitted", "auto-generated"},
	}}
	// set_content: lines joined with "\n", ending with one; 7bit when it is ASCII with
	// short lines, 8bit when only its characters aren't, quoted-printable otherwise.
	text := strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	short := true
	for _, l := range strings.Split(text, "\n") {
		if utf8.RuneCountInString(l) > 78 {
			short = false
		}
	}
	cte := "7bit"
	switch {
	case !short:
		cte = "quoted-printable"
		var qb bytes.Buffer
		w := quotedprintable.NewWriter(&qb)
		w.Write([]byte(text))
		w.Close()
		text = qb.String()
	case !isASCII(text):
		cte = "8bit"
	}
	m.Headers = append(m.Headers, [2]string{"Content-Type", `text/plain; charset="utf-8"`},
		[2]string{"Content-Transfer-Encoding", cte}, [2]string{"MIME-Version", "1.0"})
	m.Body = text
	return m
}

// Send hands one message to msmtp (/usr/sbin/sendmail). Root only. env nil reads
// mail.env. A failure is an *Error. (A variable: tests replace it.)
var Send = func(to []string, subject, body string, env map[string]string) error {
	if env == nil {
		env = ReadEnv("")
	}
	if !Configured(env) {
		return mailErr("mail isn't set up on this machine (dev mail setup)")
	}
	if len(to) == 0 {
		return mailErr("no recipient")
	}
	msg := Build(env, to, subject, body)
	args := append([]string{"-i", "-f", env["MAIL_FROM"], "--"}, to...)
	code, stdout, stderr, err := Command(60*time.Second, msg.Bytes(), Sendmail, args...)
	if err != nil {
		return err
	}
	if code != 0 {
		out := stderr
		if len(out) == 0 {
			out = stdout
		}
		why := pystr.Tail(pystr.Strip(strings.ToValidUTF8(string(out), "�")), 300)
		if why == "" {
			why = fmt.Sprintf("sendmail exit %d", code)
		}
		return &Error{why}
	}
	return nil
}

// FQDN is the machine's fully qualified name (socket.getfqdn; tests: a fake).
var FQDN = func() string {
	h, err := os.Hostname()
	if err != nil {
		return "localhost"
	}
	return fqdnOf(h)
}

// Hostname is socket.gethostname.
var Hostname = func() string {
	h, _ := os.Hostname()
	return h
}
