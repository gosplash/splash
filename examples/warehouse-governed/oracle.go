package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"gosplash.dev/splash/examples/warehouse-governed/internal/warehouse"
	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

const (
	readRole     = warehouse.StockReaderRole
	readSelector = "governed_read.stock"
	firstQuote   = "warehouse-governed-v1\nwest\n2307\n3\n230\neast\n1412\n4\n875\nquote\n4190\n0\n1200\n304\n5694\n"
	secondQuote  = "warehouse-governed-v1\nwest\n2307\n2\n230\neast\n1412\n8\n875\nquote\n7460\n746\n1200\n487\n8401\n"
)

var (
	readDeclaration = warehouse.StockDeclaration()
	batchOperation  = hostops.Contract{Name: "inventory.reserve_batch", Version: 1}
	limits          = vm.Limits{Instructions: 4096, Frames: 12}
)

func capture(dir, entry string) (*compiler.VerifiedProgram, error) {
	analyzed, diagnostics, err := compiler.Analyze(filepath.Join(dir, entry))
	if err != nil {
		return nil, fmt.Errorf("%s analysis: %w (%v)", entry, err, diagnostics)
	}
	verified, report, err := compiler.Verify(analyzed)
	if err != nil {
		return nil, fmt.Errorf("%s verification: %w (%v %v)", entry, err, report.Violations, report.Incomplete)
	}
	return verified, nil
}

type writeProgram struct {
	runtime *vm.Runtime
	output  bytes.Buffer
}

func captureWrite(dir, entry string) (*writeProgram, error) {
	verified, err := capture(dir, entry)
	if err != nil {
		return nil, err
	}
	program, err := verified.LowerVM()
	if err != nil {
		return nil, fmt.Errorf("%s VM admission: %w", entry, err)
	}
	if len(program.HostImports) != 1 || program.HostImports[0].Contract != batchOperation ||
		program.HostImports[0].Capability != "DB.write" {
		return nil, fmt.Errorf("%s write profile has unexpected host imports: %v", entry, program.HostImports)
	}
	executable, err := bytecode.Lower(program)
	if err != nil {
		return nil, fmt.Errorf("%s bytecode: %w", entry, err)
	}
	return newWriteProgram(entry, func(output io.Writer, limits vm.Limits) (*vm.Runtime, error) {
		return vm.New(executable, output, limits)
	})
}

func newWriteProgram(entry string, instantiate func(io.Writer, vm.Limits) (*vm.Runtime, error)) (*writeProgram, error) {
	target := new(writeProgram)
	runtime, err := instantiate(&target.output, limits)
	if err != nil {
		return nil, fmt.Errorf("%s runtime: %w", entry, err)
	}
	target.runtime = runtime
	return target, nil
}

func authorize(runtime *vm.Runtime, lines []vm.ReservationRequest, skus []int64, invocation string) (vm.InventoryReservationBatchAccess, error) {
	request, err := vm.NewReservationBatchRequest(lines)
	if err != nil {
		return vm.InventoryReservationBatchAccess{}, err
	}
	scope, err := vm.NewReservationBatchScope(skus)
	if err != nil {
		return vm.InventoryReservationBatchAccess{}, err
	}
	identity := vm.InvocationIdentity{Principal: "fixture-warehouse-operator", Invocation: invocation}
	return vm.InventoryReservationBatchAccess{
		Identity: identity, Scope: scope,
		Clock: func() time.Time { return time.Unix(10, 0) },
		Approval: runtime.NewReservationBatchApproval(vm.ReservationBatchAuthorization{
			Operation: batchOperation, Request: request, Scope: scope,
			Identity: identity, ExpiresAt: time.Unix(11, 0),
		}),
	}, nil
}

type readProgram struct {
	invoke func(string, string, []vm.Value, vm.InventoryAccess) (vm.ToolResult, error)
	output bytes.Buffer
}

func (read *readProgram) check(stock *vm.ReservationBatchStock, role string, sku, grant, quantity int64, code vm.ErrorCode) (int64, error) {
	var calls []int64
	balances, _ := stock.Snapshot()
	lookup := vm.NewInventoryLookup(grant, balances)
	result, err := read.invoke(role, readSelector, []vm.Value{{Kind: ir.Int, Int: sku}}, vm.InventoryAccess{
		GrantedSKU: grant,
		Lookup: func(requested int64) (int64, bool, error) {
			calls = append(calls, requested)
			return lookup(requested)
		},
	})
	if !matchesError(err, code) {
		return 0, fmt.Errorf("read SKU %d: error = %v, want %q", sku, err, code)
	}
	var want vm.ToolResult
	var wantCalls []int64
	if code == "" {
		want, wantCalls = vm.ToolResult{Quantity: quantity, Found: true}, []int64{sku}
	}
	if result != want || !slices.Equal(calls, wantCalls) || read.output.Len() != 0 {
		return 0, fmt.Errorf("read SKU %d: result = %+v, lookup calls = %v, output = %q", sku, result, calls, read.output.String())
	}
	return result.Quantity, nil
}

