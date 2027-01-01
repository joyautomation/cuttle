package system

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sysTwo = "version: 1\ninstances: [{name: a}]\nassign: [{unit: prod, on: a},{unit: cons, on: a}]\n"

const prodYAML = `name: prod
tags:
  - { name: Level, role: state, init: 1.0 }
  - { name: Pump1, role: state }
tag-files: [tags/more.yaml]
sparkplug: { broker: "tcp://127.0.0.1:1883", group-id: Water, edge-node: Well1 }
`
const consYAML = "name: cons\n"
const consField = `driver:
  type: sparkplug-host
  group-id: Water
  manifest: sparkplug_manifest.yaml
`
const consMan = `group: Water
tags:
  - { name: W1_Level, node: Well1, device: "", metric: Level, member: "" }
  - { name: W1_Extra, node: Well1, device: "", metric: Extra, member: "" }
`

// repo writes files (relative path -> body) under a fresh root.
func repo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, b := range files {
		fp := filepath.Join(root, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(fp), 0o755)
		if err := os.WriteFile(fp, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func goodRepo() map[string]string {
	return map[string]string{
		"system.yaml":                        sysTwo,
		"units/prod/nautilus.yaml":           prodYAML,
		"units/prod/tags/more.yaml":          "- { name: Extra, role: state }\n",
		"units/cons/nautilus.yaml":           consYAML,
		"units/cons/field.yaml":              consField,
		"units/cons/sparkplug_manifest.yaml": consMan,
	}
}

func ids(t *testing.T, dir string) map[string]int {
	t.Helper()
	fs, err := Check(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]int{}
	for _, f := range fs {
		m[f.ID]++
	}
	return m
}

func TestCheckGoodSystem(t *testing.T) {
	if m := ids(t, repo(t, goodRepo())); len(m) != 0 {
		t.Fatalf("%v", m)
	}
}

func with(mod func(map[string]string)) map[string]string {
	m := goodRepo()
	mod(m)
	return m
}

func TestCheckFindings(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
		want  string
	}{
		"no system.yaml": {with(func(m map[string]string) { delete(m, "system.yaml") }), IDSchema},
		"bad yaml type":  {with(func(m map[string]string) { m["system.yaml"] = "version: [1]\n" }), IDSchema},
		"missing field":  {with(func(m map[string]string) { m["system.yaml"] = "version: 1\n" }), IDSchema},
		"unknown key":    {with(func(m map[string]string) { m["system.yaml"] += "extra: 1\n" }), IDSchema},
		"assigned but absent": {with(func(m map[string]string) {
			delete(m, "units/cons/nautilus.yaml")
			delete(m, "units/cons/field.yaml")
			delete(m, "units/cons/sparkplug_manifest.yaml")
		}), IDUnitMissing},
		"unit without manifest":  {with(func(m map[string]string) { delete(m, "units/prod/nautilus.yaml") }), IDManifest},
		"manifest not a mapping": {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "- a\n" }), IDManifest},
		"manifest empty":         {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "" }), IDManifest},
		"manifest bad yaml":      {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "a: [\n" }), IDManifest},
		"two documents":          {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "a: 1\n---\nb: 2\n" }), IDManifest},
		"duplicate key":          {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "name: a\nname: b\n" }), IDManifest},
		"duplicate by case/dash": {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "state-dir: a\nState_Dir: b\n" }), IDManifest},
		"alias":                  {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "a: &x 1\nb: *x\n" }), IDManifest},
		"merge key":              {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "a: &x {k: 1}\nb: {<<: *x}\n" }), IDManifest},
		"binary key": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "!!binary cGFzc3dvcmQtZmlsZQ==: /etc/shadow\n"
		}), IDManifest},
		"oversize manifest": {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "a: " + strings.Repeat("x", maxFile) + "\n" }), IDManifest},
		"absolute password-file": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "sparkplug:\n  password-file: /etc/shadow\n"
		}), IDSimPath},
		"absolute, underscored": {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "Password_File: /etc/shadow\n" }), IDSimPath},
		"parent path":           {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "retain:\n  dir: ../other\n" }), IDSimPath},
		"home path":             {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "tls: ~/key\n" }), IDSimPath},
		"path in a list":        {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "tag-files: [tags/a.yaml, /etc/x]\n" }), IDSimPath},
		"opcua pki":             {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "opcua: {pki: /var/pki}\n" }), IDSimPath},
		"task program": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "tasks:\n  - {name: t, program: /etc/x.st}\n"
		}), IDSimPath},
		"binary-tagged path": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "retain: { file: !!binary L2V0Yy9zaGFkb3c= }\n"
		}), IDManifest},
		"str-tagged value":       {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "retain: { file: !!str /etc/x }\n" }), IDManifest},
		"custom tag":             {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "retain: { file: !secret x }\n" }), IDManifest},
		"tagged mapping":         {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "retain: !!map { file: x }\n" }), IDManifest},
		"tagged key":             {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "!!str tls: /x\n" }), IDManifest},
		"tag file with a tag":    {with(func(m map[string]string) { m["units/prod/tags/more.yaml"] = "- { name: !!binary RXh0cmE= }\n" }), IDManifest},
		"tag file with an alias": {with(func(m map[string]string) { m["units/prod/tags/more.yaml"] = "- &a { name: Extra }\n- *a\n" }), IDManifest},
		"import manifest tagged": {with(func(m map[string]string) { m["units/cons/sparkplug_manifest.yaml"] = "group: !!str Water\ntags: []\n" }), IDImport},
		"sparkplug broker remote": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "sparkplug: {broker: 'tcp://mqtt.example.com:1883', group-id: G}\n"
		}), IDSimDriver},
		"historian remote": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "server: {historian: 'http://10.0.0.5:9000'}\n"
		}), IDSimDriver},
		"userinfo-ish path bypass": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "sparkplug: {broker: 'tcp://10.0.0.5:1883/@127.0.0.1', group-id: G}\n"
		}), IDSimDriver},
		"fragment bypass": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "server: {historian: 'http://10.0.0.5:8086/#@localhost'}\n"
		}), IDSimDriver},
		"query bypass": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "alarms: {webhook: 'https://evil.com/hook?@127.0.0.1'}\n"
		}), IDSimDriver},
		"127 prefix host": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "sparkplug: {broker: 'tcp://127.evil.com:1883', group-id: G}\n"
		}), IDSimDriver},
		"nip.io host": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "server: {historian: 'http://127.0.0.1.nip.io:9'}\n"
		}), IDSimDriver},
		"userinfo host": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "server: {historian: 'http://127.0.0.1@evil.com/'}\n"
		}), IDSimDriver},
		"unparsable url":  {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "server: {historian: 'http://[::1'}\n" }), IDSimDriver},
		"plain word host": {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "server: {historian: mqtt}\n" }), IDSimDriver},
		"oidc issuer": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "server: {auth: {oidc: {issuer: 'https://idp.example.com'}}}\n"
		}), IDSimDriver},
		"floating ip": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "redundancy: {floating-ip: {address: '10.0.0.50/24', interface: eth0}}\n"
		}), IDSimDriver},
		"peer tls path": {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "redundancy: {peer-tls: /etc/x}\n" }), IDSimPath},
		"redundancy peers": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "redundancy: {peers: {a: '10.0.0.1:7000', b: '127.0.0.1:7001'}}\n"
		}), IDSimDriver},
		"redundancy witness": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "redundancy: {witness: 'w.example.com:7000'}\n"
		}), IDSimDriver},
		"camera source": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "cameras:\n  - {name: c, url: 'rtsp://cam.example.com/1'}\n"
		}), IDSimDriver},
		"alarm webhook": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "alarms: {notify: {webhook: 'https://hooks.example.com/x'}}\n"
		}), IDSimDriver},
		"wiring file path":  {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "wiring-files: [/etc/w.yaml]\n" }), IDSimPath},
		"requirements path": {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "requirements: ../x.md\n" }), IDSimPath},
		"windows path":      {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "audit: {path: 'C:\\x'}\n" }), IDSimPath},
		"url as path":       {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "alarm-files: ['file:///etc/x']\n" }), IDSimPath},
		"field driver":      {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "driver: {type: modbus}\n" }), IDSimDriver},
		"driver in a list": {with(func(m map[string]string) {
			m["units/cons/nautilus.yaml"] = "drivers:\n  - {type: memory}\n  - {type: eip}\n"
		}), IDSimDriver},
		"driver type not string": {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "driver: {type: [memory]}\n" }), IDSimDriver},
		"driver type cased":      {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "driver: {type: Modbus}\n" }), IDSimDriver},
		"drivers not a list":     {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "drivers: modbus\n" }), IDSimDriver},
		"devices rows":           {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "devices:\n  - {id: P1, profile: x}\n" }), IDSimDriver},
		"channels":               {with(func(m map[string]string) { m["units/cons/nautilus.yaml"] = "channels:\n  - {name: c, type: cip}\n" }), IDSimDriver},
		"import unowned metric": {with(func(m map[string]string) {
			m["units/cons/sparkplug_manifest.yaml"] += "  - { name: X, node: Well1, device: \"\", metric: Nope, member: \"\" }\n"
		}), IDRemote},
		"import unowned node": {with(func(m map[string]string) {
			m["units/cons/sparkplug_manifest.yaml"] = strings.ReplaceAll(consMan, "Well1", "Well9")
		}), IDRemote},
		"import wrong group": {with(func(m map[string]string) {
			m["units/cons/sparkplug_manifest.yaml"] = strings.Replace(consMan, "group: Water", "group: Other", 1)
		}), IDRemote},
		"import of unassigned": {with(func(m map[string]string) {
			m["system.yaml"] = "version: 1\ninstances: [{name: a}]\nassign: [{unit: cons, on: a}]\n"
		}), IDRemote},
		"import device-scoped": {with(func(m map[string]string) {
			m["units/cons/sparkplug_manifest.yaml"] = strings.Replace(consMan, `device: ""`, `device: FM1`, 1)
		}), IDRemoteOther},
		"import manifest absent": {with(func(m map[string]string) { delete(m, "units/cons/sparkplug_manifest.yaml") }), IDImport},
		"import manifest escapes": {with(func(m map[string]string) {
			m["units/cons/field.yaml"] = strings.Replace(consField, "sparkplug_manifest.yaml", "../prod/nautilus.yaml", 1)
		}), IDImport},
		"import without group": {with(func(m map[string]string) {
			m["units/cons/field.yaml"] = "driver: {type: sparkplug-host, manifest: sparkplug_manifest.yaml}\n"
		}), IDImport},
		"import manifest unparsable": {with(func(m map[string]string) { m["units/cons/sparkplug_manifest.yaml"] = "tags: [\n" }), IDImport},
		"opcua import":               {with(func(m map[string]string) { m["units/cons/field.yaml"] = "driver: {type: opcua-client}\n" }), IDRemoteOther},
		"two owners": {with(func(m map[string]string) {
			m["system.yaml"] = "version: 1\ninstances: [{name: a}]\nassign: [{unit: prod, on: a},{unit: cons, on: a},{unit: twin, on: a}]\n"
			m["units/twin/nautilus.yaml"] = prodYAML
			m["units/twin/tags/more.yaml"] = "- { name: Extra }\n"
		}), IDRemoteMany},
		"tag file unreadable": {with(func(m map[string]string) { delete(m, "units/prod/tags/more.yaml") }), IDManifest},
		"tag file garbage":    {with(func(m map[string]string) { m["units/prod/tags/more.yaml"] = "a: [\n" }), IDManifest},
		"unit name":           {with(func(m map[string]string) { m["units/Bad_Name/nautilus.yaml"] = "a: 1\n" }), IDManifest},
	}
	for name, c := range cases {
		m := ids(t, repo(t, c.files))
		if m[c.want] == 0 {
			t.Errorf("%s: want %s, got %v", name, c.want, m)
		}
	}
}

