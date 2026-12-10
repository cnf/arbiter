package pipeline

import (
	"sync"
	"time"

	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/pkg/types"
)

// sizeMemory remembers, per conversation thread, the input size the upstream
// actually reported on its last turn (#98), so the next turn's size is
// estimated from a real count instead of chars/4 alone. The char heuristic
// does not see tool definitions, images or the model's tokenizer; for an
// agent with dozens of tools that is tens of thousands of tokens, which
// matters most exactly when a conversation nears a window.
//
// In memory only, like the cooldowns: a restart or a config reload costs one
// turn of chars/4 before the thread's next reply restores the real count.
type sizeMemory struct {
	mu      sync.Mutex
	threads map[string]threadSize
}

type threadSize struct {
	real   int // input tokens the upstream reported, cache included
	chars  int // CharEstimateTokens of that same request
	seenAt time.Time
}

const (
	// sizeMemoryTTL drops a thread nothing has been heard from for this long.
	sizeMemoryTTL = 12 * time.Hour
	// sizeMemoryMax bounds the map; past it, expired entries are pruned.
	sizeMemoryMax = 10000
)

func newSizeMemory() *sizeMemory {
	return &sizeMemory{threads: make(map[string]threadSize)}
}

// estimate is the thread's size: the last real count plus the char estimate
// of what the conversation gained since. 0 when the thread has no real count,
// or when the request is smaller than the one counted (compacted, or not the
// same conversation): the old count then says nothing about it.
func (m *sizeMemory) estimate(key string, req *types.NormalizedRequest) int {
	if key == "" {
		return 0
	}
	m.mu.Lock()
	t, ok := m.threads[key]
	m.mu.Unlock()
	if !ok || time.Since(t.seenAt) > sizeMemoryTTL {
		return 0
	}
	chars := types.CharEstimateTokens(req)
	if chars < t.chars {
		return 0
	}
	return t.real + (chars - t.chars)
}

// record stores a served turn's real input size. charEstimate is the
// request's CharEstimateTokens, taken before routing.
func (m *sizeMemory) record(key string, charEstimate int, wire string, u types.Usage) {
	real := promptTokens(wire, u)
	if key == "" || real <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.threads) >= sizeMemoryMax {
		for k, t := range m.threads {
			if time.Since(t.seenAt) > sizeMemoryTTL {
				delete(m.threads, k)
			}
		}
	}
	m.threads[key] = threadSize{real: real, chars: charEstimate, seenAt: time.Now()}
}

// promptTokens is the whole prompt's size from a usage report. The Anthropic
// wire reports cache reads and writes beside input_tokens; the OpenAI wire's
// prompt_tokens already includes the cached part.
func promptTokens(wire string, u types.Usage) int {
	if wire == translator.WireOf("anthropic") {
		return u.InputTokens + u.CacheRead + u.CacheWrite
	}
	return u.InputTokens
}

// sizeKey is the thread a size belongs to: one prompt family within one
// session, the same slot an affinity pin uses. Empty without a session key.
func sizeKey(sessionKey, promptHash string, hasKey bool) string {
	if !hasKey {
		return ""
	}
	return affinityKey(sessionKey, promptHash)
}
