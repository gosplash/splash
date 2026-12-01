package compiler_test

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/safety"
	"gosplash.dev/splash/internal/vm"
)

const sourceApprovalProgram = `module approval_fixture
approve fn adjust(n: Int) -> Int {
    println("body")
    return n + 1
}
fn main() {
    let adjusted = adjust(-7)
    println(adjusted)
}
`

func TestSourceApprovalDeniesBeforeBodyWithoutTrustedAuthority(t *testing.T) {
	verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "main.splash", sourceApprovalProgram)))
	var output bytes.Buffer
	err := verified.RunVM(&output, vm.Limits{Instructions: 100, Frames: 2})
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != vm.SourceApprovalDenied ||
		fault.Source.Line != 7 || output.Len() != 0 {
		t.Fatalf("denied run = %q, %v", output.String(), err)
	}
}

const multipleSourceApprovalProgram = `module approval_fixture
approve fn adjust(n: Int, label: String, step: Int, accepted: Bool) -> Int {
    println("body")
    return n + step
}
fn main() {
    let result = adjust(-7, "café", 1, false)
    println(result)
}
`

func multipleSourceApprovalArguments() []vm.Value {
	return []vm.Value{
		{Kind: ir.Int, Int: -7}, {Kind: ir.String, Text: "café"},
		{Kind: ir.Int, Int: 1}, {Kind: ir.Bool},
	}
}

func TestSourceApprovalMultipleArgumentsBindsOrderAndSnapshots(t *testing.T) {
	owner := ir.SourceDeclaration{Path: "main.splash", Module: "approval_fixture", Name: "adjust"}
	verified, authorization := sourceApprovalFixture(t, multipleSourceApprovalProgram, owner)
	requireSourceApprovalRun(t, verified, vm.HostAccess{}, sourceApprovalLimits, "", vm.SourceApprovalDenied)
	authorization.Request.Argument = 0
	for _, edit := range []func([]vm.Value) []vm.Value{
		func(args []vm.Value) []vm.Value { return args[:len(args)-1] },
		func(args []vm.Value) []vm.Value { return append(args, vm.Value{Kind: ir.Bool}) },
		func(args []vm.Value) []vm.Value { args[0], args[2] = args[2], args[0]; return args },
		func(args []vm.Value) []vm.Value { args[3] = vm.Value{Kind: ir.Int}; return args },
		func(args []vm.Value) []vm.Value { args[1].Text = "cafe\u0301"; return args },
	} {
		authorization.Request.Arguments = edit(multipleSourceApprovalArguments())
		issued := vm.DurableSourceApprovalIssuance{
			Issuer: "reviewer", IssuanceID: "decision", Authorization: authorization,
		}
		access := durableSourceAccess(t, issued, func(_ vm.DurableSourceApprovalBinding) (vm.DurableSourceApprovalReply, error) {
			t.Fatal("argument mismatch called the durable store")
			return vm.DurableSourceApprovalReply{}, nil
		})
		requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "", vm.SourceApprovalDenied)
	}

	authorization.Request.Arguments = multipleSourceApprovalArguments()
	access := fixtureSourceAccess(authorization)
	authorization.Request.Arguments[0].Int = 90
	requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "body\n-6\n", "")
	requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "", vm.SourceApprovalDenied)

	program, err := verified.LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	executable, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	params := []ir.Kind{ir.Int, ir.String, ir.Int, ir.Bool}
	if len(executable.SourceApprovalGates) != 1 || !slices.Equal(executable.SourceApprovalGates[0].Parameters, params) {
		t.Fatalf("unexpected gate metadata: %+v", executable.SourceApprovalGates)
	}
	program.SourceApprovalGates[0].Parameters[1] = ir.Bool
	if err := ir.Validate(program); err == nil {
		t.Fatal("IR accepted altered gate parameter metadata")
	}
	if err := bytecode.Validate(executable); err != nil {
		t.Fatalf("bytecode borrowed the IR gate's parameter slice: %v", err)
	}
	executable.SourceApprovalGates[0].Parameters = slices.Delete(executable.SourceApprovalGates[0].Parameters, 1, 2)
	if err := bytecode.Validate(executable); err == nil {
		t.Fatal("bytecode accepted shortened gate parameter metadata")
	}
}

