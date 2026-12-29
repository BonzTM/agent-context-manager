// Package summarize provides Summarizer implementations behind the
// core.Summarizer seam. Deterministic is the default and the always-available
// fallback: it selects verbatim statements with no LLM call, so compaction works
// offline and reproducibly. LLM-backed summarizers (reusing the host agent's
// model) are provided alongside it.
package summarize

import (
	"context"

	"github.com/bonztm/agent-context-manager/internal/core"
)

const (
	defaultTargetTokens = 512
	charsPerToken       = 4
)

// Deterministic produces an extractive, no-LLM summary. Every line is a verbatim
// piece of an original message, labeled with who said it and whether it is a
// rule, a question, an unresolved point, an error, or a decision. Explicit user
// rules are kept first. Bulky tool output is replaced by a statement of its size.
type Deterministic struct{}

// Provenance identifies the extractive summarizer.
func (Deterministic) Provenance() core.SummaryProvenance {
	return core.SummaryProvenance{Summarizer: core.SummarizerDeterministic, Quality: core.QualityExtractive}
}

// Summarize renders the extract. It never returns an error.
func (d Deterministic) Summarize(_ context.Context, in core.SummarizeInput) (core.SummarizeResult, error) {
	result := core.SummarizeResult{SummaryProvenance: d.Provenance()}
	if len(in.Sources) == 0 {
		return result, nil
	}
	target := in.TargetTokens
	if target <= 0 {
		target = defaultTargetTokens
	}
	result.Text = extract(in, target)
	return result, nil
}
