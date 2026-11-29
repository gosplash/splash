package vm

import (
	"math"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
)

func TestAggregateSlotBudgetIsCumulativeAcrossFrames(t *testing.T) {
	recordKind, listKind := ir.RecordBase, ir.ListKind(ir.Int)
	recordSite := token.Position{File: "invoice.splash", Line: 2, Column: 10}
	callSite := token.Position{File: "invoice.splash", Line: 3, Column: 10}
	listSite := token.Position{File: "items.splash", Line: 2, Column: 7}
	program := bytecode.Program{
		Entry:   -1,
		Records: []ir.Record{{Fields: []ir.Kind{ir.Int}}},
		Functions: []bytecode.Function{
			{Result: ir.Int, Locals: []ir.Kind{recordKind, listKind}, Code: []bytecode.Instruction{
				{Op: bytecode.Const, Kind: ir.Int, Int: 7},
				{Op: bytecode.MakeRecord, Kind: recordKind, Source: recordSite},
				{Op: bytecode.Store, Index: 0}, {Op: bytecode.Call, Index: 1, Source: callSite}, {Op: bytecode.Store, Index: 1},
				{Op: bytecode.Load, Index: 0}, {Op: bytecode.GetField, Kind: recordKind},
				{Op: bytecode.Load, Index: 1}, {Op: bytecode.ListLength, Kind: listKind}, {Op: bytecode.Add},
				{Op: bytecode.Load, Index: 1}, {Op: bytecode.Const, Kind: ir.Int},
				{Op: bytecode.ListAt, Kind: listKind}, {Op: bytecode.Add}, {Op: bytecode.Return},
			}},
			{Result: listKind, Code: []bytecode.Instruction{
				{Op: bytecode.Const, Kind: ir.Int, Int: 11}, {Op: bytecode.Const, Kind: ir.Int, Int: 22},
				{Op: bytecode.MakeList, Kind: listKind, Index: 2, Source: listSite}, {Op: bytecode.Return},
			}},
		},
	}
	for _, test := range []struct {
		name         string
		slots        uint64
		instructions uint64
		frames       int
		wantError    ErrorCode
		dispatched   uint64
		depth        int
		position     token.Position
	}{
		{name: "exact budget including reused list", slots: 5, instructions: 30, frames: 2},
		{name: "maximum budget", slots: math.MaxUint64, instructions: 30, frames: 2},
		{"callee shares remaining budget", 4, 30, 2, AggregateSlotLimit, 7, 2, listSite},
		{"record includes object and field", 1, 30, 2, AggregateSlotLimit, 2, 1, recordSite},
		{"instruction limit precedes allocation", 4, 6, 2, InstructionLimit, 6, 2, listSite},
		{"frame limit precedes allocation", 4, 30, 1, FrameLimit, 4, 1, callSite},
	} {
		t.Run(test.name, func(t *testing.T) {
			runtime, err := New(program, nil, Limits{Instructions: test.instructions, Frames: test.frames, AggregateSlots: &test.slots})
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				result, err := runtime.Invoke(0, nil)
				if test.wantError != "" {
					requireError(t, err, test.wantError, test.dispatched, test.depth, test.position)
				} else if err != nil || result != (Value{Kind: ir.Int, Int: 20}) {
					t.Fatalf("invocation returned %v, %v; want Int 20", result, err)
				}
			}
		})
	}
}

func TestEmptyAggregateChargesOneSlotAndRuntimeSnapshotsBudget(t *testing.T) {
	recordKind, listKind := ir.RecordBase, ir.ListKind(ir.Bool)
	recordSite := token.Position{File: "invoice.splash", Line: 3, Column: 10}
	listSite := token.Position{File: "items.splash", Line: 3, Column: 10}
	program := bytecode.Program{
		Entry:   -1,
		Records: []ir.Record{{}},
		Functions: []bytecode.Function{
			{Result: recordKind, Code: []bytecode.Instruction{{Op: bytecode.MakeRecord, Kind: recordKind, Source: recordSite}, {Op: bytecode.Return}}},
			{Result: listKind, Code: []bytecode.Instruction{{Op: bytecode.MakeList, Kind: listKind, Source: listSite}, {Op: bytecode.Return}}},
		},
	}
	defaultRuntime, err := New(program, nil, Limits{Instructions: 2, Frames: 1})
	if err != nil {
		t.Fatal(err)
	}
	if defaultRuntime.maxAggregateSlots != 1_000_000 {
		t.Fatalf("default aggregate budget is %d slots, want 1000000", defaultRuntime.maxAggregateSlots)
	}

	slots := uint64(1)
	limits := Limits{Instructions: 2, Frames: 1, AggregateSlots: &slots}
	allowed, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	slots = 0
	denied, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	for functionID, source := range []token.Position{recordSite, listSite} {
		if result, err := allowed.Invoke(functionID, nil); err != nil || result.Kind != program.Functions[functionID].Result {
			t.Fatalf("one slot should allow an empty aggregate: got %v, %v", result, err)
		}
		_, err := denied.Invoke(functionID, nil)
		requireError(t, err, AggregateSlotLimit, 1, 1, source)
	}
	slots = 1_000_000
	_, err = denied.Invoke(0, nil)
	requireError(t, err, AggregateSlotLimit, 1, 1, recordSite)
}

func TestAggregateSlotBudgetRetainsChargesForSharedNestedRecords(t *testing.T) {
	leafKind, pairKind := ir.RecordBase, ir.RecordBase+1
	pairSite := token.Position{File: "pairs.splash", Line: 5, Column: 12}
	program := bytecode.Program{
		Entry: -1,
		Records: []ir.Record{
			{Fields: []ir.Kind{ir.Int}},
			{Fields: []ir.Kind{leafKind, leafKind}},
		},
		Functions: []bytecode.Function{
			{Result: pairKind, Locals: []ir.Kind{leafKind}, Code: []bytecode.Instruction{
				{Op: bytecode.Call, Index: 1}, {Op: bytecode.Store, Index: 0},
				{Op: bytecode.Load, Index: 0}, {Op: bytecode.Load, Index: 0},
				{Op: bytecode.MakeRecord, Kind: pairKind, Source: pairSite}, {Op: bytecode.Return},
			}},
			{Result: leafKind, Code: []bytecode.Instruction{
				{Op: bytecode.Const, Kind: ir.Int, Int: 42},
				{Op: bytecode.MakeRecord, Kind: leafKind}, {Op: bytecode.Return},
			}},
		},
	}

	// The returned leaf costs two slots. The pair stores two handles and costs three more.
	budget := uint64(5)
	limits := Limits{Instructions: 10, Frames: 2, AggregateSlots: &budget}
	allowed, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := allowed.Invoke(0, nil); err != nil || result.Kind != pairKind {
		t.Fatalf("five slots should allow the shared pair: got %v, %v", result, err)
	}

	budget = 4
	denied, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	_, err = denied.Invoke(0, nil)
	requireError(t, err, AggregateSlotLimit, 8, 1, pairSite)
}