func TestSourceApprovalZeroArgumentsRequiresExplicitEmptyRequest(t *testing.T) {
	const program = `module approval_fixture
approve fn confirm() -> Bool { return true }
fn main() { let result = confirm() println(result) }
`
	owner := ir.SourceDeclaration{Path: "main.splash", Module: "approval_fixture", Name: "confirm"}
	verified, authorization := sourceApprovalFixture(t, program, owner)
	authorization.Request.Argument = 0
	requireSourceApprovalRun(t, verified, fixtureSourceAccess(authorization), sourceApprovalLimits, "", vm.SourceApprovalDenied)
	authorization.Request.Arguments = []vm.Value{}
	requireSourceApprovalRun(t, verified, fixtureSourceAccess(authorization), sourceApprovalLimits, "true\n", "")
}

func TestCheckedScalarSourceApprovalBindsTypeAndValue(t *testing.T) {
	for _, test := range []struct {
		name, signature, body, argument, output string
		request, differentValue, differentType  vm.Value
		resultKind                              ir.Kind
	}{
		{
			name: "Bool to String", signature: "Bool) -> String", body: `return "confirmed"`,
			argument: "false", output: "body\nconfirmed\n",
			request: vm.Value{Kind: ir.Bool, Int: 99, Text: "unused"}, differentValue: vm.Value{Kind: ir.Bool, Bool: true},
			differentType: vm.Value{Kind: ir.Int}, resultKind: ir.String,
		},
		{
			name: "String to Bool", signature: "String) -> Bool", body: "return true",
			argument: `"café"`, output: "body\ntrue\n",
			request:        vm.Value{Kind: ir.String, Text: "café"},
			differentValue: vm.Value{Kind: ir.String, Text: "cafe\u0301"},
			differentType:  vm.Value{Kind: ir.Bool}, resultKind: ir.Bool,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := "module approval_fixture\napprove fn approve_value(value: " + test.signature +
				" { println(\"body\") " + test.body + " }\nfn main() { let result = approve_value(" + test.argument + ") println(result) }\n"
			owner := ir.SourceDeclaration{Path: "main.splash", Module: "approval_fixture", Name: "approve_value"}
			verified, authorization := sourceApprovalFixture(t, program, owner)
			requireSourceApprovalRun(t, verified, vm.HostAccess{}, sourceApprovalLimits, "", vm.SourceApprovalDenied)
			authorization.Request.Argument = 0
			for _, wrong := range []vm.Value{test.differentValue, test.differentType, {Kind: ir.IntOptional},
				{Kind: ir.String, Text: "\xff"}} {
				authorization.Request.TypedArgument = wrong
				requireSourceApprovalRun(t, verified, fixtureSourceAccess(authorization), sourceApprovalLimits, "", vm.SourceApprovalDenied)
			}

			authorization.Request.TypedArgument = test.request
			conflict := authorization
			conflict.Request.Argument = 1
			requireSourceApprovalRun(t, verified, fixtureSourceAccess(conflict), sourceApprovalLimits, "", vm.SourceApprovalDenied)

			lowered, err := verified.LowerVM()
			if err != nil {
				t.Fatal(err)
			}
			executable, err := bytecode.Lower(lowered)
			if err != nil {
				t.Fatal(err)
			}
			if len(executable.SourceApprovalGates) != 1 {
				t.Fatalf("gate count = %d", len(executable.SourceApprovalGates))
			}
			gate := executable.SourceApprovalGates[0]
			if gate.Declaration != owner || !slices.Equal(gate.Parameters, []ir.Kind{test.request.Kind}) || gate.Result != test.resultKind {
				t.Fatalf("unexpected scalar gate: %+v", gate)
			}

			access := fixtureSourceAccess(authorization)
			authorization.Request.TypedArgument = test.differentValue
			var events []vm.SourceApprovalAudit
			access.SourceApproval.Audit = func(event vm.SourceApprovalAudit) { events = append(events, event) }
			requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, test.output, "")
			requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "", vm.SourceApprovalDenied)
			var outcomes []vm.SourceApprovalOutcome
			for _, event := range events {
				if event.Declaration != owner || event.CaptureID != authorization.Request.CaptureID {
					t.Fatalf("unexpected audit event: %+v", event)
				}
				outcomes = append(outcomes, event.Outcome)
			}
			if !slices.Equal(outcomes, []vm.SourceApprovalOutcome{vm.SourceAdmitted, vm.SourceReturned, vm.SourceDenied}) {
				t.Fatalf("unexpected audit outcomes: %v", outcomes)
			}
		})
	}
}