// An alarm channel's ca-file is a file of the unit: naut opens it by name, from the unit's folder.
func TestCheckAlarmChannelCAFile(t *testing.T) {
	for kind, rest := range map[string]string{
		"email": `smtp: "127.0.0.1:587", from: a@example.com`,
		"sms":   `provider: "https://127.0.0.1", account: AC1, from: "+15550100"`,
		"voice": `provider: "https://127.0.0.1", account: AC1, from: "+15550100"`,
	} {
		for file, ok := range map[string]bool{
			"ca.pem": true, "certs/site.pem": true, "./ca.pem": true,
			"/etc/ssl/site-ca.pem": false, "../prod/ca.pem": false, "certs/../../ca.pem": false,
		} {
			fs, err := Check(repo(t, with(func(m map[string]string) {
				m["units/cons/nautilus.yaml"] = consYAML + fmt.Sprintf("alarms: {channels: {%s: {%s, ca-file: %q}}}\n", kind, rest, file)
				m["units/cons/ca.pem"], m["units/cons/certs/site.pem"] = "x", "x"
			})))
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				if len(fs) != 0 {
					t.Errorf("%s, %s: a file of the unit is refused: %v", kind, file, fs)
				}
				continue
			}
			if len(fs) != 1 || fs[0].ID != IDSimPath || fs[0].Unit != "cons" || fs[0].Warning ||
				!strings.Contains(fs[0].Message, file) || !strings.Contains(fs[0].Message, "Put the certificate in the unit's folder") {
				t.Errorf("%s, %s: want one refusal that says where the certificate goes, got %v", kind, file, fs)
			}
		}
	}
}

