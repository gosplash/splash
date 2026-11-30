package warehouse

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
	"gosplash.dev/splash/internal/vm"
)

const (
	maxPromotionReceiptBytes = 64 * 1024
	maxPromotedFixtureInput  = maxArtifactFixtureInput + 2*((maxPromotionReceiptBytes+2)/3*4) + 128
	localPromotionPrefix     = "splash-governed-warehouse-promotion-v1:sha256:"
	integrationPrefix        = "splash-governed-vm-integration-v1:sha256:"
)

// PromotedFixture owns the role-checked programs and expected transcript digest
// of one receipt-bound snapshot. Its zero value is invalid.
type PromotedFixture struct {
	programs            FixturePrograms
	transcriptDigest    string
	hostedReceiptDigest [sha256.Size]byte
	commitDigest        [sha256.Size]byte
	shortageDigest      [sha256.Size]byte
}

// NewReadRuntime creates an isolated runtime for the promoted stock tool.
func (fixture *PromotedFixture) NewReadRuntime(output io.Writer, limits vm.Limits) (*vm.Runtime, error) {
	return fixture.programs.NewReadRuntime(output, limits)
}

// NewCommitRuntime creates a runtime that requires an approval for this commit target.
func (fixture *PromotedFixture) NewCommitRuntime(output io.Writer, limits vm.Limits) (*vm.Runtime, error) {
	return vm.NewPromotedReservationBatchRuntime(fixture.programs.commit, output, limits,
		fixture.hostedReceiptDigest, "commit", fixture.commitDigest)
}

// NewShortageRuntime creates a runtime that requires an approval for this shortage target.
func (fixture *PromotedFixture) NewShortageRuntime(output io.Writer, limits vm.Limits) (*vm.Runtime, error) {
	return vm.NewPromotedReservationBatchRuntime(fixture.programs.shortage, output, limits,
		fixture.hostedReceiptDigest, "shortage", fixture.shortageDigest)
}

// TranscriptDigest returns the recorded SHA-256 with its sha256: prefix.
func (fixture *PromotedFixture) TranscriptDigest() string {
	return fixture.transcriptDigest
}

// LoadPromotedFixture checks a snapshot against the raw hosted receipt digest
// supplied by the trusted supervisor. The supervisor authenticates the origin
// and checks freshness before calling this loader.
func LoadPromotedFixture(input io.Reader, expectedReceipt string) (*PromotedFixture, error) {
	if !lowerHex(expectedReceipt, 64) {
		return nil, errors.New("invalid hosted promotion receipt SHA-256")
	}
	data, err := io.ReadAll(io.LimitReader(input, maxPromotedFixtureInput+1))
	if err != nil {
		return nil, fmt.Errorf("read promoted fixture: %w", err)
	}
	if len(data) > maxPromotedFixtureInput {
		return nil, errors.New("promoted fixture input exceeds the byte limit")
	}
	hostedBytes, localBytes, artifacts, err := readPromotedEnvelope(data)
	if err != nil {
		return nil, err
	}
	hostedReceiptDigest := sha256.Sum256(hostedBytes)
	if fmt.Sprintf("%x", hostedReceiptDigest) != expectedReceipt {
		return nil, errors.New("hosted promotion receipt digest mismatch")
	}
	transcriptDigest, err := admitPromotedArtifacts(hostedBytes, localBytes, artifacts)
	if err != nil {
		return nil, err
	}
	programs, err := prepareArtifacts(artifacts)
	if err != nil {
		return nil, err
	}
	return &PromotedFixture{
		programs: *programs, transcriptDigest: transcriptDigest, hostedReceiptDigest: hostedReceiptDigest,
		commitDigest: sha256.Sum256(artifacts.Commit), shortageDigest: sha256.Sum256(artifacts.Shortage),
	}, nil
}

func readPromotedEnvelope(data []byte) ([]byte, []byte, fixtureArtifacts, error) {
	var hosted, local []byte
	var artifacts fixtureArtifacts
	if err := readPromotionEnvelope(data, map[string]promotionEnvelopeField{
		"hostedReceipt": {&hosted, maxPromotionReceiptBytes}, "localReceipt": {&local, maxPromotionReceiptBytes},
		"read":   {&artifacts.Read, bytecode.MaxClosedApplicationBytes},
		"commit": {&artifacts.Commit, bytecode.MaxClosedApplicationBytes}, "shortage": {&artifacts.Shortage, bytecode.MaxClosedApplicationBytes},
	}); err != nil {
		return nil, nil, fixtureArtifacts{}, err
	}
	return hosted, local, artifacts, nil
}

type promotionEnvelopeField struct {
	destination *[]byte
	limit       int
}

func readPromotionEnvelope(data []byte, fields map[string]promotionEnvelopeField) error {
	invalid := errors.New("invalid promoted fixture envelope")
	decoder := json.NewDecoder(bytes.NewReader(data))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return invalid
	}
	for decoder.More() {
		key, err := decoder.Token()
		name, _ := key.(string)
		field, found := fields[name]
		var text string
		if err != nil || !found || decoder.Decode(&text) != nil || len(text) > base64.StdEncoding.EncodedLen(field.limit) ||
			strings.ContainsAny(text, "\r\n") {
			return invalid
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(text)
		if err != nil || len(raw) == 0 || len(raw) > field.limit {
			return invalid
		}
		*field.destination = raw
		delete(fields, name)
	}
	if close, err := decoder.Token(); err != nil || close != json.Delim('}') || len(fields) != 0 {
		return invalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return invalid
	}
	return nil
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
		return tool.text("path") == stockDeclaration.Path && tool.text("module") == stockDeclaration.Module &&
			tool.text("name") == stockDeclaration.Name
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