var sourceApprovalLimits = vm.Limits{Instructions: 100, Frames: 3}
var sourceApprovalNow = time.Unix(10, 0)

func sourceApprovalFixture(t *testing.T, source string, declaration ir.SourceDeclaration) (*compiler.VerifiedProgram, vm.SourceAuthorization) {
	t.Helper()
	program := analyze(t, writeSource(t, t.TempDir(), "main.splash", source))
	return verify(t, program), vm.SourceAuthorization{
		Request: vm.SourceApprovalRequest{
			CaptureID: program.Identity().AnalysisID, Declaration: declaration, Argument: -7,
		},
		Identity:  vm.InvocationIdentity{Principal: "fixture-principal", Invocation: "fixture-invocation"},
		ExpiresAt: sourceApprovalNow.Add(time.Second),
	}
}

func fixtureSourceAccess(authorization vm.SourceAuthorization) vm.HostAccess {
	return vm.HostAccess{SourceApproval: vm.SourceApprovalAccess{
		Identity: authorization.Identity, Clock: func() time.Time { return sourceApprovalNow },
		Approval: vm.NewSourceApproval(authorization),
	}}
}

func requireSourceApprovalRun(t *testing.T, verified *compiler.VerifiedProgram, access vm.HostAccess, limits vm.Limits, wantOutput string, wantCode vm.ErrorCode) {
	t.Helper()
	var output bytes.Buffer
	err := verified.RunVMWithHost(&output, limits, access)
	var fault *vm.Error
	if output.String() != wantOutput || (wantCode == "" && err != nil) ||
		(wantCode != "" && (!errors.As(err, &fault) || fault.Code != wantCode)) {
		t.Fatalf("run = output %q, error %v, want output %q and VM code %q", output.String(), err, wantOutput, wantCode)
	}
}

