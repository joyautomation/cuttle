package guestsetup

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/adapter/claude"
	"github.com/joyautomation/cuttle/internal/guest"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// These tests read the script and never run it: that is for a machine that can
// be thrown away, which is CI's workflow "guest".

func script(t *testing.T, name string) (text, exe string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(dir, name)
	if err := os.WriteFile(exe, []byte("a cuttle"), 0o755); err != nil {
		t.Fatal(err)
	}
	text, err = Script(exe)
	if err != nil {
		t.Fatal(err)
	}
	return text, exe
}

// value is what sh makes of the script's line name=..., on its own.
func value(t *testing.T, text, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^`+name+`=.*$`).FindAllString(text, -1)
	if len(m) != 1 {
		t.Fatalf("%d lines set %s", len(m), name)
	}
	out, err := exec.Command("/bin/sh", "-c", m[0]+"\nprintf %s \"$"+name+"\"").CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v: %s", m[0], err, out)
	}
	return string(out)
}

func TestScriptNamesTheCuttleThatPrintsIt(t *testing.T) {
	for _, name := range []string{"cuttle", "my cuttle", "it's $(echo x) `echo y` \"z\" \\ *", "@CUTTLE_SUM@", "küttel"} {
		text, exe := script(t, name)
		if got := value(t, text, "cuttle_from"); got != exe {
			t.Errorf("sh reads the path as %q, want %q", got, exe)
		}
		if got, want := value(t, text, "cuttle_sum"), fmt.Sprintf("%x", sha256.Sum256([]byte("a cuttle"))); got != want {
			t.Errorf("%s: the sum is %q, want %q", name, got, want)
		}
		if out, err := exec.Command("/bin/sh", "-n", "-c", text).CombinedOutput(); err != nil {
			t.Errorf("%s: sh doesn't take the script: %v: %s", name, err, out)
		}
	}
}

func TestScriptFollowsALink(t *testing.T) {
	_, exe := script(t, "cuttle")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	text, err := Script(link)
	if err != nil || value(t, text, "cuttle_from") != exe {
		t.Errorf("%v, want the file behind the link", err)
	}
}

func TestScriptRefusesAPathOrFile(t *testing.T) {
	dir := t.TempDir()
	for name, make := range map[string]func(string) error{
		"a line\nbreak":     func(p string) error { return os.WriteFile(p, nil, 0o755) },
		"an \x1b[2K escape": func(p string) error { return os.WriteFile(p, nil, 0o755) },
		"not \xff utf-8":    func(p string) error { return os.WriteFile(p, nil, 0o755) },
		"turn \u202e over":  func(p string) error { return os.WriteFile(p, nil, 0o755) },
		"a directory":       func(p string) error { return os.Mkdir(p, 0o755) },
		"nothing":           func(string) error { return nil },
	} {
		p := filepath.Join(dir, name)
		if err := make(p); err != nil {
			t.Fatal(err)
		}
		if s, err := Script(p); err == nil || s != "" {
			t.Errorf("%q: %v", name, err)
		}
	}
	if _, err := Script("guestsetup.go"); err == nil {
		t.Error("a path that isn't full")
	}
}

func TestScriptIsWhole(t *testing.T) {
	text, _ := script(t, "cuttle")
	if m := regexp.MustCompile(`@[A-Z][A-Z0-9_]+@`).FindString(text); m != "" {
		t.Errorf("%s has no value", m)
	}
	if !strings.HasSuffix(text, "\nmain \"$@\"\n") || strings.Count(text, "\nmain \"$@\"\n") != 2 {
		t.Error("main isn't the last line of the script, and of the sandbox's setup in it, and nowhere else")
	}
	// The sandbox's setup arrives as it is: what sh puts in the file.
	const end = "CUTTLE_SANDBOX_SETUP"
	if n := len(regexp.MustCompile(`(?m)^`+end+`$`).FindAllString(text, -1)); n != 1 {
		t.Fatalf("%d lines end the sandbox's setup", n)
	}
	_, rest, _ := strings.Cut(text, "<<'"+end+"'\n")
	body, _, _ := strings.Cut(rest, "\n"+end+"\n")
	if body+"\n" != sandbox.UbuntuSetup {
		t.Error("the sandbox's setup in the script isn't `cuttle sandbox-setup`")
	}
}

// Every refusal comes before the first change.
func TestScriptRefusesBeforeItChanges(t *testing.T) {
	text, _ := script(t, "cuttle")
	i := strings.LastIndex(text, "\nmain() {\n")
	// And those for Hyper-V alone, each in its place.
	at := i
	for _, l := range []string{"  check_programs\n  [ \"$kind\" != hyperv ] || check_hyperv\n", "  check_fresh\n", "\" | put \"$mark\"\n",
		"    block_modules\n", "    name_cuttle\n", "    keep_out\n", "  install_packages\n",
		"  make_account\n  [ \"$kind\" != hyperv ] || install_firewall\n", "  loginctl enable-linger cuttle\n", "  install_programs\n", "  install_runner\n"} {
		n := strings.Index(text[at:], l)
		if n < 0 || strings.Count(text[i:], l) != 1 {
			t.Fatalf("%q isn't in its place in main", l)
		}
		at += n + len(l)
	}
	if strings.Count(text, "enable-linger") != 1 {
		t.Error("the account's programs can start before the firewall is there")
	}
	var steps []string
	for _, l := range strings.Split(text[i:], "\n") {
		if f := strings.Fields(l); len(f) > 0 && regexp.MustCompile(`^(check|root|install|make|finish)`).MatchString(f[0]) {
			steps = append(steps, f[0])
		}
	}
	want := "check_args check_machine check_programs check_fresh check_cuttle root_dir install_packages make_account " +
		"root_dir root_dir root_dir root_dir install_programs install_sandbox install_runner finish"
	if got := strings.Join(steps, " "); got != want {
		t.Errorf("the steps are\n%s\nwant\n%s", got, want)
	}
	// "refuse" says that nothing was changed, so only the checks may say it.
	refusals, steps2, ok := strings.Cut(text, "\n# --- The steps ---\n")
	if !ok || strings.Contains(steps2, "refuse \"") {
		t.Error("a step says that nothing was changed")
	}
	_, refusals, _ = strings.Cut(refusals, "\n# --- What it refuses.")
	refusals = regexp.MustCompile(`(?m)^ *#.*$`).ReplaceAllString(refusals, "")
	refusals = strings.ReplaceAll(refusals, ">/dev/null", "")
	refusals = strings.ReplaceAll(refusals, "Take them out: sudo apt-get purge$here", "") // what a person is told
	for _, w := range []string{"mkdir", "rm ", "mv ", "install ", "useradd", "apt-get", "systemctl", "put ", ">/", ">\"", "enable"} {
		if strings.Contains(refusals, w) {
			t.Errorf("a check has %q", w)
		}
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../..", p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The pins are those that the rest of Cuttle was tested with.
func TestPins(t *testing.T) {
	if v := claude.SubscriptionVersions; v[len(v)-1] != claudeVersion {
		t.Errorf("claude %s, and the runner takes %v", claudeVersion, v)
	}
	readme := read(t, "README.md")
	for _, s := range []string{
		"install.sh | bash -s " + claudeVersion + "\n",
		"https://go.dev/dl/go" + goVersion + ".linux-amd64.tar.gz",
		goSumAMD64 + " go" + goVersion + ".linux-amd64.tar.gz",
	} {
		if !strings.Contains(readme, s) {
			t.Errorf("the README doesn't say %q", s)
		}
	}
	pin := read(t, "overlay/diagram/NAUTILUS_PIN")
	for _, s := range []string{"\nrepo=" + nautRepo + "\n", "\ncommit=" + nautCommit + "\n"} {
		if !strings.Contains(pin, s) {
			t.Errorf("NAUTILUS_PIN doesn't say %q", s)
		}
	}
	text, _ := script(t, "cuttle")
	seen := map[string]bool{}
	for name, want := range map[string]string{
		"claude_version": claudeVersion, "claude_sum_amd64": claudeSumAMD64, "claude_sum_arm64": claudeSumARM64,
		"go_version": goVersion, "go_sum_amd64": goSumAMD64, "go_sum_arm64": goSumARM64,
		"naut_repo": nautRepo, "naut_commit": nautCommit,
	} {
		got := value(t, text, name)
		if got != want || seen[got] {
			t.Errorf("%s is %q, want %q, and no other's value", name, got, want)
		}
		seen[got] = true
		if strings.Contains(name, "_sum_") && !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(got) {
			t.Errorf("%s is no sha256: %q", name, got)
		}
	}
}

// Each kind that the script makes is one that --guest knows by the same mark.
func TestKinds(t *testing.T) {
	text, _ := script(t, "cuttle")
	m := regexp.MustCompile(`(?m)^  ([a-z]+)\) virt=([a-z]+) ;;$`).FindAllStringSubmatch(text, -1)
	if len(m) != len(guest.Kinds) {
		t.Fatalf("%q", m)
	}
	for _, k := range m {
		got, err := guest.Lookup(k[1])
		if err != nil || got.VM != k[2] {
			t.Errorf("%s with %s: %+v %v", k[1], k[2], got, err)
		}
	}
}

// between is the script's text from one line to the next line that is end.
func between(t *testing.T, text, from, end string) string {
	t.Helper()
	if n := strings.Count(text, "\n"+from+"\n"); n != 1 {
		t.Fatalf("%d lines are %q", n, from)
	}
	_, rest, _ := strings.Cut(text, "\n"+from+"\n")
	body, _, ok := strings.Cut(rest, "\n"+end+"\n")
	if !ok {
		t.Fatalf("%q has no end", from)
	}
	return body + "\n"
}

// The rules as they were tried in a real guest on Hyper-V. Every character counts:
// with "meta skuid >= 1000" in the last rule of output, a program of the account
// gets out by a socket whose packets are the kernel's own, and with "established"
// before the account's jump it answers whoever connects to it. Without the chain
// input it still does so where the kernel answers for it.
func TestFirewallsRules(t *testing.T) {
	text, _ := script(t, "cuttle")
	body := between(t, text, `  put "$rules" <<RULES`, "RULES")
	got, err := exec.Command("/bin/sh", "-c", "uid=1001 admin_uid=1000 cuttle_ip=192.0.2.7 port=8443 host=192.0.2.1\ncat <<RULES\n"+body+"RULES\n").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, got)
	}
	const want = `# What the runner's account may reach. Accounts by number: 1001 cuttle, 1000 this guest's login.
# Its own chain comes first, and knows only addresses. "Established" there would let the account answer one that came in,
# or send on a flow by UDP that a system account opened, from the port that this one just left.
# The last rule of output has no number, so it refuses what no other rule knows.
# Some answers have no number either: the kernel's own, for a listener whose queue is full. So nothing comes in from outside
# but ssh from the PC that this guest runs on, 192.0.2.1. The first rule of input is for the runner, which can't read
# these rules: only that rule gives its try this answer.
table inet cuttle_egress
delete table inet cuttle_egress
table inet cuttle_egress {
  chain output {
    type filter hook output priority filter; policy accept;
    meta skuid 1001 jump runner
    ct state established,related accept
    meta skuid 0-999 accept
    meta skuid 1000 accept
    meta skuid 61184-65519 accept
    counter reject with icmpx admin-prohibited
  }
  chain runner {
    ip daddr 127.0.0.53 udp dport 53 accept
    ip daddr 127.0.0.53 tcp dport 53 accept
    ip daddr { 160.79.104.0/23, 153.61.224.0/22 } tcp dport 443 accept
    ip daddr 192.0.2.7 tcp dport 8443 accept
    counter reject with icmpx admin-prohibited
  }
  chain input {
    type filter hook input priority filter; policy drop;
    # The runner sees this rule and no other. So whoever changes these rules later, in any chain, must take another address
    # here and in the runner, or it takes the rules of an older guest for the new ones. 127.0.0.2 was the one before.
    ip saddr 127.0.0.3 ip daddr 127.0.0.53 tcp dport 53 reject with icmp type prot-unreachable
    iifname "lo" accept
    ct state established,related accept
    ip saddr 192.0.2.1 tcp dport 22 accept
    counter drop
  }
}
`
	if string(got) != want {
		t.Errorf("the rules are\n%s", got)
	}
	// The runner tells the rules apart by the address in the first rule of input. So each address stands for one text of them,
	// comments and empty lines aside. When the rules change, don't change a sum here: take a new address, in the script and in the runner
	// (inputFrom in internal/guest), and add a line for it.
	sums := map[string]string{
		"127.0.0.2": "77927f4afec199625e7f86aa305746d90df4537b60272ac272cc2f5a7f451ccd",
		"127.0.0.3": "c5231f6b6c8f242e93f5eb625212052b3f6adc7e3b0608e0c74ba772a41404cc",
	}
	rules := regexp.MustCompile(`(?m)^[ \t]*(#.*)?\n`).ReplaceAllString(string(got), "")
	from := regexp.MustCompile(`(?m)^    ip saddr (\S+) ip daddr 127\.0\.0\.53 tcp dport 53 reject `).FindStringSubmatch(rules)
	if from == nil {
		t.Fatal("input has no rule for the runner's try")
	}
	if sum := fmt.Sprintf("%x", sha256.Sum256([]byte(rules))); sums[from[1]] == "" {
		t.Errorf("no sum for the address %s: if these are its first rules, add %s", from[1], sum)
	} else if sums[from[1]] != sum {
		t.Errorf("other rules (%s) under the address %s, which stands for %q: they need a new address", sum, from[1], sums[from[1]])
	}
	unit := between(t, text, "  put /etc/systemd/system/cuttle-egress.service <<UNIT", "UNIT")
	// The script's own put, over the file that an older script left.
	file := filepath.Join(t.TempDir(), "unit")
	if err := os.WriteFile(file, []byte("[Unit]\nBefore=network-pre.target\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	put := "put() {\n" + between(t, text, "put() {", "}") + "}\n"
	if out, err := exec.Command("/bin/sh", "-c", "set -eu\nuid=1234\n"+put+"put \"$1\" <<UNIT\n"+unit+"UNIT\n", "sh", file).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	written, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	unit = string(written)
	// Without the second line logind and systemd never stop asking each other about the account when the rules don't load.
	if !strings.Contains(unit, "\nBefore=network-pre.target\nBefore=user@1234.service\n") || strings.Contains(unit, "$") {
		t.Errorf("the firewall's unit doesn't name the account's:\n%s", unit)
	}
	if n := strings.Count(text, "restart systemd-resolved"); n != 1 || !strings.Contains(text, "\n  systemctl reset-failed systemd-resolved.service\n  systemctl restart systemd-resolved.service\n") {
		t.Errorf("%d restarts of the guest's DNS service, or one that systemd may refuse", n)
	}
	// This, and not the line above, is what keeps the account down without its rules.
	if d := between(t, text, "  put \"/etc/systemd/system/user@$uid.service.d/cuttle-egress.conf\" <<'UNIT'", "UNIT"); d != "[Unit]\nRequires=cuttle-egress.service\nAfter=cuttle-egress.service\n" {
		t.Errorf("the account's unit has %q", d)
	}
	for _, l := range []string{"ExecStart=/usr/sbin/nft -f /etc/cuttle/egress.nft\nExecStart=/bin/sh /etc/cuttle/egress-check.sh\n", "RemainAfterExit=yes\n", "Type=oneshot\n"} {
		if !strings.Contains(unit, l) {
			t.Errorf("the firewall's unit has no %q", l)
		}
	}
	// A condition that isn't met is no failure, so the account would start without rules.
	if strings.Contains(unit, "Condition") {
		t.Error("the firewall's unit has a condition")
	}
	// Restarting it would end the account's programs. Only when the rules don't load that is
	// wanted, and then the unit must be stopped, or it counts as met at the next start.
	failed := between(t, text, "firewall_failed() {", "}")
	if !regexp.MustCompile(`(?m)^  systemctl stop "user@\$uid\.service" cuttle-egress\.service \|\| true$`).MatchString(failed) {
		t.Error("with rules that don't load the firewall's unit goes on")
	}
	if regexp.MustCompile(`(?m)^[^#\n]*(restart|stop)[^\n]* cuttle-egress`).MatchString(strings.Replace(text, failed, "", 1)) {
		t.Error("the script restarts or stops the firewall's unit")
	}
}

// The check of the rules, with a stand-in for nft that prints a chain.
func TestFirewallsCheck(t *testing.T) {
	text, _ := script(t, "cuttle")
	check := between(t, text, "  put /etc/cuttle/egress-check.sh <<'CHECK'", "CHECK")
	const (
		nft  = "/usr/sbin/nft list chain inet cuttle_egress $c"
		good = "counter packets 0 bytes 0 reject with icmpx admin-prohibited"
	)
	if strings.Count(check, nft) != 1 {
		t.Fatal("it asks nft in another way")
	}
	const drop = "counter packets 0 bytes 0 drop"
	hook := func(c string) string { return "type filter hook " + c + " priority filter; policy accept;" }
	type chain struct{ hook, first, middle, last string }
	const known, cuttles = "ct state established,related accept", "ip daddr 192.0.2.7 tcp dport 8443 accept"
	run := func(c string, change func(*chain)) error {
		all := map[string]*chain{
			"output": {hook("output"), "meta skuid 1001 jump runner", known, good},
			"runner": {"", "ip daddr 127.0.0.53 udp dport 53 accept", cuttles, good},
			"input": {"type filter hook input priority filter; policy drop;",
				"ip saddr 127.0.0.3 ip daddr 127.0.0.53 tcp dport 53 reject with icmp prot-unreachable", known, drop},
		}
		change(all[c])
		dir := t.TempDir()
		for name, c := range all {
			if *c == (chain{}) {
				continue // the kernel has no such chain
			}
			s := "table inet cuttle_egress {\n\tchain " + name + " {\n"
			for _, l := range []string{c.hook, c.first, c.middle, c.last} {
				if l != "" {
					s += "\t\t" + l + "\n"
				}
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(s+"\t}\n}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("/bin/sh", "-c", strings.Replace(check, nft, `cat "$c"`, 1))
		cmd.Dir = dir
		return cmd.Run()
	}
	if err := run("output", func(*chain) {}); err != nil {
		t.Fatalf("the control: %v", err)
	}
	for _, c := range []string{"output", "runner", "input"} {
		if run(c, func(c *chain) { *c = chain{} }) == nil {
			t.Errorf("without the chain %s it passes", c)
		}
	}
	for _, ok := range []string{"reject with icmpx admin-prohibited", "counter packets 17 bytes 1020 reject"} {
		if err := run("output", func(c *chain) { c.last = ok }); err != nil {
			t.Errorf("%q as the last rule: %v", ok, err)
		}
	}
	for _, ok := range []string{"drop", "counter packets 17 bytes 1020 drop"} {
		if err := run("input", func(c *chain) { c.last = ok }); err != nil {
			t.Errorf("%q as the last rule of input: %v", ok, err)
		}
	}
	const accept = "counter packets 0 bytes 0 accept"
	for c, bad := range map[string][]string{
		"output": {"", "meta skuid >= 1000 " + good, "meta skuid 1001 reject", "accept", accept, "ip daddr 192.0.2.7 reject", drop, good + "\n\t\taccept"},
		"input":  {"", "ct state new drop", "ct state new " + drop, "ip saddr 192.0.2.9 drop", "accept", accept, good, drop + "\n\t\taccept"},
	} {
		for _, l := range bad {
			if run(c, func(c *chain) { c.last = l }) == nil {
				t.Errorf("%q as the last rule of %s passes", l, c)
			}
			if c == "output" && run("runner", func(c *chain) { c.last = l }) == nil {
				t.Errorf("%q as the last rule of runner passes", l)
			}
		}
	}
	for c, bad := range map[string][]string{
		"output": {"ct state established,related accept", "accept", "meta skuid 1001 accept", "meta skuid 1001 jump runner2", "meta skuid != 1001 jump runner"},
		"runner": {"ct state established,related accept", "ct state established,related ct direction original accept", "ct direction original accept", "accept",
			"udp dport 53 accept", "ip daddr 127.0.0.53 accept"},
		"input": {"accept", "ip saddr 127.0.0.2 ip daddr 127.0.0.53 tcp dport 53 reject with icmp prot-unreachable", "iifname \"lo\" accept", "ip saddr 127.0.0.3 ip daddr 127.0.0.53 tcp dport 53 accept",
			"ip saddr 127.0.0.3 ip daddr 127.0.0.53 tcp dport 53 reject with icmp port-unreachable"},
	} {
		for _, l := range bad {
			if run(c, func(c *chain) { c.first = l }) == nil {
				t.Errorf("%q as the first rule of %s passes", l, c)
			}
		}
	}
	for _, l := range []string{known, "ct state established,related ct direction original accept", "udp dport 53 ct state established accept",
		"@nh,128,32 0xc6336402 ct state established accept",
		cuttles + "\n\t\tct direction original accept"} {
		if run("runner", func(c *chain) { c.middle = l }) == nil {
			t.Errorf("%q in the middle of runner passes", l)
		}
	}
	for _, c := range []string{"output", "input"} {
		for _, l := range []string{"", hook("forward"), hook("prerouting"), "type filter hook " + c + " priority filter; policy accept; comment"} {
			if run(c, func(c *chain) { c.hook = l }) == nil {
				t.Errorf("%s with %q passes", c, l)
			}
		}
	}
}

// The PC's address, and who else is signed in. These functions of the script only read.
func TestThePCsAddress(t *testing.T) {
	text, _ := script(t, "cuttle")
	line := regexp.MustCompile(`(?m)^ways_out\(\) .*$`).FindString(text)
	logins := "other_logins() {\n" + between(t, text, "other_logins() {", "}") + "}\n"
	for _, c := range [][3]string{
		{line + "\nways_out", "default via 192.0.2.1 dev eth0 proto static \n", "192.0.2.1"},
		{line + "\nways_out", "default via 192.0.2.1 dev eth0 proto dhcp src 192.0.2.4 metric 100 \ndefault via 192.0.2.1 dev eth1 metric 200\n", "192.0.2.1"},
		{line + "\nways_out", "default via 192.0.2.1 dev eth0\ndefault via 192.0.2.9 dev eth1\n", "192.0.2.1 192.0.2.9"},
		{line + "\nways_out", "default dev ppp0 scope link\n", ""},
		{line + "\nways_out", "", ""},
		{logins + "other_logins", "", ""},
		{logins + "other_logins", "0      0      192.0.2.2:22    192.0.2.1:50000 \n", ""},
		{logins + "other_logins", "0 0 [::ffff:192.0.2.2]:22 [::ffff:192.0.2.1]:50000\n0 0 127.0.0.1:22 127.0.0.1:4\n0 0 [::1]:22 [::1]:5\n", ""},
		{logins + "other_logins", "0 0 192.0.2.2:22 192.0.2.10:50000\n0 0 192.0.2.2:22 192.0.2.10:50001\n0 0 [2001:db8::2]:22 [2001:db8::1]:5\n", " 192.0.2.10 2001:db8::1"},
		{logins + "other_logins", "0 0 [fe80::2%eth0]:22 [fe80::1%eth0]:5\n", " fe80::1%eth0"},
	} {
		cmd := exec.Command("/bin/sh", "-euc", "host=192.0.2.1\n"+c[0])
		cmd.Stdin = strings.NewReader(c[1])
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSuffix(string(out), "\n") != c[2] {
			t.Errorf("%q: %q, %v; want %q", c[1], out, err, c[2])
		}
	}
	// The whole check, with stand-ins for ip and ss: the rules take the address, so it must be one before anything changes.
	if !strings.Contains(between(t, text, "check_hyperv() {", "}"), "\n  check_way_in\n") {
		t.Error("nobody looks at who is signed in")
	}
	all := line + "\n" + logins + "is_ipv4() (\n" + between(t, text, "is_ipv4() (", ")") + ")\n" +
		"check_way_in() {\n" + between(t, text, "check_way_in() {", "}") + "}\n" + `
refuse() { echo "$*"; exit 1; }
ip() { [ "$*" = "-4 route show default" ] && printf "$routes"; }
ss() { [ "$*" = "-Htn state established sport = :22" ] && printf "$logins"; }
routes=$1 logins=$2
check_way_in
echo "ok $host"`
	const one = "default via 192.0.2.1 dev eth0\n"
	for _, c := range []struct {
		routes, logins string
		want           []string
	}{
		{one, "", []string{"ok 192.0.2.1\n"}},
		{one, "0 0 192.0.2.2:22 192.0.2.1:50000\n", []string{"ok 192.0.2.1\n"}},
		{one, "0 0 192.0.2.2:22 192.0.2.10:50000\n", []string{"by ssh from 192.0.2.10,", "default gateway, 192.0.2.1.", "Run this by ssh from 192.0.2.1,"}},
		{one, "0 0 [fe80::2%%eth0]:22 [fe80::1%%eth0]:5\n", []string{"by ssh from fe80::1%eth0,"}},
		{"", "", []string{"must have one way out", "go to: nothing."}},
		{one + "default via 192.0.2.9 dev eth1\n", "", []string{"must have one way out", "go to: 192.0.2.1 192.0.2.9."}},
	} {
		out, err := exec.Command("/bin/sh", "-euc", all, "sh", c.routes, c.logins).CombinedOutput()
		if (err == nil) != strings.HasPrefix(c.want[0], "ok") {
			t.Errorf("%q, %q: %v", c.routes, c.logins, err)
		}
		for _, w := range c.want {
			if !strings.Contains(string(out), w) {
				t.Errorf("%q, %q: no %q in %q", c.routes, c.logins, w, out)
			}
		}
	}
}

// ssh refuses the account and nobody else, with stand-ins for sshd and systemctl.
func TestNoSSHForTheAccount(t *testing.T) {
	text, _ := script(t, "cuttle")
	if strings.Count(text, "\n  refuse_ssh\n") != 1 || !strings.Contains(text, "\n    systemctl start cuttle-egress.service || firewall_failed\n  fi\n  refuse_ssh\n}\n") {
		t.Error("it isn't written with the firewall, before a program of the account can run")
	}
	f := "put() {\n" + between(t, text, "put() {", "}") + "}\nrefuse_ssh() {\n" + between(t, text, "refuse_ssh() {", "}") + "}\n"
	const reads = "denyusers news\ndenyusers cuttle\n"
	for _, c := range []struct {
		name, sshd, settings string // sshd's exit code, or "" without sshd; and what it reads
		runs                 bool
		calls, fails         string
	}{
		{"no sshd", "", "", false, "", ""},
		{"it runs", "0", reads, true, "-t -T reload", ""},
		{"it doesn't run", "0", reads, false, "-t -T", ""},
		{"settings that it doesn't take", "1", reads, true, "-t", "sshd doesn't take its settings"},
		{"it doesn't read the file", "0", "denyusers news\n", true, "-t -T", "sshd doesn't read "},
		{"it reads another account", "0", "denyusers cuttle2\nallowusers cuttle\n", true, "-t -T", "sshd doesn't read "},
	} {
		dir := t.TempDir()
		if c.sshd != "" {
			fake := "#!/bin/sh\necho \"$1\" >>" + dir + "/calls\n[ \"$1\" != -T ] || printf '" + c.settings + "'\nexit " + c.sshd + "\n"
			if err := os.WriteFile(filepath.Join(dir, "sshd"), []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		sh := strings.NewReplacer("/usr/sbin/sshd", dir+"/sshd", "/run/sshd", dir+"/run", "/etc/ssh", dir+"/etc/ssh").Replace(f)
		sh = "host=192.0.2.1\nstop() { echo \"$*\"; exit 1; }\nsystemctl() {\n  case $* in\n" +
			"  '--quiet is-active ssh.service') " + fmt.Sprint(c.runs) + " ;;\n  'reload ssh.service') echo reload >>" + dir + "/calls ;;\n  *) exit 9 ;;\n  esac\n}\n" +
			sh + "refuse_ssh\n"
		out, err := exec.Command("/bin/sh", "-euc", sh).CombinedOutput()
		if (err == nil) != (c.fails == "") || !strings.Contains(string(out), c.fails) {
			t.Errorf("%s: %v %s", c.name, err, out)
		}
		calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
		if got := strings.Join(strings.Fields(string(calls)), " "); got != c.calls {
			t.Errorf("%s: it did %q, want %q", c.name, got, c.calls)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "etc/ssh/sshd_config.d/20-cuttle-guest.conf")); err != nil || string(got) != "DenyUsers cuttle\n" {
			t.Errorf("%s: the file is %q, %v", c.name, got, err)
		}
	}
}

// The modules that the kernel would load for the account, by the families that the runner tries.
func TestBlockedModules(t *testing.T) {
	text, _ := script(t, "cuttle")
	m := regexp.MustCompile(`(?m)^  modules="([a-z0-9_ ]+)"$`).FindStringSubmatch(text)
	if m == nil || !strings.Contains(text, "\n  for m in $modules; do echo \"install $m /bin/false\"; done | put $conf\n") {
		t.Fatal("no list of modules")
	}
	for _, want := range strings.Fields("vsock hv_sock vsock_loopback vsock_diag smc smc_diag rxrpc rds rds_tcp rds_rdma pppox pppoe pptp l2tp_ppp " +
		"appletalk atm can can_raw can_bcm can_isotp can_j1939 can_gw bluetooth nfc qrtr") {
		if !slices.Contains(strings.Fields(m[1]), want) {
			t.Errorf("%s isn't blocked", want)
		}
	}
}

// The lists of cron and at, whose jobs start without the firewall's unit.
func TestNoJobsOfCronAndAt(t *testing.T) {
	text, _ := script(t, "cuttle")
	dir := t.TempDir()
	in := func(s string) string { return strings.ReplaceAll(s, "/etc/", dir+"/") }
	put := "put() {\n" + between(t, text, "put() {", "}") + "}\n"
	deny := "for f in /etc/cron.deny /etc/at.deny; do\n" + between(t, text, "  for f in /etc/cron.deny /etc/at.deny; do", "  done") + "done\n"
	allow := "for f in /etc/cron.allow /etc/at.allow; do\n" + between(t, text, "  for f in /etc/cron.allow /etc/at.allow; do", "  done") + "done\n"
	sh := func(s string) ([]byte, error) { return exec.Command("/bin/sh", "-euc", in(s)).CombinedOutput() }
	for _, c := range [][2]string{{"ABSENT", "cuttle\n"}, {"", "cuttle\n"}, {"news\ncuttle2", "news\ncuttle2\ncuttle\n"}, {"cuttle\nnews\n", "news\ncuttle\n"}} {
		for _, f := range []string{"cron.deny", "at.deny"} {
			p := filepath.Join(dir, f)
			os.Remove(p)
			if c[0] != "ABSENT" {
				if err := os.WriteFile(p, []byte(c[0]), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		for range 2 {
			if out, err := sh(put + deny); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			for _, f := range []string{"cron.deny", "at.deny"} {
				if got, err := os.ReadFile(filepath.Join(dir, f)); err != nil || string(got) != c[1] {
					t.Errorf("%s was %q and is %q, %v", f, c[0], got, err)
				}
			}
		}
	}
	const refuse = "refuse() { echo \"$*\"; exit 1; }\n"
	if out, err := sh(refuse + allow); err != nil {
		t.Errorf("no lists of who may: %v %s", err, out)
	}
	for _, f := range []string{"cron.allow", "at.allow"} {
		p := filepath.Join(dir, f)
		for s, ok := range map[string]bool{"": true, "ann\ncuttle2\n": true, "ann\ncuttle\n": false, " cuttle ": false} {
			if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := sh(refuse + allow); (err == nil) != ok || !ok && !strings.Contains(string(out), f+" lets the account cuttle") {
				t.Errorf("%s with %q: %v %s", f, s, err, out)
			}
		}
		os.Remove(p)
	}
	// Before a program of the account can run.
	if strings.Index(text, "for f in /etc/cron.deny") > strings.Index(text, "\nfirewall_failed() {") {
		t.Error("the lists aren't written with the firewall")
	}
}

// What goes into the rules and into /etc/hosts. These functions of the script only read.
func TestAddresses(t *testing.T) {
	text, _ := script(t, "cuttle")
	var fs string
	for _, f := range []string{"is_ipv4() (", "check_network() {"} {
		end := map[bool]string{true: ")", false: "}"}[strings.HasSuffix(f, "(")]
		fs += f + "\n" + between(t, text, f, end) + end + "\n"
	}
	ask := func(server, ip, resolver string) (string, bool) {
		out, err := exec.Command("/bin/sh", "-euc", "refuse() { echo \"$*\"; exit 1; }\n"+fs+
			"server=$1 cuttle_ip=$2 resolver=$3\ncheck_network\necho \"$name $port\"", "sh", server, ip, resolver).CombinedOutput()
		return strings.TrimSpace(string(out)), err == nil
	}
	for _, c := range [][4]string{
		{"https://cuttle.test:8443", "192.0.2.7", "192.0.2.1", "cuttle.test 8443"},
		{"https://cuttle", "10.0.0.255", "1.1.1.1", "cuttle 443"},
		{"https://192.0.2.7:1", "192.0.2.7", "223.255.255.255", "192.0.2.7 1"},
		{"https://a-1.b:65535", "100.64.0.0", "8.8.8.8", "a-1.b 65535"},
	} {
		if got, ok := ask(c[0], c[1], c[2]); !ok || got != c[3] {
			t.Errorf("%q: %q", c, got)
		}
	}
	for _, ip := range []string{"", "1", "1.2.3", "1.2.3.4.5", "1.2.3.4.", ".1.2.3.4", "1..2.3", "1.2.3.256", "1.2.3.0004", "01.2.3.4", "1.2.3.999999999999999999999",
		"0.0.0.0", "127.0.0.1", "224.0.0.1", "255.255.255.255", "1.2.3.4/0", "1.2.3.4 accept", "1.2.3.4\n", "1.2.3.4;", "::1", "a.b.c.d", "*", "-1.2.3.4"} {
		if got, ok := ask("https://cuttle.test:8443", ip, "192.0.2.1"); ok || !strings.Contains(got, "Cuttle's address must be") {
			t.Errorf("%q as Cuttle's address: %v %q", ip, ok, got)
		}
		if got, ok := ask("https://cuttle.test:8443", "192.0.2.7", ip); ok || !strings.Contains(got, "The DNS server must be") {
			t.Errorf("%q as the DNS server: %v %q", ip, ok, got)
		}
	}
	for _, s := range []string{"https://", "https://:8443", "https://cuttle.test:", "https://cuttle.test:0", "https://cuttle.test:08", "https://cuttle.test:65536",
		"https://cuttle.test:999999", "https://cuttle.test:x", "https://cuttle.test:1:2", "https://-a:1", "https://.a:1", "https://a.:1", "https://a..b:1",
		"https://localhost:8443", "https://LocalHost:8443", "https://192.0.2.8:8443", "https://192.0.2:8443"} {
		if got, ok := ask(s, "192.0.2.7", "192.0.2.1"); ok {
			t.Errorf("%q passes: %q", s, got)
		}
	}
}

// A person on Windows gets a line for ssh, and one on a Mac the one for Lima.
func TestLinesForTheKeys(t *testing.T) {
	text, _ := script(t, "cuttle")
	body := between(t, text, "finish() {", "}")
	i := strings.Index(body, "  take=")
	j := strings.Index(body, "  cat <<TEXT\n")
	if i < 0 || j < i {
		t.Fatal("no lines for the keys")
	}
	const as = `sudo -H -u cuttle sh -c 'umask 077; mkdir -p ~/.config/cuttle; cat > ~/.config/cuttle/<name>'`
	for kind, want := range map[string]string{
		"hyperv": `ssh ann@<guest> "` + as + `" < <file>`,
		"lima":   `limactl shell <guest> ` + as + ` < <file>`,
	} {
		out, err := exec.Command("/bin/sh", "-c", "kind=$1 SUDO_USER=ann\n"+body[i:j]+`printf %s "$line"`, "sh", kind).CombinedOutput()
		if err != nil || string(out) != want {
			t.Errorf("%s: %v\n%s\nwant\n%s", kind, err, out, want)
		}
	}
}

// What resolvectl prints, when the guest asks our DNS server alone and when not.
func TestOtherResolvers(t *testing.T) {
	text, _ := script(t, "cuttle")
	f := "other_resolvers() {\n" + between(t, text, "other_resolvers() {", "}") + "}\n"
	for in, want := range map[string]string{
		"Global: 192.0.2.1\nLink 2 (eth0):\n":                     "",
		"Global: 192.0.2.1\nLink 2 (eth0): 192.0.2.1\n":           "",
		"Global: 192.0.2.1\nLink 2 (eth0): 192.0.2.1 192.0.2.9\n": " 192.0.2.9",
		"Global: 192.0.2.1\nLink 2 (eth0): fec0::3\n":             " fec0::3",
		"Global: 192.0.2.1 1.1.1.1\nLink 2 (eth0):\n":             " 1.1.1.1",
		"Global: 192.0.2.10\n":                                    " 192.0.2.10",
		"Global:\nLink 2 (eth0): 192.0.2.1\n":                     " no server for all names",
		"Link 2 (eth0): 192.0.2.1\n":                              " no answer",
		"":                                                        " no answer",
	} {
		cmd := exec.Command("/bin/sh", "-euc", "resolver=192.0.2.1\n"+f+"other_resolvers")
		cmd.Stdin = strings.NewReader(in)
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
			t.Errorf("%q: %q, %v; want %q", in, out, err, want)
		}
	}
}
