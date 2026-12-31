package builder

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// Made-up strings, none a real key.
var fakeKeys = map[string]string{
	"anthropic": "sk-ant-api03-" + "FAKEFAKEFAKEFAKEFAKE0123",
	"runner":    "cuttle_rt_" + "FAKEFAKEFAKEFAKE0123",
	"service":   "cuttle_svc_" + "FAKEFAKEFAKEFAKE0123",
	"instance":  "cuttle_inst_" + "FAKEFAKEFAKEFAKE0123",
	"personal":  "cuttle_pat_" + "FAKEFAKEFAKEFAKE0123",
	"bearer":    "Authorization: Bearer " + "fakefakefake0123456789.fake",
	"pem":       "-----BEGIN OPENSSH PRIVATE KEY-----",

	"bearer, a name and value":   `"Bearer": "` + "fakefakefake0123456789.fake" + `"`,
	"bearer, a no-break space":   "Bearer\u00a0" + "fakefakefake0123456789.fake",
	"bearer, starts with -":      "Bearer -" + "fakefakefake0123456789.fake",
	"bearer, starts with _":      "Bearer _" + "fakefakefake0123456789.fake",
	"bearer, starts with +":      "Bearer +" + "fakefakefake0123456789.fake",
	"bearer, starts with /":      "Bearer /" + "fakefakefake0123456789.fake",
	"bearer, starts with .":      "Bearer ." + "fakefakefake0123456789.fake",
	"bearer, starts with ~":      "Bearer ~" + "fakefakefake0123456789.fake",
	"pem, lower case":            "-----begin private " + "key-----",
	"pem, SSH2's four dashes":    "---- BEGIN SSH2 ENCRYPTED PRIVATE " + "KEY ----",
	"pem, no space, four dashes": "----BEGIN PRIVATE " + "KEY----",
	"aws":                        "AKIA" + "FAKEFAKEFAKE2345",
	"aws, temporary":             "ASIA" + "FAKEFAKEFAKE2345",
	"github":                     "ghp_" + strings.Repeat("FAKE", 9),
	"github app":                 "ghs_" + strings.Repeat("FAKE", 9),
	"github fine-grained":        "github_" + "pat_" + strings.Repeat("FAKE", 5) + "0a_" + strings.Repeat("FAKE", 14),
	"slack bot":                  "xox" + "b-123456789012-123456789012-" + strings.Repeat("FAKE", 6),
	"slack app":                  "xap" + "p-1-A0FAKEFAKE-1234567890-" + strings.Repeat("fake", 8),
	"openai":                     "sk-" + "proj-" + strings.Repeat("FAKE", 12),
	"openai, service":            "sk-" + "svcacct-" + strings.Repeat("FAKE", 12),
	"openai, old":                "sk-" + strings.Repeat("FAKE", 5) + "T3Blbk" + "FJ" + strings.Repeat("FAKE", 5),
	"jwt":                        "eyJ" + "hbGciOiJIUzI1NiJ9." + "eyJ" + "zdWIiOiJGQUtFIn0." + strings.Repeat("FAKE", 10),
	// How the base64 of each kind of private key starts: seen on keys that
	// openssl and ssh-keygen made, which are gone.
	"openssh body":   "b3BlbnNzaC1r" + "ZXktdjEA" + strings.Repeat("FAKE", 8),
	"rsa body":       "MIIEoA" + "IBAAKCAQEA" + strings.Repeat("FAKE", 8),
	"rsa 1024 body":  "MIICXQ" + "IBAAKBgQ" + strings.Repeat("FAKE", 8),
	"pkcs8 rsa body": "MIIJQg" + "IBADANBgkqhkiG9w0BAQEFAASC" + strings.Repeat("FAKE", 8),
	"pkcs8 ec body":  "MIGHAgEA" + "MBMGByqGSM49AgEGCCqG" + strings.Repeat("FAKE", 8),
	"pkcs8 384 body": "MIG2AgEA" + "MBAGByqGSM49AgEGBSuB" + strings.Repeat("FAKE", 8),
	"ec body":        "MHcCAQ" + "EEI" + strings.Repeat("FAKE", 10),
	"ec 384 body":    "MIGkAg" + "EBBDD" + strings.Repeat("FAKE", 10),
	"ec 521 body":    "MIHcAg" + "EBBEIA" + strings.Repeat("FAKE", 10),
	"ed25519 body":   "MC4CAQ" + "AwBQYDK2VwBCIEI" + strings.Repeat("FAKE", 10),
	"x25519 body":    "MC4CAQ" + "AwBQYDK2VuBCIEI" + strings.Repeat("FAKE", 10),
	"ed448 body":     "MEcCAQ" + "AwBQYDK2VxBDsEO" + strings.Repeat("FAKE", 10),
}

