package compiler

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/callgraph"
	"gosplash.dev/splash/internal/effects"
	"gosplash.dev/splash/internal/typechecker"
	"gosplash.dev/splash/internal/types"
)

type ComparisonStatus string

const (
	ComparisonUnchanged     ComparisonStatus = "unchanged"
	ComparisonChanged       ComparisonStatus = "changed"
	ComparisonIndeterminate ComparisonStatus = "indeterminate"
)

// AuthorityFunctionID identifies a declaration across captures of similarly
// laid-out source trees. Moving or renaming a declaration changes its ID.
type AuthorityFunctionID struct {
	Path   string `json:"path"`
	Module string `json:"module"`
	Name   string `json:"name"`
}

func compareAuthorityFunctionIDs(a, b AuthorityFunctionID) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Module, b.Module), cmp.Compare(a.Name, b.Name))
}

type AuthorityDeclarationLocation struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

type DeclaredAuthorityChange struct {
	Function AuthorityFunctionID           `json:"function"`
	Kind     string                        `json:"kind"`
	Before   *AuthorityDeclarationLocation `json:"before"`
	After    *AuthorityDeclarationLocation `json:"after"`
	Added    []string                      `json:"added"`
	Removed  []string                      `json:"removed"`
}

type PublicSignatureChange struct {
	Function AuthorityFunctionID `json:"function"`
	Kind     string              `json:"kind"`
	Before   *Signature          `json:"before"`
	After    *Signature          `json:"after"`
	Reason   string              `json:"reason,omitempty"`
}

type DeclaredAuthorityComparison struct {
	Status  ComparisonStatus          `json:"status"`
	Changes []DeclaredAuthorityChange `json:"changes"`
}

type PublicSignatureComparison struct {
	Status   ComparisonStatus        `json:"status"`
	Complete bool                    `json:"complete"`
	Changes  []PublicSignatureChange `json:"changes"`
}

// AuthorityComparison describes differences in modeled source properties.
type AuthorityComparison struct {
	DeclaredAuthority            DeclaredAuthorityComparison             `json:"declaredAuthority"`
	PublicSignatures             PublicSignatureComparison               `json:"publicSignatures"`
	InferredEffects              *InferredEffectsComparison              `json:"inferredEffects,omitempty"`
	PrivilegedReachability       *PrivilegedReachabilityComparison       `json:"privilegedReachability,omitempty"`
	GateFreeReachability         *PrivilegedReachabilityComparison       `json:"gateFreeReachability,omitempty"`
	ApprovalDeclarations         *AuthorityDeclarationMarkerComparison   `json:"approvalDeclarations,omitempty"`
	ToolDeclarations             *AuthorityDeclarationMarkerComparison   `json:"toolDeclarations,omitempty"`
	ToolInputSchemas             *ToolInputSchemaComparison              `json:"toolInputSchemas,omitempty"`
	RedlineDeclarations          *AuthorityDeclarationMarkerComparison   `json:"redlineDeclarations,omitempty"`
	ModuleContainment            *ModuleContainmentComparison            `json:"moduleContainment,omitempty"`
	SandboxPolicies              *SandboxPolicyComparison                `json:"sandboxPolicies,omitempty"`
	FieldClassifications         *FieldClassificationComparison          `json:"fieldClassifications,omitempty"`
	AgentAllowedDeclarations     *AuthorityDeclarationMarkerComparison   `json:"agentAllowedDeclarations,omitempty"`
	RequiredApprovalPaths        *RequiredApprovalPathComparison         `json:"requiredApprovalPaths,omitempty"`
	ModeledOperationReachability *ModeledOperationReachabilityComparison `json:"modeledOperationReachability,omitempty"`
}

type authorityFunctionFacts struct {
	location *AuthorityDeclarationLocation
	effects  *effects.Summary
	public   *authorityPublicFunction
	owner    *typechecker.TypedFile
}

