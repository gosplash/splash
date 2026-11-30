package compiler

// ImpactAuthorityReport keeps authority coverage and totals when change rows
// are projected to a prefix. Comparison is detached from both captures.
type ImpactAuthorityReport struct {
	Comparison AuthorityComparison `json:"comparison"`
	Totals     map[string]int      `json:"totals"`
	Truncated  bool                `json:"truncated"`
}

func projectImpactAuthority(comparison AuthorityComparison, limit int) ImpactAuthorityReport {
	report := ImpactAuthorityReport{Totals: make(map[string]int)}
	limitAuthorityRows(&report, "declaredAuthority", &comparison.DeclaredAuthority.Changes, limit)
	limitAuthorityRows(&report, "publicSignatures", &comparison.PublicSignatures.Changes, limit)
	limitAuthorityRows(&report, "inferredEffects", &comparison.InferredEffects.Changes, limit)
	limitAuthorityRows(&report, "privilegedReachability", &comparison.PrivilegedReachability.Changes, limit)
	limitAuthorityRows(&report, "gateFreeReachability", &comparison.GateFreeReachability.Changes, limit)
	limitAuthorityRows(&report, "approvalDeclarations", &comparison.ApprovalDeclarations.Changes, limit)
	limitAuthorityRows(&report, "toolDeclarations", &comparison.ToolDeclarations.Changes, limit)
	limitAuthorityRows(&report, "toolInputSchemas", &comparison.ToolInputSchemas.Changes, limit)
	limitAuthorityRows(&report, "toolInputSchemaUncertainties", &comparison.ToolInputSchemas.Uncertainties, limit)
	limitAuthorityRows(&report, "redlineDeclarations", &comparison.RedlineDeclarations.Changes, limit)
	limitAuthorityRows(&report, "moduleContainment", &comparison.ModuleContainment.Changes, limit)
	limitAuthorityRows(&report, "sandboxPolicies", &comparison.SandboxPolicies.Changes, limit)
	limitAuthorityRows(&report, "fieldClassifications", &comparison.FieldClassifications.Changes, limit)
	limitAuthorityRows(&report, "fieldClassificationUncertainties", &comparison.FieldClassifications.Uncertainties, limit)
	limitAuthorityRows(&report, "toolReturnClassificationUncertainties", &comparison.FieldClassifications.ToolReturnUncertainties, limit)
	limitAuthorityRows(&report, "agentAllowedDeclarations", &comparison.AgentAllowedDeclarations.Changes, limit)
	limitAuthorityRows(&report, "requiredApprovalPaths", &comparison.RequiredApprovalPaths.Changes, limit)
	limitAuthorityRows(&report, "modeledOperationReachability", &comparison.ModeledOperationReachability.Changes, limit)
	report.Comparison = comparison
	return report
}

func limitAuthorityRows[T any](report *ImpactAuthorityReport, name string, rows *[]T, limit int) {
	report.Totals[name] = len(*rows)
	if len(*rows) > limit {
		*rows = (*rows)[:limit]
		report.Truncated = true
	}
}