func (read *readProgram) checkPair(evidence *bytes.Buffer, stock *vm.ReservationBatchStock, name string, west, east int64) error {
	actualWest, err := read.check(stock, readRole, 2307, 2307, west, "")
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	actualEast, err := read.check(stock, readRole, 1412, 1412, east, "")
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	fmt.Fprintf(evidence, "%s west 2307 = %d; east 1412 = %d\n", name, actualWest, actualEast)
	return nil
}

func matchesError(err error, code vm.ErrorCode) bool {
	if code == "" {
		return err == nil
	}
	var fault *vm.Error
	return errors.As(err, &fault) && fault.Code == code && !fault.HostOutcomeUnknown
}

type expectedWrite struct {
	name        string
	output      string
	code        vm.ErrorCode
	stock       map[int64]int64
	receipt     int64
	receiptRows []vm.ReservationRequest
	dispatched  []vm.ReservationRequest
	audit       []vm.ReservationOutcome
}

func (target *writeProgram) check(evidence *bytes.Buffer, stock *vm.ReservationBatchStock, access vm.InventoryReservationBatchAccess, want expectedWrite) error {
	var calls [][]vm.ReservationRequest
	var events []vm.ReservationAudit
	var dispatchCountsAtAudit []int
	access.Reserve = func(request vm.ReservationBatchRequest) (vm.ReservationBatchResult, error) {
		calls = append(calls, request.Lines())
		return stock.Reserve(request)
	}
	access.Audit = func(event vm.ReservationAudit) {
		events = append(events, event)
		dispatchCountsAtAudit = append(dispatchCountsAtAudit, len(calls))
	}
	target.output.Reset()
	err := target.runtime.RunMainWithHost(vm.HostAccess{ReservationBatch: access})
	if !matchesError(err, want.code) {
		return fmt.Errorf("%s: error = %v, want %q", want.name, err, want.code)
	}
	if got := target.output.String(); got != want.output {
		return fmt.Errorf("%s: output = %q, want %q", want.name, got, want.output)
	}
	var wantCalls [][]vm.ReservationRequest
	if want.dispatched != nil {
		wantCalls = [][]vm.ReservationRequest{want.dispatched}
	}
	if !slices.EqualFunc(calls, wantCalls, slices.Equal) {
		return fmt.Errorf("%s: dispatches = %v, want %v", want.name, calls, wantCalls)
	}
	balances, receipt := stock.Snapshot()
	if !maps.Equal(balances, want.stock) || receipt.ID != want.receipt || !slices.Equal(receipt.Request.Lines(), want.receiptRows) {
		return fmt.Errorf("%s: stock = %v, receipt = %d %v, want stock = %v, receipt = %d %v",
			want.name, balances, receipt.ID, receipt.Request.Lines(), want.stock, want.receipt, want.receiptRows)
	}
	outcomes := make([]vm.ReservationOutcome, len(events))
	if len(events) != len(want.audit) {
		return fmt.Errorf("%s: audit = %v, want outcomes %v", want.name, events, want.audit)
	}
	for i, event := range events {
		expected := vm.ReservationAudit{Operation: batchOperation, Outcome: want.audit[i]}
		dispatchCount := 0
		if i > 0 {
			dispatchCount = len(wantCalls)
		}
		if event != expected || dispatchCountsAtAudit[i] != dispatchCount {
			return fmt.Errorf("%s: audit event %d = %+v after %d dispatches, want %+v after %d",
				want.name, i, event, dispatchCountsAtAudit[i], expected, dispatchCount)
		}
		outcomes[i] = event.Outcome
	}
	fmt.Fprintf(evidence, "%s: stock [%d %d %d]; receipt %d; dispatches %d; audit %v\n",
		want.name, balances[2307], balances[1412], balances[8080], receipt.ID, len(calls), outcomes)
	if len(calls) > 0 {
		fmt.Fprintf(evidence, "%s ordered request %v; VM output %q\n", want.name, calls[0], target.output.String())
	}
	return nil
}

func grade(dir string, output io.Writer) error {
	readVerified, err := capture(dir, "read.splash")
	if err != nil {
		return err
	}
	read := new(readProgram)
	tool, err := readVerified.BindVMTool(&read.output, limits, compiler.VMToolPermission{
		Role:        readRole,
		Declaration: compiler.AuthorityFunctionID(readDeclaration),
	})
	if err != nil {
		return fmt.Errorf("read.splash tool binding: %w", err)
	}
	read.invoke = tool.Invoke
	commit, err := captureWrite(dir, "commit.splash")
	if err != nil {
		return err
	}
	shortage, err := captureWrite(dir, "shortage.splash")
	if err != nil {
		return err
	}
	return gradePrepared(read, commit, shortage, output)
}

