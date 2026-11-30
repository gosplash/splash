// Package vmembed provides invocation state shared by Go embedding packages.
package vmembed

import (
	"errors"
	"sync"

	runtimevm "gosplash.dev/splash/internal/vm"
)

type InstanceState struct {
	mu      sync.Mutex
	Machine *runtimevm.Runtime
	Output  BoundedOutput
}

func NewInstanceState(outputBytes int) *InstanceState {
	return &InstanceState{Output: BoundedOutput{limit: outputBytes}}
}

func (state *InstanceState) BeginInvocation() bool {
	return state.mu.TryLock()
}

func (state *InstanceState) EndInvocation() {
	state.Output.data = nil
	state.mu.Unlock()
}

var errOutputLimit = errors.New("output byte limit exceeded")

type BoundedOutput struct {
	limit int
	data  []byte
}

func (out *BoundedOutput) Write(data []byte) (int, error) {
	if !out.reserve(len(data)) {
		return 0, errOutputLimit
	}
	out.data = append(out.data, data...)
	return len(data), nil
}

func (out *BoundedOutput) WriteString(data string) (int, error) {
	if !out.reserve(len(data)) {
		return 0, errOutputLimit
	}
	out.data = append(out.data, data...)
	return len(data), nil
}

// Bytes returns the written bytes, capped at their current length. The caller
// retains ownership after the invocation ends and the buffer is reset.
func (out *BoundedOutput) Bytes() []byte {
	return out.data[:len(out.data):len(out.data)]
}

func (out *BoundedOutput) reserve(size int) bool {
	if size > out.limit-len(out.data) {
		return false
	}
	if needed := len(out.data) + size; needed > cap(out.data) {
		capacity := cap(out.data)
		capacity += min(capacity, out.limit-capacity)
		next := make([]byte, len(out.data), max(needed, capacity))
		copy(next, out.data)
		out.data = next
	}
	return true
}