func TestSourceApprovalBindsCheckedOwnerCaptureArgumentAndIdentity(t *testing.T) {
	dir := t.TempDir()
	writeSource(t, dir, "left.splash", "module common\nexpose adjust\napprove fn adjust(n: Int) -> Int { println(\"left\") return n + 1 }\n")
	writeSource(t, dir, "right.splash", "module common\nexpose adjust\napprove fn adjust(n: Int) -> Int { println(\"right\") return n - 1 }\n")
	path := writeSource(t, dir, "main.splash", `module approval_fixture
use left as selected
use right as other
fn main() {
    let adjusted = selected.adjust(-7)
    println(adjusted)
}
`)
	analyzed := analyze(t, path)
	verified := verify(t, analyzed)
	// Retain both declaration identities in a distinct, verified source capture.
	writeSource(t, dir, "right.splash", "module common\nexpose adjust\napprove fn adjust(n: Int) -> Int { return n }\n")
	otherCapture := analyze(t, path)
	verify(t, otherCapture)
	owner := ir.SourceDeclaration{Path: "left.splash", Module: "common", Name: "adjust"}
	authorization := vm.SourceAuthorization{
		Request: vm.SourceApprovalRequest{
			CaptureID: analyzed.Identity().AnalysisID, Declaration: owner, Argument: -7,
		},
		Identity:  vm.InvocationIdentity{Principal: "fixture-principal", Invocation: "fixture-invocation"},
		ExpiresAt: sourceApprovalNow.Add(time.Second),
	}

	for _, test := range []struct {
		name string
		edit func(*vm.SourceApprovalAccess, *vm.SourceAuthorization)
	}{
		{"same name and module, different owner", func(_ *vm.SourceApprovalAccess, a *vm.SourceAuthorization) {
			a.Request.Declaration.Path = "right.splash"
		}},
		{"different capture", func(_ *vm.SourceApprovalAccess, a *vm.SourceAuthorization) {
			a.Request.CaptureID = otherCapture.Identity().AnalysisID
		}},
		{"different signed argument", func(_ *vm.SourceApprovalAccess, a *vm.SourceAuthorization) { a.Request.Argument = 7 }},
		{"different principal", func(access *vm.SourceApprovalAccess, _ *vm.SourceAuthorization) {
			access.Identity.Principal += "-other"
		}},
		{"missing principal", func(access *vm.SourceApprovalAccess, a *vm.SourceAuthorization) {
			access.Identity.Principal, a.Identity.Principal = "", ""
		}},
		{"different invocation", func(access *vm.SourceApprovalAccess, _ *vm.SourceAuthorization) {
			access.Identity.Invocation += "-other"
		}},
		{"missing invocation", func(access *vm.SourceApprovalAccess, a *vm.SourceAuthorization) {
			access.Identity.Invocation, a.Identity.Invocation = "", ""
		}},
		{"missing clock", func(access *vm.SourceApprovalAccess, _ *vm.SourceAuthorization) { access.Clock = nil }},
		{"zero time", func(access *vm.SourceApprovalAccess, _ *vm.SourceAuthorization) {
			access.Clock = func() time.Time { return time.Time{} }
		}},
		{"missing expiry", func(_ *vm.SourceApprovalAccess, a *vm.SourceAuthorization) { a.ExpiresAt = time.Time{} }},
		{"expiry boundary", func(_ *vm.SourceApprovalAccess, a *vm.SourceAuthorization) { a.ExpiresAt = sourceApprovalNow }},
		{"past expiry", func(_ *vm.SourceApprovalAccess, a *vm.SourceAuthorization) {
			a.ExpiresAt = sourceApprovalNow.Add(-time.Second)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			decision := authorization
			access := fixtureSourceAccess(decision)
			test.edit(&access.SourceApproval, &decision)
			access.SourceApproval.Approval = vm.NewSourceApproval(decision)
			var events []vm.SourceApprovalAudit
			access.SourceApproval.Audit = func(event vm.SourceApprovalAudit) { events = append(events, event) }
			requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "", vm.SourceApprovalDenied)
			want := vm.SourceApprovalAudit{CaptureID: authorization.Request.CaptureID, Declaration: owner, Outcome: vm.SourceDenied}
			if !slices.Equal(events, []vm.SourceApprovalAudit{want}) {
				t.Fatalf("audit = %+v, want %v", events, want)
			}
		})
	}

	access := fixtureSourceAccess(authorization)
	var events []vm.SourceApprovalAudit
	access.SourceApproval.Audit = func(event vm.SourceApprovalAudit) { events = append(events, event) }
	requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "left\n-6\n", "")
	want := []vm.SourceApprovalAudit{
		{CaptureID: authorization.Request.CaptureID, Declaration: owner, Outcome: vm.SourceAdmitted},
		{CaptureID: authorization.Request.CaptureID, Declaration: owner, Outcome: vm.SourceReturned},
	}
	if !slices.Equal(events, want) {
		t.Fatalf("audit = %+v, want %+v", events, want)
	}
}

