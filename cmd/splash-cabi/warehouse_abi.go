//go:build splash_c_abi && splash_warehouse_c_abi && cgo

package main

/*
#include <stdlib.h>
#include <string.h>
#include "splash_warehouse.h"

typedef struct {
    splash_warehouse_v1_request request;
    splash_warehouse_v1_reply reply;
    uint8_t identities[4][SPLASH_WAREHOUSE_V1_MAX_IDENTITY_BYTES];
} warehouse_callback_storage;

static inline uint32_t warehouse_call_reserve(splash_warehouse_v1_reserve reserve,
        void *context, const splash_warehouse_v1_request *request,
        splash_warehouse_v1_reply *reply) {
    return reserve(context, request, reply);
}
*/
import "C"

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"time"
	"unicode/utf8"
	"unsafe"

	"gosplash.dev/splash/vm"
)

//export splash_warehouse_v1_abi_version
func splash_warehouse_v1_abi_version() C.uint32_t {
	return 1
}

//export splash_warehouse_v1_default_limits
func splash_warehouse_v1_default_limits(out *C.splash_warehouse_v1_limits) C.splash_warehouse_v1_status {
	if out == nil {
		return C.SPLASH_WAREHOUSE_V1_INVALID_ARGUMENT
	}
	limits := vm.DefaultLimits()
	*out = C.splash_warehouse_v1_limits{
		instructions:    C.uint64_t(limits.Instructions),
		frames:          C.uint64_t(limits.Frames),
		aggregate_slots: C.uint64_t(limits.AggregateSlots),
		output_bytes:    C.uint64_t(limits.OutputBytes),
	}
	return C.SPLASH_WAREHOUSE_V1_OK
}

//export splash_warehouse_v1_commit
func splash_warehouse_v1_commit(input C.splash_warehouse_v1_input, reserve C.splash_warehouse_v1_reserve,
	callbackContext unsafe.Pointer, result *C.splash_warehouse_v1_result) C.splash_warehouse_v1_status {
	if result == nil {
		return C.SPLASH_WAREHOUSE_V1_INVALID_ARGUMENT
	}
	C.memset(unsafe.Pointer(result), 0, C.size_t(C.sizeof_splash_warehouse_v1_result))
	if input == nil || reserve == nil {
		return C.SPLASH_WAREHOUSE_V1_INVALID_ARGUMENT
	}
	envelope, ok := warehouseSpan(input.envelope, C.SPLASH_WAREHOUSE_V1_MAX_ENVELOPE_BYTES)
	if !ok {
		return C.SPLASH_WAREHOUSE_V1_INVALID_ARGUMENT
	}
	if input.limits.frames > math.MaxInt || input.limits.output_bytes > math.MaxInt {
		return C.SPLASH_WAREHOUSE_V1_INVALID_LIMITS
	}
	grant, issued, ok := warehouseAuthority(input)
	if !ok {
		return C.SPLASH_WAREHOUSE_V1_INVALID_ARGUMENT
	}
	limits := vm.Limits{
		Instructions:   uint64(input.limits.instructions),
		Frames:         int(input.limits.frames),
		AggregateSlots: uint64(input.limits.aggregate_slots),
		OutputBytes:    int(input.limits.output_bytes),
	}
	receipt := warehouseDigest(input.receipt_pin)
	store := func(_ context.Context, request vm.WarehouseCommitRequest) (vm.WarehouseCommitReply, error) {
		return warehouseReserve(reserve, callbackContext, request)
	}
	committer, err := vm.LoadPromotedWarehouseCommitter(envelope, hex.EncodeToString(receipt[:]), limits, store)
	if err != nil {
		if errors.Is(err, vm.ErrInvalidPromotedWarehouseArtifact) {
			return C.SPLASH_WAREHOUSE_V1_INVALID_ARTIFACT
		}
		return C.SPLASH_WAREHOUSE_V1_EXECUTION_FAULT
	}
	outcome, err := committer.Commit(context.Background(), warehouseOrder(input.order), grant, issued)
	result.outcome = warehouseNativeOutcome(outcome)
	if err == nil {
		return C.SPLASH_WAREHOUSE_V1_OK
	}
	var fault *vm.Error
	if errors.As(err, &fault) {
		code := unsafe.Slice((*byte)(unsafe.Pointer(&result.fault_code[0])), len(result.fault_code)-1)
		copy(code, string(fault.Code))
	}
	return C.SPLASH_WAREHOUSE_V1_EXECUTION_FAULT
}

func warehouseSpan(span C.splash_warehouse_v1_span, maximum C.uint64_t) ([]byte, bool) {
	if span.data == nil || span.size == 0 || span.size > maximum {
		return nil, false
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(span.data)), int(span.size)), true
}

func warehouseRole(role C.uint32_t) string {
	if role == C.SPLASH_WAREHOUSE_V1_ROLE_COMMIT {
		return vm.WarehouseCommitterRole
	}
	return ""
}

