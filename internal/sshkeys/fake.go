package sshkeys

// FakeSshd answers sshd -t and sshd -T -C user=<x> as a real sshd would for the files given:
// the base file's AllowUsers (admin, root) and, when the people file is there, its lines.
// Tests (this package's and the helper's) use it in place of the machine's sshd.
type FakeSshd struct {
	Conf, Base string
	// Refuse is what sshd -t says ("" = it accepts).
	Refuse string
	// BaseAllow is the base file's AllowUsers.
	BaseAllow []string
	// Override is settings a person gets from elsewhere (another drop-in).
	Override map[string][]string
	// Shrink, when set, changes what Effective answers (a file that drops someone).
	Shrink  func(eff map[string][]string)
	Reloads int
	// Tested is the people file's text at each sshd -t ("<none>" when there was none).
	Tested []string
}

// NewFakeSshd is a stand-in sshd whose base file lets in admin and root.
func NewFakeSshd(conf, base, admin string) *FakeSshd {
	return &FakeSshd{Conf: conf, Base: base, BaseAllow: []string{admin, "root"}}
}

func (f *FakeSshd) Test() (string, error) {
	text := "<none>"
	if b, err := readFile(f.Conf); err == nil {
		text = b
	}
	f.Tested = append(f.Tested, text)
	return f.Refuse, nil
}

func (f *FakeSshd) Effective(user string) (map[string][]string, error) {
	allow := append([]string{}, f.BaseAllow...)
	eff := map[string][]string{
		"authorizedkeysfile": {".ssh/authorized_keys .ssh/authorized_keys2"}, "passwordauthentication": {"no"},
		"kbdinteractiveauthentication": {"no"}, "authorizedkeyscommand": {"none"},
		"authorizedprincipalsfile": {"none"}, "hostbasedauthentication": {"no"}, "pubkeyauthentication": {"yes"},
		"authenticationmethods": {"any"}, "trustedusercakeys": {"none"}, "allowtcpforwarding": {"yes"},
		"allowstreamlocalforwarding": {"yes"}, "permittunnel": {"no"}}
	people, err := Current(f.Conf)
	if err != nil {
		return nil, err
	}
	allow = append(allow, people...)
	if contains(people, user) {
		for _, p := range PersonSettings {
			eff[p.Key] = []string{p.Want(f.Base)}
		}
		for k, v := range f.Override {
			eff[k] = v
		}
	}
	eff["allowusers"] = allow
	if f.Shrink != nil {
		f.Shrink(eff)
	}
	return eff, nil
}

func (f *FakeSshd) Reload() error {
	f.Reloads++
	return nil
}
