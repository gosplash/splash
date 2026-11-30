package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
)

const (
	maxPromotionReceiptBytes = 64 * 1024
	maxPromotedFixtureInput  = maxArtifactFixtureInput + 2*((maxPromotionReceiptBytes+2)/3*4) + 128
	localPromotionPrefix     = "splash-governed-warehouse-promotion-v1:sha256:"
	integrationPrefix        = "splash-governed-vm-integration-v1:sha256:"
)

type promotionCandidate struct {
	Repository string `json:"candidateRepository"`
	Ref        string `json:"candidateRef"`
	Commit     string `json:"candidateCommit"`
}

// These projections use only the facts the synthetic host needs from the
// two authenticated receipts. Promotion owns the remaining evidence fields.
type hostedPromotionReceipt struct {
	promotionCandidate
	SchemaVersion      int    `json:"schemaVersion"`
	LocalPromotionID   string `json:"localPromotionId"`
	LocalReceiptSHA256 string `json:"localReceiptSha256"`
	Origins            map[string]struct {
		IntegrationID string `json:"integrationId"`
	} `json:"origins"`
}

type localPromotionReceipt struct {
	promotionCandidate
	SchemaVersion int    `json:"schemaVersion"`
	PromotionID   string `json:"promotionId"`
	Oracle        struct {
		TranscriptDigest string `json:"transcriptDigest"`
	} `json:"oracle"`
	Artifacts map[string]struct {
		IntegrationID string           `json:"integrationId"`
		Artifact      promotedArtifact `json:"artifact"`
	} `json:"artifacts"`
}

type promotedArtifact struct {
	Name          string            `json:"name"`
	Kind          string            `json:"kind"`
	FormatVersion int               `json:"formatVersion"`
	Profile       int               `json:"profile"`
	Size          int               `json:"size"`
	Digest        string            `json:"digest"`
	Selection     promotedSelection `json:"selection"`
}

type promotedSelection struct {
	Entry string              `json:"entry"`
	Tool  *ir.ToolDeclaration `json:"tool"`
}

func runPromotedFixture(input io.Reader, output io.Writer, expectedReceipt string) error {
	if !lowerHex(expectedReceipt, 64) {
		return errors.New("invalid hosted promotion receipt SHA-256")
	}
	data, err := io.ReadAll(io.LimitReader(input, maxPromotedFixtureInput+1))
	if err != nil {
		return fmt.Errorf("read promoted fixture: %w", err)
	}
	if len(data) > maxPromotedFixtureInput {
		return errors.New("promoted fixture input exceeds the byte limit")
	}
	hostedBytes, localBytes, artifacts, err := readPromotedEnvelope(data)
	if err != nil {
		return err
	}
	if digestText(hostedBytes) != expectedReceipt {
		return errors.New("hosted promotion receipt digest mismatch")
	}
	transcriptDigest, err := admitPromotedArtifacts(hostedBytes, localBytes, artifacts)
	if err != nil {
		return err
	}
	var evidence bytes.Buffer
	if err := gradeArtifacts(artifacts, &evidence); err != nil {
		return err
	}
	if "sha256:"+digestText(evidence.Bytes()) != transcriptDigest {
		return errors.New("promoted Warehouse transcript digest mismatch")
	}
	_, err = evidence.WriteTo(output)
	return err
}

