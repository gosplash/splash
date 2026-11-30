package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"gosplash.dev/splash/internal/bytecode"
)

const (
	maxPromotionReceiptBytes = 64 * 1024
	maxPromotedFixtureInput  = maxArtifactFixtureInput + 2*((maxPromotionReceiptBytes+2)/3*4) + 128
	localPromotionPrefix     = "splash-governed-warehouse-promotion-v1:sha256:"
	integrationPrefix        = "splash-governed-vm-integration-v1:sha256:"
)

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
	hosted := readReceiptObject(hostedBytes)
	candidate := hosted.candidate()
	localDigest, localID := hosted.text("localReceiptSha256"), hosted.text("localPromotionId")
	origins := hosted.object("origins")
	if hosted.number("schemaVersion") != 1 || candidate.repository == "" || candidate.ref == "" || candidate.commit == "" ||
		!lowerHex(localDigest, 64) || !taggedDigest(localID, localPromotionPrefix) || len(origins) != 3 {
		return "", errors.New("invalid hosted promotion receipt")
	}
	if digestText(localBytes) != localDigest {
		return "", errors.New("local promotion receipt digest mismatch")
	}
	local := readReceiptObject(localBytes)
	transcriptDigest := local.object("oracle").text("transcriptDigest")
	records := local.object("artifacts")
	if local.number("schemaVersion") != 1 || local.text("promotionId") != localID ||
		!taggedDigest(transcriptDigest, "sha256:") || len(records) != 3 {
		return "", errors.New("invalid local promotion receipt")
	}
	if local.candidate() != candidate {
		return "", errors.New("promotion candidate mismatch")
	}
	// Check the complete triplet before any of its bytes reach the bytecode decoder.
	for _, entry := range []struct {
		role string
		raw  []byte
	}{{"read", artifacts.Read}, {"commit", artifacts.Commit}, {"shortage", artifacts.Shortage}} {
		originID := origins.object(entry.role).text("integrationId")
		record := records.object(entry.role)
		if !taggedDigest(originID, integrationPrefix) || originID != record.text("integrationId") {
			return "", fmt.Errorf("promoted %s integration mismatch", entry.role)
		}
		artifact := record.object("artifact")
		if !validPromotedArtifact(artifact, entry.role) {
			return "", fmt.Errorf("invalid promoted %s artifact record", entry.role)
		}
		if artifact.number("size") != int64(len(entry.raw)) || artifact.text("digest") != "sha256:"+digestText(entry.raw) {
			return "", fmt.Errorf("promoted %s artifact digest mismatch", entry.role)
		}
	}
	return transcriptDigest, nil
}

func validPromotedArtifact(artifact receiptObject, role string) bool {
	selection := artifact.object("selection")
	size := artifact.number("size")
	if artifact.text("name") != role+".spb" || artifact.text("kind") != "splash-vm-governed-bytecode" ||
		artifact.number("formatVersion") != 1 || artifact.number("profile") != 2 ||
		size <= 0 || size > bytecode.MaxClosedApplicationBytes || !taggedDigest(artifact.text("digest"), "sha256:") ||
		selection.text("entry") != role+".splash" {
		return false
	}
	if role == "read" {
		tool := selection.object("tool")
		return tool.text("path") == readDeclaration.Path && tool.text("module") == readDeclaration.Module &&
			tool.text("name") == readDeclaration.Name
	}
	return selection["tool"] == nil
}

// Admission projects exact member names from the authenticated objects.
// Other evidence values are parsed for JSON validity without imposing a schema.
type receiptObject map[string]any

type promotionCandidate struct {
	repository string
	ref        string
	commit     string
}

func (object receiptObject) object(name string) receiptObject {
	value, _ := object[name].(receiptObject)
	return value
}

func (object receiptObject) text(name string) string {
	value, _ := object[name].(string)
	return value
}

func (object receiptObject) number(name string) int64 {
	value, _ := object[name].(json.Number)
	integer, err := value.Int64()
	if err != nil {
		return 0
	}
	return integer
}

func (object receiptObject) candidate() promotionCandidate {
	return promotionCandidate{
		repository: object.text("candidateRepository"),
		ref:        object.text("candidateRef"),
		commit:     object.text("candidateCommit"),
	}
}

func readReceiptObject(raw []byte) receiptObject {
	if !validReceiptUnicode(raw) {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, ok := readReceiptValue(decoder, 0)
	if !ok {
		return nil
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil
	}
	object, _ := value.(receiptObject)
	return object
}

func readReceiptValue(decoder *json.Decoder, depth int) (any, bool) {
	// Bound the stack independently of the receipt's byte limit.
	if depth > 10_000 {
		return nil, false
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, false
	}
	switch token {
	case json.Delim('{'):
		object := make(receiptObject)
		for decoder.More() {
			key, err := decoder.Token()
			name, isName := key.(string)
			if _, exists := object[name]; err != nil || !isName || exists {
				return nil, false
			}
			value, ok := readReceiptValue(decoder, depth+1)
			if !ok {
				return nil, false
			}
			object[name] = value
		}
		end, err := decoder.Token()
		return object, err == nil && end == json.Delim('}')
	case json.Delim('['):
		for decoder.More() {
			if _, ok := readReceiptValue(decoder, depth+1); !ok {
				return nil, false
			}
		}
		// No admission field uses arrays, so a non-object marker suffices.
		end, err := decoder.Token()
		return json.Delim('['), err == nil && end == json.Delim(']')
	default:
		_, delimiter := token.(json.Delim)
		return token, !delimiter
	}
}

func validReceiptUnicode(raw []byte) bool {
	if !utf8.Valid(raw) {
		return false
	}
	// Reject unpaired UTF-16 escapes before decoding turns them into U+FFFD.
	for index := 0; index < len(raw); index++ {
		if raw[index] != '\\' {
			continue
		}
		index++
		if index >= len(raw) || raw[index] != 'u' {
			continue
		}
		if len(raw)-index < 5 {
			return false
		}
		unit, err := strconv.ParseUint(string(raw[index+1:index+5]), 16, 16)
		if err != nil || unit >= 0xDC00 && unit <= 0xDFFF {
			return false
		}
		index += 4
		if unit < 0xD800 || unit > 0xDBFF {
			continue
		}
		if len(raw)-index < 7 || string(raw[index+1:index+3]) != `\u` {
			return false
		}
		low, err := strconv.ParseUint(string(raw[index+3:index+7]), 16, 16)
		if err != nil || low < 0xDC00 || low > 0xDFFF {
			return false
		}
		index += 6
	}
	return true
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
