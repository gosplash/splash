package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"gosplash.dev/splash/examples/warehouse-governed/embedding"
	"gosplash.dev/splash/vm"
)

type typedGrantJSON struct {
	grantJSON
	role string
}

func (grant *typedGrantJSON) UnmarshalJSON(data []byte) error {
	return decodeObject(data, map[string]any{
		"role": &grant.role, "principal": &grant.principal, "invocation": &grant.invocation, "scope": &grant.scope,
	})
}

func (target *targetJSON) UnmarshalJSON(data []byte) error {
	return decodeObject(data, map[string]any{
		"receiptSha256": &target.ReceiptSHA256, "role": &target.Role, "artifactSha256": &target.ArtifactSHA256,
	})
}

type typedWorkerConfig struct {
	adapterConfig
	order  embedding.WarehouseOrder
	issued embedding.WarehouseCommitIssuance
	grant  embedding.WarehouseCommitGrant
}

var typedBatchOperation = operationJSON{Name: "inventory.reserve_batch", Version: 1}

func decodeTypedWorkerConfig(input io.Reader) (typedWorkerConfig, error) {
	var config typedWorkerConfig
	data, err := readConfig(input)
	if err != nil {
		return config, err
	}
	var order []lineJSON
	var target targetJSON
	var grant typedGrantJSON
	var auth authorizationJSON
	var issuer, issuanceID string
	if err := decodeObject(data, map[string]any{
		"python": &config.python, "adapter": &config.adapter, "database": &config.database,
		"issuer": &issuer, "issuanceId": &issuanceID, "authorization": &auth,
		"grant": &grant, "order": &order, "target": &target,
	}); err != nil {
		return config, errors.New("invalid trusted typed order configuration")
	}
	if err := config.validatePaths(); err != nil {
		return config, err
	}
	receiptDigest, receiptValid := decodeDigest(target.ReceiptSHA256)
	artifactDigest, artifactValid := decodeDigest(target.ArtifactSHA256)
	if len(order) != 2 || len(auth.Lines) != 2 || auth.Operation != typedBatchOperation ||
		!receiptValid || !artifactValid || auth.ExpiresNanoseconds < 0 || auth.ExpiresNanoseconds >= int64(time.Second) {
		return config, errors.New("invalid issued target, order, operation or expiry")
	}
	config.order = embedding.WarehouseOrder{embedding.WarehouseOrderLine(order[0]), embedding.WarehouseOrderLine(order[1])}
	config.issued = embedding.WarehouseCommitIssuance{
		Issuer: issuer, IssuanceID: issuanceID,
		Target: embedding.WarehouseCommitTarget{Role: target.Role, ReceiptDigest: receiptDigest, ArtifactDigest: artifactDigest},
		Order:  embedding.WarehouseOrder{embedding.WarehouseOrderLine(auth.Lines[0]), embedding.WarehouseOrderLine(auth.Lines[1])},
		Scope:  auth.Scope, Principal: auth.Principal, Invocation: auth.Invocation,
		ExpiresAt: time.Unix(auth.ExpiresUnixSeconds, auth.ExpiresNanoseconds).UTC(),
	}
	config.grant = embedding.WarehouseCommitGrant{
		Role: grant.role, Principal: grant.principal, Invocation: grant.invocation, Scope: grant.scope,
	}
	return config, nil
}

func typedOrderLines(order embedding.WarehouseOrder) []lineJSON {
	return []lineJSON{lineJSON(order[0]), lineJSON(order[1])}
}

func (config typedWorkerConfig) reserveTyped(ctx context.Context, request embedding.WarehouseCommitRequest) (embedding.WarehouseCommitReply, error) {
	issued := request.Issuance
	data, err := config.callStore(ctx, requestJSON{
		Issuer: issued.Issuer, IssuanceID: issued.IssuanceID,
		Target: targetJSON{
			ReceiptSHA256:  hex.EncodeToString(issued.Target.ReceiptDigest[:]),
			Role:           issued.Target.Role,
			ArtifactSHA256: hex.EncodeToString(issued.Target.ArtifactDigest[:]),
		},
		Authorization: authorizationJSON{
			Operation: typedBatchOperation, Lines: typedOrderLines(issued.Order),
			Scope: issued.Scope, Principal: issued.Principal, Invocation: issued.Invocation,
			ExpiresUnixSeconds: issued.ExpiresAt.Unix(), ExpiresNanoseconds: int64(issued.ExpiresAt.Nanosecond()),
		},
	})
	if err != nil {
		return embedding.WarehouseCommitReply{}, err
	}
	return decodeTypedAdapterReply(data)
}