func readPromotedEnvelope(data []byte) ([]byte, []byte, fixtureArtifacts, error) {
	invalid := errors.New("invalid promoted fixture envelope")
	var hosted, local []byte
	var artifacts fixtureArtifacts
	fields := map[string]struct {
		destination *[]byte
		limit       int
	}{
		"hostedReceipt": {&hosted, maxPromotionReceiptBytes}, "localReceipt": {&local, maxPromotionReceiptBytes},
		"read":   {&artifacts.Read, bytecode.MaxClosedApplicationBytes},
		"commit": {&artifacts.Commit, bytecode.MaxClosedApplicationBytes}, "shortage": {&artifacts.Shortage, bytecode.MaxClosedApplicationBytes},
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return nil, nil, fixtureArtifacts{}, invalid
	}
	for decoder.More() {
		key, err := decoder.Token()
		name, _ := key.(string)
		field, found := fields[name]
		var text string
		if err != nil || !found || decoder.Decode(&text) != nil || len(text) > base64.StdEncoding.EncodedLen(field.limit) ||
			strings.ContainsAny(text, "\r\n") {
			return nil, nil, fixtureArtifacts{}, invalid
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(text)
		if err != nil || len(raw) == 0 || len(raw) > field.limit {
			return nil, nil, fixtureArtifacts{}, invalid
		}
		*field.destination = raw
		delete(fields, name)
	}
	if close, err := decoder.Token(); err != nil || close != json.Delim('}') || len(fields) != 0 {
		return nil, nil, fixtureArtifacts{}, invalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, nil, fixtureArtifacts{}, invalid
	}
	return hosted, local, artifacts, nil
}

func admitPromotedArtifacts(hostedBytes, localBytes []byte, artifacts fixtureArtifacts) (string, error) {
	var hosted hostedPromotionReceipt
	if json.Unmarshal(hostedBytes, &hosted) != nil || hosted.SchemaVersion != 1 ||
		hosted.Repository == "" || hosted.Ref == "" || hosted.Commit == "" ||
		!lowerHex(hosted.LocalReceiptSHA256, 64) || !taggedDigest(hosted.LocalPromotionID, localPromotionPrefix) || len(hosted.Origins) != 3 {
		return "", errors.New("invalid hosted promotion receipt")
	}
	if digestText(localBytes) != hosted.LocalReceiptSHA256 {
		return "", errors.New("local promotion receipt digest mismatch")
	}
	var local localPromotionReceipt
	if json.Unmarshal(localBytes, &local) != nil || local.SchemaVersion != 1 ||
		local.PromotionID != hosted.LocalPromotionID || !taggedDigest(local.Oracle.TranscriptDigest, "sha256:") || len(local.Artifacts) != 3 {
		return "", errors.New("invalid local promotion receipt")
	}
	if local.promotionCandidate != hosted.promotionCandidate {
		return "", errors.New("promotion candidate mismatch")
	}
	// Check the complete triplet before any of its bytes reach the bytecode decoder.
	for _, entry := range []struct {
		role string
		raw  []byte
	}{{"read", artifacts.Read}, {"commit", artifacts.Commit}, {"shortage", artifacts.Shortage}} {
		origin := hosted.Origins[entry.role]
		record := local.Artifacts[entry.role]
		if !taggedDigest(origin.IntegrationID, integrationPrefix) || origin.IntegrationID != record.IntegrationID {
			return "", fmt.Errorf("promoted %s integration mismatch", entry.role)
		}
		if !record.Artifact.valid(entry.role) {
			return "", fmt.Errorf("invalid promoted %s artifact record", entry.role)
		}
		if record.Artifact.Size != len(entry.raw) || record.Artifact.Digest != "sha256:"+digestText(entry.raw) {
			return "", fmt.Errorf("promoted %s artifact digest mismatch", entry.role)
		}
	}
	return local.Oracle.TranscriptDigest, nil
}

func (artifact promotedArtifact) valid(role string) bool {
	tool := artifact.Selection.Tool
	return artifact.Name == role+".spb" && artifact.Kind == "splash-vm-governed-bytecode" && artifact.FormatVersion == 1 && artifact.Profile == 2 &&
		artifact.Size > 0 && artifact.Size <= bytecode.MaxClosedApplicationBytes && taggedDigest(artifact.Digest, "sha256:") &&
		artifact.Selection.Entry == role+".splash" && ((role == "read" && tool != nil && *tool == readDeclaration) || (role != "read" && tool == nil))
}

func lowerHex(value string, size int) bool {
	if len(value) != size {
		return false
	}
	for _, digit := range value {
		if (digit < '0' || digit > '9') && (digit < 'a' || digit > 'f') {
			return false
		}
	}
	return true
}

func taggedDigest(value, prefix string) bool {
	digest, ok := strings.CutPrefix(value, prefix)
	return ok && lowerHex(digest, 64)
}

func digestText(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