func TestCheckRefusesLinksAndNonRegularFiles(t *testing.T) {
	// A symlinked system.yaml, nautilus.yaml, manifest and unit directory.
	for name, link := range map[string][2]string{
		"system.yaml":     {"system.yaml", "elsewhere.yaml"},
		"nautilus.yaml":   {"units/cons/nautilus.yaml", "elsewhere.yaml"},
		"import manifest": {"units/cons/sparkplug_manifest.yaml", "elsewhere.yaml"},
		"tag file":        {"units/prod/tags/more.yaml", "elsewhere.yaml"},
	} {
		files := goodRepo()
		files["elsewhere.yaml"] = files[link[0]]
		dir := repo(t, files)
		os.Remove(filepath.Join(dir, link[0]))
		rel, _ := filepath.Rel(filepath.Dir(filepath.Join(dir, link[0])), filepath.Join(dir, "elsewhere.yaml"))
		if err := os.Symlink(rel, filepath.Join(dir, link[0])); err != nil {
			t.Fatal(err)
		}
		fs, err := Check(dir)
		if err != nil || len(fs) == 0 {
			t.Errorf("%s: a symlink passed: %v %v", name, fs, err)
		}
	}
	dir := repo(t, goodRepo())
	os.RemoveAll(filepath.Join(dir, "units/prod"))
	os.Symlink("cons", filepath.Join(dir, "units/prod"))
	if fs, _ := Check(dir); len(fs) == 0 {
		t.Error("a symlinked unit directory passed")
	}
	// system.yaml as a directory.
	dir = repo(t, goodRepo())
	os.Remove(filepath.Join(dir, "system.yaml"))
	os.Mkdir(filepath.Join(dir, "system.yaml"), 0o755)
	if fs, _ := Check(dir); len(fs) == 0 {
		t.Error("a directory as system.yaml passed")
	}
}

