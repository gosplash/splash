package vm

import (
	"errors"
	"fmt"

	runtimevm "gosplash.dev/splash/internal/vm"
)

// ErrorCode identifies an invocation fault.
type ErrorCode string

const (
	InstructionLimit     ErrorCode = ErrorCode(runtimevm.InstructionLimit)
	FrameLimit           ErrorCode = ErrorCode(runtimevm.FrameLimit)
	AggregateSlotLimit   ErrorCode = ErrorCode(runtimevm.AggregateSlotLimit)
	OutputLimit          ErrorCode = "SPLASH_VM_OUTPUT_LIMIT"
	IntegerOverflow      ErrorCode = ErrorCode(runtimevm.IntegerOverflow)
	DivisionByZero       ErrorCode = ErrorCode(runtimevm.DivisionByZero)
	AbsentOptional       ErrorCode = ErrorCode(runtimevm.AbsentOptional)
	ListIndexBounds      ErrorCode = ErrorCode(runtimevm.ListIndexBounds)
	EnumVariantMismatch  ErrorCode = ErrorCode(runtimevm.EnumVariantMismatch)
	ToolInvocationDenied ErrorCode = ErrorCode(runtimevm.ToolInvocationDenied)
	HostInvalidRequest   ErrorCode = ErrorCode(runtimevm.HostInvalidRequest)
	HostOperationDenied  ErrorCode = ErrorCode(runtimevm.HostOperationDenied)
	HostUnavailable      ErrorCode = ErrorCode(runtimevm.HostUnavailable)
	HostInvalidResponse  ErrorCode = ErrorCode(runtimevm.HostInvalidResponse)
)

var errOutputLimit = errors.New("output byte limit exceeded")

// Error describes one execution fault. Portable v1 artifacts omit
// source locations. InstructionCount is the number of dispatched instructions
// and FrameDepth is the number of active frames when the fault was reported.
type Error struct {
	Code             ErrorCode
	Detail           string
	InstructionCount uint64
	FrameDepth       int
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Detail)
}

func executionError(err error) error {
	if fault, ok := err.(*runtimevm.Error); ok {
		code := ErrorCode(fault.Code)
		if fault.Code == runtimevm.OutputError {
			code = OutputLimit
		}
		return &Error{Code: code, Detail: fault.Detail, InstructionCount: fault.InstructionCount, FrameDepth: fault.FrameDepth}
	}
	return err
}