func (f authorityFunctionFacts) declared() effects.EffectSet {
	if f.location == nil {
		return effects.None
	}
	return f.effects.Declared
}

type authorityPublicFunction struct {
	shape       Signature
	checkedType *types.FunctionType
	declaration *ast.FunctionDecl
}

func (f *authorityPublicFunction) displaySignature() *Signature {
	if f == nil {
		return nil
	}
	f.shape.setDisplayTypes(f.checkedType)
	return &f.shape
}

// CompareAuthority compares two captures verified by this compiler. The
// comparison reports modeled declarations and signatures for human review.
func CompareAuthority(base, head *VerifiedProgram) (AuthorityComparison, error) {
	return compareAuthority(base, head, false, nil)
}

// CompareSemanticAuthority includes the available modeled implementation evidence.
func CompareSemanticAuthority(base, head *VerifiedProgram) (AuthorityComparison, error) {
	return compareAuthority(base, head, true, nil)
}

func compareAuthority(base, head *VerifiedProgram, semantic bool, scope authorityModuleScope) (AuthorityComparison, error) {
	if base == nil || base.verified == nil || head == nil || head.verified == nil {
		return AuthorityComparison{}, ErrUnverifiedProgram
	}
	before, err := base.verified.authorityFacts()
	if err != nil {
		return AuthorityComparison{}, fmt.Errorf("base: %w", err)
	}
	after, err := head.verified.authorityFacts()
	if err != nil {
		return AuthorityComparison{}, fmt.Errorf("head: %w", err)
	}
	ids := make(map[AuthorityFunctionID]struct{}, len(before))
	for id := range before {
		ids[id] = struct{}{}
	}
	for id := range after {
		ids[id] = struct{}{}
	}
	ordered := slices.SortedFunc(maps.Keys(ids), compareAuthorityFunctionIDs)
	comparison := AuthorityComparison{
		DeclaredAuthority: DeclaredAuthorityComparison{Status: ComparisonUnchanged, Changes: []DeclaredAuthorityChange{}},
		PublicSignatures:  PublicSignatureComparison{Status: ComparisonUnchanged, Complete: true, Changes: []PublicSignatureChange{}},
	}
	for _, id := range ordered {
		if !scope.includesFunction(id) {
			continue
		}
		old, next := before[id], after[id]
		oldGrants, newGrants := old.declared(), next.declared()
		if old.location == nil || next.location == nil || oldGrants != newGrants {
			kind := "modified"
			if old.location == nil {
				kind = "added"
			} else if next.location == nil {
				kind = "removed"
			}
			comparison.DeclaredAuthority.Status = ComparisonChanged
			comparison.DeclaredAuthority.Changes = append(comparison.DeclaredAuthority.Changes, DeclaredAuthorityChange{
				Function: id, Kind: kind, Before: old.location, After: next.location,
				Added: (newGrants &^ oldGrants).Labels(), Removed: (oldGrants &^ newGrants).Labels(),
			})
		}
		comparison.PublicSignatures.add(base.verified, head.verified, id, old.public, next.public)
	}
	if !semantic {
		return comparison, nil
	}
	beforePolicies, err := base.verified.containmentPolicies()
	if err != nil {
		return AuthorityComparison{}, fmt.Errorf("base: %w", err)
	}
	afterPolicies, err := head.verified.containmentPolicies()
	if err != nil {
		return AuthorityComparison{}, fmt.Errorf("head: %w", err)
	}
	containment := compareModuleContainment(beforePolicies, afterPolicies, scope)
	scopedContainment := scope != nil && (len(beforePolicies) != 0 || len(afterPolicies) != 0)
	beforeRestrictedInScope := scopeContainsRestrictedModule(scope, beforePolicies)
	afterRestrictedInScope := scopeContainsRestrictedModule(scope, afterPolicies)
	oldGraph, newGraph := base.verified.authorityGraph(before), head.verified.authorityGraph(after)
	inferred := &InferredEffectsComparison{Status: ComparisonUnchanged, Complete: true, Changes: []InferredEffectChange{}}
	// Verification requires source coverage for agent roots and their resolved
	// closures. Inferred effects retain separate approval-host uncertainty.
	reachable := &PrivilegedReachabilityComparison{Status: ComparisonUnchanged, Complete: true, Changes: []PrivilegedReachabilityChange{}}
	gateFree := &PrivilegedReachabilityComparison{Status: ComparisonUnchanged, Complete: true, Changes: []PrivilegedReachabilityChange{}}
	requiredApprovals := &RequiredApprovalPathComparison{Status: ComparisonUnchanged, Complete: true, Changes: []RequiredApprovalPathChange{}}
	operations := &ModeledOperationReachabilityComparison{Status: ComparisonUnchanged, Complete: true, Changes: []ModeledOperationReachabilityChange{}}
	approvals := &AuthorityDeclarationMarkerComparison{Status: ComparisonUnchanged, Changes: []AuthorityDeclarationMarkerChange{}}
	tools := &AuthorityDeclarationMarkerComparison{Status: ComparisonUnchanged, Changes: []AuthorityDeclarationMarkerChange{}}
	redlines := &AuthorityDeclarationMarkerComparison{Status: ComparisonUnchanged, Changes: []AuthorityDeclarationMarkerChange{}}
	allowed := &AuthorityDeclarationMarkerComparison{Status: ComparisonUnchanged, Changes: []AuthorityDeclarationMarkerChange{}}
	toolSchemas := &ToolInputSchemaComparison{
		Status: ComparisonUnchanged, Complete: true,
		Changes: []ToolInputSchemaChange{}, Uncertainties: []ToolInputSchemaUncertainty{},
	}
	sandboxes := &SandboxPolicyComparison{Status: ComparisonUnchanged, Changes: []SandboxPolicyChange{}}
	hasApprovals := len(oldGraph.approvals) != 0 || len(newGraph.approvals) != 0
	approvalDependenciesMayChange := hasApprovals && !sameApprovalDependencies(oldGraph, newGraph)
	var approvalWork approvalPathWork
	if approvalDependenciesMayChange {
		approvalWork = newApprovalPathWork(oldGraph, newGraph)
		approvalWork.scope = scope
	}
	for _, id := range ordered {
		if scope.includesFunction(id) {
			inferred.add(base.verified, head.verified, id, before[id].effects, after[id].effects)
			approvals.add(id, oldGraph.approvals[oldGraph.privileged[id]], newGraph.approvals[newGraph.privileged[id]])
			tools.add(id, oldGraph.tools[id], newGraph.tools[id])
			redlines.add(id, oldGraph.redlines[id], newGraph.redlines[id])
			allowed.add(id, oldGraph.agentAllowed[id], newGraph.agentAllowed[id])
			if err := sandboxes.add(id, before[id], after[id]); err != nil {
				return AuthorityComparison{}, err
			}
			if oldGraph.tools[id] || newGraph.tools[id] {
				toolSchemas.add(id, before[id], oldGraph.tools[id], after[id], newGraph.tools[id])
			}
		}
		if oldGraph.roots[id] == "" && newGraph.roots[id] == "" {
			continue
		}
		// Compare one root at a time and materialize witnesses only for changes.
		oldPaths, newPaths := oldGraph.paths(id, nil), newGraph.paths(id, nil)
		if scopedContainment {
			// No relevant crossing can exist unless the root or a
			// restricted destination belongs to the selected scope.
			rootSelected := scope.includesFunction(id)
			var beforeContainment, afterContainment callgraph.PathTree
			if beforeRestrictedInScope || (rootSelected && len(beforePolicies) != 0) {
				if len(oldPaths) == 0 {
					oldPaths = oldGraph.rootPaths(id, nil)
				}
				beforeContainment = oldPaths
			}
			if afterRestrictedInScope || (rootSelected && len(afterPolicies) != 0) {
				if len(newPaths) == 0 {
					newPaths = newGraph.rootPaths(id, nil)
				}
				afterContainment = newPaths
			}
			if len(beforeContainment) != 0 || len(afterContainment) != 0 {
				containment.addIncoming(id, oldGraph, newGraph, beforeContainment, afterContainment, beforePolicies, afterPolicies, scope)
			}
		}
		reachable.addRoot(oldGraph, newGraph, id, oldPaths, newPaths, scope)
		if len(oldGraph.operations) != 0 || len(newGraph.operations) != 0 {
			operations.addRoot(base.verified, head.verified, oldGraph, newGraph, id, oldPaths, newPaths, scope)
		}
		if !hasApprovals {
			continue
		}
		if approvalDependenciesMayChange {
			requiredApprovals.addRoot(oldGraph, newGraph, id, oldPaths, newPaths, &approvalWork)
		}
		if len(oldGraph.approvals) != 0 {
			oldPaths = oldGraph.paths(id, oldGraph.approvals)
		}
		if len(newGraph.approvals) != 0 {
			newPaths = newGraph.paths(id, newGraph.approvals)
		}
		gateFree.addRoot(oldGraph, newGraph, id, oldPaths, newPaths, scope)
	}
	if !hasApprovals {
		gateFree.Status = reachable.Status
		gateFree.Changes = slices.Clone(reachable.Changes)
		for i := range gateFree.Changes {
			gateFree.Changes[i].Witness = slices.Clone(gateFree.Changes[i].Witness)
		}
	}
	comparison.InferredEffects = inferred
	comparison.PrivilegedReachability = reachable
	comparison.GateFreeReachability = gateFree
	comparison.ApprovalDeclarations = approvals
	comparison.ToolDeclarations = tools
	comparison.ToolInputSchemas = toolSchemas
	comparison.RedlineDeclarations = redlines
	comparison.ModuleContainment = containment
	comparison.SandboxPolicies = sandboxes
	comparison.FieldClassifications = compareFieldClassifications(base.verified, head.verified, scope,
		before, after, oldGraph.tools, newGraph.tools)
	comparison.AgentAllowedDeclarations = allowed
	comparison.RequiredApprovalPaths = requiredApprovals
	comparison.ModeledOperationReachability = operations
	return comparison, nil
}

