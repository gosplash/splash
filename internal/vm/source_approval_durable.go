package vm

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"

	"gosplash.dev/splash/internal/ir"
)

const (
	// SourceApprovalIndeterminate means the store may have consumed the
	// issuance and no matching confirmation was available.
	SourceApprovalIndeterminate ErrorCode             = "SPLASH_VM_SOURCE_APPROVAL_INDETERMINATE"
	SourceConsumptionUnknown    SourceApprovalOutcome = "consumption_unknown"
)

// DurableSourceApprovalIssuance identifies a decision provisioned by a trusted
// issuer independently of the VM invocation.
type DurableSourceApprovalIssuance struct {
	Issuer        string
	IssuanceID    string
	Authorization SourceAuthorization
}

// DurableSourceApprovalBinding allows the host to correlate a store claim
// without passing the approved argument or invocation identity to the store.
type DurableSourceApprovalBinding struct {
	Issuer     string
	IssuanceID string
	Digest     [sha256.Size]byte
}

// DurableSourceApprovalReply reports whether this attempt consumed the exact
// issuance. A digest correlates the reply and does not authenticate the store.
type DurableSourceApprovalReply struct {
	Digest   [sha256.Size]byte
	Consumed bool
}

// ConsumeSourceApproval is a synchronous trusted store callback. The store
// verifies the independently provisioned binding and expiry and claims the
// issuance atomically. Report Consumed only after the claim is durable.
// The caller manages callback deadlines. Errors supply no consumption facts.
type ConsumeSourceApproval func(DurableSourceApprovalBinding) (DurableSourceApprovalReply, error)

// ConsumeSourceApprovalContext is a trusted store callback that receives the
// invocation context. Cancellation or any other error leaves the claim unknown.
type ConsumeSourceApprovalContext func(context.Context, DurableSourceApprovalBinding) (DurableSourceApprovalReply, error)

type durableSourceApproval struct {
	binding DurableSourceApprovalBinding
	consume ConsumeSourceApprovalContext
}

// Binding derives the stable identity a trusted issuer can provision in its
// store. Exactly one argument uses V1. V2 records the argument count before
// the arguments. Lengths and integers are big-endian 64-bit words. Signed
// integers use two's complement. Strings are framed by byte length.
func (issuance DurableSourceApprovalIssuance) Binding() (DurableSourceApprovalBinding, error) {
	authorization, ok := normalizeSourceAuthorization(issuance.Authorization)
	if !ok {
		return DurableSourceApprovalBinding{}, errors.New("invalid typed source approval argument")
	}
	return issuance.binding(authorization)
}

func (issuance DurableSourceApprovalIssuance) binding(authorization SourceAuthorization) (DurableSourceApprovalBinding, error) {
	request := authorization.Request
	owner := request.Declaration
	if issuance.Issuer == "" || issuance.IssuanceID == "" || request.CaptureID == "" ||
		owner.Path == "" || owner.Module == "" || owner.Name == "" ||
		authorization.Identity.Principal == "" || authorization.Identity.Invocation == "" || authorization.ExpiresAt.IsZero() {
		return DurableSourceApprovalBinding{}, errors.New("durable source approval requires an issuer, issuance, capture, declaration, invocation and expiry")
	}
	hash := sha256.New()
	var word [8]byte
	number := func(value uint64) {
		binary.BigEndian.PutUint64(word[:], value)
		hash.Write(word[:])
	}
	text := func(value string) {
		number(uint64(len(value)))
		io.WriteString(hash, value)
	}
	if len(request.Arguments) == 1 {
		io.WriteString(hash, "splash-durable-source-approval-v1\x00")
	} else {
		io.WriteString(hash, "splash-durable-source-approval-v2\x00")
	}
	for _, value := range [...]string{issuance.Issuer, issuance.IssuanceID, request.CaptureID, owner.Path, owner.Module, owner.Name} {
		text(value)
	}
	if len(request.Arguments) != 1 {
		number(uint64(len(request.Arguments)))
	}
	for _, argument := range request.Arguments {
		switch argument.Kind {
		case ir.Int:
			text("int")
			number(uint64(argument.Int))
		case ir.Bool:
			text("bool")
			if argument.Bool {
				number(1)
			} else {
				number(0)
			}
		case ir.String:
			text("string")
			text(argument.Text)
		}
	}
	text(authorization.Identity.Principal)
	text(authorization.Identity.Invocation)
	number(uint64(authorization.ExpiresAt.Unix()))
	number(uint64(authorization.ExpiresAt.Nanosecond()))
	binding := DurableSourceApprovalBinding{Issuer: issuance.Issuer, IssuanceID: issuance.IssuanceID}
	hash.Sum(binding.Digest[:0])
	return binding, nil
}

// NewDurableSourceApproval takes a snapshot of an existing issuance. It does
// not provision it or permit a local fallback if the store cannot confirm it.
func NewDurableSourceApproval(issuance DurableSourceApprovalIssuance, consume ConsumeSourceApproval) (*SourceApproval, error) {
	if consume == nil {
		return nil, errors.New("durable source approval requires a trusted store")
	}
	return NewDurableSourceApprovalWithContext(issuance, func(_ context.Context, binding DurableSourceApprovalBinding) (DurableSourceApprovalReply, error) {
		return consume(binding)
	})
}

// NewDurableSourceApprovalWithContext takes a snapshot of an existing issuance
// and passes the invocation context to the trusted store during consumption.
func NewDurableSourceApprovalWithContext(issuance DurableSourceApprovalIssuance, consume ConsumeSourceApprovalContext) (*SourceApproval, error) {
	if consume == nil {
		return nil, errors.New("durable source approval requires a trusted store")
	}
	authorization, ok := normalizeSourceAuthorization(issuance.Authorization)
	if !ok {
		return nil, errors.New("invalid typed source approval argument")
	}
	binding, err := issuance.binding(authorization)
	if err != nil {
		return nil, err
	}
	return &SourceApproval{state: &sourceApprovalState{
		authorization: authorization,
		durable:       &durableSourceApproval{binding: binding, consume: consume},
	}}, nil
}
