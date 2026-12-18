package builder

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"
)

// body is n characters as a made-up key has them: no piece of it is a word.
func body(n int) string { return strings.Repeat("FAKE0fake1", n/10+1)[:n] }

// splitKeys are made-up keys, one for each of splitPatterns, and how many
// characters their prefix has.
var splitKeys = map[string]struct {
	key    string
	prefix int
}{
	"anthropic":           {"sk-" + "ant-api03-" + body(95), 7},
	"cuttle":              {"cuttle_" + "pat_" + body(43), 11},
	"aws":                 {"AKIA" + "FAKE2FAKE3FAKE45", 4},
	"github":              {"ghp" + "_" + body(36), 4},
	"github fine-grained": {"github_" + "pat_" + body(82), 11},
	"slack":               {"xox" + "b-123456789012-123456789012-" + body(24), 5},
	"openai":              {"sk-" + "proj-" + body(120), 8},
	"openai, old":         {"sk-" + body(20) + "T3Blbk" + "FJ" + body(20), 3},
	"jwt":                 {"eyJ" + "hbGciOiJIUzI1NiJ9." + "eyJ" + "zdWIiOiJGQUtFIn0." + body(43), 3},
	"a key's base64":      {"MIIEoA" + "IBAAKCAQEA" + body(60), 6},
}

// A key with one break in it is known wherever the break is, its prefix
// included, or else one side of it is a key by itself.
func TestSplitKeyOneBreak(t *testing.T) {
	for name, k := range splitKeys {
		for _, gap := range []string{"\n", " ", "\t", "\r\n  ", " "} {
			for i := 1; i < len(k.key); i++ {
				text := "The key is " + k.key[:i] + gap + k.key[i:] + " for the pump."
				if !holdsKey(text) {
					t.Errorf("%s at %d: %q", name, i, text)
				}
			}
		}
	}
	for _, re := range splitPatterns {
		n := 0
		for _, k := range splitKeys {
			if re.MatchString(k.key) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d keys for %s", n, re)
		}
	}
	if len(splitKeys) != len(splitPatterns) {
		t.Errorf("%d keys, %d patterns", len(splitKeys), len(splitPatterns))
	}
}

func TestSplitKeyMoreBreaks(t *testing.T) {
	for name, k := range splitKeys {
		for _, n := range []int{5, 8, 16} {
			text := string(bytes.Join(slices.Collect(slices.Chunk([]byte(k.key), n)), []byte("\n")))
			if len(text) <= len(k.key) || !holdsKey(text) {
				t.Errorf("%s in pieces of %d: %q", name, n, text)
			}
		}
	}
	for _, text := range []string{
		"-----BEGIN PRIVATE\nKEY-----", "-----BEGIN  RSA\tPRIVATE KEY-----", "-----END PRIVATE\nKEY-----",
		"Authorization: Bearer\n" + body(30), "bearer:\n  " + body(30),
		"sk-" + "ant-api03-\nAb3dEf\nplant\nQ7rT9x2Z", // one piece is a word by chance
		strings.Repeat("sk-ant- is how the first of them starts, and ", 49) + "sk-" + "ant-api03-\n" + body(19),
		"sk-ant- is not like " + "sk-" + "ant-api03-\n" + body(19), // the words after the first reach into the second
	} {
		if !holdsKey(text) {
			t.Errorf("%q", text)
		}
	}
}

// What still passes, as the MCP tool docs say: a last piece that reads as a
// word, and a key after many that only look like the start of one.
func TestSplitKeyNotCaught(t *testing.T) {
	for _, text := range []string{
		"AKIA" + "FAKE2FAKE3FA\nKE", "AKIA" + "FAKE2FAK\nEFAKEFAK",
		"ghp" + "_" + body(34) + "\nak",
		strings.Repeat("sk-ant- is how the first of them starts, and ", 50) + "sk-" + "ant-api03-\n" + body(19),
	} {
		if holdsKey(text) {
			t.Errorf("caught now, so say so: %q", text)
		}
	}
}

// Sentences that name a prefix are no keys, however their words run on.
func TestSplitKeyLeavesProse(t *testing.T) {
	for _, text := range []string{
		"a cuttle_rt_ token is the runner's and the cuttle_pat_ ones are for people",
		"Keys start with sk-ant- and go on with letters and digits after that",
		"The prefix sk-ant-api03- is followed by the key itself, which nobody may paste here",
		"The prefix sk-ant-api03- is followed by 95 characters or so",
		"rotate the sk-ant-api03- one in vault-2 and the ops-team-3 one too",
		"the sk-ant-oat01- in vault-2 and B-7 are old",
		"mark risk-ant-17 B-7 C-9 D-11 E-13 as done",
		"ASIA PACIFIC REGION 2 PLANTS and AKIA KEYS FOR PLANT 3 ARE ROTATED",
		"look for ghp_ and github_pat_ in the repository history before you make it public again, please",
		"the task-proj- prefix names every project's tasks and subtasks alike",
		"a JWT starts with eyJ and has two dots in it. eyJ also starts its second part. Then comes the signature",
		"sk-proj- and sk-admin- keys are OpenAI's and belong in the vault",
		"token " + "sk-ant-" + "oat01-access-value here\"), 0o644)",
		`{"text":"Looking at ` + "sk-ant-" + `api03-abcdefghijk now."},{"type":"tool_use"}`,
		"the bearer\nsigns the delivery note",
		`the gateway sets it with req.Header.Set("Authorization", "Bearer "+a.systemAccessToken)`,
		strings.Repeat("Trip the pump on high level and raise an alarm.\n", 50),
	} {
		if holdsKey(text) {
			t.Errorf("%q", text)
		}
	}
}

// However an agent's text is made, the check ends soon. Four times what is
// taken, so that a cost that grows with the square of it shows.
func TestSplitKeyCost(t *testing.T) {
	for _, s := range []string{"eyJ", "eyJ ", "eyJab cd ef ", "sk-ant- a b ", "sk-ant-", "-----", "MII IBAAKC ", "a "} {
		text := strings.Repeat(s, 4*maxRequestText/len(s))
		for _, tail := range []string{"", ".eyJ" + body(10) + "." + body(20)} {
			t0 := time.Now()
			holdsKey(text[:len(text)-len(tail)] + tail)
			if d := time.Since(t0); d > 30*time.Second {
				t.Errorf("%q %q: %s", s, tail, d)
			}
		}
	}
}
