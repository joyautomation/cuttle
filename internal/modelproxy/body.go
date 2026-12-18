package modelproxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// bodyKeys are the request fields the proxy passes (what Claude Code sends,
// plus the plain sampling fields). Anything else is refused: mcp_servers
// and container would run tools, with the real key, outside the sandbox.
var bodyKeys = map[string]bool{
	"model": true, "messages": true, "system": true, "tools": true, "tool_choice": true,
	"max_tokens": true, "metadata": true, "stream": true, "thinking": true,
	"context_management": true, "output_config": true, "stop_sequences": true,
	"temperature": true, "top_p": true, "top_k": true,
}

// request is a parsed and checked body: the tree the proxy checked is the
// tree it re-encodes and sends, never the agent's own bytes.
type request struct {
	top       map[string]any
	model     string
	maxTokens int64 // 0 when absent (count_tokens)
	stream    bool  // stream is JSON true
	// dearCache: a cache_control asks for a TTL other than the default 5
	// minutes (or isn't an object), so the input may be written to the
	// cache at 2x the input price rather than 1.25x.
	dearCache bool
}

// parseBody parses a request body and refuses, before anything is sent:
//
//   - anything but one JSON object (trailing data included);
//   - a key twice in any object (with escapes decoded, so "type" is
//     "type"): a checker and the API could read different values;
//   - a field not in bodyKeys;
//   - a server tool (web search, web fetch, code execution: a tool whose
//     type is anything but "custom", or not a string);
//   - a url or file source, or a file_id (the API fetches the URL, or
//     reads the workspace's files).
func parseBody(body []byte) (*request, error) {
	if err := noDuplicateKeys(body); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, errors.New("the body is not JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("the body has data after its JSON object")
	}
	top, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("the body is not a JSON object")
	}
	for k := range top {
		if !bodyKeys[k] {
			return nil, fmt.Errorf("the field %q isn't allowed", clip(k, clipLen))
		}
	}
	if t, ok := top["tools"]; ok {
		tools, ok := t.([]any)
		if !ok {
			return nil, errors.New("tools is not a list")
		}
		for _, tl := range tools {
			tool, ok := tl.(map[string]any)
			if !ok {
				return nil, errors.New("a tool is not an object")
			}
			if raw, ok := tool["type"]; ok {
				if typ, ok := raw.(string); !ok || typ != "custom" {
					return nil, fmt.Errorf("the server tool %q isn't allowed", clip(fmt.Sprint(raw), clipLen))
				}
			}
		}
	}
	for _, k := range []string{"messages", "system"} {
		if err := walkSources(top[k]); err != nil {
			return nil, err
		}
	}
	r := &request{top: top}
	if m, ok := top["model"]; ok {
		if r.model, ok = m.(string); !ok {
			return nil, errors.New("model is not a string")
		}
	}
	if m, ok := top["max_tokens"]; ok {
		n, ok := m.(json.Number)
		i, err := n.Int64()
		if !ok || err != nil || i < 1 {
			return nil, errors.New("max_tokens is not a positive integer")
		}
		r.maxTokens = i
	}
	r.stream = top["stream"] == true
	r.dearCache = dearCache(top)
	return r, nil
}

// thinkingBudget is thinking.budget_tokens, or 0.
func (r *request) thinkingBudget() int64 {
	th, _ := r.top["thinking"].(map[string]any)
	n, _ := th["budget_tokens"].(json.Number)
	i, err := n.Int64()
	if err != nil {
		return 0
	}
	return i
}

// setMaxTokens clamps max_tokens in the body to be sent.
func (r *request) setMaxTokens(n int64) {
	r.maxTokens = n
	r.top["max_tokens"] = json.Number(fmt.Sprint(n))
}

// encode is the body the proxy sends: the checked tree, re-encoded.
func (r *request) encode() ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r.top); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// noDuplicateKeys walks the body's tokens and refuses an object that has a
// key twice.
func noDuplicateKeys(body []byte) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	type frame struct {
		obj    bool
		keys   map[string]bool
		wanted bool // the next string token is a key
	}
	var stack []*frame
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errors.New("the body is not JSON")
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{', '[':
				if top != nil && top.obj {
					top.wanted = true // this value done; a key comes next
				}
				stack = append(stack, &frame{obj: t == '{', keys: map[string]bool{}, wanted: true})
			case '}', ']':
				stack = stack[:len(stack)-1]
			}
			continue
		case string:
			if top != nil && top.obj && top.wanted {
				if top.keys[t] {
					return fmt.Errorf("the key %q appears twice in an object", clip(t, clipLen))
				}
				top.keys[t] = true
				top.wanted = false
				continue
			}
		}
		if top != nil && top.obj {
			top.wanted = true // a scalar value done
		}
	}
}

