package config

// Typed options for the `config:` block of every classifier, router and
// guardrail type (#108).
//
// The `config:` block itself is still stored as a plain map on
// ClassifierConfig/RouterConfig/GuardrailConfig, so the epoch hash and the
// admin config page see exactly what the operator wrote, and the builders
// keep reading it with their existing type-specific parsers and messages.
// These structs are the definition of what that map may contain: Validate
// rejects any key that is not a field here (checkComponentKeys), and
// TestBuilderKeysAreDeclared fails when a builder reads a key no struct
// declares — so a new key cannot be wired without being documented here.
//
// Doc comment convention (#102 generates the config reference from these):
// the FIRST paragraph of a field's comment is user-facing text — what the key
// does, its values, its default. Anything after a blank `//` line is
// developer notes and is not shown to users.
//
// Fields whose YAML has more than one accepted shape (labels, match, levels,
// a rule's target) are interface{} and keep their dedicated parsers in
// pkg/types — one parser for validation and construction, so the two cannot
// disagree about a shape.

// HeuristicOptions is the config of a "heuristic" classifier (and of the
// legacy "capability_detector" type, which takes the same keys and always
// fills the capabilities axis).
type HeuristicOptions struct {
	// Keyword groups: group name -> words. A request whose first user text
	// contains a word from a group gets that group's name as the axis value.
	Keywords map[string][]string `yaml:"keywords,omitempty"`
	// Older spelling of keywords, still accepted. Use keywords in new
	// configs.
	Detectors map[string][]string `yaml:"detectors,omitempty"`

	// Text patterns that identify a request by its own wording (for example
	// a client's title-generation prompt). A pattern string, a list of
	// patterns, or {mode, pattern} entries; mode is one of exact, prefix
	// (default), line_exact, line_prefix, paragraph_exact, paragraph_prefix,
	// regex. Needs value and/or request_kind.
	Match interface{} `yaml:"match,omitempty"`
	// The axis value a match hit fills.
	Value string `yaml:"value,omitempty"`
	// The request kind a match hit records (for example "title" or
	// "subagent"); router rules and session_affinity.no_pin can use it.
	RequestKind string `yaml:"request_kind,omitempty"`
	// Where match looks: system, messages or all.
	Where []string `yaml:"where,omitempty"`
	// When true, a match hit ends classification: no classifier after this
	// one runs.
	Decisive bool `yaml:"decisive,omitempty"`

	// Capabilities proven from the request's structure rather than its
	// words: tool_use, attachment, long_context. Capabilities axis only.
	Detect []string `yaml:"detect,omitempty"`
	// Token threshold for detect: long_context. Required when long_context
	// is detected.
	LongContextTokens int `yaml:"long_context_tokens,omitempty"`
}

// LLMOptions is the config of an "llm" classifier: a chat model asked to pick
// one label.
type LLMOptions struct {
	// Alias the classification call is sent through (a pinned or group
	// alias). Set exactly one of alias or model.
	Alias string `yaml:"alias,omitempty"`
	// Model the classification call is sent to, as a declared provider
	// model. Set exactly one of alias or model.
	Model string `yaml:"model,omitempty"`
	// The labels the model may answer with: a list of names, or a map of
	// name -> description telling the model where each label's boundary is.
	Labels interface{} `yaml:"labels,omitempty"`
	// The label meaning "none of these fit". Must be one of labels; an
	// escape answer fills the axis with "unmatched".
	Escape string `yaml:"escape,omitempty"`
	// Replaces the default framing sentence of the classification prompt.
	Instructions string `yaml:"instructions,omitempty"`
	// Classifier to use when the call fails or times out. Required; must
	// not itself be an llm or decisions classifier.
	Fallback string `yaml:"fallback,omitempty"`
	// How long to wait for the model (Go duration, for example "5s").
	Timeout string `yaml:"timeout,omitempty"`
	// Cap on the characters of request text sent to the classifier. Omit
	// for the built-in default; a negative value means unlimited.
	MaxInputChars int `yaml:"max_input_chars,omitempty"`
	// Reasoning settings for the classification call itself, same keys and
	// values as a policy rule's set. Use it to turn thinking off on a model
	// that thinks by default, so thinking does not eat the reply's few
	// output tokens.
	Set *PolicySetOptions `yaml:"set,omitempty"`
}

