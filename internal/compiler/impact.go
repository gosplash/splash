package compiler

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// ImpactDeclarationID identifies a checked declaration across similarly laid
// out captures. Source import aliases do not participate in its identity.
type ImpactDeclarationID struct {
	AuthorityFunctionID
	Kind string `json:"kind"`
}

type ImpactChange struct {
	Declaration ImpactDeclarationID           `json:"declaration"`
	Kind        string                        `json:"kind"`
	Reasons     []string                      `json:"reasons"`
	Before      *AuthorityDeclarationLocation `json:"before"`
	After       *AuthorityDeclarationLocation `json:"after"`
}

type ImpactSourceChange struct {
	Path    string   `json:"path"`
	Kind    string   `json:"kind"`
	Reasons []string `json:"reasons"`
}

type ImpactAffected struct {
	Declaration ImpactDeclarationID `json:"declaration"`
	Reasons     []ImpactReason      `json:"reasons"`
}

type ImpactReason struct {
	Capture string               `json:"capture"`
	Kind    string               `json:"kind"`
	Via     *ImpactDeclarationID `json:"via,omitempty"`
	Path    string               `json:"path,omitempty"`
}

type ImpactGap struct {
	Kind        string                        `json:"kind"`
	Scope       string                        `json:"scope"`
	Path        string                        `json:"path"`
	Declaration *ImpactDeclarationID          `json:"declaration,omitempty"`
	Location    *AuthorityDeclarationLocation `json:"location,omitempty"`
	Reason      string                        `json:"reason"`
}

type ImpactCaptureCoverage struct {
	Scope                   string      `json:"scope"`
	Complete                bool        `json:"complete"`
	CallEdgesComplete       bool        `json:"callEdgesComplete"`
	TypeEdgesComplete       bool        `json:"typeEdgesComplete"`
	SourceStructureComplete bool        `json:"sourceStructureComplete"`
	TotalGaps               int         `json:"totalGaps"`
	Gaps                    []ImpactGap `json:"gaps"`
}

type ImpactCoverage struct {
	Complete     bool                  `json:"complete"`
	Base         ImpactCaptureCoverage `json:"base"`
	Candidate    ImpactCaptureCoverage `json:"candidate"`
	OutsideModel []string              `json:"outsideModel"`
}

type ImpactProjection struct {
	Limit              int  `json:"limit"`
	TotalChanges       int  `json:"totalChanges"`
	TotalSourceChanges int  `json:"totalSourceChanges"`
	TotalAffected      int  `json:"totalAffected"`
	Truncated          bool `json:"truncated"`
}

// ImpactReport describes modeled Splash source dependencies. The coverage and
// projection fields describe different limits on what the report establishes.
type ImpactReport struct {
	Changes           []ImpactChange         `json:"changes"`
	SourceChanges     []ImpactSourceChange   `json:"sourceChanges"`
	Affected          []ImpactAffected       `json:"affected"`
	Root              *ImpactRootEvidence    `json:"root,omitempty"`
	Coverage          ImpactCoverage         `json:"coverage"`
	Projection        ImpactProjection       `json:"projection"`
	Authority         *ImpactAuthorityReport `json:"authority"`
	RequiresFullSuite bool                   `json:"requiresFullSuite"`
}

func compareImpactIDs(a, b ImpactDeclarationID) int {
	return cmp.Or(compareAuthorityFunctionIDs(a.AuthorityFunctionID, b.AuthorityFunctionID), cmp.Compare(a.Kind, b.Kind))
}

// CompareImpact compares two AnalyzeForImpact captures even when source policy
// cannot verify them. Authority comparison is available only when both
// verified handles authorize those exact captures.
func CompareImpact(base, candidate *AnalyzedProgram, baseVerified, candidateVerified *VerifiedProgram, limit int) (ImpactReport, error) {
	return compareImpact(base, candidate, baseVerified, candidateVerified, limit, nil)
}

