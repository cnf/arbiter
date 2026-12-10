package upstream

import (
	"context"
	"net/http"
	"strings"
)

// RateLimitHeaderObserver receives the rate-limit/quota response headers of
// every upstream response that carries any (#90 groundwork): provider, HTTP
// status, and the matching headers, lower-cased. Wired to a log line so an
// operator can see what actually arrives — in particular whether Anthropic's
// anthropic-ratelimit-unified-* quota headers survive a proxy such as
// CLIProxyAPI on ordinary 200 responses, not only on a 429.
type RateLimitHeaderObserver func(ctx context.Context, provider string, status int, headers map[string]string)

// SetRateLimitHeaderObserver installs obs (nil disables observation).
func (c *HTTPClient) SetRateLimitHeaderObserver(obs RateLimitHeaderObserver) {
	c.observeRateLimit = obs
}

// observeRateLimitHeaders passes resp's rate-limit headers to the observer, if
// one is installed and resp carries any. Only these names are ever passed on
// — never the whole header set, which can carry cookies or tokens.
func (c *HTTPClient) observeRateLimitHeaders(ctx context.Context, provider string, resp *http.Response) {
	if c.observeRateLimit == nil || resp == nil {
		return
	}
	if found := rateLimitHeaders(resp.Header); len(found) > 0 {
		c.observeRateLimit(ctx, provider, resp.StatusCode, found)
	}
}

// rateLimitHeaders returns h's rate-limit/quota headers, lower-cased:
// anthropic-ratelimit-*, x-ratelimit-*, and retry-after.
func rateLimitHeaders(h http.Header) map[string]string {
	var out map[string]string
	for name, vals := range h {
		lower := strings.ToLower(name)
		if lower != "retry-after" && !strings.HasPrefix(lower, "anthropic-ratelimit-") && !strings.HasPrefix(lower, "x-ratelimit-") {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[lower] = strings.Join(vals, ", ")
	}
	return out
}