func warehouseAuthority(input C.splash_warehouse_v1_input) (vm.WarehouseCommitGrant, vm.WarehouseCommitIssuance, bool) {
	var grant vm.WarehouseCommitGrant
	var issued vm.WarehouseCommitIssuance
	if input.grant.scope.count == 0 || input.grant.scope.count > C.SPLASH_WAREHOUSE_V1_MAX_SCOPE ||
		input.issuance.scope.count == 0 || input.issuance.scope.count > C.SPLASH_WAREHOUSE_V1_MAX_SCOPE ||
		input.issuance.expires_nanoseconds >= C.uint32_t(time.Second) {
		return grant, issued, false
	}
	for _, field := range []struct {
		span C.splash_warehouse_v1_span
		text *string
	}{
		{input.grant.principal, &grant.Principal}, {input.grant.invocation, &grant.Invocation},
		{input.issuance.issuer, &issued.Issuer}, {input.issuance.issuance_id, &issued.IssuanceID},
		{input.issuance.principal, &issued.Principal}, {input.issuance.invocation, &issued.Invocation},
	} {
		data, ok := warehouseSpan(field.span, C.SPLASH_WAREHOUSE_V1_MAX_IDENTITY_BYTES)
		if !ok || !utf8.Valid(data) {
			return grant, issued, false
		}
		*field.text = string(data)
	}
	grant.Role = warehouseRole(input.grant.role)
	grant.Scope = warehouseScope(input.grant.scope)
	issued.Target = vm.WarehouseCommitTarget{
		Role:           warehouseRole(input.issuance.target.role),
		ReceiptDigest:  warehouseDigest(input.issuance.target.receipt_digest),
		ArtifactDigest: warehouseDigest(input.issuance.target.artifact_digest),
	}
	issued.Order = warehouseOrder(input.issuance.order)
	issued.Scope = warehouseScope(input.issuance.scope)
	issued.ExpiresAt = time.Unix(int64(input.issuance.expires_unix_seconds), int64(input.issuance.expires_nanoseconds)).UTC()
	return grant, issued, true
}

func warehouseScope(scope C.splash_warehouse_v1_scope) []int64 {
	decoded := make([]int64, int(scope.count))
	for i := range decoded {
		decoded[i] = int64(scope.skus[i])
	}
	return decoded
}

func warehouseDigest(value C.splash_warehouse_v1_digest) (out [sha256.Size]byte) {
	for i := range out {
		out[i] = byte(value.bytes[i])
	}
	return out
}

func warehouseNativeDigest(value [sha256.Size]byte) (out C.splash_warehouse_v1_digest) {
	for i, b := range value {
		out.bytes[i] = C.uint8_t(b)
	}
	return out
}

func warehouseOrder(order C.splash_warehouse_v1_order) (out vm.WarehouseOrder) {
	for i, line := range order.lines {
		out[i] = vm.WarehouseOrderLine{SKU: int64(line.sku), Quantity: int64(line.quantity)}
	}
	return out
}

func warehouseNativeOrder(order vm.WarehouseOrder) (out C.splash_warehouse_v1_order) {
	for i, line := range order {
		out.lines[i] = C.splash_warehouse_v1_line{sku: C.int64_t(line.SKU), quantity: C.int64_t(line.Quantity)}
	}
	return out
}

func warehouseReserve(reserve C.splash_warehouse_v1_reserve, callbackContext unsafe.Pointer,
	request vm.WarehouseCommitRequest) (vm.WarehouseCommitReply, error) {
	storage := (*C.warehouse_callback_storage)(C.calloc(1, C.size_t(C.sizeof_warehouse_callback_storage)))
	if storage == nil {
		return vm.WarehouseCommitReply{}, errors.New("cannot allocate Warehouse callback storage")
	}
	defer C.free(unsafe.Pointer(storage))

	issued := request.Issuance
	native := &storage.request.issuance
	for i, field := range []struct {
		text string
		span *C.splash_warehouse_v1_span
	}{
		{issued.Issuer, &native.issuer}, {issued.IssuanceID, &native.issuance_id},
		{issued.Principal, &native.principal}, {issued.Invocation, &native.invocation},
	} {
		data := &storage.identities[i][0]
		copy(unsafe.Slice((*byte)(unsafe.Pointer(data)), len(storage.identities[i])), field.text)
		*field.span = C.splash_warehouse_v1_span{data: data, size: C.uint64_t(len(field.text))}
	}
	native.target = C.splash_warehouse_v1_target{
		role:            C.SPLASH_WAREHOUSE_V1_ROLE_COMMIT,
		receipt_digest:  warehouseNativeDigest(issued.Target.ReceiptDigest),
		artifact_digest: warehouseNativeDigest(issued.Target.ArtifactDigest),
	}
	native.order = warehouseNativeOrder(issued.Order)
	native.scope.count = C.uint32_t(len(issued.Scope))
	for i, sku := range issued.Scope {
		native.scope.skus[i] = C.int64_t(sku)
	}
	native.expires_unix_seconds = C.int64_t(issued.ExpiresAt.Unix())
	native.expires_nanoseconds = C.uint32_t(issued.ExpiresAt.Nanosecond())
	storage.request.request_digest = warehouseNativeDigest(request.RequestDigest)
	if C.warehouse_call_reserve(reserve, callbackContext, &storage.request, &storage.reply) != 0 {
		return vm.WarehouseCommitReply{}, errors.New("Warehouse reserve callback failed")
	}
	return vm.WarehouseCommitReply{
		RequestDigest:         warehouseDigest(storage.reply.request_digest),
		WarehouseCommitResult: warehouseReplyOutcome(storage.reply.outcome),
	}, nil
}

