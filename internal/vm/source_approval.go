package vm

import (
	"context"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"gosplash.dev/splash/internal/ir"
)

// SourceApprovalRequest contains the exact checked scalar request in a source capture.
type SourceApprovalRequest struct {
	CaptureID   string
	Declaration ir.SourceDeclaration
	// Argument supplies the legacy Int request. Use TypedArgument for an
	// explicitly typed request and leave Argument zero.
	Argument      int64
	TypedArgument Value
	// Set Arguments to an ordered list for an explicit request. An empty,
	// non-nil list supplies zero arguments. Leave both unary fields zero.
	Arguments []Value
}

// SourceAuthorization is the exact invocation approved by the trusted host.
type SourceAuthorization struct {
	Request   SourceApprovalRequest
	Identity  InvocationIdentity
	ExpiresAt time.Time
}

// SourceApproval holds one issuance. Copies share its consumption state.
type SourceApproval struct {
	state *sourceApprovalState
}

type sourceApprovalState struct {
	authorization SourceAuthorization
	use           approvalUse
	durable       *durableSourceApproval
}

// NewSourceApproval issues approval using a snapshot of the host's decision.
// An invalid request produces an unissued handle.
func NewSourceApproval(authorization SourceAuthorization) *SourceApproval {
	authorization, ok := normalizeSourceAuthorization(authorization)
	if !ok {
		return &SourceApproval{}
	}
	return &SourceApproval{state: &sourceApprovalState{authorization: authorization}}
}

func normalizeSourceAuthorization(authorization SourceAuthorization) (SourceAuthorization, bool) {
	request := &authorization.Request
	arguments := request.Arguments
	if arguments == nil {
		argument := request.TypedArgument
		if argument == (Value{}) {
			argument = Value{Kind: ir.Int, Int: request.Argument}
		} else if request.Argument != 0 {
			return SourceAuthorization{}, false
		}
		arguments = []Value{argument}
	} else if request.Argument != 0 || request.TypedArgument != (Value{}) {
		return SourceAuthorization{}, false
	}
	request.Arguments = make([]Value, len(arguments))
	for i, argument := range arguments {
		if !ir.IsPrimitiveValue(argument.Kind) || argument.Kind == ir.String && !utf8.ValidString(argument.Text) {
			return SourceAuthorization{}, false
		}
		request.Arguments[i] = sourceApprovalScalar(argument)
	}
	request.Argument = 0
	request.TypedArgument = Value{}
	return authorization, true
}

// sourceApprovalScalar retains only the checked type and its active value.
func sourceApprovalScalar(value Value) Value {
	switch value.Kind {
	case ir.Int:
		return Value{Kind: ir.Int, Int: value.Int}
	case ir.Bool:
		return Value{Kind: ir.Bool, Bool: value.Bool}
	case ir.String:
		return Value{Kind: ir.String, Text: value.Text}
	default:
		return Value{}
	}
}

// SourceApprovalAccess supplies trusted context for one ordinary VM run.
// The clock and audit callback must support concurrent use if shared.
type SourceApprovalAccess struct {
	Identity InvocationIdentity
	Approval *SourceApproval
	Clock    func() time.Time
	Audit    func(SourceApprovalAudit)
}

type SourceApprovalOutcome string

const (
	SourceDenied          SourceApprovalOutcome = "denied"
	SourceCanceled        SourceApprovalOutcome = "canceled"
	SourceBudgetExhausted SourceApprovalOutcome = "budget_exhausted"
	SourceAdmitted        SourceApprovalOutcome = "admitted"
	SourceReturned        SourceApprovalOutcome = "returned"
	SourceInterrupted     SourceApprovalOutcome = "interrupted"
)

// SourceApprovalAudit carries redacted gate evidence for an approved function.
type SourceApprovalAudit struct {
	CaptureID   string
	Declaration ir.SourceDeclaration
	Outcome     SourceApprovalOutcome
}

func (access SourceApprovalAccess) admit(ctx context.Context, request SourceApprovalRequest) (SourceApprovalOutcome, error) {
	if access.Identity.Principal == "" || access.Identity.Invocation == "" ||
		access.Approval == nil || access.Approval.state == nil || access.Clock == nil {
		return SourceDenied, nil
	}
	state := access.Approval.state
	authorization := state.authorization
	if authorization.Request.CaptureID != request.CaptureID || authorization.Request.Declaration != request.Declaration ||
		authorization.Identity != access.Identity || authorization.ExpiresAt.IsZero() ||
		!slices.EqualFunc(authorization.Request.Arguments, request.Arguments, func(approved, actual Value) bool {
			return approved == sourceApprovalScalar(actual)
		}) {
		return SourceDenied, nil
	}
	claimed, err := state.use.consumeContext(ctx, access.Clock, authorization.ExpiresAt)
	if err != nil {
		return SourceCanceled, err
	}
	if !claimed {
		return SourceDenied, nil
	}
	if durable := state.durable; durable != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		reply, err := durable.consume(ctx, durable.binding)
		if err != nil || reply.Digest != durable.binding.Digest {
			return SourceConsumptionUnknown, nil
		}
		if !reply.Consumed {
			return SourceDenied, nil
		}
	}
	return SourceAdmitted, nil
}

func (runtime *Runtime) auditSourceApproval(access SourceApprovalAccess, declaration ir.SourceDeclaration, outcome SourceApprovalOutcome) {
	if access.Audit != nil && declaration != (ir.SourceDeclaration{}) {
		access.Audit(SourceApprovalAudit{
			CaptureID: runtime.program.SourceApprovalCapture, Declaration: declaration, Outcome: outcome,
		})
	}
}

func (runtime *Runtime) admitSourceApproval(ctx context.Context, access SourceApprovalAccess, declaration ir.SourceDeclaration, arguments []Value) error {
	outcome, err := access.admit(ctx, SourceApprovalRequest{
		CaptureID: runtime.program.SourceApprovalCapture, Declaration: declaration, Arguments: arguments,
	})
	runtime.auditSourceApproval(access, declaration, outcome)
	if err != nil {
		return err
	}
	switch outcome {
	case SourceAdmitted:
		return nil
	case SourceConsumptionUnknown:
		return &Error{Code: SourceApprovalIndeterminate, Detail: "durable source approval consumption is unknown", HostOutcomeUnknown: true}
	default:
		return &Error{Code: SourceApprovalDenied, Detail: sourceApprovalRequired}
	}
}

const sourceApprovalRequired = "function requires an active source approval for the exact request and invocation"

type approvalUse struct {
	mu       sync.Mutex
	consumed bool
}

func (state *approvalUse) consume(clock func() time.Time, expiry time.Time) bool {
	consumed, _ := state.consumeContext(nil, clock, expiry)
	return consumed
}

func (state *approvalUse) consumeContext(ctx context.Context, clock func() time.Time, expiry time.Time) (bool, error) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	if state.consumed {
		return false, nil
	}
	now := clock()
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	if now.IsZero() || !now.Before(expiry) {
		return false, nil
	}
	state.consumed = true
	return true, nil
}
