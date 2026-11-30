package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/vm"
)

const (
	maxConfigBytes  = 64 * 1024
	maxAdapterBytes = 16 * 1024
)

type adapterConfig struct {
	python, adapter, database string
}

type workerConfig struct {
	adapterConfig
	issuer, issuanceID string
	authorization      authorizationJSON
	grant              grantJSON
}

type operationJSON struct {
	Name    string `json:"name"`
	Version uint32 `json:"version"`
}

func (operation *operationJSON) UnmarshalJSON(data []byte) error {
	return decodeObject(data, map[string]any{"name": &operation.Name, "version": &operation.Version})
}

type lineJSON struct {
	SKU      int64 `json:"sku"`
	Quantity int64 `json:"quantity"`
}

func (line *lineJSON) UnmarshalJSON(data []byte) error {
	return decodeObject(data, map[string]any{"sku": &line.SKU, "quantity": &line.Quantity})
}

type authorizationJSON struct {
	Operation          operationJSON `json:"operation"`
	Lines              []lineJSON    `json:"lines"`
	Scope              []int64       `json:"scope"`
	Principal          string        `json:"principal"`
	Invocation         string        `json:"invocation"`
	ExpiresUnixSeconds int64         `json:"expiresUnixSeconds"`
	ExpiresNanoseconds int64         `json:"expiresNanoseconds"`
}

func (auth *authorizationJSON) UnmarshalJSON(data []byte) error {
	return decodeObject(data, map[string]any{
		"operation": &auth.Operation, "lines": &auth.Lines, "scope": &auth.Scope,
		"principal": &auth.Principal, "invocation": &auth.Invocation,
		"expiresUnixSeconds": &auth.ExpiresUnixSeconds, "expiresNanoseconds": &auth.ExpiresNanoseconds,
	})
}

type grantJSON struct {
	principal, invocation string
	scope                 []int64
}

func (grant *grantJSON) UnmarshalJSON(data []byte) error {
	return decodeObject(data, map[string]any{
		"principal": &grant.principal, "invocation": &grant.invocation, "scope": &grant.scope,
	})
}

func readConfig(input io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(input, maxConfigBytes+1))
	if err != nil || len(data) > maxConfigBytes || !utf8.Valid(data) {
		return nil, errors.New("cannot read a bounded UTF-8 configuration")
	}
	return data, nil
}

func decodeConfig(input io.Reader) (workerConfig, error) {
	var config workerConfig
	data, err := readConfig(input)
	if err != nil {
		return config, err
	}
	if err := decodeObject(data, map[string]any{
		"python": &config.python, "adapter": &config.adapter, "database": &config.database,
		"issuer": &config.issuer, "issuanceId": &config.issuanceID,
		"authorization": &config.authorization, "grant": &config.grant,
	}); err != nil {
		return config, errors.New("invalid trusted configuration")
	}
	return config, config.validatePaths()
}

func (config adapterConfig) validatePaths() error {
	for _, path := range []string{config.python, config.adapter, config.database} {
		if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
			return errors.New("Python, adapter and database paths must be absolute")
		}
	}
	return nil
}

func (config workerConfig) access(target vm.DurableReservationTarget) (vm.DurableReservationBatchAccess, error) {
	var access vm.DurableReservationBatchAccess
	auth := config.authorization
	if config.issuer == "" || config.issuanceID == "" || auth.Principal == "" || auth.Invocation == "" ||
		config.grant.principal == "" || config.grant.invocation == "" ||
		auth.ExpiresNanoseconds < 0 || auth.ExpiresNanoseconds >= int64(time.Second) {
		return access, errors.New("invalid issuance or invocation identity")
	}
	request, err := batchRequest(auth.Lines)
	if err != nil {
		return access, err
	}
	approvalScope, err := vm.NewReservationBatchScope(auth.Scope)
	if err != nil {
		return access, err
	}
	grantScope, err := vm.NewReservationBatchScope(config.grant.scope)
	if err != nil {
		return access, err
	}
	return vm.DurableReservationBatchAccess{
		Issuance: vm.DurableReservationBatchRequest{
			Issuer: config.issuer, IssuanceID: config.issuanceID, Target: target,
			Authorization: vm.ReservationBatchAuthorization{
				Operation: hostops.Contract(auth.Operation),
				Request:   request,
				Scope:     approvalScope,
				Identity:  vm.InvocationIdentity{Principal: auth.Principal, Invocation: auth.Invocation},
				ExpiresAt: time.Unix(auth.ExpiresUnixSeconds, auth.ExpiresNanoseconds).UTC(),
			},
		},
		Identity: vm.InvocationIdentity{Principal: config.grant.principal, Invocation: config.grant.invocation},
		Scope:    grantScope,
		Reserve:  config.reserve,
	}, nil
}

