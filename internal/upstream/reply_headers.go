package upstream

import (
	"context"
	"net/http"
	"sync"

	"github.com/cnf/arbiter/pkg/types"
)

// ReplyHeaders is a per-request slot for the upstream's reply headers (#117),
// carried on ctx so Send/SendStream keep their signatures: the client fills it
// on every attempt that got an HTTP response, and the pipeline reads it when
// it records the request row. The caller resets it before each attempt, so
// what is left at the end is the reply of the attempt that decided the
// outcome — the one that served the request, or the one whose failure was
// returned — never an earlier fallback's or a classifier call's.
//
// Values are redacted the same way as the client's headers
// (types.RedactedHeaders): a reply can set cookies.
type ReplyHeaders struct {
	mu sync.Mutex
	h  map[string]string
}

type replyHeadersKey struct{}

// WithReplyHeaders returns ctx carrying a fresh, empty slot and the slot.
func WithReplyHeaders(ctx context.Context) (context.Context, *ReplyHeaders) {
	rh := &ReplyHeaders{}
	return context.WithValue(ctx, replyHeadersKey{}, rh), rh
}

// ReplyHeadersFrom returns ctx's slot, nil when there is none.
func ReplyHeadersFrom(ctx context.Context) *ReplyHeaders {
	rh, _ := ctx.Value(replyHeadersKey{}).(*ReplyHeaders)
	return rh
}

// Reset empties the slot; call it before each upstream attempt. Nil-safe.
func (r *ReplyHeaders) Reset() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.h = nil
	r.mu.Unlock()
}

// Get returns the captured headers, nil when no reply arrived. Nil-safe.
func (r *ReplyHeaders) Get() map[string]string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.h
}

// Set replaces the captured headers. Nil-safe. Exported for Client
// implementations outside this package (test fakes); HTTPClient goes through
// captureReplyHeaders, which redacts first.
func (r *ReplyHeaders) Set(h map[string]string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.h = h
	r.mu.Unlock()
}

// captureReplyHeaders stores resp's headers, redacted, in ctx's slot if it
// has one.
func captureReplyHeaders(ctx context.Context, resp *http.Response) {
	if resp == nil {
		return
	}
	ReplyHeadersFrom(ctx).Set(types.RedactedHeaders(resp.Header))
}
