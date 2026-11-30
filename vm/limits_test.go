package vm_test

import (
	"context"
	"errors"
	"testing"

	"gosplash.dev/splash/vm"
)

func loadApplication(t *testing.T, source string) *vm.ClosedApplication {
	t.Helper()
	app, err := vm.LoadClosed(closedArtifact(t, source))
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func instantiate(t *testing.T, app *vm.ClosedApplication, limits vm.Limits) *vm.Instance {
	t.Helper()
	instance, err := app.Instantiate(limits)
	if err != nil {
		t.Fatal(err)
	}
	return instance
}

func requireVMError(t *testing.T, err error, code vm.ErrorCode) *vm.Error {
	t.Helper()
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != code || fault.Detail == "" {
		t.Fatalf("error = %v, want VM fault %s with detail", err, code)
	}
	return fault
}

func TestClosedInvocationLimits(t *testing.T) {
	if got := vm.DefaultLimits(); got != (vm.Limits{Instructions: 1_000_000, Frames: 256, AggregateSlots: 1_000_000, OutputBytes: 131_072}) {
		t.Fatalf("portable defaults = %+v", got)
	}
	ctx := context.Background()
	print := loadApplication(t, `module demo
fn main() { println(7) }
`)
	t.Run("instruction accounting", func(t *testing.T) {
		limits := vm.Limits{Frames: 1, OutputBytes: 2}
		for _, test := range []struct {
			instructions uint64
			output       string
			code         vm.ErrorCode
		}{
			{0, "", vm.InstructionLimit},
			{3, "", vm.InstructionLimit},
			{4, "7\n", vm.InstructionLimit},
			{5, "7\n", ""},
		} {
			limits.Instructions = test.instructions
			out, err := instantiate(t, print, limits).Run(ctx)
			if string(out) != test.output {
				t.Fatalf("%d instructions: output %q, want %q", test.instructions, out, test.output)
			}
			if test.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				continue
			}
			fault := requireVMError(t, err, test.code)
			if fault.InstructionCount != test.instructions || fault.FrameDepth != 1 {
				t.Fatalf("fault counters = %+v", fault)
			}
		}
	})
	t.Run("main and called frames", func(t *testing.T) {
		limits := vm.DefaultLimits()
		limits.Frames = 0
		out, err := instantiate(t, print, limits).Run(ctx)
		fault := requireVMError(t, err, vm.FrameLimit)
		if len(out) != 0 || fault.InstructionCount != 0 || fault.FrameDepth != 0 {
			t.Fatalf("entry output %q and counters %+v", out, fault)
		}

		app := loadApplication(t, `module demo
fn units() -> Int { return 7 }
fn main() { println(units()) }
`)
		limits.Frames = 1
		out, err = instantiate(t, app, limits).Run(ctx)
		fault = requireVMError(t, err, vm.FrameLimit)
		if len(out) != 0 || fault.InstructionCount != 1 || fault.FrameDepth != 1 {
			t.Fatalf("call output %q and counters %+v", out, fault)
		}
		limits.Frames = 2
		out, err = instantiate(t, app, limits).Run(ctx)
		if err != nil || string(out) != "7\n" {
			t.Fatalf("two frames output %q, error %v", out, err)
		}
	})
	t.Run("aggregate slots", func(t *testing.T) {
		app := loadApplication(t, `module demo
fn main() {
    let units: List<Int> = [17, 23]
    println(units[0])
}
`)
		limits := vm.DefaultLimits()
		for _, slots := range []uint64{0, 2} {
			limits.AggregateSlots = slots
			out, err := instantiate(t, app, limits).Run(ctx)
			requireVMError(t, err, vm.AggregateSlotLimit)
			if len(out) != 0 {
				t.Fatalf("denied aggregate emitted %q", out)
			}
		}
		limits.AggregateSlots = 3
		out, err := instantiate(t, app, limits).Run(ctx)
		if err != nil || string(out) != "17\n" {
			t.Fatalf("exact aggregate limit output %q, error %v", out, err)
		}
	})
}

func TestClosedOutputLimitRetainsIndependentCompletedWrites(t *testing.T) {
	app := loadApplication(t, `module demo
fn main() {
    println("π")
    println("abc")
}
`)
	for _, test := range []struct {
		bytes  int
		output string
		count  uint64
	}{
		{0, "", 4},
		{2, "", 4},
		{3, "π\n", 8},
		{6, "π\n", 8},
		{7, "π\nabc\n", 0},
	} {
		limits := vm.DefaultLimits()
		limits.OutputBytes = test.bytes
		instance := instantiate(t, app, limits)
		out, err := instance.Run(context.Background())
		if string(out) != test.output {
			t.Fatalf("cap %d output = %q, want %q", test.bytes, out, test.output)
		}
		if test.count == 0 {
			if err != nil {
				t.Fatal(err)
			}
		} else if got := requireVMError(t, err, vm.OutputLimit); got.InstructionCount != test.count || got.FrameDepth != 1 {
			t.Fatalf("cap %d fault counters: instructions %d, frames %d", test.bytes, got.InstructionCount, got.FrameDepth)
		}
		if len(out) > 0 {
			out[0] = '!'
		}
		again, nextErr := instance.Run(context.Background())
		if string(again) != test.output || (len(out) > 0 && out[0] != '!') || (nextErr == nil) != (err == nil) {
			t.Fatalf("cap %d previous = %q, next = %q, next error = %v", test.bytes, out, again, nextErr)
		}
	}
}

func TestClosedRuntimeFaultReturnsOutputAndDetachedFault(t *testing.T) {
	app := loadApplication(t, `module demo
fn divide(units: Int) -> Int { return 8 / units }
fn main() {
    println("ready")
    println(divide(0))
}
`)
	instance := instantiate(t, app, vm.DefaultLimits())
	out, err := instance.Run(context.Background())
	fault := requireVMError(t, err, vm.DivisionByZero)
	if string(out) != "ready\n" || fault.FrameDepth != 2 {
		t.Fatalf("output = %q, fault = %+v", out, fault)
	}
	fault.Detail = "caller change"
	again, err := instance.Run(context.Background())
	if next := requireVMError(t, err, vm.DivisionByZero); next == fault || next.Detail == fault.Detail || string(again) != "ready\n" {
		t.Fatalf("next output = %q, fault = %+v", again, next)
	}
}
