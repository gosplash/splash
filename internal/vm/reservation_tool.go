package vm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
)

// NewPromotedReservationBatchToolRuntime binds one exact typed commit export
// to the receipt and bytecode digests supplied by the trusted supervisor.
// The supervisor authenticates the promotion and checks its freshness before
// instantiation. Keep the artifact unchanged during this call.
func NewPromotedReservationBatchToolRuntime(artifact []byte, expected ir.ToolDeclaration, output io.Writer, limits Limits,
	receiptDigest, artifactDigest [sha256.Size]byte) (*Runtime, error) {
	if len(artifact) > bytecode.MaxClosedApplicationBytes || sha256.Sum256(artifact) != artifactDigest {
		return nil, &Error{Code: InvalidBytecode, Detail: "promoted batch tool artifact digest or size mismatch"}
	}
	program, err := bytecode.DecodeGovernedBatchTool(bytes.NewReader(artifact))
	if err != nil {
		return nil, &Error{Code: InvalidBytecode, Detail: err.Error()}
	}
	if program.ToolExports[0].Declaration != expected {
		return nil, &Error{Code: ToolInvocationDenied, Detail: "promoted batch tool declaration does not match"}
	}
	runtime, err := New(program, output, limits)
	if err != nil {
		return nil, err
	}
	runtime.batchTarget = &reservationBatchTarget{receiptDigest: receiptDigest, role: "commit", artifactDigest: artifactDigest}
	return runtime, nil
}

// ReservationBatchToolResult is the application's checked optional receipt.
// The durable disposition is the authoritative record of store outcomes.
type ReservationBatchToolResult struct {
	ReceiptID int64
	Present   bool
}

// InvokeReservationBatchToolContext invokes the runtime's sole admitted order
// tool with separately supplied inputs, grant and durable issuance. An error
// can accompany a known durable disposition. Unknown outcomes need reconciliation.
func (runtime *Runtime) InvokeReservationBatchToolContext(ctx context.Context, order [2]ReservationRequest,
	access DurableReservationBatchAccess) (ReservationBatchToolResult, DurableReservationBatchDisposition, error) {
	var app ReservationBatchToolResult
	var disposition DurableReservationBatchDisposition
	if ctx == nil {
		return app, disposition, &Error{Code: InvalidInvocation, Detail: "nil invocation context"}
	}
	if err := ctx.Err(); err != nil {
		return app, disposition, err
	}
	target, ok := runtime.DurableReservationTarget()
	if !ok || len(runtime.program.ToolExports) != 1 || runtime.program.ToolExports[0].ABI != ir.InventoryBatchOrderTool {
		return app, disposition, &Error{Code: ToolInvocationDenied, Detail: "typed reservation requires a promoted batch order export"}
	}
	request, err := NewReservationBatchRequest(order[:])
	operation := hostops.InventoryReserveBatch().Contract
	if err != nil {
		auditReservation(access.Audit, operation, ReservationInvalidRequest, false)
		return app, disposition, &Error{Code: HostInvalidRequest, Detail: "batch order requires two positive SKU and quantity pairs"}
	}
	if request != access.Issuance.Authorization.Request {
		auditReservation(access.Audit, operation, ReservationDenied, false)
		return app, disposition, &Error{Code: HostOperationDenied, Detail: "batch order requires a durable approval for the exact ordered inputs"}
	}

	args := [...]Value{
		{Kind: ir.Int, Int: order[0].SKU}, {Kind: ir.Int, Int: order[0].Quantity},
		{Kind: ir.Int, Int: order[1].SKU}, {Kind: ir.Int, Int: order[1].Quantity},
	}
	run := durableReservationInvocation{access: access, target: target}
	value, err := runtime.invoke(runtime.program.ToolExports[0].Function, args[:], run.host(), ctx, nil)
	if err := run.finish(ctx, err); err != nil {
		return app, run.disposition, err
	}
	return ReservationBatchToolResult{ReceiptID: value.Int, Present: value.present}, run.disposition, nil
}