// CompareImpactWithRoot also reports exact function membership in each
// capture. The caller supplies the canonical path, module, and name.
func CompareImpactWithRoot(base, candidate *AnalyzedProgram, baseVerified, candidateVerified *VerifiedProgram, limit int, root AuthorityFunctionID) (ImpactReport, error) {
	if root.Path == "" || root.Name == "" {
		return ImpactReport{}, errors.New("impact root requires a path and function name")
	}
	return compareImpact(base, candidate, baseVerified, candidateVerified, limit, &root)
}

func compareImpact(base, candidate *AnalyzedProgram, baseVerified, candidateVerified *VerifiedProgram, limit int, root *AuthorityFunctionID) (ImpactReport, error) {
	if base == nil || base.snapshot == nil || candidate == nil || candidate.snapshot == nil {
		return ImpactReport{}, ErrInvalidAnalysis
	}
	if base.snapshot.modules[len(base.snapshot.modules)-1].File.SourcePath == "" ||
		candidate.snapshot.modules[len(candidate.snapshot.modules)-1].File.SourcePath == "" {
		return ImpactReport{}, errors.New("impact comparison requires captures analyzed for impact")
	}
	if (baseVerified != nil && baseVerified.verified != base.snapshot) || (candidateVerified != nil && candidateVerified.verified != candidate.snapshot) {
		return ImpactReport{}, errors.New("impact authority handles do not match the analyzed captures")
	}
	if limit < 1 || limit > MaxContextLimit {
		return ImpactReport{}, fmt.Errorf("impact limit must be between 1 and %d", MaxContextLimit)
	}
	before, after := buildImpactCapture(base.snapshot), buildImpactCapture(candidate.snapshot)
	changes := impactDeclarationChanges(before, after)
	sourceChanges := impactSourceChanges(before, after)
	affected := make(map[ImpactDeclarationID][]ImpactReason)
	before.collectAffected("base", changes, sourceChanges, affected)
	after.collectAffected("candidate", changes, sourceChanges, affected)
	baseCoverage, candidateCoverage := before.coverage(limit), after.coverage(limit)
	report := ImpactReport{
		Changes: changes[:min(limit, len(changes))], SourceChanges: sourceChanges[:min(limit, len(sourceChanges))],
		Affected: make([]ImpactAffected, 0, min(limit, len(affected))), RequiresFullSuite: true,
		Coverage: ImpactCoverage{
			Complete: baseCoverage.Complete && candidateCoverage.Complete, Base: baseCoverage, Candidate: candidateCoverage,
			OutsideModel: []string{"generated_artifacts", "external_services_and_host_behavior", "test_and_build_inputs", "runtime_state", "compiler_and_toolchain_changes"},
		},
		Projection: ImpactProjection{
			Limit: limit, TotalChanges: len(changes), TotalSourceChanges: len(sourceChanges), TotalAffected: len(affected),
			Truncated: max(len(changes), len(sourceChanges), len(affected), baseCoverage.TotalGaps, candidateCoverage.TotalGaps) > limit,
		},
	}
	ordered := slices.SortedFunc(maps.Keys(affected), compareImpactIDs)
	for _, id := range ordered[:min(limit, len(ordered))] {
		report.Affected = append(report.Affected, ImpactAffected{Declaration: id, Reasons: affected[id]})
	}
	if root != nil {
		id := ImpactDeclarationID{AuthorityFunctionID: *root, Kind: "function"}
		report.Root = &ImpactRootEvidence{
			Declaration: id,
			Base:        before.rootEvidence(id, "base", baseCoverage.Complete, affected[id]),
			Candidate:   after.rootEvidence(id, "candidate", candidateCoverage.Complete, affected[id]),
		}
	}
	if baseVerified != nil && candidateVerified != nil {
		comparison, err := CompareSemanticAuthority(baseVerified, candidateVerified)
		if err != nil {
			return ImpactReport{}, err
		}
		authority := projectImpactAuthority(comparison, limit)
		report.Authority = &authority
		report.Projection.Truncated = report.Projection.Truncated || authority.Truncated
	}
	return report, nil
}
