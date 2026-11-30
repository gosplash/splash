package compiler

import (
	"crypto/sha256"
	"errors"
	"strconv"
	"unicode/utf8"

	"gosplash.dev/splash/internal/bytecode"
)

const governedArtifactIdentityPrefix = "splash-governed-vm-artifact-v1:sha256:"

var errGovernedEffectCoverage = errors.New("governed artifact derivation requires complete effect coverage")

// GovernedVMSelection describes the capture entry and, for tool-only emission,
// the exact checked declaration. A missing Tool selects the main entry.
type GovernedVMSelection struct {
	Entry string               `json:"entry"`
	Tool  *AuthorityFunctionID `json:"tool,omitempty"`
}

// GovernedVMArtifact records an exact derivation from verified source. The
// receiving builder must authenticate the emitter and capture independently.
type GovernedVMArtifact struct {
	Kind          string              `json:"kind"`
	FormatVersion uint16              `json:"formatVersion"`
	Profile       uint16              `json:"profile"`
	Selection     GovernedVMSelection `json:"selection"`
	Size          int                 `json:"size"`
	Digest        string              `json:"digest"`
	ArtifactID    string              `json:"artifactId"`
	Bytes         []byte              `json:"bytes"`
}

// EmitGovernedVMWithProvenance derives a governed artifact and reports the
// exact source capture and measured compiler digest associated with its bytes.
func (v *VerifiedProgram) EmitGovernedVMWithProvenance(compilerDigest [sha256.Size]byte, tool *AuthorityFunctionID) (GovernedVMArtifact, VerificationProvenance, error) {
	return v.emitGovernedVMWithProvenance(compilerDigest, tool, false)
}

// EmitGovernedVMBatchToolWithProvenance records the typed export and exact bytes
// of a verified batch tool derivation in the distinct batch tool profile.
func (v *VerifiedProgram) EmitGovernedVMBatchToolWithProvenance(compilerDigest [sha256.Size]byte, tool AuthorityFunctionID) (GovernedVMArtifact, VerificationProvenance, error) {
	return v.emitGovernedVMWithProvenance(compilerDigest, &tool, true)
}

func (v *VerifiedProgram) emitGovernedVMWithProvenance(compilerDigest [sha256.Size]byte, tool *AuthorityFunctionID, batchTool bool) (GovernedVMArtifact, VerificationProvenance, error) {
	if v == nil || v.verified == nil {
		return GovernedVMArtifact{}, VerificationProvenance{}, ErrUnverifiedProgram
	}
	if !v.effectsComplete {
		return GovernedVMArtifact{}, VerificationProvenance{}, errGovernedEffectCoverage
	}

	selection := GovernedVMSelection{Entry: v.verified.sourcePath(v.verified.entryPath)}
	if !utf8.ValidString(selection.Entry) {
		return GovernedVMArtifact{}, VerificationProvenance{}, errors.New("governed artifact capture entry is not valid UTF-8")
	}
	profile := uint16(bytecode.GovernedArtifactProfile)
	var raw []byte
	var err error
	if tool == nil {
		raw, err = v.EmitGovernedVM()
	} else {
		selected := *tool
		selection.Tool = &selected
		if batchTool {
			profile = bytecode.GovernedBatchToolArtifactProfile
			raw, err = v.EmitGovernedVMBatchTool(selected)
		} else {
			raw, err = v.EmitGovernedVMTool(selected)
		}
	}
	if err != nil {
		return GovernedVMArtifact{}, VerificationProvenance{}, err
	}

	evidence := v.verificationProvenance(compilerDigest)
	artifact := GovernedVMArtifact{
		Kind: "splash-vm-governed-bytecode", FormatVersion: bytecode.GovernedArtifactVersion,
		Profile: profile, Selection: selection,
		Size: len(raw), Digest: formatSHA256(sha256.Sum256(raw)), Bytes: raw,
	}
	fields := []string{evidence.VerificationID, artifact.Kind, strconv.Itoa(int(artifact.FormatVersion)),
		strconv.Itoa(int(artifact.Profile)), selection.Entry}
	if tool := selection.Tool; tool != nil {
		fields = append(fields, "tool", tool.Path, tool.Module, tool.Name)
	} else {
		fields = append(fields, "main")
	}
	fields = append(fields, strconv.Itoa(artifact.Size), artifact.Digest)
	artifact.ArtifactID = manifestIdentity(governedArtifactIdentityPrefix, fields...)
	return artifact, evidence, nil
}