func warehouseReplyOutcome(outcome C.splash_warehouse_v1_outcome) vm.WarehouseCommitResult {
	const invalidState = vm.WarehouseCommitState(255)
	const invalidConsumption = vm.WarehouseApprovalConsumption(255)
	result := vm.WarehouseCommitResult{
		State:       invalidState,
		Consumption: invalidConsumption,
		Receipt: vm.WarehouseCommitReceipt{
			ID:    int64(outcome.receipt.id),
			Order: warehouseOrder(outcome.receipt.order),
		},
	}
	switch outcome.state {
	case C.SPLASH_WAREHOUSE_V1_NO_DISPATCH:
		result.State = vm.WarehouseCommitNoDispatch
	case C.SPLASH_WAREHOUSE_V1_COMMITTED:
		result.State = vm.WarehouseCommitCommitted
	case C.SPLASH_WAREHOUSE_V1_REJECTED:
		result.State = vm.WarehouseCommitRejected
	case C.SPLASH_WAREHOUSE_V1_UNKNOWN:
		result.State = vm.WarehouseCommitUnknown
	}
	switch outcome.consumption {
	case C.SPLASH_WAREHOUSE_V1_UNCONSUMED:
		result.Consumption = vm.WarehouseApprovalUnconsumed
	case C.SPLASH_WAREHOUSE_V1_CONSUMED:
		result.Consumption = vm.WarehouseApprovalConsumed
	case C.SPLASH_WAREHOUSE_V1_CONSUMPTION_UNKNOWN:
		result.Consumption = vm.WarehouseApprovalConsumptionUnknown
	}
	switch outcome.rejection {
	case C.SPLASH_WAREHOUSE_V1_NO_REJECTION:
	case C.SPLASH_WAREHOUSE_V1_INSUFFICIENT_STOCK:
		result.Rejection = vm.WarehouseInsufficientStock
	case C.SPLASH_WAREHOUSE_V1_QUANTITY_OVERFLOW:
		result.Rejection = vm.WarehouseQuantityOverflow
	case C.SPLASH_WAREHOUSE_V1_RECEIPT_EXHAUSTED:
		result.Rejection = vm.WarehouseReceiptExhausted
	default:
		result.State = invalidState
	}
	return result
}

func warehouseNativeOutcome(result vm.WarehouseCommitResult) (out C.splash_warehouse_v1_outcome) {
	switch result.State {
	case vm.WarehouseCommitNoDispatch:
		out.state = C.SPLASH_WAREHOUSE_V1_NO_DISPATCH
	case vm.WarehouseCommitCommitted:
		out.state = C.SPLASH_WAREHOUSE_V1_COMMITTED
		out.receipt.id = C.int64_t(result.Receipt.ID)
		out.receipt.order = warehouseNativeOrder(result.Receipt.Order)
	case vm.WarehouseCommitRejected:
		out.state = C.SPLASH_WAREHOUSE_V1_REJECTED
	case vm.WarehouseCommitUnknown:
		out.state = C.SPLASH_WAREHOUSE_V1_UNKNOWN
	}
	switch result.Consumption {
	case vm.WarehouseApprovalUnconsumed:
		out.consumption = C.SPLASH_WAREHOUSE_V1_UNCONSUMED
	case vm.WarehouseApprovalConsumed:
		out.consumption = C.SPLASH_WAREHOUSE_V1_CONSUMED
	case vm.WarehouseApprovalConsumptionUnknown:
		out.consumption = C.SPLASH_WAREHOUSE_V1_CONSUMPTION_UNKNOWN
	}
	switch result.Rejection {
	case "":
		out.rejection = C.SPLASH_WAREHOUSE_V1_NO_REJECTION
	case vm.WarehouseInsufficientStock:
		out.rejection = C.SPLASH_WAREHOUSE_V1_INSUFFICIENT_STOCK
	case vm.WarehouseQuantityOverflow:
		out.rejection = C.SPLASH_WAREHOUSE_V1_QUANTITY_OVERFLOW
	case vm.WarehouseReceiptExhausted:
		out.rejection = C.SPLASH_WAREHOUSE_V1_RECEIPT_EXHAUSTED
	}
	return out
}
