package provider

import (
	"net/url"
	"strings"
)

// cacheFamily returns the cache family of a model ID: "claude", "qwen", "kimi", or "".
// It takes the ID in lower case and keeps the text after the last "/". The family is the
// prefix of that text.
func cacheFamily(model string) string {
	m := strings.ToLower(model)
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	for _, f := range []string{"claude", "qwen", "kimi"} {
		if strings.HasPrefix(m, f) {
			return f
		}
	}
	return ""
}

// validSplit reports whether stable splits system into a stable start and a rest. The value
// is valid when 0 < stable < len(system), system[stable:] starts with "\n\n", and the text
// after the "\n\n" is not empty.
func validSplit(system string, stable int) bool {
	if stable <= 0 || stable >= len(system) {
		return false
	}
	rest, ok := strings.CutPrefix(system[stable:], "\n\n")
	return ok && rest != ""
}

// modelOf returns the model of the request body: req.Model, else the model of the
// endpoint. Chain.call clears req.Model for each entry after the first.
func (e endpoint) modelOf(req Request) string {
	if req.Model != "" {
		return req.Model
	}
	return e.model
}

// isAnthropicHost reports whether the host of baseURL is api.anthropic.com. Only that host
// gets the tools marker and the ttl field.
func isAnthropicHost(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "api.anthropic.com")
}