type targetJSON struct {
	ReceiptSHA256  string `json:"receiptSha256"`
	Role           string `json:"role"`
	ArtifactSHA256 string `json:"artifactSha256"`
}

type requestJSON struct {
	Issuer        string            `json:"issuer"`
	IssuanceID    string            `json:"issuanceId"`
	Target        targetJSON        `json:"target"`
	Authorization authorizationJSON `json:"authorization"`
}

func adapterRequest(request vm.DurableReservationBatchRequest) requestJSON {
	auth := request.Authorization
	return requestJSON{
		Issuer: request.Issuer, IssuanceID: request.IssuanceID,
		Target: targetJSON{
			ReceiptSHA256:  hex.EncodeToString(request.Target.ReceiptDigest[:]),
			Role:           request.Target.Role,
			ArtifactSHA256: hex.EncodeToString(request.Target.ArtifactDigest[:]),
		},
		Authorization: authorizationJSON{
			Operation:          operationJSON(auth.Operation),
			Lines:              batchLines(auth.Request),
			Scope:              auth.Scope.SKUs(),
			Principal:          auth.Identity.Principal,
			Invocation:         auth.Identity.Invocation,
			ExpiresUnixSeconds: auth.ExpiresAt.Unix(),
			ExpiresNanoseconds: int64(auth.ExpiresAt.Nanosecond()),
		},
	}
}

type receiptJSON struct {
	ID    int64      `json:"id"`
	Lines []lineJSON `json:"lines"`
}

type adapterReply struct {
	digest             [sha256.Size]byte
	state, consumption string
	result             *resultJSON
}

func decodeDigest(text string) ([sha256.Size]byte, bool) {
	var digest [sha256.Size]byte
	decoded, err := hex.DecodeString(text)
	if err != nil || len(decoded) != len(digest) || hex.EncodeToString(decoded) != text {
		return digest, false
	}
	copy(digest[:], decoded)
	return digest, true
}

func decodeAdapterWireReply(data []byte) (adapterReply, error) {
	var reply adapterReply
	invalid := errors.New("invalid durable store reply")
	if len(data) > maxAdapterBytes || !utf8.Valid(data) {
		return reply, invalid
	}
	var digest string
	var result json.RawMessage
	if err := decodeObject(data, map[string]any{
		"requestDigest": &digest, "state": &reply.state, "consumption": &reply.consumption, "result": &result,
	}); err != nil {
		return reply, invalid
	}
	var ok bool
	if reply.digest, ok = decodeDigest(digest); !ok {
		return reply, invalid
	}
	if reply.consumption != "unconsumed" && reply.consumption != "consumed" {
		return reply, invalid
	}
	switch reply.state {
	case "no_dispatch":
		if reply.consumption != "unconsumed" || string(result) != "null" {
			return reply, invalid
		}
		return reply, nil
	case "committed", "rejected":
	default:
		return reply, invalid
	}

	reply.result = new(resultJSON)
	var receipt json.RawMessage
	if err := decodeObject(result, map[string]any{"outcome": &reply.result.Outcome, "receipt": &receipt}); err != nil {
		return reply, invalid
	}
	if string(receipt) != "null" {
		reply.result.Receipt = new(receiptJSON)
		record := reply.result.Receipt
		if err := decodeObject(receipt, map[string]any{"id": &record.ID, "lines": &record.Lines}); err != nil {
			return reply, invalid
		}
	}
	return reply, nil
}

