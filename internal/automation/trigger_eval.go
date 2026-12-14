package automation

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

const (
	MaxTriggerContextChars         = 256 * 1024
	MaxTriggerContextSourceChars   = 120
	MaxTriggerContextSummaryChars  = 1000
	MaxTriggerEvidenceItems        = 128
	MaxTriggerEvidenceSourceChars  = 80
	MaxTriggerEvidenceTitleChars   = 160
	MaxTriggerEvidenceRefChars     = 240
	MaxTriggerEvidenceSnippetChars = 1200

	MaxSemanticEvaluationResponseChars = 64 * 1024
	MaxSemanticEvaluationReasonChars   = 8 * 1024
	MaxSemanticEvaluationTitleChars    = 512
	MaxSemanticEvaluationEvidenceRefs  = 128
	MaxSemanticEvaluationRefChars      = 512
)

type TriggerContext struct {
	Source   string            `json:"source"`
	Summary  string            `json:"summary"`
	Evidence []TriggerEvidence `json:"evidence"`
}

type SemanticEvaluation struct {
	Matched      bool     `json:"matched"`
	Confidence   float64  `json:"confidence"`
	Reason       string   `json:"reason"`
	Title        string   `json:"title"`
	EvidenceRefs []string `json:"evidence_refs"`
}

func BoundedTriggerContext(ctx TriggerContext) TriggerContext {
	ctx.Source = trimRunes(strings.TrimSpace(ctx.Source), MaxTriggerContextSourceChars)
	ctx.Summary = trimRunes(strings.TrimSpace(ctx.Summary), MaxTriggerContextSummaryChars)
	total := len([]rune(ctx.Source)) + len([]rune(ctx.Summary))
	evidenceCapacity := min(len(ctx.Evidence), MaxTriggerEvidenceItems)
	evidence := make([]TriggerEvidence, 0, evidenceCapacity)
	for _, item := range ctx.Evidence {
		if len(evidence) >= MaxTriggerEvidenceItems {
			break
		}
		next := TriggerEvidence{
			Source:  trimRunes(strings.TrimSpace(item.Source), MaxTriggerEvidenceSourceChars),
			Title:   trimRunes(strings.TrimSpace(item.Title), MaxTriggerEvidenceTitleChars),
			Ref:     trimRunes(strings.TrimSpace(item.Ref), MaxTriggerEvidenceRefChars),
			Snippet: trimRunes(strings.TrimSpace(item.Snippet), MaxTriggerEvidenceSnippetChars),
		}
		itemSize := len([]rune(next.Source)) + len([]rune(next.Title)) + len([]rune(next.Ref)) + len([]rune(next.Snippet))
		if total+itemSize > MaxTriggerContextChars {
			break
		}
		total += itemSize
		evidence = append(evidence, next)
	}
	ctx.Evidence = evidence
	return ctx
}

func ParseSemanticEvaluation(raw string) (SemanticEvaluation, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return SemanticEvaluation{}, fmt.Errorf("semantic evaluation is empty")
	}
	if len(raw) > MaxSemanticEvaluationResponseChars*utf8.UTFMax || utf8.RuneCountInString(raw) > MaxSemanticEvaluationResponseChars {
		return SemanticEvaluation{}, fmt.Errorf("semantic evaluation exceeds %d characters", MaxSemanticEvaluationResponseChars)
	}
	var eval SemanticEvaluation
	if err := json.Unmarshal([]byte(raw), &eval); err != nil {
		return SemanticEvaluation{}, fmt.Errorf("parse semantic evaluation failed: %w", err)
	}
	return ValidateSemanticEvaluation(eval)
}

func ValidateSemanticEvaluation(eval SemanticEvaluation) (SemanticEvaluation, error) {
	eval.Reason = strings.TrimSpace(eval.Reason)
	eval.Title = strings.TrimSpace(eval.Title)
	if utf8.RuneCountInString(eval.Reason) > MaxSemanticEvaluationReasonChars {
		return SemanticEvaluation{}, fmt.Errorf("semantic evaluation reason exceeds %d characters", MaxSemanticEvaluationReasonChars)
	}
	if utf8.RuneCountInString(eval.Title) > MaxSemanticEvaluationTitleChars {
		return SemanticEvaluation{}, fmt.Errorf("semantic evaluation title exceeds %d characters", MaxSemanticEvaluationTitleChars)
	}
	if math.IsNaN(eval.Confidence) || math.IsInf(eval.Confidence, 0) || eval.Confidence < 0 || eval.Confidence > 1 {
		return SemanticEvaluation{}, fmt.Errorf("semantic evaluation confidence must be between 0 and 1")
	}
	refs := eval.EvidenceRefs[:0]
	seen := make(map[string]bool, len(eval.EvidenceRefs))
	for _, ref := range eval.EvidenceRefs {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] {
			continue
		}
		if utf8.RuneCountInString(ref) > MaxSemanticEvaluationRefChars {
			return SemanticEvaluation{}, fmt.Errorf("semantic evaluation evidence ref exceeds %d characters", MaxSemanticEvaluationRefChars)
		}
		if len(refs) >= MaxSemanticEvaluationEvidenceRefs {
			return SemanticEvaluation{}, fmt.Errorf("semantic evaluation exceeds %d evidence refs", MaxSemanticEvaluationEvidenceRefs)
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	eval.EvidenceRefs = refs
	return eval, nil
}

func ValidateSemanticEvaluationEvidence(eval SemanticEvaluation, ctx TriggerContext) (SemanticEvaluation, error) {
	var err error
	eval, err = ValidateSemanticEvaluation(eval)
	if err != nil {
		return SemanticEvaluation{}, err
	}
	allowed := make(map[string]bool, len(ctx.Evidence)*2)
	for _, evidence := range ctx.Evidence {
		if ref := strings.TrimSpace(evidence.Ref); ref != "" {
			allowed[ref] = true
		}
		if title := strings.TrimSpace(evidence.Title); title != "" {
			allowed[title] = true
		}
	}
	for _, ref := range eval.EvidenceRefs {
		if !allowed[ref] {
			return SemanticEvaluation{}, fmt.Errorf("semantic evaluation evidence ref %q is outside bounded context", ref)
		}
	}
	return eval, nil
}

func trimRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	count := 0
	for index := range value {
		if count == limit {
			return value[:index]
		}
		count++
	}
	return value
}
