package remote

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

// Askpass answers git's credential prompt (`cuttle git-askpass <prompt>`).
// The token file's path and the one host it may be given to come in the
// environment; the token itself never does. It answers only a prompt that
// names that host, so a redirect or a second remote gets nothing.
func Askpass(prompt string, env func(string) string, out io.Writer) error {
	file, host := env("CUTTLE_ASKPASS_FILE"), env("CUTTLE_ASKPASS_HOST")
	if file == "" || host == "" {
		return errors.New("git-askpass: not run by cuttle")
	}
	if !promptNames(prompt, host) {
		return errors.New("git-askpass: not the configured host")
	}
	switch {
	case strings.HasPrefix(prompt, "Username"):
		_, err := fmt.Fprintln(out, "x-access-token")
		return err
	case strings.HasPrefix(prompt, "Password"):
		tok, err := readToken(file)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, tok)
		return err
	}
	return errors.New("git-askpass: unknown prompt")
}

// promptNames is true if the prompt is for exactly host: git writes
// "Password for 'https://x-access-token@host': ".
func promptNames(prompt, host string) bool {
	i := strings.Index(prompt, "'https://")
	if i < 0 {
		return false
	}
	rest := prompt[i+len("'https://"):]
	j := strings.IndexByte(rest, '\'')
	if j < 0 {
		return false
	}
	// The authority ends at the first "/": a path may hold an "@".
	h, _, _ := strings.Cut(rest[:j], "/")
	if k := strings.LastIndexByte(h, '@'); k >= 0 {
		h = h[k+1:]
	}
	return strings.EqualFold(h, host)
}
