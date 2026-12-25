package upstream

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cnf/arbiter/internal/translator"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// temperatureRefusalTTL is how long a refusal is remembered. After it the
// next request asks again, at the cost of one more refusal.
const temperatureRefusalTTL = 24 * time.Hour

// temperatureRefusals remembers which models refused a temperature (#143), so
// it is left out from then on. A client naming an alias cannot know which
// model it gets, so the refusal is not its mistake.
type temperatureRefusals struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func newTemperatureRefusals() *temperatureRefusals {
	return &temperatureRefusals{until: map[string]time.Time{}}
}

// sharedTemperatureRefusals is process-wide so a config reload, which builds
// a new HTTPClient, keeps it. Not kept across restarts.
var sharedTemperatureRefusals = newTemperatureRefusals()

// temperatureKey includes the reasoning sent: some models take a temperature
// only with reasoning off.
func temperatureKey(route types.Route, req *types.NormalizedRequest) string {
	sent := translator.ReasoningFor(req, translator.WireOf(route.Config.Type))
	return strings.Join([]string{route.Provider, route.Model, sent.Effort, types.ThinkingLabel(sent.Thinking)}, "\x00")
}

func (r *temperatureRefusals) refused(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Now().Before(r.until[key])
}

func (r *temperatureRefusals) remember(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.until[key] = time.Now().Add(temperatureRefusalTTL)
}

// temperatureRefused reports whether err is the upstream saying this model
// takes no temperature, or only its default. A value outside the allowed
// range is the client's own mistake and is not matched.
func temperatureRefused(err error) bool {
	var ue *arbitererrors.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusBadRequest {
		return false
	}
	var body struct {
		Error struct {
			Code    interface{} `json:"code"` // a number on some upstreams
			Param   string      `json:"param"`
			Message string      `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(ue.Message), &body) != nil {
		return false
	}
	// OpenAI names the field and the reason.
	if body.Error.Param == "temperature" {
		return body.Error.Code == "unsupported_parameter" || body.Error.Code == "unsupported_value"
	}
	// Anthropic has only the message: "`temperature` is deprecated for this
	// model.", "`temperature` may only be set to 1 when thinking is enabled".
	for _, reason := range []string{"is deprecated", "is not supported", "may only be set"} {
		if strings.Contains(body.Error.Message, "`temperature` "+reason) {
			return true
		}
	}
	return false
}

// applyTemperatureRefusal leaves the temperature out when this model is known
// to refuse it.
func (c *HTTPClient) applyTemperatureRefusal(route types.Route, req *types.NormalizedRequest) {
	if req.Temperature != nil && c.temperature.refused(temperatureKey(route, req)) {
		req.Temperature = nil
	}
}

// dropRefused reacts to an upstream refusing something the request is fine
// without: kept reasoning or the temperature. It takes that out and reports
// whether to send again. Each can go only once, so a request is sent at most
// three times.
func (c *HTTPClient) dropRefused(route types.Route, req *types.NormalizedRequest, replayed []string, err error) bool {
	switch {
	case len(replayed) > 0 && reasoningRefused(err):
		c.reasoning.forget(replayed)
		return true
	case req.Temperature != nil && temperatureRefused(err):
		slog.Warn("model refuses temperature; leaving it out",
			"provider", route.Provider, "model", route.Model, "for", temperatureRefusalTTL.String())
		c.temperature.remember(temperatureKey(route, req))
		req.Temperature = nil
		return true
	}
	return false
}