func TestSourceApprovalRejectsAnUnissuedHandle(t *testing.T) {
	verified, authorization := sourceApprovalFixture(t, sourceApprovalProgram, ir.SourceDeclaration{Path: "main.splash", Module: "approval_fixture", Name: "adjust"})
	access := fixtureSourceAccess(authorization)
	access.SourceApproval.Approval = &vm.SourceApproval{}
	requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "", vm.SourceApprovalDenied)
}

func TestSourceApprovalSharesConsumptionAcrossCopiesAndAliases(t *testing.T) {
	dir := t.TempDir()
	writeSource(t, dir, "worker.splash", "module worker\nexpose adjust\napprove fn adjust(n: Int) -> Int { println(\"body\") return n }\n")
	path := writeSource(t, dir, "main.splash", `module approval_fixture
use worker as first
use worker as second
fn main() {
    let before = first.adjust(-7)
    let after = second.adjust(-7)
    println(after)
}
`)
	program := analyze(t, path)
	verified := verify(t, program)
	authorization := vm.SourceAuthorization{
		Request: vm.SourceApprovalRequest{
			CaptureID: program.Identity().AnalysisID, Argument: -7,
			Declaration: ir.SourceDeclaration{Path: "worker.splash", Module: "worker", Name: "adjust"},
		},
		Identity:  vm.InvocationIdentity{Principal: "fixture-principal", Invocation: "fixture-invocation"},
		ExpiresAt: sourceApprovalNow.Add(time.Second),
	}
	access := fixtureSourceAccess(authorization)
	start := make(chan struct{})
	results := make(chan string, 12)
	var workers sync.WaitGroup
	for range cap(results) {
		copied := access
		issuance := *copied.SourceApproval.Approval
		copied.SourceApproval.Approval = &issuance
		workers.Go(func() {
			<-start
			var output bytes.Buffer
			err := verified.RunVMWithHost(&output, sourceApprovalLimits, copied)
			var fault *vm.Error
			if !errors.As(err, &fault) || fault.Code != vm.SourceApprovalDenied {
				t.Errorf("shared issuance = output %q, error %v", output.String(), err)
			}
			results <- output.String()
		})
	}
	close(start)
	workers.Wait()
	close(results)
	bodyRuns := 0
	for output := range results {
		if output == "body\n" {
			bodyRuns++
		} else if output != "" {
			t.Errorf("output = %q", output)
		}
	}
	if bodyRuns != 1 {
		t.Fatalf("body ran %d times, want 1", bodyRuns)
	}
}