func (a *analysis) authorityFacts() (map[AuthorityFunctionID]authorityFunctionFacts, error) {
	summaries := make(map[*ast.FunctionDecl]*effects.Summary, len(a.effects))
	for _, summary := range a.effects {
		summaries[summary.Function] = summary
	}
	result := make(map[AuthorityFunctionID]authorityFunctionFacts, len(a.effects))
	for _, owner := range a.modules {
		var module string
		if owner.File.Module != nil {
			module = owner.File.Module.Name
		}
		exposes := make(map[string]bool, len(owner.File.Exposes))
		for _, name := range owner.File.Exposes {
			exposes[name] = true
		}
		for _, fact := range owner.EffectFacts {
			function := fact.Function
			pos := function.Pos()
			id := AuthorityFunctionID{Path: a.sourcePath(pos.File), Module: module, Name: function.Name}
			if _, exists := result[id]; exists {
				return nil, fmt.Errorf("ambiguous function declaration %q in %q", id.Name, id.Path)
			}
			functionFacts := authorityFunctionFacts{
				location: &AuthorityDeclarationLocation{Line: pos.Line, Column: pos.Column},
				effects:  summaries[function],
				owner:    owner,
			}
			if len(exposes) == 0 || exposes[function.Name] {
				fnType := checkedFunctionType(owner, function)
				functionFacts.public = &authorityPublicFunction{
					shape: a.functionSignatureShape(fnType, function), checkedType: fnType, declaration: function,
				}
			}
			result[id] = functionFacts
		}
	}
	return result, nil
}