// DecisionsOptions is the config of a "decisions" classifier: several typed
// questions asked in one call to a decisions provider.
type DecisionsOptions struct {
	// Alias the decision call is sent through; it must resolve to a
	// provider of type decisions. Set exactly one of alias or model.
	Alias string `yaml:"alias,omitempty"`
	// Model the decision call is sent to, declared by a provider of type
	// decisions. Set exactly one of alias or model.
	Model string `yaml:"model,omitempty"`
	// The questions, by name. All are asked in one call; each fills the
	// axis it names.
	Questions map[string]DecisionQuestionOptions `yaml:"questions,omitempty"`
	// Classifier to use when the call fails or times out. Required; must
	// not itself be a decisions classifier.
	Fallback string `yaml:"fallback,omitempty"`
	// How long to wait for the decision call (Go duration, for example
	// "5s").
	Timeout string `yaml:"timeout,omitempty"`
	// Cap on the characters of request text sent to the classifier. Omit
	// for the built-in default; a negative value means unlimited.
	MaxInputChars int `yaml:"max_input_chars,omitempty"`
}

// DecisionQuestionOptions is one question of a decisions classifier.
type DecisionQuestionOptions struct {
	// Question kind: choice (pick one label, the default), noul (yes/no;
	// yes fills value) or score (a position on the ordered levels).
	Type string `yaml:"type,omitempty"`
	// The axis this question's answer fills: domain, difficulty,
	// workload, capabilities or tags. Required.
	Axis string `yaml:"axis,omitempty"`
	// choice only: the labels to choose from, as a list of names or a map
	// of name -> description.
	Labels interface{} `yaml:"labels,omitempty"`
	// choice only: the label meaning "none of these fit".
	Escape string `yaml:"escape,omitempty"`
	// noul only: the axis value applied on yes.
	Value string `yaml:"value,omitempty"`
	// score only: the ordered levels, low to high (at least two), as names
	// or {name, description} entries.
	Levels interface{} `yaml:"levels,omitempty"`
	// The question text shown to the model.
	Instructions string `yaml:"instructions,omitempty"`
}

// SimpleRouterOptions is the config of a "simple" router: every request goes
// to one provider.
type SimpleRouterOptions struct {
	// Provider every request is sent to. Required.
	DefaultProvider string `yaml:"default_provider,omitempty"`
	// Provider used when default_provider is unavailable.
	FallbackProvider string `yaml:"fallback_provider,omitempty"`
}

// PolicyRouterOptions is the config of a "policy" router: an ordered list of
// rules; the first rule that matches routes the request.
type PolicyRouterOptions struct {
	// The rules, tried top to bottom.
	Rules []PolicyRuleOptions `yaml:"rules,omitempty"`
}

// PolicyRuleOptions is one rule of a policy router.
type PolicyRuleOptions struct {
	// Conditions on the request's classification. Every condition set must
	// hold; an absent when (or when: {}) matches every request.
	When *PolicyWhenOptions `yaml:"when,omitempty"`
	// Where a matching request goes: an alias name, or {stop: {error,
	// message}} to refuse it with that HTTP status and message. Use target
	// or provider, not both.
	Target interface{} `yaml:"target,omitempty"`
	// Send a matching request to this provider (with model). Use target or
	// provider, not both.
	Provider string `yaml:"provider,omitempty"`
	// The model on provider.
	Model string `yaml:"model,omitempty"`
	// Change the request's reasoning settings. A rule with only set shapes
	// the request and lets matching continue to the next rule.
	Set *PolicySetOptions `yaml:"set,omitempty"`
	// Never pin a session to this request's route, and send no session id
	// upstream for it. A session already pinned keeps its pin. A rule with
	// only no_pin (and set) opts the request out and lets matching continue,
	// like a set-only rule.
	//
	// #132. Either this or session_affinity.no_pin is enough to opt out.
	NoPin bool `yaml:"no_pin,omitempty"`
}

// PolicyWhenOptions is the conditions of a policy rule. An unset field
// matches anything.
type PolicyWhenOptions struct {
	// Matches the domain axis exactly.
	Domain string `yaml:"domain,omitempty"`
	// Older spelling of domain, still accepted.
	Intent string `yaml:"intent,omitempty"`
	// Matches the difficulty axis exactly.
	Difficulty string `yaml:"difficulty,omitempty"`
	// Matches the reasoning effort the client asked for, verbatim.
	Effort string `yaml:"effort,omitempty"`
	// Every listed capability must be required by the request (vision,
	// tool_use, long_context).
	Capabilities []string `yaml:"capabilities,omitempty"`
	// Every listed tag must be on the request.
	Tags []string `yaml:"tags,omitempty"`
	// Matches the workload axis exactly: one-shot, interactive, extended
	// or agentic.
	Workload string `yaml:"workload,omitempty"`
	// Matches the request kind exactly (for example "title").
	RequestKind string `yaml:"request_kind,omitempty"`
	// The rule's target must accept every listed input (text, image,
	// file); if it cannot, the rule is skipped and matching continues.
	RequiresInputModalities []string `yaml:"requires_input_modalities,omitempty"`
	// Skip this rule unless the target provider's quota windows are below
	// these used fractions (0..1): { "5h": 0.9 } means the rule applies only
	// while the 5-hour window is under 90% used. A window with no reading
	// (nothing observed yet, or already reset) does not skip the rule; an
	// old reading still counts until its window resets.
	QuotaUsedBelow map[string]float64 `yaml:"quota_used_below,omitempty"`
}

