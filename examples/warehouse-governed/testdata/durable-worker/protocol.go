package main

import (
	"bytes"
	"context"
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

type workerConfig struct {
	python, adapter, database string
	issuer, issuanceID        string
	authorization             authorizationJSON
	grant                     grantJSON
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

func decodeConfig(input io.Reader) (workerConfig, error) {
	var config workerConfig
	data, err := io.ReadAll(io.LimitReader(input, maxConfigBytes+1))
	if err != nil || len(data) > maxConfigBytes || !utf8.Valid(data) {
		return config, errors.New("cannot read a bounded UTF-8 configuration")
	}
	if err := decodeObject(data, map[string]any{
		"python": &config.python, "adapter": &config.adapter, "database": &config.database,
		"issuer": &config.issuer, "issuanceId": &config.issuanceID,
		"authorization": &config.authorization, "grant": &config.grant,
	}); err != nil {
		return config, errors.New("invalid trusted configuration")
	}
	for _, path := range []string{config.python, config.adapter, config.database} {
		if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
			return config, errors.New("Python, adapter and database paths must be absolute")
		}
	}
	return config, nil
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

func decodeAdapterReply(data []byte) (vm.DurableReservationBatchReply, error) {
	var reply vm.DurableReservationBatchReply
	invalid := errors.New("invalid durable store reply")
	if len(data) > maxAdapterBytes || !utf8.Valid(data) {
		return reply, invalid
	}
	var digest, state, consumption string
	var result json.RawMessage
	if err := decodeObject(data, map[string]any{
		"requestDigest": &digest, "state": &state, "consumption": &consumption, "result": &result,
	}); err != nil {
		return reply, invalid
	}
	digestBytes, err := hex.DecodeString(digest)
	if err != nil || len(digestBytes) != len(reply.RequestDigest) || digest != hex.EncodeToString(digestBytes) {
		return reply, invalid
	}
	copy(reply.RequestDigest[:], digestBytes)
	switch consumption {
	case "unconsumed":
		reply.Consumption = vm.DurableUnconsumed
	case "consumed":
		reply.Consumption = vm.DurableConsumed
	default:
		return reply, invalid
	}
	switch state {
	case "no_dispatch":
		if reply.Consumption != vm.DurableUnconsumed || string(result) != "null" {
			return reply, invalid
		}
		return reply, nil
	case "committed":
		reply.State = vm.BatchCommitted
	case "rejected":
		reply.State = vm.BatchRejected
	default:
		return reply, invalid
	}

	var receipt json.RawMessage
	if err := decodeObject(result, map[string]any{
		"outcome": &reply.Result.Outcome, "receipt": &receipt,
	}); err != nil {
		return reply, invalid
	}
	if string(receipt) != "null" {
		var record receiptJSON
		if err := decodeObject(receipt, map[string]any{"id": &record.ID, "lines": &record.Lines}); err != nil {
			return reply, invalid
		}
		request, err := batchRequest(record.Lines)
		if err != nil {
			return reply, invalid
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
	Outcome vm.ReservationOutcome `json:"outcome"`
	Receipt *receiptJSON          `json:"receipt"`
}

type errorJSON struct {
	Code             vm.ErrorCode `json:"code"`
	Canceled         bool         `json:"canceled"`
	DeadlineExceeded bool         `json:"deadlineExceeded"`
	OutcomeUnknown   bool         `json:"outcomeUnknown"`
}

func workerOutcome(disposition vm.DurableReservationBatchDisposition, err error) outcomeJSON {
	report := outcomeJSON{State: "no_dispatch", Consumption: "unconsumed"}
	switch disposition.State {
	case vm.BatchCommitted:
		report.State = "committed"
		receipt := disposition.Result.Receipt
		report.Result = &resultJSON{
			Outcome: disposition.Result.Outcome,
			Receipt: &receiptJSON{ID: receipt.ID, Lines: batchLines(receipt.Request)},
		}
	case vm.BatchRejected:
		report.State = "rejected"
		report.Result = &resultJSON{Outcome: disposition.Result.Outcome}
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
			report.Error.Code = runtimeErr.Code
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
