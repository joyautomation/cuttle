package builder

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// keyPatterns are the shapes of a key or token (the MCP tool
// docs list them for people). Each wants a body
// after its prefix, so the bare word "sk-ant" or a "Bearer <token>"
// placeholder in prose does not match. They are known prefixes only: nothing
// here guesses from how random a string looks, and nothing is decoded. A
// pattern that hits ordinary plant files doesn't belong here: the flag would
// soon be ignored, and the card would hide program from its reader. A shape
// added here belongs in splitPatterns too.
var keyPatterns = []*regexp.Regexp{
	// Anthropic.
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{20,}`),
	// Cuttle: a runner's, a service's and a personal token.
	regexp.MustCompile(`cuttle_(?:rt|svc|pat|inst)_[A-Za-z0-9_-]{16,}`),
	// An OAuth bearer, in a header, or as a name and its value. After a colon or
	// a quote it starts with a letter or digit, which in the code
	// `"Bearer "+a.systemAccessToken` it doesn't.
	regexp.MustCompile("(?i)\\bbearer[\\t\\p{Z}]+[A-Za-z0-9._~+/-]{20,}=*|\\bbearer[\\t\\p{Z}:\"'`]+[A-Za-z0-9][A-Za-z0-9._~+/-]{19,}=*"),
	// AWS: an access key's id, long-lived or temporary. Its secret half has no
	// prefix, but mostly stands beside the id.
	regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z2-7]{16}\b`),
	// GitHub: classic and app tokens, and fine-grained ones.
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{36,}`),
	// Slack: bot, user, app and config tokens. A number follows the prefix in
	// each, which "xoxb-your-token-here" doesn't have.
	regexp.MustCompile(`\b(?:xox[a-z]|xapp)-[0-9][A-Za-z0-9-]{19,}`),
	// OpenAI: project, service account and admin keys, and the old kind, which
	// has the same eight letters in its middle.
	regexp.MustCompile(`\bsk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9]{20}T3BlbkFJ[A-Za-z0-9]{20}`),
	// A signed JWT: two JSON objects ({" is eyJ in base64) and a signature.
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{20,}`),
	// A private key, by its first line or by how its base64 starts.
	pemBegin,
	keyOpening,
}

// pemBegin is a private key's BEGIN line, also in lower case and with four
// dashes, as SSH2 writes it. It takes no more than five at its end: those after
// them are the next marker's. A public certificate is not a secret.
var pemBegin = regexp.MustCompile(`(?i)-{4,} ?BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)? ?-{4,5}`)

// openings is the start of an unencrypted private key's base64, which is the
// same for every key of its kind and differs from a public key's and a
// certificate's. So a key pasted without its BEGIN line is known too. In
// order: OpenSSH; RSA of 1024 bits or more (PKCS #1, then PKCS #8); EC on P-256,
// P-384 and P-521 (PKCS #8, then SEC 1); Ed25519 and X25519; Ed448.
const openings = `(?:b3BlbnNzaC1rZXktdjE|MII[A-Za-z0-9+/]{3}IBAAK[BC]|MII[A-Za-z0-9+/]{3}IBADANBgkqhkiG9w0BAQEF` +
	`|MI[GH][A-Za-z0-9+/]AgEAM[A-Z]{2}GByqGSM49AgEG|(?:MHcCAQEEI|MIGkAgEBBD|MIHcAgEBBE)|MC4CAQAwBQYDK2V[uw]BCIEI|MEcCAQAwBQYDK2VxBDsEO)`

// keyOpening is an opening and the base64 after it, to its end. JSON writes a
// key's line breaks as \n.
var keyOpening = regexp.MustCompile(openings + `(?:[A-Za-z0-9+/]|\\+[rn]){20,}={0,2}`)

// KeyRedacted replaces what the diff card shows in place of a matched string.
const KeyRedacted = "[key-shaped string hidden]"

// keyShapedLine reports whether a line holds a key-shaped string.
func keyShapedLine(s string) bool {
	for _, re := range keyPatterns {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// KeyShapedString reports whether one decoded string holds a key-shaped
// string, by the same patterns the card's text diff hides.
func KeyShapedString(s string) bool { return keyShapedLine(s) }

// redactOther runs a piece of a line through every pattern.
func redactOther(s string) string {
	for _, re := range keyPatterns {
		s = re.ReplaceAllString(s, KeyRedacted)
	}
	return s
}

var pemEnd = regexp.MustCompile(`(?i)-{4,} ?END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)? ?-{4,5}`)

// RedactKeys returns a unified diff with every key-shaped string replaced
// by KeyRedacted, and whether it found one. The card shows this text. A PEM
// private key is hidden from its BEGIN line through its END line, or to the
// end of the hunk when the END line is missing: its base64 body is the secret.
// One without a BEGIN line is hidden as far as keyBody follows it.
func RedactKeys(unified string) (string, bool) { return redactKeys(unified, true) }

// redactKeys is RedactKeys for a diff, or for any other text. Only a diff
// has hunks: in a program's source a line that starts with "@@" ends no
// key, and a line's first character is no prefix to keep.
func redactKeys(text string, diff bool) (string, bool) {
	if !keyShapedLine(text) {
		return text, false
	}
	lines := strings.Split(text, "\n")
	inPEM := false
	var body *keyBody // of a key without a BEGIN, nil outside one
	for i, ln := range lines {
		keep, rest := "", ln // a diff's +, - or space, and the line without it
		if diff && ln != "" && strings.ContainsRune("+- ", rune(ln[0])) {
			keep, rest = ln[:1], ln[1:]
		}
		if body != nil {
			hide, on := body.next(rest)
			if hide {
				lines[i] = keep + KeyRedacted
			}
			if on {
				continue
			}
			body = nil
		}
		if inPEM {
			// Every line up to the hunk's end is body or END, whether or not
			// it carries a diff prefix (+, - or a space).
			if !diff || !strings.HasPrefix(ln, "@@") && !strings.HasPrefix(ln, "diff ") {
				lines[i] = keep + KeyRedacted
				if e := pemEnd.FindStringIndex(rest); e != nil {
					inPEM = false
					lines[i] += redactOther(rest[e[1]:])
				}
				continue
			}
			inPEM = false
		}
		if loc := pemBegin.FindStringIndex(rest); loc != nil {
			lines[i] = keep + redactOther(rest[:loc[0]]) + KeyRedacted
			e := pemEnd.FindStringIndex(rest[loc[1]:])
			inPEM = e == nil
			if e != nil {
				lines[i] += redactOther(rest[loc[1]+e[1]:])
			}
			continue
		}
		body = opens(rest)
		lines[i] = keep + redactOther(rest)
	}
	return strings.Join(lines, "\n"), true
}

// redactChange is RedactKeys for a file whose two versions are known, "" for
// the one that isn't there. A hunk shows a few lines of a file, so one that
// starts inside a PEM block has no BEGIN line to go by. Here the blocks are
// found in the whole old and new file, and their lines are hidden by number in
// every hunk. It ends with ctx.
func redactChange(ctx context.Context, unified, before, after string) (string, error) {
	red, _ := RedactKeys(unified)
	oldPEM, err := pemLines(ctx, before)
	if err != nil {
		return "", err
	}
	newPEM, err := pemLines(ctx, after)
	if err != nil {
		return "", err
	}
	if len(oldPEM)+len(newPEM) == 0 {
		return red, nil
	}
	raw, out := strings.Split(unified, "\n"), strings.Split(red, "\n") // the same lines
	hide := func(i int) {
		out[i] = raw[i][:1] + KeyRedacted
		if e := pemEnd.FindStringIndex(raw[i]); e != nil {
			out[i] += redactOther(raw[i][e[1]:])
		}
	}
	// A change can take the BEGIN and END off a key, or put them on. The
	// version without them doesn't know its own lines of it, but they stand
	// among the other version's: in a run of changed lines that touches a key
	// or a marker, every line that could be a key's is hidden.
	var run []int
	touches := false
	endRun := func() {
		for _, i := range run {
			if touches && pemBody.MatchString(visible(raw[i][1:])) {
				hide(i)
			}
		}
		run, touches = run[:0], false
	}
	inHunk, o, n := false, 0, 0
	for i, ln := range raw {
		if m := hunkHead.FindStringSubmatch(ln); m != nil {
			endRun()
			inHunk = true
			o, _ = strconv.Atoi(m[2])
			n, _ = strconv.Atoi(m[3])
			if m[4] != "" {
				// git puts an earlier line of the file here, to say where
				// the hunk is: it may be a line of the key.
				out[i] = m[1] + " " + KeyRedacted
			}
			continue
		}
		if !inHunk || ln == "" {
			continue
		}
		switch ln[0] {
		case ' ':
			endRun()
			if oldPEM[o] || newPEM[n] {
				hide(i)
			}
			o, n = o+1, n+1
		case '-', '+':
			run = append(run, i)
			v := visible(ln)
			touches = touches || oldPEM[o] || newPEM[n] || pemBegin.MatchString(v) || pemEnd.MatchString(v)
			if ln[0] == '-' {
				if oldPEM[o] {
					hide(i)
				}
				o++
			} else {
				if newPEM[n] {
					hide(i)
				}
				n++
			}
		}
	}
	endRun()
	return strings.Join(out, "\n"), nil
}

var (
	hunkHead = regexp.MustCompile(`^(@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@)(.*)$`)
	// pemBody is a full line of a key's base64, of any width: most tools
	// wrap at 64 or 70, but base64 -w takes any. Its last line can be shorter
	// (pemTail), and a PGP key has a checksum after it (pemSum).
	pemBody = regexp.MustCompile(`^\s*[A-Za-z0-9+/]{14,}={0,2}\s*$`)
	pemTail = regexp.MustCompile(`^\s*[A-Za-z0-9+/]{1,15}={0,2}\s*$`)
	pemSum  = regexp.MustCompile(`^\s*=[A-Za-z0-9+/]{4}\s*$`)
	// pemHeader is a line such as "DEK-Info: ...", which may stand between a
	// BEGIN and the base64.
	pemHeader = regexp.MustCompile(`^\s*[A-Za-z0-9-]+: `)
)

// keyLine is a line with nothing but base64 and what a file puts around each
// line of a long text: a comment mark, quotes, a written-out line break, a comma
// or a sign that joins it to the next. The base64 is its group.
var keyLine = regexp.MustCompile("^\\s*(?:(?:#+\\s*|(?://+|--|[*>;-])\\s+))*[\"'`]*([A-Za-z0-9+/]+)={0,2}(?:\\\\+[rn])*" +
	"(?:[\"'`]+[\\s,;.&+)\\]}\\\\]*|\\s*\\\\)?\\s*$")

