package modelproxy

import (
	"sort"
	"strings"
)

// Price is a model's price in US dollars per million tokens.
type Price struct {
	Input, Output float64
	// CacheRead is the price of a cache hit. Zero means a tenth of Input.
	CacheRead float64
}

// Prices are the Anthropic first-party prices (cached 2026-11-03). A model
// the table doesn't name is refused before any request goes upstream, so a
// new model needs a line here before an agent can use it. Where a price is
// tiered (Haiku 5.5 over 100K tokens), the higher tier is used: the meter
// may count high, never low. Cache writes cost 1.25x Input for the
// 5-minute TTL and 2x for the hour, and fast mode doubles everything.
var Prices = map[string]Price{
	"claude-fable-5-2":  {Input: 8, Output: 40, CacheRead: 0.20},
	"claude-mythos-5-2": {Input: 8, Output: 40, CacheRead: 0.20},
	"claude-fable-5-1":  {Input: 10, Output: 50, CacheRead: 0.25},
	"claude-mythos-5-1": {Input: 10, Output: 50, CacheRead: 0.25},
	"claude-fable-5":    {Input: 10, Output: 50},
	"claude-opus-5-5":   {Input: 4, Output: 20, CacheRead: 0.20},
	"claude-opus-5":     {Input: 5, Output: 25},
	"claude-opus-4-8":   {Input: 5, Output: 25},
	"claude-opus-4-7":   {Input: 5, Output: 25},
	"claude-opus-4-6":   {Input: 5, Output: 25},
	"claude-sonnet-5-5": {Input: 2, Output: 10, CacheRead: 0.10},
	"claude-sonnet-5":   {Input: 2, Output: 10},
	"claude-sonnet-4-6": {Input: 3, Output: 15},
	"claude-haiku-5-5":  {Input: 0.50, Output: 2.50},
	"claude-haiku-4-5":  {Input: 1, Output: 5},
}

// Aliases the CLI accepts for --model. The proxy sees the full id the CLI
// resolves them to, but a Job may name one.
var aliases = map[string]string{
	"fable":  "claude-fable-5-2",
	"opus":   "claude-opus-5-5",
	"sonnet": "claude-sonnet-5-5",
	"haiku":  "claude-haiku-5-5",
}

// webSearchUSD is the price of one server-side web search. The agent has no
// web tools, but a response that reports searches is still billed.
const webSearchUSD = 0.01

var priceKeys = func() []string {
	keys := make([]string, 0, len(Prices))
	for k := range Prices {
		keys = append(keys, k)
	}
	// Longest first, so claude-opus-5-5 wins over claude-opus-5.
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	return keys
}()

// PriceOf finds a model's price: an exact id, an alias, or an id with a
// date suffix (claude-haiku-4-5-20251001). ok is false for anything else.
func PriceOf(model string) (Price, bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	if a, ok := aliases[m]; ok {
		m = a
	}
	if p, ok := Prices[m]; ok {
		return p, true
	}
	for _, k := range priceKeys {
		if rest, ok := strings.CutPrefix(m, k+"-"); ok && isDigits(rest) {
			return Prices[k], true
		}
	}
	return Price{}, false
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Usage is the usage object of a Messages response.
type Usage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreation            *struct {
		Ephemeral5m int64 `json:"ephemeral_5m_input_tokens"`
		Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	ServerToolUse *struct {
		WebSearchRequests int64 `json:"web_search_requests"`
	} `json:"server_tool_use"`
	Speed string `json:"speed"`
}

// merge takes the larger of each count: message_delta's usage is
// cumulative, and may repeat or leave out what message_start gave.
func (u *Usage) merge(v Usage) {
	mx := func(a *int64, b int64) {
		if b > *a {
			*a = b
		}
	}
	mx(&u.InputTokens, v.InputTokens)
	mx(&u.OutputTokens, v.OutputTokens)
	mx(&u.CacheCreationInputTokens, v.CacheCreationInputTokens)
	mx(&u.CacheReadInputTokens, v.CacheReadInputTokens)
	if v.CacheCreation != nil {
		if u.CacheCreation == nil {
			u.CacheCreation = v.CacheCreation
		} else {
			mx(&u.CacheCreation.Ephemeral5m, v.CacheCreation.Ephemeral5m)
			mx(&u.CacheCreation.Ephemeral1h, v.CacheCreation.Ephemeral1h)
		}
	}
	if v.ServerToolUse != nil {
		if u.ServerToolUse == nil {
			u.ServerToolUse = v.ServerToolUse
		} else {
			mx(&u.ServerToolUse.WebSearchRequests, v.ServerToolUse.WebSearchRequests)
		}
	}
	if v.Speed != "" {
		u.Speed = v.Speed
	}
}

// Cost prices a usage. Cache writes whose TTL isn't broken down are priced
// at the hour's rate, the higher one.
func (p Price) Cost(u Usage) float64 {
	read := p.CacheRead
	if read == 0 {
		read = p.Input / 10
	}
	w5, w1 := int64(0), u.CacheCreationInputTokens
	if u.CacheCreation != nil {
		w5, w1 = u.CacheCreation.Ephemeral5m, u.CacheCreation.Ephemeral1h
		if rest := u.CacheCreationInputTokens - w5 - w1; rest > 0 {
			w1 += rest
		}
	}
	usd := (float64(u.InputTokens)*p.Input +
		float64(u.OutputTokens)*p.Output +
		float64(u.CacheReadInputTokens)*read +
		float64(w5)*p.Input*1.25 +
		float64(w1)*p.Input*2) / 1e6
	if u.Speed == "fast" {
		usd *= 2
	}
	if u.ServerToolUse != nil {
		usd += float64(u.ServerToolUse.WebSearchRequests) * webSearchUSD
	}
	return usd
}
