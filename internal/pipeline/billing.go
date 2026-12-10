package pipeline

// billingOf is how provider is paid for, recorded on each request it serves
// (#89): its configured billing, "metered" when unset. "" for a request that
// never reached an upstream (or an unknown provider) — no billing to record.
func (p *Pipeline) billingOf(provider string) string {
	cfg, ok := p.providers[provider]
	if !ok {
		return ""
	}
	if cfg.Billing == "" {
		return "metered"
	}
	return cfg.Billing
}