func TestSourceApprovalPreflightBudgetKeepsIssuanceAndRawInvocationDenies(t *testing.T) {
	verified, authorization := sourceApprovalFixture(t, sourceApprovalProgram, ir.SourceDeclaration{Path: "main.splash", Module: "approval_fixture", Name: "adjust"})
	access := fixtureSourceAccess(authorization)
	program, err := verified.LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	executable, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	main := executable.Functions[executable.Entry]
	callIndex := slices.IndexFunc(main.Code, func(inst bytecode.Instruction) bool { return inst.Op == bytecode.Call })
	if callIndex < 0 {
		t.Fatal("fixture lost its checked call")
	}
	for _, test := range []struct {
		limits vm.Limits
		code   vm.ErrorCode
	}{
		{vm.Limits{Instructions: 100, Frames: 1}, vm.FrameLimit},
		{vm.Limits{Instructions: uint64(callIndex), Frames: 2}, vm.InstructionLimit},
		{vm.Limits{Instructions: uint64(callIndex + 1), Frames: 2}, vm.InstructionLimit},
	} {
		var events []vm.SourceApprovalAudit
		access.SourceApproval.Audit = func(event vm.SourceApprovalAudit) { events = append(events, event) }
		requireSourceApprovalRun(t, verified, access, test.limits, "", test.code)
		want := vm.SourceApprovalAudit{CaptureID: authorization.Request.CaptureID, Declaration: authorization.Request.Declaration, Outcome: vm.SourceBudgetExhausted}
		if !slices.Equal(events, []vm.SourceApprovalAudit{want}) {
			t.Fatalf("audit = %+v, want %+v", events, want)
		}
	}
	var output bytes.Buffer
	runtime, err := vm.New(executable, &output, sourceApprovalLimits)
	if err != nil {
		t.Fatal(err)
	}
	for _, function := range []int{executable.Entry, main.Code[callIndex].Index} {
		arguments := []vm.Value{{Kind: ir.Int, Int: -7}}
		if function == executable.Entry {
			arguments = nil
		}
		value, err := runtime.Invoke(function, arguments)
		var fault *vm.Error
		if !errors.As(err, &fault) || fault.Code != vm.SourceApprovalDenied || output.Len() != 0 || value != (vm.Value{}) {
			t.Fatalf("raw invocation = %+v, output %q, error %v", value, output.String(), err)
		}
	}
	for _, arguments := range [][]vm.Value{nil, {{Kind: ir.Bool, Bool: true}}} {
		value, err := runtime.Invoke(main.Code[callIndex].Index, arguments)
		var fault *vm.Error
		if !errors.As(err, &fault) || fault.Code != vm.InvalidInvocation || output.Len() != 0 || value != (vm.Value{}) {
			t.Fatalf("raw invocation with invalid arguments = %+v, output %q, error %v", value, output.String(), err)
		}
	}
	access.SourceApproval.Audit = nil
	requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "body\n-6\n", "")
}

func TestSourceApprovalRetainsPolicyAndToolAdmission(t *testing.T) {
	for _, test := range []struct {
		name, source      string
		verificationError error
	}{
		{"nested approval expression", strings.Replace(sourceApprovalProgram, "let adjusted = adjust(-7)", "let adjusted = adjust(-7) + 1", 1), safety.ErrRejected},
		{"optional parameter", "module approval_fixture\napprove fn adjust(n: Int?) -> Int { return 0 }\nfn main() {}", nil},
		{"optional result", "module approval_fixture\napprove fn adjust(n: Int) -> Int? { return none }\nfn main() {}", nil},
		{"mixed optional parameter", "module approval_fixture\napprove fn adjust(n: Int, flag: Bool?) -> Int { return n }\nfn main() {}", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := analyze(t, writeSource(t, t.TempDir(), "main.splash", test.source))
			verified, _, err := compiler.Verify(program)
			if !errors.Is(err, test.verificationError) {
				t.Fatalf("verification = %v, want %v", err, test.verificationError)
			}
			if test.verificationError == nil {
				_, err := verified.LowerVM()
				var admission *compiler.VMAdmissionError
				if !errors.As(err, &admission) {
					t.Fatalf("VM admission = %v", err)
				}
			}
		})
	}
	source := warehouseToolSource + "\napprove fn adjust(n: Int) -> Int { return n }\n"
	verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "warehouse.splash", source)))
	_, err := verified.BindVMTool(&bytes.Buffer{}, sourceApprovalLimits, compiler.VMToolPermission{
		Role: "warehouse-reader", Declaration: compiler.AuthorityFunctionID{Path: "warehouse.splash", Module: "warehouse", Name: "stock"},
	})
	var admission *compiler.VMAdmissionError
	if !errors.As(err, &admission) {
		t.Fatalf("tool admission = %v", err)
	}
}

