package embedding

import (
	runtimevm "gosplash.dev/splash/internal/vm"
	"gosplash.dev/splash/internal/vmembed"
	"gosplash.dev/splash/vm"
)

func runtimeLimits(limits vm.Limits) runtimevm.Limits {
	return runtimevm.Limits{
		Instructions: limits.Instructions, Frames: limits.Frames, AggregateSlots: &limits.AggregateSlots,
	}
}

func executionError(fault *runtimevm.Error) *vm.Error {
	return &vm.Error{
		Code: vm.ErrorCode(vmembed.ErrorCode(fault.Code)), Detail: fault.Detail,
		InstructionCount: fault.InstructionCount, FrameDepth: fault.FrameDepth,
	}
}
