package compiler

import (
	"gosplash.dev/splash/internal/effects"
	"gosplash.dev/splash/internal/token"
)

// InferredEffectsComparison compares the known lower bounds of modeled effects.
type InferredEffectsComparison struct {
	Status   ComparisonStatus       `json:"status"`
	Complete bool                   `json:"complete"`
	Changes  []InferredEffectChange `json:"changes"`
}

type InferredEffectChange struct {
	Function     AuthorityFunctionID       `json:"function"`
	AddedKnown   []AuthorityInferredEffect `json:"addedKnown"`
	RemovedKnown []AuthorityInferredEffect `json:"removedKnown"`
	BeforeGap    *AuthorityEffectGap       `json:"beforeGap,omitempty"`
	AfterGap     *AuthorityEffectGap       `json:"afterGap,omitempty"`
}

type AuthorityInferredEffect struct {
	Label            string                `json:"label"`
	Witness          []AuthorityEffectStep `json:"witness"`
	WitnessLength    int                   `json:"witnessLength"`
	WitnessTruncated bool                  `json:"witnessTruncated"`
}

type AuthorityEvidencePoint struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

type AuthorityEffectStep struct {
	Target      string                  `json:"target"`
	Site        AuthorityEvidencePoint  `json:"site"`
	End         AuthorityEvidencePoint  `json:"end"`
	Declaration *AuthorityEvidencePoint `json:"declaration,omitempty"`
}

type AuthorityEffectGap struct {
	Reason           string                 `json:"reason"`
	Site             AuthorityEvidencePoint `json:"site"`
	End              AuthorityEvidencePoint `json:"end"`
	ApprovalBoundary bool                   `json:"approvalBoundary,omitempty"`
}

func (comparison *InferredEffectsComparison) add(base, head *analysis, id AuthorityFunctionID, before, after *effects.Summary) {
	oldEffects, newEffects := inferredSet(before), inferredSet(after)
	oldGap, newGap := base.authorityEffectGap(before), head.authorityEffectGap(after)
	if oldEffects == newEffects && oldGap == nil && newGap == nil {
		return
	}
	if oldGap != nil || newGap != nil {
		comparison.Complete = false
	}
	if oldEffects != newEffects {
		comparison.Status = ComparisonChanged
	} else if comparison.Status == ComparisonUnchanged {
		comparison.Status = ComparisonIndeterminate
	}
	comparison.Changes = append(comparison.Changes, InferredEffectChange{
		Function: id, BeforeGap: oldGap, AfterGap: newGap,
		AddedKnown:   head.authorityEffectWitnesses(after, newEffects&^oldEffects),
		RemovedKnown: base.authorityEffectWitnesses(before, oldEffects&^newEffects),
	})
}

func inferredSet(summary *effects.Summary) effects.EffectSet {
	if summary == nil {
		return effects.None
	}
	return summary.Inferred
}

func (a *analysis) authorityEffectGap(summary *effects.Summary) *AuthorityEffectGap {
	if summary == nil || summary.Gap == nil {
		return nil
	}
	gap := summary.Gap
	return &AuthorityEffectGap{
		Reason: gap.Reason, Site: a.authorityEvidencePoint(gap.Position), End: a.authorityEvidencePoint(gap.End),
		ApprovalBoundary: gap.ApprovalBoundary,
	}
}

func (a *analysis) authorityEffectWitnesses(summary *effects.Summary, changed effects.EffectSet) []AuthorityInferredEffect {
	labels := changed.Labels()
	result := make([]AuthorityInferredEffect, 0, len(labels))
	for _, label := range labels {
		flag, _ := effects.Lookup(label)
		steps, length := summary.InferredWitness(flag)
		effect := AuthorityInferredEffect{
			Label: label, WitnessLength: length, WitnessTruncated: len(steps) < length,
			Witness: make([]AuthorityEffectStep, 0, len(steps)),
		}
		for _, step := range steps {
			projected := AuthorityEffectStep{
				Target: step.Target, Site: a.authorityEvidencePoint(step.Site), End: a.authorityEvidencePoint(step.End),
			}
			if step.Declaration.File != "" {
				declaration := a.authorityEvidencePoint(step.Declaration)
				projected.Declaration = &declaration
			}
			effect.Witness = append(effect.Witness, projected)
		}
		result = append(result, effect)
	}
	return result
}

func (a *analysis) authorityEvidencePoint(position token.Position) AuthorityEvidencePoint {
	point := AuthorityEvidencePoint{Line: position.Line, Column: position.Column}
	if position.File != "" {
		point.Path = a.sourcePath(position.File)
	}
	return point
}