func TestSourceApprovalDoesNotGrantIndependentHostOperation(t *testing.T) {
	source := `module approval_fixture
use std/inventory as stock
approve fn adjust(n: Int) needs DB.write -> Int {
    return stock.reserve(17, n) ?? -1
}
fn main() needs DB.write {
    let adjusted = adjust(3)
    println(adjusted)
}
`
	verified, authorization := sourceApprovalFixture(t, source, ir.SourceDeclaration{Path: "main.splash", Module: "approval_fixture", Name: "adjust"})
	authorization.Request.Argument = 3
	access := fixtureSourceAccess(authorization)
	stock, err := vm.NewReservationStock(17, 10)
	if err != nil {
		t.Fatal(err)
	}
	access.Reservation = vm.InventoryReservationAccess{
		Identity: authorization.Identity, GrantedSKU: 17, Clock: access.SourceApproval.Clock, Reserve: stock.Reserve,
	}
	var events []vm.SourceApprovalAudit
	access.SourceApproval.Audit = func(event vm.SourceApprovalAudit) { events = append(events, event) }
	requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "", vm.HostOperationDenied)
	if remaining, receipt := stock.Snapshot(); remaining != 10 || receipt.ID != 0 {
		t.Fatalf("stock = %d, receipt = %+v", remaining, receipt)
	}
	if len(events) != 2 || events[0].Outcome != vm.SourceAdmitted || events[1].Outcome != vm.SourceInterrupted {
		t.Fatalf("source audit = %+v", events)
	}
	requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "", vm.SourceApprovalDenied)
	_, reservation, _ := newReservationFixture(t, 10)
	reservation.Reserve = stock.Reserve
	requireSourceApprovalRun(t, verified, vm.HostAccess{Reservation: reservation}, sourceApprovalLimits, "", vm.SourceApprovalDenied)
	access = fixtureSourceAccess(authorization)
	access.Reservation = reservation
	requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "1\n", "")
	if remaining, receipt := stock.Snapshot(); remaining != 7 || receipt.ID != 1 {
		t.Fatalf("stock = %d, receipt = %+v", remaining, receipt)
	}
}

func TestSourceApprovalMetadataValidatedAtBothStages(t *testing.T) {
	verified, authorization := sourceApprovalFixture(t, sourceApprovalProgram, ir.SourceDeclaration{Path: "main.splash", Module: "approval_fixture", Name: "adjust"})

	for _, test := range []struct {
		name string
		edit func(*string, *[]ir.SourceApprovalGate, *ir.SourceDeclaration)
	}{
		{"absent capture", func(capture *string, _ *[]ir.SourceApprovalGate, _ *ir.SourceDeclaration) { *capture = "" }},
		{"malformed capture", func(capture *string, _ *[]ir.SourceApprovalGate, _ *ir.SourceDeclaration) {
			*capture = strings.Replace(*capture, ":sha256:", ":unknown:", 1)
		}},
		{"malformed capture digest", func(capture *string, _ *[]ir.SourceApprovalGate, _ *ir.SourceDeclaration) {
			*capture = (*capture)[:len(*capture)-1] + "g"
		}},
		{"capture without gates", func(_ *string, gates *[]ir.SourceApprovalGate, owner *ir.SourceDeclaration) {
			*gates = nil
			*owner = ir.SourceDeclaration{}
		}},
		{"wrong parameter", func(_ *string, gates *[]ir.SourceApprovalGate, _ *ir.SourceDeclaration) {
			(*gates)[0].Parameters[0] = ir.Bool
		}},
		{"wrong result", func(_ *string, gates *[]ir.SourceApprovalGate, _ *ir.SourceDeclaration) {
			(*gates)[0].Result = ir.IntOptional
		}},
		{"unassociated gate", func(_ *string, _ *[]ir.SourceApprovalGate, owner *ir.SourceDeclaration) {
			*owner = ir.SourceDeclaration{}
		}},
		{"different owner", func(_ *string, _ *[]ir.SourceApprovalGate, owner *ir.SourceDeclaration) {
			owner.Path = "different.splash"
		}},
		{"invalid owner", func(_ *string, gates *[]ir.SourceApprovalGate, owner *ir.SourceDeclaration) {
			owner.Path = ""
			(*gates)[0].Declaration = *owner
		}},
		{"invalid callable", func(_ *string, gates *[]ir.SourceApprovalGate, _ *ir.SourceDeclaration) { (*gates)[0].Function = -1 }},
		{"duplicate gate", func(_ *string, gates *[]ir.SourceApprovalGate, _ *ir.SourceDeclaration) {
			*gates = append(*gates, (*gates)[0])
		}},
		{"missing gate", func(capture *string, gates *[]ir.SourceApprovalGate, _ *ir.SourceDeclaration) {
			*capture, *gates = "", nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			program, err := verified.LowerVM()
			if err != nil {
				t.Fatal(err)
			}
			executable, err := bytecode.Lower(program)
			if err != nil {
				t.Fatal(err)
			}
			if program.SourceApprovalCapture != authorization.Request.CaptureID ||
				executable.SourceApprovalCapture != program.SourceApprovalCapture ||
				len(program.SourceApprovalGates) != 1 || !reflect.DeepEqual(executable.SourceApprovalGates, program.SourceApprovalGates) {
				t.Fatalf("gate metadata did not follow the verified capture: IR %+v, bytecode %+v", program.SourceApprovalGates, executable.SourceApprovalGates)
			}
			gate := program.SourceApprovalGates[0]
			if gate.Declaration != authorization.Request.Declaration || !slices.Equal(gate.Parameters, []ir.Kind{ir.Int}) || gate.Result != ir.Int {
				t.Fatalf("gate = %+v, request = %+v", gate, authorization.Request)
			}
			test.edit(&program.SourceApprovalCapture, &program.SourceApprovalGates, &program.Functions[gate.Function].SourceApproval)
			if _, err := bytecode.Lower(program); err == nil {
				t.Fatal("malformed IR gate passed validation")
			}
			test.edit(&executable.SourceApprovalCapture, &executable.SourceApprovalGates, &executable.Functions[gate.Function].SourceApproval)
			_, err = vm.New(executable, &bytes.Buffer{}, sourceApprovalLimits)
			var fault *vm.Error
			if !errors.As(err, &fault) || fault.Code != vm.InvalidBytecode {
				t.Fatalf("malformed bytecode gate produced error %v", err)
			}
		})
	}
}

