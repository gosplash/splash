package compiler

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

func impactSourceChanges(before, after *impactCapture) []ImpactSourceChange {
	paths := make(map[string]*impactSource, len(before.sources)+len(after.sources))
	maps.Copy(paths, before.sources)
	maps.Copy(paths, after.sources)
	changes := make([]ImpactSourceChange, 0)
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		old, next := before.sources[path], after.sources[path]
		change := ImpactSourceChange{Path: path, Kind: "modified"}
		switch {
		case old == nil:
			change.Kind, change.Reasons = "added", []string{"source_added"}
		case next == nil:
			change.Kind, change.Reasons = "removed", []string{"source_removed"}
		default:
			if old.module != next.module {
				change.Reasons = append(change.Reasons, "module")
			}
			if !slices.Equal(old.exports, next.exports) {
				change.Reasons = append(change.Reasons, "exports")
			}
			if !slices.Equal(old.imports, next.imports) {
				change.Reasons = append(change.Reasons, "imports")
			}
			if !slices.Equal(old.structureAtSurvivingDeclarations(after), next.structureAtSurvivingDeclarations(before)) {
				change.Reasons = append(change.Reasons, "source_structure")
			}
			if !sameImpactDeclarationOrder(old.order, next.order, before, after) {
				change.Reasons = append(change.Reasons, "declaration_order")
			}
		}
		if len(change.Reasons) != 0 {
			changes = append(changes, change)
		}
	}
	return changes
}

// Retain the position of source text around surviving declarations, while
// allowing added and removed declarations to count as their own changes.
func (source *impactSource) structureAtSurvivingDeclarations(other *impactCapture) []string {
	parts := make([]string, 0, len(source.between))
	var pending strings.Builder
	for i, id := range source.order {
		gap := source.between[i]
		if other.declarations[id] == nil {
			pending.WriteString(gap)
			continue
		}
		if pending.Len() > 0 {
			pending.WriteString(gap)
			gap = pending.String()
			pending.Reset()
		}
		parts = append(parts, gap)
	}
	last := source.between[len(source.between)-1]
	if pending.Len() > 0 {
		pending.WriteString(last)
		last = pending.String()
	}
	return append(parts, last)
}

func sameImpactDeclarationOrder(old, next []ImpactDeclarationID, before, after *impactCapture) bool {
	i, j := 0, 0
	for {
		for i < len(old) && after.declarations[old[i]] == nil {
			i++
		}
		for j < len(next) && before.declarations[next[j]] == nil {
			j++
		}
		if i == len(old) || j == len(next) {
			return i == len(old) && j == len(next)
		}
		if old[i] != next[j] {
			return false
		}
		i++
		j++
	}
}

func (c *impactCapture) collectAffected(capture string, changes []ImpactChange, sourceChanges []ImpactSourceChange, affected map[ImpactDeclarationID][]ImpactReason) {
	add := func(id ImpactDeclarationID, kind string, via *ImpactDeclarationID, path string) {
		for _, reason := range affected[id] {
			if reason.Capture == capture && reason.Kind == kind {
				return
			}
		}
		affected[id] = append(affected[id], ImpactReason{Capture: capture, Kind: kind, Via: via, Path: path})
	}

	roots := make([]ImpactDeclarationID, 0, len(changes))
	for _, change := range changes {
		if c.declarations[change.Declaration] != nil {
			roots = append(roots, change.Declaration)
			add(change.Declaration, "declaration_changed", nil, "")
		}
	}
	c.walkImpact(roots, func(edge impactDependency, target ImpactDeclarationID) {
		add(edge.declaration, edge.kind, &target, "")
	})

	if len(changes)+len(sourceChanges) == 0 {
		return
	}
	modules := make(map[string]bool)
	for _, change := range sourceChanges {
		if c.sources[change.Path] != nil {
			modules[change.Path] = true
			c.gaps = append(c.gaps, ImpactGap{
				Kind: "source_structure", Scope: "module_and_importers", Path: change.Path,
				Reason: "source structure and initialization dependencies are only partially modeled",
			})
		}
	}
	fallback := make(map[ImpactDeclarationID]bool)
	for _, gap := range c.gaps {
		switch gap.Kind {
		case "unresolved_call", "unmodeled_source_dependency":
			// A target could have changed anywhere in this capture. Widen
			// from the unknown call's owner even when it has no known edge
			// to any changed declaration.
			fallback[*gap.Declaration] = true
			add(*gap.Declaration, gap.Kind, nil, "")
		case "type_dependency", "source_structure":
			modules[gap.Path] = true
		}
	}
	paths := slices.Sorted(maps.Keys(modules))
	for head := 0; head < len(paths); head++ {
		path := paths[head]
		for _, id := range c.sources[path].order {
			fallback[id] = true
			add(id, "module_scope", nil, path)
		}
		for _, importer := range c.importers[path] {
			if !modules[importer] {
				modules[importer] = true
				paths = append(paths, importer)
			}
		}
	}
	c.walkImpact(slices.SortedFunc(maps.Keys(fallback), compareImpactIDs), func(edge impactDependency, target ImpactDeclarationID) {
		add(edge.declaration, "coverage_fallback_dependency", &target, "")
	})
}

// walkImpact visits each reachable vertex once per walk. Visiting edges to an
// already queued vertex preserves a dependency reason even for a changed root.
func (c *impactCapture) walkImpact(queue []ImpactDeclarationID, visit func(impactDependency, ImpactDeclarationID)) {
	seen := make(map[ImpactDeclarationID]bool, len(queue))
	for _, id := range queue {
		seen[id] = true
	}
	for head := 0; head < len(queue); head++ {
		target := queue[head]
		for _, edge := range c.reverse[target] {
			visit(edge, target)
			if !seen[edge.declaration] {
				seen[edge.declaration] = true
				queue = append(queue, edge.declaration)
			}
		}
	}
}

func (c *impactCapture) coverage(limit int) ImpactCaptureCoverage {
	report := ImpactCaptureCoverage{
		Scope: "entry_closure", Complete: len(c.gaps) == 0, CallEdgesComplete: true, TypeEdgesComplete: true,
		SourceStructureComplete: true, TotalGaps: len(c.gaps),
	}
	for _, gap := range c.gaps {
		switch gap.Kind {
		case "unresolved_call", "unmodeled_source_dependency":
			report.CallEdgesComplete = false
		case "type_dependency":
			report.TypeEdgesComplete = false
		case "source_structure":
			report.SourceStructureComplete = false
		}
	}
	slices.SortFunc(c.gaps, func(a, b ImpactGap) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Path, b.Path),
			compareImpactGapOwners(a.Declaration, b.Declaration), compareImpactLocations(a.Location, b.Location),
			cmp.Compare(a.Reason, b.Reason))
	})
	report.Gaps = c.gaps[:min(limit, len(c.gaps))]
	return report
}

func compareImpactGapOwners(a, b *ImpactDeclarationID) int {
	if a == nil || b == nil {
		return cmp.Compare(boolOrder(a != nil), boolOrder(b != nil))
	}
	return compareImpactIDs(*a, *b)
}

func compareImpactLocations(a, b *AuthorityDeclarationLocation) int {
	if a == nil || b == nil {
		return cmp.Compare(boolOrder(a != nil), boolOrder(b != nil))
	}
	return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
}

func boolOrder(value bool) int {
	if value {
		return 1
	}
	return 0
}