func walkSources(v any) error {
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x["file_id"]; ok {
			return errors.New("a file_id isn't allowed")
		}
		if s, ok := x["source"]; ok {
			src, ok := s.(map[string]any)
			if !ok {
				return errors.New("a source is not an object")
			}
			if t, _ := src["type"].(string); t != "base64" && t != "text" && t != "content" {
				return fmt.Errorf("a %q source isn't allowed", clip(fmt.Sprint(src["type"]), clipLen))
			}
		}
		for _, e := range x {
			if err := walkSources(e); err != nil {
				return err
			}
		}
	case []any:
		for _, e := range x {
			if err := walkSources(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// inputEstimate is the input a request's body could cost, in tokens: a
// token per bytesPerToken bytes of the body as sent, whatever they hold.
// It gives no kind of value (a bool, a number,
// base64 data) a way to count for less: the first estimate, by kind,
// put 2 MB of true at 30 tokens. It may count
// low for dense text, or an image billed by its pixels; message_start's
// usage replaces it once the stream starts.
const bytesPerToken = 3

func inputEstimate(body []byte) int64 {
	return int64(len(body)+bytesPerToken-1) / bytesPerToken
}

// inputCost prices n input tokens as the dearest they could be billed:
// written to the cache, for 5 minutes (1.25x input) or, if the request
// asks for any other TTL, the hour (2x).
func (r *request) inputCost(p Price, n int64) int64 {
	u := Usage{CacheCreationInputTokens: n, CacheCreation: &struct {
		Ephemeral5m int64 `json:"ephemeral_5m_input_tokens"`
		Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	}{}}
	if r.dearCache {
		u.CacheCreation.Ephemeral1h = n
	} else {
		u.CacheCreation.Ephemeral5m = n
	}
	return microUSD(p.Cost(u))
}

// dearCache reports a cache_control anywhere in v whose ttl is set and
// isn't "5m", or that isn't an object.
func dearCache(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		if cc, ok := x["cache_control"]; ok && cc != nil {
			m, ok := cc.(map[string]any)
			if !ok {
				return true
			}
			if ttl, ok := m["ttl"]; ok && ttl != "5m" {
				return true
			}
		}
		for _, e := range x {
			if dearCache(e) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if dearCache(e) {
				return true
			}
		}
	}
	return false
}

// clip cuts an agent's value to about n bytes for a refusal line, at a
// rune boundary: a line names what was refused, it doesn't carry it.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// clipLen is how much of an agent's value a refusal line keeps.
const clipLen = 200

// allowedBetas are the Anthropic-Beta values the proxy passes: what
// claude 2.1.346 sends (captured in the live test, 2026-12-12). Any other
// value refuses the request and names itself, so a CLI upgrade that adds
// one fails loudly. Never add a beta that makes Anthropic act on the
// agent's behalf: forbiddenBetas.
var allowedBetas = map[string]bool{
	"claude-code-20250219":                     true,
	"interleaved-thinking-2025-05-14":          true,
	"context-management-2025-06-27":            true,
	"per-turn-control-2026-07-01":              true,
	"mid-conversation-tool-changes-2026-07-01": true,
	"thinking-token-count-2026-05-13":          true,
	"effort-2025-11-24":                        true,
	"thinking-display-updates-2026-08-18":      true,
}

// forbiddenBetas are refused even if someone adds them to allowedBetas.
var forbiddenBetas = []string{"mcp-client", "files-api", "code-execution", "web-fetch", "web-search", "computer-use", "skills", "container"}

// checkBetas returns the request's betas, checked, as one header value.
func checkBetas(values []string) (string, error) {
	var out []string
	for _, v := range values {
		for _, b := range strings.Split(v, ",") {
			b = strings.TrimSpace(b)
			if b == "" {
				continue
			}
			for _, f := range forbiddenBetas {
				if strings.Contains(b, f) {
					return "", fmt.Errorf("the beta %q isn't allowed", clip(b, clipLen))
				}
			}
			if !allowedBetas[b] {
				return "", fmt.Errorf("the beta %q isn't on cuttle's list", clip(b, clipLen))
			}
			out = append(out, b)
		}
	}
	return strings.Join(out, ","), nil
}