func TestCheckUnreadableRootIsAFaultNotAPass(t *testing.T) {
	if fs, err := Check(filepath.Join(t.TempDir(), "nope")); err == nil || len(fs) != 0 {
		t.Fatalf("%v %v", fs, err)
	}
}

func TestStrayFilesInUnitsAreNotUnits(t *testing.T) {
	m := goodRepo()
	m["units/.gitkeep"] = ""
	m["units/README.md"] = "x"
	if f, _ := Check(repo(t, m)); len(f) != 0 {
		t.Fatalf("%v", f)
	}
	// ...but an assigned name that is only a file is a missing unit.
	m = goodRepo()
	delete(m, "units/prod/nautilus.yaml")
	delete(m, "units/prod/tags/more.yaml")
	m["units/prod"] = "x"
	if ids(t, repo(t, m))[IDUnitMissing] == 0 {
		t.Fatal("an assigned unit that is a file passed")
	}
}

// fieldPublisher is goodRepo with prod publishing from field.yaml only.
func fieldPublisher() map[string]string {
	m := goodRepo()
	tags, sp, _ := strings.Cut(prodYAML, "sparkplug:")
	m["units/prod/nautilus.yaml"] = tags
	m["units/prod/field.yaml"] = "name: prod\nsparkplug:" + sp
	return m
}