func plus(line string) string { return "@@ -0,0 +1 @@\n+" + line + "\n" }

func TestKeyShapedEachPattern(t *testing.T) {
	for name, k := range fakeKeys {
		d := []api.FileDiff{{Path: "units/x/notes.md", Unified: plus("token = " + k)}, {Path: "units/x/clean.st", Unified: plus("x := 1;")}}
		f := KeyShaped(d)
		if f == nil || f.Kind != store.FlagKeyShaped || f.Severity != store.Red || strings.Join(f.Paths, ",") != "units/x/notes.md" {
			t.Errorf("%s: %+v", name, f)
			continue
		}
		if strings.Contains(f.Detail, k) || strings.Contains(f.Detail, "FAKEFAKE") {
			t.Errorf("%s: the flag echoes the secret: %q", name, f.Detail)
		}
		red, hit := RedactKeys(d[0].Unified)
		if !hit || strings.Contains(red, "FAKEFAKE") || strings.Contains(red, "fakefakefake") || strings.Contains(strings.ToUpper(red), "PRIVATE KEY") || !strings.Contains(red, KeyRedacted) {
			t.Errorf("%s: redacted %q", name, red)
		}
	}
}

// Every pattern has a key of its own above: one that no other pattern knows.
func TestEachPatternIsNeeded(t *testing.T) {
	for _, re := range keyPatterns {
		if !slices.ContainsFunc(slices.Collect(maps.Values(fakeKeys)), func(k string) bool {
			return re.MatchString(k) && !slices.ContainsFunc(keyPatterns, func(x *regexp.Regexp) bool { return x != re && x.MatchString(k) })
		}) {
			t.Errorf("no key for %s", re)
		}
	}
}

func TestKeyShapedCleanNegative(t *testing.T) {
	clean := []string{
		"the sk-ant prefix is what Anthropic keys start with",
		"export ANTHROPIC=sk-ant-<key>",
		"send Authorization: Bearer <token> to the server",
		"a cuttle_rt_ token is the runner's",
		"a cuttle_svc_ token is a service's, a cuttle_pat_ one a person's",
		"cuttle_xx_FAKEFAKEFAKEFAKE0123 is no token of ours",
		"-----BEGIN CERTIFICATE-----",
		"Bearer short",
		"bearer: the person who holds it",
		"bearer = request.headers.authorization",
		`req.Header.Set("Authorization", "Bearer "+a.systemAccessToken)`,
		`headers: {Authorization: 'Bearer '+session.accessToken.value}`,
		"ASIA PACIFIC REGION 2",
		"AKIA" + "FAKEFAKEFAKE0189",     // digits that an AWS id doesn't have
		"AKIA" + "FAKEFAKEFAKE23456789", // too long for an AWS id
		"XAKIA" + "FAKEFAKEFAKE2345",
		"ghp_short, github_pat_short",
		"xoxb-your-token-goes-here-please",
		"the task-proj-" + strings.Repeat("long-name-", 4),
		"class=\"sk-" + strings.Repeat("a", 48) + "\"",
		"eyJhbGciOiJIUzI1NiJ9 is a header alone",
		"---- BEGIN PUBLIC KEY ----",
		"--- begin private key handling ---",
		// The public halves, and a certificate.
		"MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAFAKEFAKEFAKEFAKE",
		"MIIBCgKCAQEAFAKEFAKEFAKEFAKEFAKEFAKEFAKE",
		"MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEFAKEFAKEFAKEFAKE",
		"MCowBQYDK2VwAyEAFAKEFAKEFAKEFAKEFAKEFAKEFAKE",
		"MIIC+TCCAeGgAwIBAgIUFAKEFAKEFAKEFAKEFAKEFAKEFAKE",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFAKEFAKEFAKEFAKEFAKE",
	}
	for _, c := range clean {
		if f := KeyShaped([]api.FileDiff{{Path: "a.md", Unified: plus(c)}}); f != nil {
			t.Errorf("flagged %q", c)
		}
		if got, hit := RedactKeys(plus(c)); hit || got != plus(c) {
			t.Errorf("redacted %q", c)
		}
	}
}

