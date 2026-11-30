//go:build splash_c_abi && cgo

// Command splash-cabi exposes the closed VM through a versioned C ABI.
package main

/*
#include <stdlib.h>
#include <string.h>
#include "splash_vm.h"
*/
import "C"

import (
	"context"
	"errors"
	"math"
	"unsafe"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/vm"
)

var handles registry

// Keep the C span limit equal to the bytecode decoder limit.
var _ [bytecode.MaxClosedApplicationBytes]struct{} = [C.SPLASH_VM_V1_MAX_CLOSED_ARTIFACT_BYTES]struct{}{}

func main() {}

//export splash_vm_v1_abi_version
func splash_vm_v1_abi_version() C.uint32_t {
	return 1
}

//export splash_vm_v1_default_limits
func splash_vm_v1_default_limits(out *C.splash_vm_v1_limits) C.splash_vm_v1_status {
	if out == nil {
		return C.SPLASH_VM_V1_INVALID_ARGUMENT
	}
	limits := vm.DefaultLimits()
	*out = C.splash_vm_v1_limits{
		instructions:    C.uint64_t(limits.Instructions),
		frames:          C.uint64_t(limits.Frames),
		aggregate_slots: C.uint64_t(limits.AggregateSlots),
		output_bytes:    C.uint64_t(limits.OutputBytes),
	}
	return C.SPLASH_VM_V1_OK
}

//export splash_vm_v1_application_load
func splash_vm_v1_application_load(data C.splash_vm_v1_bytes, size C.uint64_t, out *C.splash_vm_v1_handle, result *C.splash_vm_v1_result) C.splash_vm_v1_status {
	if !initializeCreation(out, result) {
		return C.SPLASH_VM_V1_INVALID_ARGUMENT
	}
	if data == nil || size == 0 || size > bytecode.MaxClosedApplicationBytes {
		result.detail = C.CString("artifact requires a nonempty span within the closed artifact byte limit")
		return C.SPLASH_VM_V1_INVALID_ARGUMENT
	}
	span := unsafe.Slice((*byte)(unsafe.Pointer(data)), int(size))
	app, err := vm.LoadClosed(span)
	if err != nil {
		return recordResult(result, nil, err)
	}
	id, err := handles.addApplication(app)
	*out = C.splash_vm_v1_handle(id)
	return recordResult(result, nil, err)
}

//export splash_vm_v1_instance_create
func splash_vm_v1_instance_create(application C.splash_vm_v1_handle, limits C.splash_vm_v1_limits, out *C.splash_vm_v1_handle, result *C.splash_vm_v1_result) C.splash_vm_v1_status {
	if !initializeCreation(out, result) {
		return C.SPLASH_VM_V1_INVALID_ARGUMENT
	}
	if limits.frames > math.MaxInt || limits.output_bytes > math.MaxInt {
		result.detail = C.CString("frame or output limit exceeds the host integer range")
		return C.SPLASH_VM_V1_INVALID_LIMITS
	}
	id, err := handles.createInstance(handle(application), vm.Limits{
		Instructions:   uint64(limits.instructions),
		Frames:         int(limits.frames),
		AggregateSlots: uint64(limits.aggregate_slots),
		OutputBytes:    int(limits.output_bytes),
	})
	*out = C.splash_vm_v1_handle(id)
	return recordResult(result, nil, err)
}

//export splash_vm_v1_invocation_create
func splash_vm_v1_invocation_create(out *C.splash_vm_v1_handle) C.splash_vm_v1_status {
	if out == nil {
		return C.SPLASH_VM_V1_INVALID_ARGUMENT
	}
	id, err := handles.createInvocation()
	*out = C.splash_vm_v1_handle(id)
	return status(err)
}

//export splash_vm_v1_invocation_cancel
func splash_vm_v1_invocation_cancel(invocation C.splash_vm_v1_handle) C.splash_vm_v1_status {
	return status(handles.cancelInvocation(handle(invocation)))
}

//export splash_vm_v1_instance_run
func splash_vm_v1_instance_run(instance, invocation C.splash_vm_v1_handle, result *C.splash_vm_v1_result) C.splash_vm_v1_status {
	if result == nil {
		return C.SPLASH_VM_V1_INVALID_ARGUMENT
	}
	zeroResult(result)
	var returned C.splash_vm_v1_status
	handles.runWithResult(handle(instance), handle(invocation), func(out []byte, err error) {
		returned = recordResult(result, out, err)
	})
	return returned
}

//export splash_vm_v1_handle_release
func splash_vm_v1_handle_release(id C.splash_vm_v1_handle) C.splash_vm_v1_status {
	return status(handles.release(handle(id)))
}

//export splash_vm_v1_result_dispose
func splash_vm_v1_result_dispose(result *C.splash_vm_v1_result) {
	if result != nil {
		C.free(unsafe.Pointer(result.output))
		C.free(unsafe.Pointer(result.code))
		C.free(unsafe.Pointer(result.detail))
		zeroResult(result)
	}
}

func initializeCreation(out *C.splash_vm_v1_handle, result *C.splash_vm_v1_result) bool {
	if out != nil {
		*out = 0
	}
	if result != nil {
		zeroResult(result)
		if out == nil {
			result.detail = C.CString("handle output pointer is required")
		}
	}
	return out != nil && result != nil
}

func zeroResult(result *C.splash_vm_v1_result) {
	// The caller may supply an unused, uninitialized C value. Clear it on
	// the C side before storing C pointers in it.
	C.memset(unsafe.Pointer(result), 0, C.size_t(C.sizeof_splash_vm_v1_result))
}

func recordResult(result *C.splash_vm_v1_result, out []byte, err error) C.splash_vm_v1_status {
	if len(out) != 0 {
		result.output = (*C.uint8_t)(C.CBytes(out))
		result.output_len = C.uint64_t(len(out))
	}
	if fault, ok := err.(*vm.Error); ok {
		result.code = C.CString(string(fault.Code))
		result.detail = C.CString(fault.Detail)
		result.instruction_count = C.uint64_t(fault.InstructionCount)
		result.frame_depth = C.uint64_t(fault.FrameDepth)
	} else if err != nil {
		result.detail = C.CString(err.Error())
	}
	return status(err)
}

func status(err error) C.splash_vm_v1_status {
	switch {
	case err == nil:
		return C.SPLASH_VM_V1_OK
	case errors.Is(err, vm.ErrInvalidArtifact):
		return C.SPLASH_VM_V1_INVALID_ARTIFACT
	case errors.Is(err, vm.ErrInvalidLimits):
		return C.SPLASH_VM_V1_INVALID_LIMITS
	case errors.Is(err, errInvalidHandle):
		return C.SPLASH_VM_V1_INVALID_HANDLE
	case errors.Is(err, errBusy), errors.Is(err, vm.ErrInstanceBusy):
		return C.SPLASH_VM_V1_BUSY
	case errors.Is(err, errInvocationUsed):
		return C.SPLASH_VM_V1_INVOCATION_USED
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return C.SPLASH_VM_V1_CANCELED
	case errors.Is(err, errHandleExhausted):
		return C.SPLASH_VM_V1_HANDLE_EXHAUSTED
	default:
		return C.SPLASH_VM_V1_EXECUTION_FAULT
	}
}
