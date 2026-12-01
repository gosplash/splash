package ir

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// SourceDeclaration identifies a function in its captured source closure.
type SourceDeclaration struct {
	Path   string
	Module string
	Name   string
}

func (declaration SourceDeclaration) valid() bool {
	return declaration.Path != "" && utf8.ValidString(declaration.Path) &&
		declaration.Module != "" && utf8.ValidString(declaration.Module) &&
		declaration.Name != "" && utf8.ValidString(declaration.Name)
}

// SourceApprovalGate binds a checked source approval boundary to its callable.
type SourceApprovalGate struct {
	Declaration SourceDeclaration
	Function    int
	Parameters  []Kind
	Result      Kind
}

// IsSourceApprovalSignature limits source approval to checked scalar values.
func IsSourceApprovalSignature(parameters []Kind, result Kind) bool {
	for _, parameter := range parameters {
		if !IsPrimitiveValue(parameter) {
			return false
		}
	}
	return IsPrimitiveValue(result)
}

// CloneSourceApprovalGates copies gate metadata and each parameter list.
func CloneSourceApprovalGates(gates []SourceApprovalGate) []SourceApprovalGate {
	cloned := slices.Clone(gates)
	for i := range cloned {
		cloned[i].Parameters = slices.Clone(cloned[i].Parameters)
	}
	return cloned
}

// ValidateSourceApprovalGates checks that gate metadata and callable owners
// agree in the representation being validated.
func ValidateSourceApprovalGates(capture string, gates []SourceApprovalGate, entry, toolCount, functionCount int, function func(int) (SourceDeclaration, []Kind, Kind)) error {
	if len(gates) == 0 {
		if capture != "" {
			return fmt.Errorf("source approval capture requires a gate")
		}
	} else {
		digest, ok := strings.CutPrefix(capture, "splash-analysis-v1:sha256:")
		if !ok || len(digest) != 2*sha256.Size || strings.ToLower(digest) != digest {
			return fmt.Errorf("source approval gates require a valid analysis capture identity")
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return fmt.Errorf("source approval gates require a valid analysis capture identity")
		}
		if entry < 0 || toolCount != 0 {
			return fmt.Errorf("source approval gates require an ordinary VM artifact with main")
		}
	}
	functions := make(map[int]bool, len(gates))
	owners := make(map[SourceDeclaration]bool, len(gates))
	for _, gate := range gates {
		if !gate.Declaration.valid() || gate.Function < 0 || gate.Function >= functionCount ||
			functions[gate.Function] || owners[gate.Declaration] {
			return fmt.Errorf("invalid or duplicate source approval gate owner or function")
		}
		owner, params, result := function(gate.Function)
		if owner != gate.Declaration || !IsSourceApprovalSignature(gate.Parameters, gate.Result) ||
			!slices.Equal(params, gate.Parameters) || result != gate.Result {
			return fmt.Errorf("source approval gate does not match its owned function and signature")
		}
		functions[gate.Function], owners[gate.Declaration] = true, true
	}
	for index := range functionCount {
		owner, _, _ := function(index)
		if owner != (SourceDeclaration{}) && !functions[index] {
			return fmt.Errorf("source approval callable is missing its gate")
		}
	}
	return nil
}