// Only a line the change adds counts: a context or removed line is main's.
func TestKeyShapedOnlyAddedLines(t *testing.T) {
	k := fakeKeys["anthropic"]
	if f := KeyShaped([]api.FileDiff{{Path: "a.md", Unified: "@@ -1,2 +1,2 @@\n " + k + "\n-" + k + "\n+ok\n"}}); f != nil {
		t.Errorf("flagged a context/removed line: %+v", f)
	}
}

// The scan is wired into both flag paths; removing it fails here.
func TestKeyShapedWired(t *testing.T) {
	d := []api.FileDiff{{Path: "units/x/a.st", Unified: plus(fakeKeys["runner"])}}
	x := store.Request{}
	round := store.Round{Kind: store.RoundRebase}
	fl := rebaseFlags(x, []string{"units/x/a.st"}, d, nil, nil, nil, "", nil, round, nil)
	if !flagged(fl, store.FlagKeyShaped) {
		t.Errorf("rebase flags: %+v", fl)
	}
}

const fakePEMBody = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQFAKEFAKEFAKE"

// A PEM block is hidden from BEGIN through END, body lines included, and the
// lines after it are left alone.
func TestRedactKeysPEMBlock(t *testing.T) {
	u := "@@ -0,0 +1,6 @@\n+keep before\n+-----BEGIN RSA PRIVATE KEY-----\n+" + fakePEMBody + "\n+" + fakePEMBody + "\n+-----END RSA PRIVATE KEY-----\n+keep after\n"
	red, hit := RedactKeys(u)
	if !hit || strings.Contains(red, "FAKE") || strings.Contains(red, "MIIE") || strings.Contains(red, "PRIVATE KEY") {
		t.Fatalf("body shown: %q", red)
	}
	if !strings.Contains(red, "+keep before\n") || !strings.Contains(red, "+keep after\n") {
		t.Errorf("neighbours lost: %q", red)
	}
	// No END line: through the end of the hunk, not into the next one.
	u = "@@ -0,0 +1,3 @@\n+-----BEGIN PRIVATE KEY-----\n+" + fakePEMBody + "\n+" + fakePEMBody + "\n@@ -9 +9 @@\n+after\n"
	red, _ = RedactKeys(u)
	if strings.Contains(red, "FAKE") || !strings.Contains(red, "@@ -9 +9 @@\n+after\n") {
		t.Errorf("unterminated: %q", red)
	}
}

// A private key without its BEGIN line is hidden from its first line as far as
// it is base64, also in a hunk that starts inside it; a word in quotes is not
// taken for the start of one that goes on.
func TestRedactKeysWithoutBEGIN(t *testing.T) {
	first := fakeKeys["rsa body"] + strings.Repeat("A", 16)
	body := "SECRET" + strings.Repeat("A", 58)
	file := "keep := 1;\n" + first + "\n" + strings.Repeat(body+"\n", 9) + "SECRETend==\nkeep := 2;\n"
	u := gitDiff(t, "", file)
	red, hit := RedactKeys(u)
	if !hit || strings.Contains(red, "SECRET") || strings.Contains(red, "FAKE") || !strings.Contains(red, "+keep := 1;\n") || !strings.Contains(red, "+keep := 2;\n") {
		t.Errorf("%s", red)
	}
	after := strings.Replace(file, "SECRETend==\nkeep := 2;", "SECRETend==\nkeep := 3;", 1)
	if red := hidden(t, gitDiff(t, file, after), file, after); strings.Contains(red, "SECRET") || !strings.Contains(red, "+keep := 3;") {
		t.Errorf("a hunk inside it: %s", red)
	}
	quoted := "@@ -0,0 +1,2 @@\n+key = '" + first + "'\n+EmergencyStopActive\n"
	if red, _ := RedactKeys(quoted); strings.Contains(red, "FAKE") || !strings.Contains(red, "+EmergencyStopActive\n") {
		t.Errorf("in quotes: %s", red)
	}
}

