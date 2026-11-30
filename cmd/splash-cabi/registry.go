//go:build splash_c_abi && cgo

package main

import (
	"context"
	"errors"
	"math"
	"sync"

	"gosplash.dev/splash/vm"
)

type handle uint64

var (
	errInvalidHandle   = errors.New("invalid, stale or wrong type of handle")
	errBusy            = errors.New("instance or invocation is active")
	errInvocationUsed  = errors.New("invocation already used")
	errHandleExhausted = errors.New("handle space exhausted")
)

type registry struct {
	mu      sync.Mutex
	last    handle
	entries map[handle]registryEntry
}

type registryEntry struct {
	application *vm.ClosedApplication
	instance    *instanceEntry
	invocation  *invocationEntry
}

type instanceEntry struct {
	run    func(context.Context) ([]byte, error)
	active bool
}

type invocationEntry struct {
	context context.Context
	cancel  context.CancelFunc
	active  bool
	used    bool
}

func (r *registry) insert(entry registryEntry) (handle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == math.MaxUint64 {
		return 0, errHandleExhausted
	}
	if r.entries == nil {
		r.entries = make(map[handle]registryEntry)
	}
	r.last++
	r.entries[r.last] = entry
	return r.last, nil
}

func (r *registry) addApplication(app *vm.ClosedApplication) (handle, error) {
	return r.insert(registryEntry{application: app})
}

func (r *registry) createInstance(id handle, limits vm.Limits) (handle, error) {
	r.mu.Lock()
	app := r.entries[id].application
	r.mu.Unlock()
	if app == nil {
		return 0, errInvalidHandle
	}
	instance, err := app.Instantiate(limits)
	if err != nil {
		return 0, err
	}
	return r.addInstance(instance.Run)
}

func (r *registry) addInstance(run func(context.Context) ([]byte, error)) (handle, error) {
	return r.insert(registryEntry{instance: &instanceEntry{run: run}})
}

func (r *registry) createInvocation() (handle, error) {
	ctx, cancel := context.WithCancel(context.Background())
	id, err := r.insert(registryEntry{invocation: &invocationEntry{context: ctx, cancel: cancel}})
	if err != nil {
		cancel()
	}
	return id, err
}

func (r *registry) cancelInvocation(id handle) error {
	r.mu.Lock()
	invocation := r.entries[id].invocation
	r.mu.Unlock()
	if invocation == nil {
		return errInvalidHandle
	}
	invocation.cancel()
	return nil
}

func (r *registry) beginRun(instanceID, invocationID handle) (*instanceEntry, *invocationEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	instance := r.entries[instanceID].instance
	invocation := r.entries[invocationID].invocation
	if instance == nil || invocation == nil {
		return nil, nil, errInvalidHandle
	}
	if instance.active || invocation.active {
		return nil, nil, errBusy
	}
	if invocation.used {
		return nil, nil, errInvocationUsed
	}
	instance.active = true
	invocation.active = true
	invocation.used = true
	return instance, invocation, nil
}

// runWithResult holds the active lease until the caller has finalized its result.
func (r *registry) runWithResult(instanceID, invocationID handle, project func([]byte, error)) {
	instance, invocation, err := r.beginRun(instanceID, invocationID)
	if err != nil {
		project(nil, err)
		return
	}
	defer func() {
		r.mu.Lock()
		instance.active = false
		invocation.active = false
		r.mu.Unlock()
	}()
	project(instance.run(invocation.context))
}

func (r *registry) release(id handle) error {
	r.mu.Lock()
	entry, ok := r.entries[id]
	if !ok {
		r.mu.Unlock()
		return errInvalidHandle
	}
	if (entry.instance != nil && entry.instance.active) || (entry.invocation != nil && entry.invocation.active) {
		r.mu.Unlock()
		return errBusy
	}
	delete(r.entries, id)
	r.mu.Unlock()
	if entry.invocation != nil {
		entry.invocation.cancel()
	}
	return nil
}
