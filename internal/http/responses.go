package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/internal/upstream"
	"github.com/cnf/arbiter/pkg/types"
)

// responsesToolKinds reads how the request declared its tools. The body has
// already been parsed once by the pipeline, so it is known to be valid; a
// failure here only loses the custom/namespace distinction.
func responsesToolKinds(body []byte) translator.ResponsesTools {
	req, err := translator.ParseResponsesRequest(body)
	if err != nil {
		return nil
	}
	return translator.ToolKinds(req)
}

// handleResponsesStream writes a Responses API stream (#20): every frame is
// named with `event: <type>` and its data carries the same type, and the
// stream ends at response.completed (or response.incomplete). There is no
// [DONE] sentinel on this wire.
func (h *Handler) handleResponsesStream(ctx context.Context, w http.ResponseWriter, traceID string, streamResp *upstream.StreamResponse, kinds translator.ResponsesTools) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Arbiter-Trace-Id", traceID)

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	s := translator.NewResponsesStream(traceID, time.Now().Unix(), kinds)
	write := func(evs []types.ResponsesStreamEvent) bool {
		for _, e := range evs {
			data, err := json.Marshal(e)
			if err != nil {
				h.logger.LogError(ctx, "error", err, map[string]interface{}{"phase": "marshal_stream_event"})
				return false
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Type, data); err != nil {
				h.logger.LogError(ctx, "error", err, map[string]interface{}{"phase": "write_stream_event"})
				return false
			}
		}
		if len(evs) > 0 {
			flusher.Flush()
		}
		return true
	}
	for evt := range streamResp.EventChan {
		if !write(s.Next(evt)) {
			// Keep draining so the pipeline's recorder sees the stream end.
			for range streamResp.EventChan {
			}
			return
		}
	}
	write(s.Finish())
}