func (c *PublicSignatureComparison) add(base, head *analysis, id AuthorityFunctionID, before, after *authorityPublicFunction) {
	if before == nil && after == nil {
		return
	}
	reason := before.uncertainty()
	if reason == "" {
		reason = after.uncertainty()
	}
	var kind string
	switch {
	case before == nil:
		kind = "added"
	case after == nil:
		kind = "removed"
	case knownSignatureDifference(base, head, before, after):
		kind = "modified"
	case reason != "":
		kind = "indeterminate"
	default:
		return
	}
	if reason != "" {
		c.Complete = false
	}
	if kind != "indeterminate" {
		c.Status = ComparisonChanged
	} else if c.Status == ComparisonUnchanged {
		c.Status = ComparisonIndeterminate
	}
	c.Changes = append(c.Changes, PublicSignatureChange{
		Function: id, Kind: kind, Before: before.displaySignature(), After: after.displaySignature(), Reason: reason,
	})
}

func (f *authorityPublicFunction) uncertainty() string {
	if f == nil {
		return ""
	}
	signature := &f.shape
	if len(signature.TypeParameters) != 0 {
		return "generic signature equivalence is outside this comparison"
	}
	if signature.ReturnTypeIdentity.Kind == "" {
		return "checked return type identity is unavailable"
	}
	for _, parameter := range signature.Parameters {
		if parameter.TypeIdentity.Kind == "" {
			return "checked parameter type identity is unavailable"
		}
	}
	return ""
}