// layouts are a key without its BEGIN line as files hold it, made from its
// lines. The line of program after it is always shown.
var layouts = map[string]func(ls []string) string{
	"alone":             func(ls []string) string { return strings.Join(ls, "\n") },
	"CRLF":              func(ls []string) string { return strings.Join(ls, "\r\n") + "\r" },
	"a blank between":   func(ls []string) string { return strings.Join(ls[:len(ls)-1], "\n\n") + "\n" + ls[len(ls)-1] },
	"YAML block":        func(ls []string) string { return "key: |\n  " + strings.Join(ls, "\n  ") },
	"in a sentence":     func(ls []string) string { return "the key is " + strings.Join(ls, "") + " for now" },
	"after a name":      func(ls []string) string { return "key: " + strings.Join(ls, "\n") },
	"a string":          func(ls []string) string { return `key = "` + strings.Join(ls, "\n") + `"` },
	"three quotes":      func(ls []string) string { return `key = """` + strings.Join(ls, "\n") + `"""` },
	"lines in quotes":   func(ls []string) string { return `"` + strings.Join(ls, "\"\n\"") + `"` },
	"joined strings":    func(ls []string) string { return `key := "` + strings.Join(ls, "\\n\" +\n\t\"") + `"` },
	"a list":            func(ls []string) string { return `key = ["` + strings.Join(ls, "\",\n  \"") + `"]` },
	"# comment":         func(ls []string) string { return "# " + strings.Join(ls, "\n# ") },
	"// comment":        func(ls []string) string { return "// key: " + strings.Join(ls, "\n// ") },
	"lines go on":       func(ls []string) string { return strings.Join(ls, "\\\n") },
	"a comment after":   func(ls []string) string { return ls[0] + " # key\n" + strings.Join(ls[1:], "\n") },
	"JSON":              func(ls []string) string { return `{"key": "` + strings.Join(ls, `\n`) + `\n"}` },
	"JSON inside JSON":  func(ls []string) string { return `"{\"key\": \"` + strings.Join(ls, `\\n`) + `\"}"` },
	"its lines in JSON": func(ls []string) string { return `"` + strings.Join(ls, "\\n\",\n\"") + `"` },
}

// bareKey is a made-up RSA key's 26 lines. Each but the first starts with
// SECRET, but for the last wide one, which starts as a comment does: base64 has
// a "/".
func bareKey() []string {
	ls := []string{wideLine(fakeKeys["rsa body"], 64)}
	for range 24 {
		ls = append(ls, wideLine("SECRET", 64))
	}
	ls[24] = wideLine("//SECRET", 64)
	return append(ls, "SECRETend+Q==")
}

// However a file holds a key without its BEGIN line, none of it is shown: not
// in program's source, in a diff, on the card or to an agent, nor in a hunk that
// starts inside it. The program around it is.
func TestRedactKeysLayouts(t *testing.T) {
	for name, f := range layouts {
		const tail = "\nkeep%d := 2;\nEmergencyStopActive\n"
		ls := bareKey()
		before := "keep0 := 1;\n" + f(ls) + strings.ReplaceAll(tail, "%d", "1")
		added := gitDiff(t, "", before)
		src, _ := redactKeys(before, false)
		diff, _ := RedactKeys(added)
		shown := map[string]string{
			"source": src, "a diff": diff, "the card": hidden(t, added, "", before),
			"an agent's source": Words(before, false), "an agent's diff": Words(added, true),
		}
		for who, s := range shown {
			if strings.Contains(s, "SECRET") || strings.Contains(s, "AAAA") || strings.Contains(s, "FAKE") {
				t.Errorf("%s, %s is shown a key:\n%s", name, who, s)
			}
			for _, w := range []string{"keep0 := 1;", "keep1 := 2;", "EmergencyStopActive"} {
				// The card hides any line that could be a key's where the
				// change adds one with the key (redactChange).
				if !strings.Contains(s, w+"\n") && (who != "the card" || w != "EmergencyStopActive") {
					t.Errorf("%s, %s isn't shown %q:\n%s", name, who, w, s)
				}
			}
			if strings.Count(s, "\n") != strings.Count(map[bool]string{true: before, false: added}[strings.HasSuffix(who, "source")], "\n") {
				t.Errorf("%s, %s: lines lost:\n%s", name, who, s)
			}
		}
		ls[12], ls[25] = wideLine("SECRETnew", 64), "SECRETnew=="
		after := "keep0 := 1;\n" + f(ls) + strings.ReplaceAll(tail, "%d", "3")
		if s := hidden(t, gitDiff(t, before, after), before, after); strings.Contains(s, "SECRET") || strings.Contains(s, "AAAA") || !strings.Contains(s, "\n+keep3 := 2;\n") {
			t.Errorf("%s, a change inside it:\n%s", name, s)
		}
	}
}

