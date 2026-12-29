package runner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"
)

// tokenRE is a runner token's shape: cuttle_rt_ and 43
// base64url characters (32 random bytes).
var tokenRE = regexp.MustCompile(`^cuttle_rt_[A-Za-z0-9_-]{43}$`)

// serviceTokenRE is a service token's shape.
var serviceTokenRE = regexp.MustCompile(`^cuttle_svc_[A-Za-z0-9_-]{43}$`)

// ReadTokenFile reads --token-file. It must be a regular file of ours, not a
// symlink, that no group or other user can read (mode 0600 or stricter),
// holding one token.
func ReadTokenFile(path string) (string, error) {
	return readTokenFile(path, tokenRE, "runner token (cuttle_rt_…)")
}

// ReadServiceTokenFile reads a service token file, with ReadTokenFile's
// checks (`cuttle status`).
func ReadServiceTokenFile(path string) (string, error) {
	return readTokenFile(path, serviceTokenRE, "service token (cuttle_svc_…)")
}

// instanceTokenRE is an instance token's shape.
var instanceTokenRE = regexp.MustCompile(`^cuttle_inst_[A-Za-z0-9_-]{43}$`)

// ReadInstanceTokenFile reads --report-token-file, with ReadTokenFile's checks.
func ReadInstanceTokenFile(path string) (string, error) {
	return readTokenFile(path, instanceTokenRE, "instance token (cuttle_inst_…)")
}

func readTokenFile(path string, shape *regexp.Regexp, what string) (string, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return "", fmt.Errorf("token file %s is a symlink", path)
		}
		return "", fmt.Errorf("token file: %w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return "", err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Mode&0o077 != 0 || int(st.Uid) != os.Getuid() {
		return "", fmt.Errorf("token file %s must be a regular file of ours with mode 0600", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(b))
	if !shape.MatchString(tok) {
		return "", fmt.Errorf("token file %s holds no %s", path, what)
	}
	return tok, nil
}

// secretRE is every secret shape the runner redacts from what it sends or
// logs: Anthropic keys, runner and access tokens, bearers.
var secretRE = regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{8,}|cuttle_(?:rt|svc|pat|inst)_[A-Za-z0-9_\-]{8,}|(?i:bearer)\s+[A-Za-z0-9._~+/=\-]{8,}`)

// redactor hides the runner's own secrets by value, then any secret by
// shape.
type redactor struct{ values []string }

func (r *redactor) add(v string) {
	if len(v) >= 8 {
		r.values = append(r.values, v)
	}
}

func (r *redactor) redact(s string) string {
	for _, v := range r.values {
		s = strings.ReplaceAll(s, v, "[redacted]")
	}
	return secretRE.ReplaceAllString(s, "[redacted]")
}