func decodeTypedAdapterReply(data []byte) (embedding.WarehouseCommitReply, error) {
	wire, err := decodeAdapterWireReply(data)
	if err != nil {
		return embedding.WarehouseCommitReply{}, err
	}
	// Use the digested reply from SQLite. The committer checks that
	// digest against its own binding before crediting any outcome.
	reply := embedding.WarehouseCommitReply{RequestDigest: wire.digest}
	if wire.consumption == "consumed" {
		reply.Consumption = embedding.WarehouseApprovalConsumed
	}
	if wire.result == nil {
		return reply, nil
	}
	if wire.state == "committed" {
		if wire.result.Outcome != "committed" {
			return embedding.WarehouseCommitReply{}, errors.New("invalid durable store commit outcome")
		}
		reply.State = embedding.WarehouseCommitCommitted
	} else {
		reply.State = embedding.WarehouseCommitRejected
		reply.Rejection = embedding.WarehouseCommitRejection(wire.result.Outcome)
	}
	if receipt := wire.result.Receipt; receipt != nil {
		if len(receipt.Lines) != 2 {
			return embedding.WarehouseCommitReply{}, errors.New("invalid durable store receipt arity")
		}
		reply.Receipt = embedding.WarehouseCommitReceipt{
			ID: receipt.ID, Order: embedding.WarehouseOrder{
				embedding.WarehouseOrderLine(receipt.Lines[0]), embedding.WarehouseOrderLine(receipt.Lines[1]),
			},
		}
	}
	return reply, nil
}

func typedWorkerOutcome(result embedding.WarehouseCommitResult, err error) outcomeJSON {
	report := outcomeJSON{State: "no_dispatch", Consumption: "unconsumed"}
	switch result.State {
	case embedding.WarehouseCommitCommitted:
		report.State = "committed"
		report.Result = &resultJSON{Outcome: "committed", Receipt: &receiptJSON{ID: result.Receipt.ID, Lines: typedOrderLines(result.Receipt.Order)}}
	case embedding.WarehouseCommitRejected:
		report.State = "rejected"
		report.Result = &resultJSON{Outcome: string(result.Rejection)}
	case embedding.WarehouseCommitUnknown:
		report.State = "unknown"
	}
	switch result.Consumption {
	case embedding.WarehouseApprovalConsumed:
		report.Consumption = "consumed"
	case embedding.WarehouseApprovalConsumptionUnknown:
		report.Consumption = "unknown"
	}
	if err != nil {
		report.Error = &errorJSON{
			Canceled: errors.Is(err, context.Canceled), DeadlineExceeded: errors.Is(err, context.DeadlineExceeded),
			OutcomeUnknown: result.State == embedding.WarehouseCommitUnknown,
		}
		var fault *vm.Error
		if errors.As(err, &fault) {
			report.Error.Code = string(fault.Code)
		}
	}
	return report
}

func runTypedWorker(ctx context.Context, envelopePath, pin, configPath string, output, diagnostic io.Writer) int {
	envelope, err := openRegular(envelopePath)
	if err != nil {
		fmt.Fprintf(diagnostic, "durable-worker admission: %v\n", err)
		return 2
	}
	const maxEnvelopeBytes = 1024 * 1024
	data, err := io.ReadAll(io.LimitReader(envelope, maxEnvelopeBytes+1))
	envelope.Close()
	if err != nil || len(data) > maxEnvelopeBytes {
		fmt.Fprintln(diagnostic, "durable-worker admission: cannot read bounded typed order envelope")
		return 2
	}
	configFile, err := openRegular(configPath)
	if err != nil {
		fmt.Fprintf(diagnostic, "durable-worker configuration: %v\n", err)
		return 2
	}
	config, err := decodeTypedWorkerConfig(configFile)
	configFile.Close()
	if err != nil {
		fmt.Fprintf(diagnostic, "durable-worker configuration: %v\n", err)
		return 2
	}

	limits := vm.DefaultLimits()
	limits.Instructions, limits.Frames = 4096, 12
	committer, err := embedding.LoadPromotedWarehouseCommitter(data, pin, limits, config.reserveTyped)
	if err != nil {
		fmt.Fprintf(diagnostic, "durable-worker admission: %v\n", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := committer.Commit(ctx, config.order, config.grant, config.issued)
	return writeWorkerOutcome(output, diagnostic, typedWorkerOutcome(result, err), err)
}