// Where a key without its BEGIN line ends, and what its lines can be.
func TestAKeysLines(t *testing.T) {
	ls := bareKey()
	key, narrow := strings.Join(ls, "\n"), wideLine("SECRET", 40)
	for name, c := range map[string]struct{ text, shown string }{
		"one short line is its last":     {key + "\nELSE\n", "ELSE"},
		"also in quotes":                 {layouts["lines in quotes"](ls) + "\n\"ELSE\"\n", `"ELSE"`},
		"no short line after a blank":    {strings.Join(ls[:25], "\n") + "\n\nELSE\n", "ELSE"},
		"a key alone, narrower lines":    {ls[0] + "\n" + narrow + "\n" + narrow + "\nSECRETend\nkeep := 1;\n", "keep := 1;"},
		"a character that shows nothing": {ls[0][:20] + "\u200b" + key[20:] + "\nkeep := 1;\n", "keep := 1;"},
	} {
		after := "new := 1;\n" + c.text
		for who, s := range map[string]string{"an agent's source": Words(c.text, false), "the card": hidden(t, gitDiff(t, "", c.text), "", c.text), "a change above it": hidden(t, gitDiff(t, c.text, after), c.text, after)} {
			if strings.Contains(s, "SECRET") || strings.Contains(s, "FAKE") || who == "an agent's source" && !strings.Contains(s, "\n"+c.shown+"\n") {
				t.Errorf("%s, %s:\n%s", name, who, s)
			}
		}
	}
}

// A key with its BEGIN line, each line in quotes: a hunk that starts inside it
// shows none of it.
func TestAQuotedKeyWithItsBEGIN(t *testing.T) {
	ls := append(append([]string{"-----BEGIN RSA PRIVATE " + "KEY-----"}, bareKey()...), "-----END RSA PRIVATE "+"KEY-----")
	before := "key := \"" + strings.Join(ls, "\\n\" +\n\t\"") + "\"\nkeep := 1;\n"
	after := strings.Replace(before, "keep := 1;", "keep := 2;", 1)
	if s := hidden(t, gitDiff(t, before, after), before, after); strings.Contains(s, "SECRET") || !strings.Contains(s, "\n+keep := 2;\n") {
		t.Errorf("%s", s)
	}
}

// What still shows, as the MCP tool docs and the flag say: the rest of a key
// after its first line, where more stands around the lines, or where the next
// one is shorter than the first.
func TestRedactKeysLayoutsNotCaught(t *testing.T) {
	ls := bareKey()
	for name, s := range map[string]string{
		"spaces":         strings.Join(ls, " "),
		"a table":        "| " + strings.Join(ls, " |\n| ") + " |",
		"line numbers":   "1 " + strings.Join(ls, "\n2 "),
		"a shorter line": "key: " + ls[0] + "\nSECRET" + strings.Repeat("A", 40) + "\n",
	} {
		if red, hit := redactKeys(s, false); !hit || strings.Contains(red, "FAKE") {
			t.Errorf("%s: its first line is shown: %s", name, red)
		} else if !strings.Contains(red, "SECRET") {
			t.Errorf("%s is caught now, so say so", name)
		}
	}
}