func knownSignatureDifference(base, head *analysis, before, after *authorityPublicFunction) bool {
	a, b := &before.shape, &after.shape
	if a.Async != b.Async || len(a.TypeParameters) != len(b.TypeParameters) || len(a.Parameters) != len(b.Parameters) {
		return true
	}
	oldReturn, newReturn := a.ReturnTypeIdentity, b.ReturnTypeIdentity
	if oldReturn.Kind == "" {
		oldReturn = base.partialSignatureTypeIdentity(before.declaration.ReturnType, before.checkedType.Return)
	}
	if newReturn.Kind == "" {
		newReturn = head.partialSignatureTypeIdentity(after.declaration.ReturnType, after.checkedType.Return)
	}
	if differentKnownTypes(oldReturn, newReturn) {
		return true
	}
	for i, old := range a.Parameters {
		next := b.Parameters[i]
		if old.Name != next.Name || old.HasDefault != next.HasDefault || old.Variadic != next.Variadic {
			return true
		}
		oldType, nextType := old.TypeIdentity, next.TypeIdentity
		if oldType.Kind == "" {
			oldType = base.partialSignatureTypeIdentity(before.declaration.Params[i].Type, before.checkedType.Params[i])
		}
		if nextType.Kind == "" {
			nextType = head.partialSignatureTypeIdentity(after.declaration.Params[i].Type, after.checkedType.Params[i])
		}
		if differentKnownTypes(oldType, nextType) {
			return true
		}
	}
	return false
}

// Compare established parts of a checked type independently. An unknown or
// symbolic leaf does not erase a concrete difference in another branch.
func differentKnownTypes(a, b TypeIdentity) bool {
	if a.Kind == "" || b.Kind == "" || a.Kind == "typeParameter" || b.Kind == "typeParameter" {
		return false
	}
	if a.Kind != b.Kind || a.Name != b.Name || a.Path != b.Path ||
		len(a.Arguments) != len(b.Arguments) || len(a.Parameters) != len(b.Parameters) {
		return true
	}
	for i, argument := range a.Arguments {
		if differentKnownTypes(argument, b.Arguments[i]) {
			return true
		}
	}
	for i, parameter := range a.Parameters {
		if differentKnownTypes(parameter, b.Parameters[i]) {
			return true
		}
	}
	return a.ReturnType != nil && b.ReturnType != nil && differentKnownTypes(*a.ReturnType, *b.ReturnType)
}