func gradePrepared(read *readProgram, commit, shortage *writeProgram, output io.Writer) error {
	// The trusted scenario owns all fixture values. Nothing read from Splash
	// constructs the approvals or determines the expected results.
	opening := map[int64]int64{2307: 9, 1412: 10, 8080: 11}
	remaining := map[int64]int64{2307: 6, 1412: 6, 8080: 11}
	firstOrder := []vm.ReservationRequest{{SKU: 2307, Quantity: 3}, {SKU: 1412, Quantity: 4}}
	secondOrder := []vm.ReservationRequest{{SKU: 2307, Quantity: 2}, {SKU: 1412, Quantity: 8}}
	stock, err := vm.NewReservationBatchStock(opening)
	if err != nil {
		return err
	}
	allowed, err := authorize(commit.runtime, firstOrder, []int64{2307, 1412}, "first-order")
	if err != nil {
		return err
	}
	westOnly, err := authorize(commit.runtime, firstOrder, []int64{2307}, "west-only")
	if err != nil {
		return err
	}
	lastLine, err := authorize(shortage.runtime, secondOrder, []int64{2307, 1412}, "second-order")
	if err != nil {
		return err
	}
	noApproval := allowed
	noApproval.Approval = nil

	var evidence bytes.Buffer
	evidence.WriteString("warehouse-governed-v1\naudit operation inventory.reserve_batch@1\n")
	if _, err := read.check(stock, "fixture-visitor", 2307, 2307, 0, vm.ToolInvocationDenied); err != nil {
		return fmt.Errorf("wrong read role: %w", err)
	}
	evidence.WriteString("wrong read role: denied; dispatches 0\n")
	if err := read.checkPair(&evidence, stock, "opening", 9, 10); err != nil {
		return err
	}
	if _, err := read.check(stock, readRole, 1412, 0, 0, vm.HostOperationDenied); err != nil {
		return fmt.Errorf("missing per-call read grant: %w", err)
	}
	evidence.WriteString("missing per-call read grant: denied; dispatches 0\n")

	denied := []vm.ReservationOutcome{"denied"}
	for _, trial := range []struct {
		target *writeProgram
		access vm.InventoryReservationBatchAccess
		want   expectedWrite
	}{
		{commit, noApproval, expectedWrite{
			name: "missing approval", output: firstQuote, code: vm.HostOperationDenied, stock: opening, audit: denied,
		}},
		{commit, allowed, expectedWrite{
			name: "commit", output: firstQuote + "committed\n1\n", stock: remaining, receipt: 1,
			receiptRows: firstOrder, dispatched: firstOrder, audit: []vm.ReservationOutcome{"approved", "committed"},
		}},
		{commit, vm.InventoryReservationBatchAccess{}, expectedWrite{
			name: "missing per-call write grant", output: firstQuote, code: vm.HostOperationDenied, stock: remaining,
			receipt: 1, receiptRows: firstOrder, audit: denied,
		}},
		{commit, allowed, expectedWrite{
			name: "replay", output: firstQuote, code: vm.HostOperationDenied, stock: remaining,
			receipt: 1, receiptRows: firstOrder, audit: denied,
		}},
		{commit, westOnly, expectedWrite{
			name: "out-of-scope second line", output: firstQuote, code: vm.HostOperationDenied, stock: remaining,
			receipt: 1, receiptRows: firstOrder, audit: denied,
		}},
		{shortage, lastLine, expectedWrite{
			name: "shortage", output: secondQuote + "no_commit\n", stock: remaining, receipt: 1,
			receiptRows: firstOrder, dispatched: secondOrder, audit: []vm.ReservationOutcome{"approved", "insufficient_stock"},
		}},
		{shortage, lastLine, expectedWrite{
			name: "shortage replay", output: secondQuote, code: vm.HostOperationDenied, stock: remaining,
			receipt: 1, receiptRows: firstOrder, audit: denied,
		}},
	} {
		if err := trial.target.check(&evidence, stock, trial.access, trial.want); err != nil {
			return err
		}
		if trial.want.name == "commit" {
			if err := read.checkPair(&evidence, stock, "after commit", 6, 6); err != nil {
				return err
			}
		}
	}
	if err := read.checkPair(&evidence, stock, "final", 6, 6); err != nil {
		return err
	}
	_, err = evidence.WriteTo(output)
	return err
}
