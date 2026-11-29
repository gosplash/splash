package vm

import (
	"fmt"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
)

func TestImmutableListsRequireExactRuntimeAndType(t *testing.T) {
	program := intListProgram(2)
	intList, boolList := ir.ListKind(ir.Int), ir.ListKind(ir.Bool)
	program.Functions = append(program.Functions, bytecode.Function{
		Result: boolList, Code: []bytecode.Instruction{{Op: bytecode.MakeList, Kind: boolList}, {Op: bytecode.Return}},
	})
	limits := Limits{Instructions: 20, Frames: 1}
	runtime, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	program.Functions[0].Code[0].Int = 9
	items, err := runtime.Invoke(0, nil)
	if err != nil {
		t.Fatal(err)
	}
	chosen, err := runtime.Invoke(1, []Value{items, {Kind: ir.Int, Int: 0}})
	if err != nil || chosen != (Value{Kind: ir.Int, Int: 1}) {
		t.Fatalf("index returned %v, %v; want 1", chosen, err)
	}
	chosen.Int = 99
	chosen, err = runtime.Invoke(1, []Value{items, {Kind: ir.Int, Int: 0}})
	if err != nil || chosen.Int != 1 {
		t.Fatalf("projected value changed the list: %v, %v", chosen, err)
	}
	length, err := runtime.Invoke(2, []Value{items})
	if err != nil || length != (Value{Kind: ir.Int, Int: 2}) {
		t.Fatalf("length returned %v, %v; want 2", length, err)
	}
	empty, err := runtime.Invoke(3, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = foreign.Invoke(2, []Value{items})
	requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
	_, err = runtime.Invoke(2, []Value{{Kind: intList}})
	requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
	empty.Kind = intList
	_, err = runtime.Invoke(2, []Value{empty})
	requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
	retagged := items
	retagged.Kind = ir.Int
	_, err = runtime.Invoke(1, []Value{items, retagged})
	requireError(t, err, InvalidInvocation, 0, 0, token.Position{})
}

func TestRecordListFieldsShareImmutableHandles(t *testing.T) {
	list, record := ir.ListKind(ir.Int), ir.RecordBase
	program := bytecode.Program{
		Entry:   -1,
		Records: []ir.Record{{Fields: []ir.Kind{list, list}}},
		Functions: []bytecode.Function{
			{Result: list, Code: []bytecode.Instruction{
				{Op: bytecode.Const, Kind: ir.Int, Int: 7}, {Op: bytecode.Const, Kind: ir.Int, Int: 9},
				{Op: bytecode.MakeList, Kind: list, Index: 2}, {Op: bytecode.Return},
			}},
			{Params: []ir.Kind{list}, Locals: []ir.Kind{list}, Result: record, Code: []bytecode.Instruction{
				{Op: bytecode.Load}, {Op: bytecode.Load}, {Op: bytecode.MakeRecord, Kind: record}, {Op: bytecode.Return},
			}},
			{Params: []ir.Kind{record}, Locals: []ir.Kind{record}, Result: list, Code: []bytecode.Instruction{
				{Op: bytecode.Load}, {Op: bytecode.GetField, Kind: record, Index: 0}, {Op: bytecode.Return},
			}},
			{Params: []ir.Kind{record}, Locals: []ir.Kind{record}, Result: list, Code: []bytecode.Instruction{
				{Op: bytecode.Load}, {Op: bytecode.GetField, Kind: record, Index: 1}, {Op: bytecode.Return},
			}},
		},
	}
	slots := uint64(3)
	limits := Limits{Instructions: 10, Frames: 1, AggregateSlots: &slots}
	runtime, err := New(program, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	items, err := runtime.Invoke(0, nil)
	if err != nil {
		t.Fatal(err)
	}
	container, err := runtime.Invoke(1, []Value{items})
	if err != nil {
		t.Fatalf("record construction should spend only its three slots: %v", err)
	}
	for _, getter := range []int{2, 3} {
		if projected, err := runtime.Invoke(getter, []Value{container}); err != nil || projected != items {
			t.Fatalf("field projection returned %v, %v; want the original immutable list handle", projected, err)
		}
	}
}

func BenchmarkImmutableListValues(b *testing.B) {
	for _, size := range []int{1, 32, 512, ir.MaxListElements} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			runtime, err := New(intListProgram(size), nil, Limits{Instructions: uint64(size + 6), Frames: 1})
			if err != nil {
				b.Fatal(err)
			}
			items, err := runtime.Invoke(0, nil)
			if err != nil {
				b.Fatal(err)
			}
			b.Run("construct", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := runtime.Invoke(0, nil); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("index", func(b *testing.B) {
				args := []Value{items, {Kind: ir.Int, Int: int64(size - 1)}}
				b.ReportAllocs()
				for b.Loop() {
					got, err := runtime.Invoke(1, args)
					if err != nil || got.Int != int64(size) {
						b.Fatalf("index returned %v, %v", got, err)
					}
				}
			})
		})
	}
}

func intListProgram(size int) bytecode.Program {
	list := ir.ListKind(ir.Int)
	construct := make([]bytecode.Instruction, 0, size+2)
	for index := range size {
		construct = append(construct, bytecode.Instruction{Op: bytecode.Const, Kind: ir.Int, Int: int64(index + 1)})
	}
	construct = append(construct, bytecode.Instruction{Op: bytecode.MakeList, Kind: list, Index: size}, bytecode.Instruction{Op: bytecode.Return})
	return bytecode.Program{Entry: -1, Functions: []bytecode.Function{
		{Result: list, Code: construct},
		{Params: []ir.Kind{list, ir.Int}, Locals: []ir.Kind{list, ir.Int}, Result: ir.Int, Code: []bytecode.Instruction{
			{Op: bytecode.Load}, {Op: bytecode.Load, Index: 1}, {Op: bytecode.ListAt, Kind: list}, {Op: bytecode.Return},
		}},
		{Params: []ir.Kind{list}, Locals: []ir.Kind{list}, Result: ir.Int, Code: []bytecode.Instruction{
			{Op: bytecode.Load}, {Op: bytecode.ListLength, Kind: list}, {Op: bytecode.Return},
		}},
	}}
}
