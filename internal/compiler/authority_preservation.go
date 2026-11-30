package compiler

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"unicode/utf8"
)

const (
	AuthorityPreserved       = "preserved"
	AuthorityReviewRequired  = "review_required"
	AuthorityIndeterminate   = "indeterminate"
	preservationDigestPrefix = "splash-preservation-contract-v%d:sha256:"
)

// AuthorityPreservationContract pins two entry closures and the required
// properties. The caller supplies the trusted contract and verifier.
type AuthorityPreservationContract struct {
	id             string
	baseAnalysisID string
	headAnalysisID string
	properties     []string
	modules        []AuthorityModuleID
}

type AuthorityPreservationProperty struct {
	Property string           `json:"property"`
	Status   ComparisonStatus `json:"status"`
	Complete bool             `json:"complete"`
}

type AuthorityPreservationResult struct {
	Verdict    string                          `json:"verdict"`
	Reason     string                          `json:"reason,omitempty"`
	ContractID string                          `json:"contractId,omitempty"`
	Properties []AuthorityPreservationProperty `json:"properties"`
	Comparison *AuthorityComparison            `json:"comparison"`
	Modules    []AuthorityPreservationModule   `json:"modules,omitempty"`
}

type AuthorityPreservationModule struct {
	Module      AuthorityModuleID `json:"module"`
	BasePresent bool              `json:"basePresent"`
	HeadPresent bool              `json:"headPresent"`
}

// ParseAuthorityPreservationContract accepts one unambiguous closure or module contract.
func ParseAuthorityPreservationContract(data []byte) (*AuthorityPreservationContract, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("preservation contract must be UTF-8")
	}
	var version int
	var scope string
	var modules []json.RawMessage
	contract := &AuthorityPreservationContract{}
	fields := map[string]any{
		"schemaVersion": &version, "scope": &scope, "modules": &modules,
		"baseAnalysisId": &contract.baseAnalysisID, "headAnalysisId": &contract.headAnalysisID,
		"preserve": &contract.properties,
	}
	if err := decodePreservationObject(data, fields); err != nil {
		return nil, err
	}
	_, noModuleField := fields["modules"]
	switch {
	case version == 1 && scope == "entryClosure" && noModuleField:
	case version == 2 && scope == "modules" && len(modules) != 0:
		seen := make(map[AuthorityModuleID]bool, len(modules))
		for _, raw := range modules {
			var module AuthorityModuleID
			if err := decodePreservationObject(raw, map[string]any{"path": &module.Path, "module": &module.Module}); err != nil {
				return nil, err
			}
			if !preservationModulePath(module.Path) || module.Module == "" || seen[module] {
				return nil, fmt.Errorf("invalid or repeated preservation module %q in %q", module.Module, module.Path)
			}
			seen[module] = true
			contract.modules = append(contract.modules, module)
		}
	default:
		return nil, errors.New("preservation contract requires version 1 entryClosure or version 2 modules scope")
	}
	if !validAnalysisID(contract.baseAnalysisID) || !validAnalysisID(contract.headAnalysisID) {
		return nil, errors.New("preservation contract requires valid base and head analysis identities")
	}
	if len(contract.properties) == 0 {
		return nil, errors.New("preservation contract requires at least one property")
	}
	available := preservationComparisons(AuthorityComparison{})
	for _, name := range contract.properties {
		if _, ok := available[name]; !ok {
			return nil, fmt.Errorf("unknown or repeated preservation property %q", name)
		}
		delete(available, name)
	}
	digest := sha256.Sum256(data)
	contract.id = fmt.Sprintf(preservationDigestPrefix, version) + hex.EncodeToString(digest[:])
	return contract, nil
}

func preservationModulePath(path string) bool {
	// sourcePath can distinguish an entry spelling from a clean imported path
	// that points to a different capture at the same lexical location.
	if entry, prefixed := strings.CutPrefix(path, "./"); prefixed {
		return fs.ValidPath(entry) && entry != "." && !strings.ContainsAny(entry, "/\\\x00")
	}
	return fs.ValidPath(path) && path != "." && !strings.ContainsAny(path, "\\\x00")
}

func decodePreservationObject(data []byte, fields map[string]any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return errors.New("preservation contract requires a JSON object")
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		name, _ := key.(string)
		destination, ok := fields[name]
		if !ok {
			return fmt.Errorf("unknown or repeated preservation contract field %q", name)
		}
		delete(fields, name)
		if err := decoder.Decode(destination); err != nil {
			return fmt.Errorf("invalid preservation contract field %q: %w", name, err)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("unexpected data after preservation contract")
	}
	return nil
}