// Under a key that shares its line with other text, a line of program that is
// one long name is shown, however it is written.
func TestAKeyOnOneLineHidesNoProgram(t *testing.T) {
	first := bareKey()[0]
	for _, key := range []string{"key: " + first, "key = '" + first + "'", `"` + first + `",`, "# " + first, first + " # key", first + `\`} {
		for _, next := range []string{"EmergencyStopActive", `"EmergencyStopActive",`, "# EmergencyStopActive", "ELSE"} {
			text := key + "\n" + next + "\n"
			src, _ := redactKeys(text, false)
			for who, s := range map[string]string{"source": src, "the card": hidden(t, gitDiff(t, "", text), "", text)} {
				if strings.Contains(s, "FAKE") || !strings.Contains(s, next+"\n") {
					t.Errorf("%s, %s", who, s)
				}
			}
		}
	}
}

// Two markers with nothing between them are two: an empty key ends on its
// line, so the END of the next line doesn't end the key after it.
func TestMarkersThatTouch(t *testing.T) {
	begin, end := "-----BEGIN PRIVATE "+"KEY-----", "-----END PRIVATE "+"KEY-----"
	secret := wideLine("SECRET", 64)
	for _, text := range []string{
		begin + end + "\n" + end + " " + begin + "\n" + secret + "\n" + end + "\nkeep\n",
		begin[:len(begin)-1] + end + "\n" + end + " " + begin + "\n" + secret + "\n" + end + "\nkeep\n",
	} {
		if s, _ := redactKeys(text, false); strings.Contains(s, "SECRET") || !strings.HasSuffix(s, "\nkeep\n") {
			t.Errorf("%s", s)
		}
	}
}

// A marker can have four dashes, and a removed line starts with one more: it
// is still shown as removed.
func TestRedactKeysKeepsTheSign(t *testing.T) {
	for _, begin := range []string{"-----BEGIN PRIVATE " + "KEY-----", "----BEGIN PRIVATE " + "KEY----"} {
		u := "@@ -1,3 +0,0 @@\n-" + begin + "\n-" + fakePEMBody + "\n-" + strings.Replace(begin, "BEGIN", "END", 1) + "\n"
		if red, _ := RedactKeys(u); red != "@@ -1,3 +0,0 @@\n"+strings.Repeat("-"+KeyRedacted+"\n", 3) {
			t.Errorf("%s: %q", begin, red)
		}
	}
}

// "++sk-ant-..." is "+++sk-ant-..." in a diff: a hunk line, not the header.
func TestKeyShapedPlusPlusLine(t *testing.T) {
	u := "--- a/x\n+++ b/x\n@@ -0,0 +1 @@\n+++" + fakeKeys["anthropic"] + "\n"
	if KeyShaped([]api.FileDiff{{Path: "x", Unified: u}}) == nil {
		t.Error("missed a line starting ++")
	}
}

// The service wires both: the flag is stored at gating time and the card
// never carries the secret. Deleting the toGating call or the detail()
// redaction fails here.
func TestKeyShapedThroughService(t *testing.T) {
	e, s := svcSetup(t, `mkdir -p units/lift && printf '%s\n' '-----BEGIN RSA PRIVATE KEY-----' '`+fakePEMBody+`' '-----END RSA PRIVATE KEY-----' > units/lift/notes.md
`)
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	r := e.want(res.ID, store.Review)
	if !flagged(r.Flags, store.FlagKeyShaped) {
		t.Errorf("no key-shaped flag: %+v", r.Flags)
	}
	d, err := s.Get(e.ctx, front, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(d)
	if strings.Contains(string(raw), "FAKEFAKE") || strings.Contains(string(raw), "MIIE") || !strings.Contains(string(raw), KeyRedacted) {
		t.Errorf("the card carries the secret or no redaction: %s", raw)
	}
}

// A key on the same line as a PEM BEGIN or END is hidden too.
func TestRedactKeysSameLineAsPEM(t *testing.T) {
	k := fakeKeys["anthropic"]
	u := "@@ -0,0 +1,3 @@\n+" + k + " -----BEGIN PRIVATE KEY-----\n+" + fakePEMBody + "\n+-----END PRIVATE KEY----- " + k + "\n+" + k + "\n"
	red, hit := RedactKeys(u)
	if !hit || strings.Contains(red, "FAKE") || strings.Contains(red, "sk-ant") {
		t.Errorf("shown: %q", red)
	}
	one := "@@ -0,0 +1 @@\n+" + k + " -----BEGIN PRIVATE KEY----- x -----END PRIVATE KEY----- " + fakeKeys["runner"] + "\n"
	if red, _ := RedactKeys(one); strings.Contains(red, "FAKE") || strings.Contains(red, "sk-ant") || strings.Contains(red, "cuttle_rt") {
		t.Errorf("one line: %q", red)
	}
}