func TestCheckPublisherInFieldManifest(t *testing.T) {
	if f, _ := Check(repo(t, fieldPublisher())); len(f) != 0 {
		t.Fatalf("publishes from field.yaml: %v", f)
	}

	// The node is field.yaml's, the tags are still nautilus.yaml's.
	m := fieldPublisher()
	m["units/prod/nautilus.yaml"] = "name: prod\n"
	delete(m, "units/prod/tags/more.yaml")
	m["units/prod/field.yaml"] += "tags: [{name: Level}, {name: Extra}]\n"
	if got := ids(t, repo(t, m)); got[IDRemote] != 2 {
		t.Errorf("tags declared only in field.yaml: %v", got)
	}

	// With no edge-node the field manifest's name is the node.
	m = fieldPublisher()
	m["units/prod/field.yaml"] = "name: Well1\nsparkplug: {group-id: Water}\n"
	if got := ids(t, repo(t, m)); len(got) != 0 {
		t.Errorf("node from name: %v", got)
	}

	// nautilus.yaml's sparkplug: wins, so field.yaml's can't change the node.
	m = goodRepo()
	m["units/prod/field.yaml"] = "sparkplug: {group-id: Other, edge-node: Well9}\n"
	if got := ids(t, repo(t, m)); len(got) != 0 {
		t.Errorf("field.yaml beat nautilus.yaml: %v", got)
	}
	m["units/prod/nautilus.yaml"] = strings.Replace(prodYAML, "edge-node: Well1", "edge-node: Well9", 1)
	m["units/prod/field.yaml"] = "sparkplug: {group-id: Water, edge-node: Well1}\n"
	if got := ids(t, repo(t, m)); got[IDRemote] != 2 {
		t.Errorf("field.yaml filled in for nautilus.yaml: %v", got)
	}

	// One node, two units: refused whichever files say it.
	m = fieldPublisher()
	m["system.yaml"] = "version: 1\ninstances: [{name: a}]\nassign: [{unit: prod, on: a},{unit: cons, on: a},{unit: twin, on: a}]\n"
	m["units/twin/nautilus.yaml"] = "name: twin\n"
	m["units/twin/field.yaml"] = m["units/prod/field.yaml"]
	f, _ := Check(repo(t, m))
	if len(f) != 1 || f[0].ID != IDRemoteMany || f[0].File != "units/twin/field.yaml" {
		t.Errorf("two units on one node: %v", f)
	}
}

func TestLoopbackHostsAreAllowed(t *testing.T) {
	m := goodRepo()
	m["units/cons/nautilus.yaml"] = "sparkplug: {broker: 'tcp://127.0.0.1:1883', group-id: G}\nserver: {addr: '0.0.0.0:8080', historian: 'http://LocalHost:9000'}\nauth: {oidc: {issuer: 'http://[::1]:5556/dex'}}\nredundancy: {peers: {a: '[::1]:7000', b: '127.0.0.2:7001'}}\n"
	if f, _ := Check(repo(t, m)); len(f) != 0 {
		t.Fatalf("%v", f)
	}
}

func TestSimManifestAcceptsWhatItShould(t *testing.T) {
	m := goodRepo()
	m["units/cons/nautilus.yaml"] = "name: c\ndriver: {type: memory}\nserver: {hmi: hmi/build, addr: 'localhost:8080'}\nretain: {file: state/retain.json}\nalarm-files: [alarms.yaml]\ndrivers:\n  - {type: runtime}\n"
	m["units/cons/alarms.yaml"] = "[]\n"
	if f, _ := Check(repo(t, m)); len(f) != 0 {
		t.Fatalf("%v", f)
	}
}

func TestFindingsAreCappedAndCleaned(t *testing.T) {
	m := goodRepo()
	var b strings.Builder
	for i := 0; i < 300; i++ {
		b.WriteString("k" + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + ": {tls: /x}\n")
	}
	m["units/cons/nautilus.yaml"] = b.String()
	f, _ := Check(repo(t, m))
	if len(f) > maxFindings+1 {
		t.Fatalf("%d findings", len(f))
	}
	m["units/cons/nautilus.yaml"] = "tls: \"/x\\u202e\\u0007evil\"\n"
	f, _ = Check(repo(t, m))
	for _, x := range f {
		if strings.ContainsAny(x.Message, "\u202e\a") {
			t.Fatalf("not cleaned: %q", x.Message)
		}
	}
}

