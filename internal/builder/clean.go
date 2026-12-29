package builder

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// Caps on what a person sends (control characters stripped,
// length capped). Lengths are in runes.
const (
	maxRequestText = 20000
	maxCommentText = 10000
	maxAnswerText  = 4000
	maxReasonText  = 2000
	maxTitle       = 80
	maxPage        = 500
	maxQuery       = 500
	maxElement     = 200
	maxFile        = 300
	maxAttachName  = 200
	maxEventText   = 4000
)

// The view's bounds.
const (
	minView, maxView = 200, 4000
	maxScroll        = 100000
	minDPR, maxDPR   = 0.5, 4.0
	maxPoint         = maxScroll + maxView // a click is in page coordinates
)

// cleanText strips control characters (keeping newlines and tabs when
// multi is set; CR LF becomes LF), makes the text valid UTF-8, trims it, and
// caps it at max runes.
func cleanText(s string, max int, multi bool) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= max {
			break
		}
		switch {
		case multi && (r == '\n' || r == '\t'):
		case unicode.IsControl(r), r == ' ', r == ' ', unicode.Is(unicode.Cf, r) && r != '‍':
			// C0, C1, line separators, and format characters such as
			// bidi overrides (ZWJ stays: emoji need it).
			if !multi {
				r = ' '
			} else {
				continue
			}
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// title is the request's first non-empty line, capped.
func title(text string) string {
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return cleanText(l, maxTitle, false)
		}
	}
	return ""
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// cleanWhere rebuilds the server's Where from what the browser sent. The
// caller sets Instance and Unit (never the browser's). Page must be a
// rooted path, because a later render loads the unit listener's own origin
// + page + query; anything that could steer that URL elsewhere is refused.
func cleanWhere(in api.WhereInput) (store.Where, error) {
	page := cleanText(in.Page, maxPage, false)
	if page == "" {
		page = "/"
	}
	if !safePage(page) {
		return store.Where{}, verr("where.page must be a path on the unit, such as /pumps")
	}
	w := store.Where{
		Page:    page,
		Element: cleanText(in.Element, maxElement, false),
		File:    cleanText(in.File, maxFile, false),
	}
	// The query is capped and kept only if it is plain query characters
	// (the overlay may cut a %XX in half at 500; that is harmless). One
	// that isn't is dropped, not refused: the request still counts.
	if q := strings.TrimPrefix(cleanText(in.Query, maxQuery, false), "?"); q != "" && queryChars.MatchString(q) {
		w.Query = "?" + q
	}
	// A point is both coordinates or neither.
	if in.X != nil && in.Y != nil {
		x, y := clampInt(*in.X, 0, maxPoint), clampInt(*in.Y, 0, maxPoint)
		w.X, w.Y = &x, &y
	}
	if in.VW != 0 {
		w.VW = clampInt(in.VW, minView, maxView)
	}
	if in.VH != 0 {
		w.VH = clampInt(in.VH, minView, maxView)
	}
	w.SX = clampInt(in.SX, 0, maxScroll)
	w.SY = clampInt(in.SY, 0, maxScroll)
	if in.DPR != 0 {
		d := in.DPR
		if d != d || d < minDPR { // NaN or too small
			d = minDPR
		}
		if d > maxDPR {
			d = maxDPR
		}
		w.DPR = d
	}
	return w, nil
}

var queryChars = regexp.MustCompile(`^[A-Za-z0-9\-._~!$&'()*+,;=:@%/?\[\]]*$`)

var pageChars = regexp.MustCompile(`^/[A-Za-z0-9\-._~!$&'()*+,;=:@%/\[\]]*$`)

// safePage reports whether p is a rooted path that can't name another
// origin: it starts with one "/", and has no "\", "?", "#", spaces or
// dot segments.
func safePage(p string) bool {
	if !pageChars.MatchString(p) || strings.HasPrefix(p, "//") {
		return false
	}
	if u, err := url.Parse(p); err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" {
		return false
	}
	dec, err := url.PathUnescape(p)
	if err != nil || strings.ContainsAny(dec, "\\?#") || strings.HasPrefix(dec, "//") || !utf8.ValidString(dec) {
		return false
	}
	for _, seg := range strings.Split(dec, "/") {
		if seg == ".." || seg == "." {
			return false
		}
	}
	return path.IsAbs(dec)
}

// attachName makes an upload's name safe to show and to store: a base
// name, printable, capped. id stands in for an empty one.
func attachName(name, id string) string {
	name = strings.NewReplacer("/", "_", "\\", "_").Replace(name)
	name = cleanText(name, maxAttachName, false)
	name = strings.TrimLeft(name, ".")
	if name == "" {
		return id
	}
	return name
}

var keyPattern = regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{8,}|cuttle_(?:rt|svc|pat|inst)_[A-Za-z0-9_\-]{8,}|(?i)(x-api-key|authorization|api[_-]?key)(["':=\s]+)(bearer\s+)?[A-Za-z0-9_\-.]{12,}`)

// cuttleToken is the prefix of one of Cuttle's own tokens.
var cuttleToken = regexp.MustCompile(`^cuttle_(?:rt|svc|pat|inst)_`)

// redact hides anything that looks like a key in agent text before it
// reaches a browser. The agent never holds the real key (the model proxy
// does), so this is a second line.
func redact(s string) string {
	return keyPattern.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasPrefix(m, "sk-ant-") {
			return "sk-ant-[redacted]"
		}
		if t := cuttleToken.FindString(m); t != "" {
			return t + "[redacted]"
		}
		sub := keyPattern.FindStringSubmatch(m)
		return sub[1] + sub[2] + sub[3] + "[redacted]"
	})
}

func verr(msg string) *api.Error { return &api.Error{Code: api.CodeValidation, Message: msg} }