func TestSourceApprovalRequiresOrdinaryArtifactAtBothStages(t *testing.T) {
	withoutMain := `module approval_fixture
approve fn adjust(n: Int) -> Int { return n }
`
	verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "main.splash", withoutMain)))
	if _, err := verified.LowerVM(); err == nil || !strings.Contains(err.Error(), "VM requires a main function") {
		t.Fatalf("source approval without main admission = %v", err)
	}

	source := sourceApprovalProgram + "fn peek(sku: Int) -> Int? { return none }\n"
	verified = verify(t, analyze(t, writeSource(t, t.TempDir(), "main.splash", source)))
	program, err := verified.LowerVM()
	if err != nil {
		t.Fatal(err)
	}
	executable, err := bytecode.Lower(program)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(program.Functions, func(fn ir.Function) bool { return fn.Result == ir.IntOptional })
	if index < 0 {
		t.Fatal("fixture is missing the callable used for the test tool export")
	}
	export := ir.ToolExport{
		Declaration: ir.ToolDeclaration{Path: "main.splash", Module: "approval_fixture", Name: "peek"},
		Function:    index, Parameter: ir.Int, Result: ir.IntOptional,
	}
	program.Entry, executable.Entry = -1, -1
	program.Functions[index].Tool, executable.Functions[index].Tool = export.Declaration, export.Declaration
	program.ToolExports, executable.ToolExports = []ir.ToolExport{export}, []ir.ToolExport{export}
	const detail = "source approval gates require an ordinary VM artifact with main"
	if err := ir.Validate(program); err == nil || !strings.Contains(err.Error(), detail) {
		t.Fatalf("IR mixed tool and source approval validation = %v", err)
	}
	if err := bytecode.Validate(executable); err == nil || !strings.Contains(err.Error(), detail) {
		t.Fatalf("bytecode mixed tool and source approval validation = %v", err)
	}
}