// PolicySetOptions is a rule's set: block.
type PolicySetOptions struct {
	// Reasoning effort to send, verbatim (for example "low", "high"), or
	// "clear" to send none.
	Effort string `yaml:"effort,omitempty"`
	// Thinking mode to send: disabled, adaptive, between_tools, or "clear"
	// to send none.
	Thinking string `yaml:"thinking,omitempty"`
}

// SystemPromptOptions is the config of a "system_prompt" guardrail.
type SystemPromptOptions struct {
	// Text added to every request's system prompt.
	Prompt string `yaml:"prompt,omitempty"`
	// When true, prompt replaces the client's system prompt instead of
	// being added to it.
	Override bool `yaml:"override,omitempty"`
}

// RateLimitOptions is the config of a "rate_limit" guardrail.
type RateLimitOptions struct {
	// Maximum requests per minute; 0 means no per-minute limit.
	PerMinute int `yaml:"per_minute,omitempty"`
	// Maximum requests per day; 0 means no per-day limit.
	PerDay int `yaml:"per_day,omitempty"`
}

// PromptRewriteOptions is the config of a "prompt_rewrite" guardrail: find
// text a client injected and strip, replace or block it.
type PromptRewriteOptions struct {
	// The text to look for. Required.
	Match string `yaml:"match,omitempty"`
	// How match is compared: exact, prefix (default), line_exact,
	// line_prefix, paragraph_exact, paragraph_prefix or regex.
	Mode string `yaml:"mode,omitempty"`
	// What to do with a match: strip, replace, block or strip_paragraph.
	Action string `yaml:"action,omitempty"`
	// The text a replace action puts in place of the match.
	Replacement string `yaml:"replacement,omitempty"`
	// The paragraph separator strip_paragraph uses (default a newline, "\n").
	ParagraphBoundary string `yaml:"paragraph_boundary,omitempty"`
	// HTTP status a block action refuses with (default 403).
	BlockStatus int `yaml:"block_status,omitempty"`
	// Where to look: system, messages or all.
	Where []string `yaml:"where,omitempty"`
}

// UnpinOptions is the config of an "unpin" guardrail: a marker in the last
// message clears the conversation's model pin so it is classified again.
type UnpinOptions struct {
	// The marker text. Required.
	Match string `yaml:"match,omitempty"`
	// How match is compared (default prefix).
	Mode string `yaml:"mode,omitempty"`
	// When true, the marker is removed from the message before it is sent.
	Strip bool `yaml:"strip,omitempty"`
}

// ResponseRewriteOptions is the config of a "response_rewrite" guardrail: find
// text in the model's reply and strip, replace or block it. Goes under
// guardrails.post.
type ResponseRewriteOptions struct {
	// The text to look for in the reply. Required.
	Match string `yaml:"match,omitempty"`
	// How match is compared: exact, prefix (default), line_exact,
	// line_prefix, paragraph_exact, paragraph_prefix or regex.
	Mode string `yaml:"mode,omitempty"`
	// What to do with every match: strip (default), replace, block or
	// strip_paragraph.
	Action string `yaml:"action,omitempty"`
	// The text a replace action puts in place of each match.
	Replacement string `yaml:"replacement,omitempty"`
	// The paragraph separator strip_paragraph uses (default a newline, "\n").
	ParagraphBoundary string `yaml:"paragraph_boundary,omitempty"`
	// HTTP status the client gets instead of a blocked reply (default 403).
	BlockStatus int `yaml:"block_status,omitempty"`
}

// ResponseFlagOptions is the config of a "response_flag" guardrail: mark a
// request in the UI when the model's reply contains one of these phrases. The
// reply itself is not changed or held back. Goes under guardrails.post.
type ResponseFlagOptions struct {
	// The phrases to look for, ignoring case, as whole words. A phrase ending
	// in * accepts any word ending: "circumvent*" also finds "circumventing".
	// Required.
	Phrases []string `yaml:"phrases,omitempty"`
	// Where to look: reasoning, text and tool_calls (the arguments, which
	// include the instructions given to subagents). Default: all three.
	Where []string `yaml:"where,omitempty"`
}