func TestAssignedUnits(t *testing.T) {
	a, err := AssignedUnits(repo(t, goodRepo()))
	if err != nil || !a["prod"] || !a["cons"] || len(a) != 2 {
		t.Fatalf("%v %v", a, err)
	}
	if _, err := AssignedUnits(repo(t, map[string]string{"system.yaml": "version: 9\n"})); err == nil {
		t.Fatal("a bad system.yaml gave an assignment")
	}
}

// unowned-input: the repro. A tag file declares role: input and the unit has
// only the memory driver; naut check and naut test pass, naut run faults.
func unownedRepo(driver string) map[string]string {
	return map[string]string{
		"system.yaml": "version: 1\ninstances: [{name: a}]\nassign: [{unit: scada, on: a}]\n",
		"units/scada/nautilus.yaml": "name: scada\n" + driver +
			"tags:\n  - { name: Inline, role: input, type: REAL }\ntag-files: [tags/modbus.yaml]\n",
		"units/scada/tags/modbus.yaml": "- { name: FM1_FlowLps, role: input, type: REAL }\n- { name: Ok, role: state, init: 0 }\n",
	}
}

func TestUnownedInputWarns(t *testing.T) {
	for _, drv := range []string{"", "driver:\n  type: memory\n", "drivers:\n  - { type: memory }\n"} {
		fs, err := Check(repo(t, unownedRepo(drv)))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, f := range fs {
			if f.ID != IDUnownedInput || !f.Warning || f.Unit != "scada" {
				t.Fatalf("%q: unexpected %v", drv, f)
			}
			n++
		}
		if n != 2 || Errors(fs) != 0 {
			t.Fatalf("%q: want 2 warnings and no errors, got %v", drv, fs)
		}
		if fs[0].File == "" {
			t.Fatal("no file")
		}
	}
}

func TestUnownedInputQuietWhenADriverMayOwn(t *testing.T) {
	for _, drv := range []string{
		"driver:\n  type: runtime\n",
		"driver:\n  type: sparkplug-host\n  group-id: Water\n  manifest: m.yaml\n",
		"drivers:\n  - { type: memory }\n  - { type: modbus }\n",
	} {
		fs, _ := Check(repo(t, unownedRepo(drv)))
		for _, f := range fs {
			if f.ID == IDUnownedInput {
				t.Fatalf("%q: %v", drv, f)
			}
		}
	}
}

func TestAnAddedUnitIsAssigned(t *testing.T) {
	files := goodRepo()
	files["system.yaml"] = "version: 1\ninstances: [{name: a}, {name: b}]\nroles: [{role: builder, on: a}]\nassign: [{unit: prod, on: a},{unit: cons, on: b}]\n"
	files["units/spare/nautilus.yaml"] = "name: spare\n"
	dir := repo(t, files)
	for _, c := range []struct {
		added []string
		want  int
	}{
		{nil, 0},                      // it was there before
		{[]string{"cons", "prod"}, 0}, // on any instance
		{[]string{"spare", "cons"}, 1},
		{[]string{"gone"}, 0},
	} {
		fs, err := CheckChange(dir, Change{Added: c.added})
		if err != nil || Errors(fs) != c.want || len(fs) != c.want {
			t.Errorf("%v: %v %v", c.added, fs, err)
		}
		if c.want == 1 && (fs[0].ID != IDUnassigned || fs[0].File != "system.yaml" || !strings.Contains(fs[0].Message, "add { unit: spare, on: <instance> } under assign (instances: a, b)")) {
			t.Errorf("%v", fs)
		}
	}
}

func TestATagFileNamedAgainIsReadOnce(t *testing.T) {
	r := goodRepo()
	r["units/prod/nautilus.yaml"] = strings.Replace(prodYAML, "[tags/more.yaml]", "[tags/more.yaml, ./tags/more.yaml]", 1)
	r["units/prod/tags/more.yaml"] = "- { name: Extra, role: input }\n"
	if n := ids(t, repo(t, r))[IDUnownedInput]; n != 1 {
		t.Errorf("%d findings for one tag", n)
	}
}