func validAnalysisID(id string) bool {
	digest, ok := strings.CutPrefix(id, analysisIdentityPrefix)
	if !ok || len(digest) != sha256.Size*2 || digest != strings.ToLower(digest) {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

// EvaluateAuthorityPreservation checks the verified snapshots against the
// contract. Incomplete evidence takes precedence over a known change.
func EvaluateAuthorityPreservation(base, head *VerifiedProgram, contract *AuthorityPreservationContract) (AuthorityPreservationResult, error) {
	result := AuthorityPreservationResult{
		Verdict: AuthorityIndeterminate, Properties: []AuthorityPreservationProperty{},
	}
	if contract == nil || contract.id == "" {
		result.Reason = "invalid_contract"
		return result, nil
	}
	result.ContractID = contract.id
	if base == nil || base.verified == nil || head == nil || head.verified == nil {
		result.Reason = "unverified_capture"
		return result, nil
	}
	if (&AnalyzedProgram{snapshot: base.verified}).Identity().AnalysisID != contract.baseAnalysisID {
		result.Reason = "baseline_identity_mismatch"
		return result, nil
	}
	if (&AnalyzedProgram{snapshot: head.verified}).Identity().AnalysisID != contract.headAnalysisID {
		result.Reason = "candidate_identity_mismatch"
		return result, nil
	}
	var scope authorityModuleScope
	scopeComplete := true
	if len(contract.modules) != 0 {
		scope = make(authorityModuleScope, len(contract.modules))
		baseline, candidate := base.verified.authorityModules(), head.verified.authorityModules()
		for _, module := range contract.modules {
			scope[module] = struct{}{}
			// A canonical module must resolve uniquely in both snapshots.
			before, after := baseline[module] == 1, candidate[module] == 1
			scopeComplete = scopeComplete && before && after
			result.Modules = append(result.Modules, AuthorityPreservationModule{
				Module: module, BasePresent: before, HeadPresent: after,
			})
		}
	}
	comparison, err := compareAuthority(base, head, true, scope)
	if err != nil {
		result.Reason = "comparison_unavailable"
		return result, err
	}
	result.Comparison = &comparison
	properties := preservationComparisons(comparison)
	result.Verdict = AuthorityPreserved
	for _, name := range contract.properties {
		status, complete := preservationCoverage(properties[name])
		if !scopeComplete {
			complete = false
			if status == ComparisonUnchanged {
				status = ComparisonIndeterminate
			}
		}
		result.Properties = append(result.Properties, AuthorityPreservationProperty{
			Property: name, Status: status, Complete: complete,
		})
		if !complete || status == ComparisonIndeterminate {
			result.Verdict, result.Reason = AuthorityIndeterminate, "incomplete_evidence"
		} else if status == ComparisonChanged && result.Verdict == AuthorityPreserved {
			result.Verdict = AuthorityReviewRequired
		}
	}
	if !scopeComplete {
		result.Verdict, result.Reason = AuthorityIndeterminate, "scope_unavailable"
	}
	return result, nil
}

func preservationComparisons(c AuthorityComparison) map[string]any {
	return map[string]any{
		"declaredAuthority": c.DeclaredAuthority, "publicSignatures": c.PublicSignatures,
		"inferredEffects": c.InferredEffects, "privilegedReachability": c.PrivilegedReachability,
		"gateFreeReachability": c.GateFreeReachability, "approvalDeclarations": c.ApprovalDeclarations,
		"toolDeclarations": c.ToolDeclarations, "toolInputSchemas": c.ToolInputSchemas,
		"redlineDeclarations": c.RedlineDeclarations, "moduleContainment": c.ModuleContainment,
		"sandboxPolicies": c.SandboxPolicies, "fieldClassifications": c.FieldClassifications,
		"agentAllowedDeclarations": c.AgentAllowedDeclarations, "requiredApprovalPaths": c.RequiredApprovalPaths,
		"modeledOperationReachability": c.ModeledOperationReachability,
	}
}

func preservationCoverage(comparison any) (ComparisonStatus, bool) {
	var status ComparisonStatus
	var complete bool
	switch c := comparison.(type) {
	case DeclaredAuthorityComparison:
		status, complete = c.Status, true
	case PublicSignatureComparison:
		status, complete = c.Status, c.Complete
	case *InferredEffectsComparison:
		if c != nil {
			status, complete = c.Status, c.Complete
		}
	case *PrivilegedReachabilityComparison:
		if c != nil {
			status, complete = c.Status, c.Complete
		}
	case *AuthorityDeclarationMarkerComparison:
		if c != nil {
			status, complete = c.Status, true
		}
	case *ToolInputSchemaComparison:
		if c != nil {
			status, complete = c.Status, c.Complete
		}
	case *ModuleContainmentComparison:
		if c != nil {
			status, complete = c.Status, true
		}
	case *SandboxPolicyComparison:
		if c != nil {
			status, complete = c.Status, true
		}
	case *FieldClassificationComparison:
		if c != nil {
			status, complete = c.Status, c.Complete
		}
	case *RequiredApprovalPathComparison:
		if c != nil {
			status, complete = c.Status, c.Complete
		}
	case *ModeledOperationReachabilityComparison:
		if c != nil {
			status, complete = c.Status, c.Complete
		}
	}
	switch status {
	case ComparisonUnchanged, ComparisonChanged:
		return status, complete
	default:
		return ComparisonIndeterminate, false
	}
}
