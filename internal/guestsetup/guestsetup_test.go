package guestsetup

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
// before the account's jump it answers whoever connects to it.
func TestFirewallsRules(t *testing.T) {
	text, _ := script(t, "cuttle")
	body := between(t, text, `  put "$rules" <<RULES`, "RULES")
	got, err := exec.Command("/bin/sh", "-c", "uid=1001 admin_uid=1000 cuttle_ip=192.0.2.7 port=8443\ncat <<RULES\n"+body+"RULES\n").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, got)
	}
	const want = `# What the runner's account may reach. Accounts by number: 1001 cuttle, 1000 this guest's login.
# Its own chain comes first: it may go on with a connection that it opened, and not answer one that came in.
# Sockets that the kernel makes (smc, rxrpc) have no number and can answer: modprobe's block is what stops those.
# The last rule of output has no number, so it refuses what no other rule knows.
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
    ct state established,related ct direction original accept
    ip daddr 127.0.0.53 udp dport 53 accept
    ip daddr 127.0.0.53 tcp dport 53 accept
    ip daddr { 160.79.104.0/23, 153.61.224.0/22 } tcp dport 443 accept
    ip daddr 192.0.2.7 tcp dport 8443 accept
    counter reject with icmpx admin-prohibited
  }
}
`
	if string(got) != want {
		t.Errorf("the rules are\n%s", got)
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
	first := map[string]string{"output": "meta skuid 1001 jump runner", "runner": "ct state established,related ct direction original accept"}
	begin := func(output, runner string) { first["output"], first["runner"] = output, runner }
	run := func(output, runner string) error {
		dir := t.TempDir()
		for c, last := range map[string]string{"output": output, "runner": runner} {
			s := "table inet cuttle_egress {\n\tchain " + c + " {\n\t\ttype filter hook output priority filter; policy accept;\n\t\t" + first[c] + "\n\t\tct state established,related accept\n"
			if last != "" {
				s += "\t\t" + last + "\n"
			}
			if err := os.WriteFile(filepath.Join(dir, c), []byte(s+"\t}\n}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("/bin/sh", "-c", strings.Replace(check, nft, `cat "$c"`, 1))
		cmd.Dir = dir
		return cmd.Run()
	}
	for _, ok := range []string{good, "reject with icmpx admin-prohibited", "counter packets 17 bytes 1020 reject"} {
		if err := run(ok, good); err != nil {
			t.Errorf("%q as the last rule: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "meta skuid >= 1000 " + good, "meta skuid 1001 reject", "accept", "counter packets 0 bytes 0 accept", "ip daddr 192.0.2.7 reject",
		"counter packets 0 bytes 0 drop", good + "\n\t\taccept"} {
		if run(bad, good) == nil {
			t.Errorf("%q as the last rule of output passes", bad)
		}
		if run(good, bad) == nil {
			t.Errorf("%q as the last rule of runner passes", bad)
		}
	}
	jump, own := first["output"], first["runner"]
	for _, bad := range []string{"ct state established,related accept", "accept", "meta skuid 1001 accept", "meta skuid 1001 jump runner2", "meta skuid != 1001 jump runner"} {
		if begin(bad, own); run(good, good) == nil {
			t.Errorf("%q as the first rule of output passes", bad)
		}
	}
	for _, bad := range []string{"ct state established,related accept", "ct direction original accept", "accept", "ct state established,related ct direction reply accept"} {
		if begin(jump, bad); run(good, good) == nil {
			t.Errorf("%q as the first rule of runner passes", bad)
		}
	}
	if begin(jump, own); run(good, good) != nil {
		t.Error("the control fails")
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