func decodeAdapterReply(data []byte) (vm.DurableReservationBatchReply, error) {
	wire, err := decodeAdapterWireReply(data)
	if err != nil {
		return vm.DurableReservationBatchReply{}, err
	}
	reply := vm.DurableReservationBatchReply{RequestDigest: wire.digest}
	if wire.consumption == "consumed" {
		reply.Consumption = vm.DurableConsumed
	}
	if wire.result == nil {
		return reply, nil
	}
	if wire.state == "committed" {
		reply.State = vm.BatchCommitted
	} else {
		reply.State = vm.BatchRejected
	}
	reply.Result.Outcome = vm.ReservationOutcome(wire.result.Outcome)
	if record := wire.result.Receipt; record != nil {
		request, err := batchRequest(record.Lines)
		if err != nil {
			return reply, errors.New("invalid durable store reply")
		}
		reply.Result.Receipt = vm.ReservationBatchReceipt{ID: record.ID, Request: request}
	}
	return reply, nil
}

func batchRequest(lines []lineJSON) (vm.ReservationBatchRequest, error) {
	ordered := make([]vm.ReservationRequest, len(lines))
	for i, line := range lines {
		ordered[i] = vm.ReservationRequest(line)
	}
	return vm.NewReservationBatchRequest(ordered)
}

func batchLines(request vm.ReservationBatchRequest) []lineJSON {
	ordered := request.Lines()
	lines := make([]lineJSON, len(ordered))
	for i, line := range ordered {
		lines[i] = lineJSON(line)
	}
	return lines
}

type outcomeJSON struct {
	State       string      `json:"state"`
	Consumption string      `json:"consumption"`
	Result      *resultJSON `json:"result"`
	Error       *errorJSON  `json:"error"`
}

type resultJSON struct {
	Outcome string       `json:"outcome"`
	Receipt *receiptJSON `json:"receipt"`
}

type errorJSON struct {
	Code             string `json:"code"`
	Canceled         bool   `json:"canceled"`
	DeadlineExceeded bool   `json:"deadlineExceeded"`
	OutcomeUnknown   bool   `json:"outcomeUnknown"`
}

func workerOutcome(disposition vm.DurableReservationBatchDisposition, err error) outcomeJSON {
	report := outcomeJSON{State: "no_dispatch", Consumption: "unconsumed"}
	switch disposition.State {
	case vm.BatchCommitted:
		report.State = "committed"
		receipt := disposition.Result.Receipt
		report.Result = &resultJSON{
			Outcome: string(disposition.Result.Outcome),
			Receipt: &receiptJSON{ID: receipt.ID, Lines: batchLines(receipt.Request)},
		}
	case vm.BatchRejected:
		report.State = "rejected"
		report.Result = &resultJSON{Outcome: string(disposition.Result.Outcome)}
	case vm.BatchUnknown:
		report.State = "unknown"
	}
	switch disposition.Consumption {
	case vm.DurableConsumed:
		report.Consumption = "consumed"
	case vm.DurableConsumptionUnknown:
		report.Consumption = "unknown"
	}
	if err != nil {
		report.Error = &errorJSON{
			Canceled: errors.Is(err, context.Canceled), DeadlineExceeded: errors.Is(err, context.DeadlineExceeded),
		}
		var runtimeErr *vm.Error
		if errors.As(err, &runtimeErr) {
			report.Error.Code = string(runtimeErr.Code)
			report.Error.OutcomeUnknown = runtimeErr.HostOutcomeUnknown
		}
	}
	return report
}

// decodeObject requires every named field exactly once. Only raw messages
// accept null, so outcome and receipt can distinguish null from an absent key.
func decodeObject(data []byte, fields map[string]any) error {
	invalid := errors.New("invalid protocol object")
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return invalid
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, _ := token.(string)
		destination, found := fields[key]
		if err != nil || !found {
			return invalid
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return invalid
		}
		if _, nullable := destination.(*json.RawMessage); !nullable && string(raw) == "null" {
			return invalid
		}
		if err := json.Unmarshal(raw, destination); err != nil {
			return invalid
		}
		delete(fields, key)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || len(fields) != 0 {
		return invalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return invalid
	}
	return nil
}