// keyBody follows a private key that has no BEGIN line from its first line down.
// Other text can stand on that line, as in "key: MII...". One long name on the
// next line is then more likely program than key, so there a line counts as the
// key's only if its base64 is as wide as the first line's, or if it stands
// right under one that is: the last line is shorter. If the first line is base64
// alone, any line of base64 goes on with it.
type keyBody struct {
	width int  // of the first line's base64
	alone bool // the first line holds nothing else
	full  bool // the line before can have a shorter last line under it
}

// opens is the key whose first line s is, nil if it is none's.
func opens(s string) *keyBody {
	m := keyOpening.FindString(s)
	if m == "" {
		return nil
	}
	if i := strings.IndexAny(m, `\=`); i >= 0 {
		m = m[:i]
	}
	alone := pemBody.MatchString(s)
	return &keyBody{width: len(m), alone: alone, full: alone}
}

// next says whether s, the line after the last one, is to be hidden, and
// whether the key can go on past it.
func (k *keyBody) next(s string) (hide, on bool) {
	if blank(s) {
		k.full = false
		return false, true
	}
	m := keyLine.FindStringSubmatch(s)
	switch {
	case m == nil:
		return false, false
	case len(m[1]) >= k.width || k.alone && pemBody.MatchString(s):
		k.full = true
	case k.full:
		k.full = false
	default:
		return false, false
	}
	return true, true
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// pemLines are the lines of a file's PEM private keys, counted from 1: from a
// BEGIN line down, and from an END line up, as far as each line could be a
// key's. So a BEGIN and an END hide what is between them only if all of it
// could be a key, and two comments that name them hide no line of program from
// the person who approves it. From a line that opens a key's base64, keyBody
// says how far it goes. The BEGIN line itself is for redactKeys, which knows it
// wherever it stands, as it does an opening with other text on its line. No line is read more than a few times, however many markers there
// are, and the scan ends with ctx.
func pemLines(ctx context.Context, text string) (map[int]bool, error) {
	text = visible(text) // a character that shows nothing must not hide a BEGIN
	if !pemBegin.MatchString(text) && !pemEnd.MatchString(text) && !keyOpening.MatchString(text) {
		return nil, ctx.Err()
	}
	lines, hide := strings.Split(text, "\n"), map[int]bool{}
	// body hides line i if it is a full line of base64, and says whether the
	// key can go on past it.
	body := func(i int) bool {
		if i < 0 || i >= len(lines) {
			return false
		}
		if pemBody.MatchString(lines[i]) {
			hide[i+1] = true
			return true
		}
		return blank(lines[i])
	}
	for i := 0; i < len(lines); {
		if i%1024 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		loc := pemBegin.FindStringIndex(lines[i])
		if loc == nil {
			k := opens(lines[i])
			if k != nil && k.alone {
				hide[i+1] = true
			}
			for i++; k != nil && i < len(lines); i++ {
				h, on := k.next(lines[i])
				if !on {
					break
				}
				if h {
					hide[i+1] = true
				}
			}
			continue
		}
		if pemEnd.MatchString(lines[i][loc[1]:]) {
			i++
			continue
		}
		for i++; i < len(lines) && pemHeader.MatchString(lines[i]); {
			i++ // passed over and not hidden: it is no secret, and may be YAML
		}
		for body(i) {
			i++
		}
	}
	for i := len(lines) - 1; i >= 0; {
		if i%1024 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		e, b := pemEnd.FindStringIndex(lines[i]), pemBegin.FindStringIndex(lines[i])
		if e == nil || b != nil && b[0] < e[0] {
			i--
			continue
		}
		hide[i+1] = true
		i--
		if i >= 0 && pemSum.MatchString(lines[i]) {
			hide[i+1] = true
			i--
		}
		// One short word above an END is a key's only under more of the key.
		if i > 0 && pemTail.MatchString(lines[i]) && (pemBody.MatchString(lines[i-1]) || pemBegin.MatchString(lines[i-1])) {
			hide[i+1] = true
			i--
		}
		for body(i) {
			i--
		}
	}
	return hide, nil
}

// hideChange hides every line of a diff, for a file that can't be read whole:
// no one can say which of them are a key's.
func hideChange(unified string) string {
	lines := strings.Split(unified, "\n")
	for i, ln := range lines {
		if ln != "" && strings.ContainsRune("+- @", rune(ln[0])) {
			lines[i] = ln[:1] + KeyRedacted
		}
	}
	return strings.Join(lines, "\n")
}

// hidesChange says whether shown, what the card shows of the diff unified,
// lacks any of a line that the change adds or takes away.
func hidesChange(unified, shown string) bool {
	raw, out, inHunk := strings.Split(unified, "\n"), strings.Split(shown, "\n"), false
	for i, ln := range raw {
		if strings.HasPrefix(ln, "@@") {
			inHunk = true
		} else if inHunk && ln != "" && (ln[0] == '+' || ln[0] == '-') && out[i] != ln {
			return true
		}
	}
	return false
}

// hiddenFlag is the red flag for files of which the card hides a changed line
// and that no flag in has names yet: the key or its markers can be on main
// already, where KeyShaped doesn't look. A person must never approve a line
// they weren't shown without being told. nil if none.
func hiddenFlag(has []store.Flag, hidden []string) *store.Flag {
	var ps []string
	for _, p := range hidden {
		if !slices.ContainsFunc(has, func(f store.Flag) bool { return f.Kind == store.FlagKeyShaped && slices.Contains(f.Paths, p) }) {
			ps = append(ps, p)
		}
	}
	if len(ps) == 0 {
		return nil
	}
	return &store.Flag{Kind: store.FlagKeyShaped, Severity: store.Red,
		Detail: "the card hides lines that this change adds or takes away, since they look like a key or part of one: read the file before you approve", Paths: ps}
}

// KeyShaped is the red flag for a changed file that holds a key-shaped
// string on a line the change adds. It names the files and
// never the string. It is Cuttle's own second check, computed from what it
// received, so a file the runner did upload is caught too. nil if none.
func KeyShaped(diffs []api.FileDiff) *store.Flag {
	var ps []string
	for _, d := range diffs {
		inHunk := false
		for _, ln := range strings.Split(d.Unified, "\n") {
			if strings.HasPrefix(ln, "@@") {
				inHunk = true
			}
			// "+++" is the file header only before the first hunk.
			if strings.HasPrefix(ln, "+") && (inHunk || !strings.HasPrefix(ln, "+++")) && keyShapedLine(ln) {
				ps = append(ps, d.Path)
				break
			}
		}
	}
	if len(ps) == 0 {
		return nil
	}
	return &store.Flag{Kind: store.FlagKeyShaped, Severity: store.Red,
		Detail: "a changed file holds a string shaped like a key or token (an API key or token of a known maker, a bearer, a private key): read the file, and treat the secret as leaked if it is real. The card hides what Cuttle knows of it, so part of a key can still show", Paths: ps}
}
