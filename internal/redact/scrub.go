package redact

import (
	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// The Scrub* functions re-apply the policy to rows already stored, so a
// database written under an older, looser policy is cleaned when the
// policy tightens (sqlite.ScrubExisting). They are idempotent: hashes and
// derived billing account ids already in a row are kept as they are, so
// they still join with new data.

// ScrubAttrs re-applies the policy to a stored span or event attribute map.
func (p Policy) ScrubAttrs(runtime string, a map[string]string) {
	acct := a[model.BillingAccountAttr]
	dropContent(a)
	p.identity(a)
	for k := range a {
		if looksLikeBillingID(k) && !identityKeys[k] {
			delete(a, k)
		}
	}
	if billingAccountShaped(acct) {
		a[model.BillingAccountAttr] = acct
	} else {
		delete(a, model.BillingAccountAttr)
	}
	keepAllowed(a, false, p.keptWhole(a, false))
}

// scrapeSources are the runtimes scraped points are stored under
// (scrape.Target.source and the profiles).
var scrapeSources = map[string]bool{"prometheus": true, "llamacpp": true, "vllm": true, "ollama": true}

// ScrubLabels re-applies the policy to a stored metric point's or
// rollup's labels. Whether a point was scraped is not stored; points of
// the scrape sources get the scrape label policy.
func (p Policy) ScrubLabels(runtime string, a map[string]string) {
	if scrapeSources[runtime] {
		p.scrapedLabels(a)
		return
	}
	p.attrs(runtime, a, nil, true)
}

// alertLabelKeys are the labels the alert engine and colony views put on
// alerts themselves (not copied from a metric).
var alertLabelKeys = map[string]bool{
	"agent": true, "band": true, "cc": true, "check": true, "endpoint": true, "gate": true, "host": true,
	"host_id": true, "kind": true, "plan": true, "root_id": true, "run_id": true, "runtime": true,
	"scope_id": true, "scope": true, "series": true, "signal": true, "source": true, "station": true,
	"store": true, "window": true, "workspace": true, "repo": true, "billing_model": true,
}

// ScrubAlertLabels re-applies the policy to a stored alert's labels: a
// metric alert copies the metric's labels, which get the metric label
// policy; the engine's own labels are kept when they are short names.
func (p Policy) ScrubAlertLabels(a map[string]string) {
	own := map[string]string{}
	for k, v := range a {
		if alertLabelKeys[k] && tokenShaped(v, maxTok, maxSpaces) && !secretValue.MatchString(v) {
			own[k] = v
			delete(a, k)
		}
	}
	// Labels of scraped points are a superset of the OTLP list; either
	// policy may have produced the alert, so keep what either keeps.
	b := make(map[string]string, len(a))
	for k, v := range a {
		b[k] = v
	}
	p.scrapedLabels(a)
	p.attrs("", b, nil, true)
	for k, v := range b {
		if _, ok := a[k]; !ok {
			a[k] = v
		}
	}
	for k, v := range own {
		a[k] = v
	}
}
