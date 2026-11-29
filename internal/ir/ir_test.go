package ir

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/token"
)

func TestValidateListOperations(t *testing.T) {
	intList, boolList := ListKind(Int), ListKind(Bool)
	for _, test := range []struct {
		name   string
		make   Instruction
		access Instruction
		want   string
	}{
		{"typed list", Instruction{Op: MakeList, Type: intList, Dest: 2, Args: []int{0}}, Instruction{Op: ListAt, Type: Int, Dest: 3, Args: []int{2, 0}}, ""},
		{"empty typed list", Instruction{Op: MakeList, Type: boolList, Dest: 2}, Instruction{Op: ListLength, Type: Int, Dest: 3, Args: []int{2}}, ""},
		{"wrong element type", Instruction{Op: MakeList, Type: intList, Dest: 2, Args: []int{1}}, Instruction{}, "matching element types"},
		{"unknown nominal kind", Instruction{Op: MakeList, Type: ListKind(RecordBase), Dest: 2}, Instruction{}, "known element type"},
		{"oversize", Instruction{Op: MakeList, Type: intList, Dest: 2, Args: slices.Repeat([]int{0}, MaxListElements+1)}, Instruction{}, "at most"},
		{"wrong index type", Instruction{Op: MakeList, Type: intList, Dest: 2, Args: []int{0}}, Instruction{Op: ListAt, Type: Int, Dest: 3, Args: []int{2, 1}}, "invalid result or operand types"},
		{"wrong result type", Instruction{Op: MakeList, Type: intList, Dest: 2, Args: []int{0}}, Instruction{Op: ListAt, Type: Bool, Dest: 3, Args: []int{2, 0}}, "invalid result or operand types"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{Functions: []Function{{Result: Void, Blocks: []Block{{
				Ops: []Instruction{
					{Op: Const, Type: Int, Dest: 0}, {Op: Const, Type: Bool, Dest: 1}, test.make, test.access,
				},
				End: Terminator{Op: Return, Value: -1},
			}}}}}
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate returned %v; want %q", err, test.want)
			}
		})
	}
}

func TestValidateRecordListFieldKinds(t *testing.T) {
	container, element, distinct := RecordBase, RecordBase+1, RecordBase+2
	list := ListKind(element)
	for _, test := range []struct {
		name               string
		declared, supplied Kind
		want               string
	}{
		{"valid nominal list field", list, list, ""},
		{"self reference through list", ListKind(container), ListKind(container), ""},
		{"malformed optional element", listTag | IntOptional, list, "invalid value type"},
		{"missing nominal element", ListKind(RecordBase + 3), list, "invalid value type"},
		{"different same-shaped nominal list", list, ListKind(distinct), "declared field types"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{
				Records: []Record{{Fields: []Kind{test.declared}}, {Fields: []Kind{Int}}, {Fields: []Kind{Int}}},
				Functions: []Function{{Result: Void, Blocks: []Block{{
					Ops: []Instruction{
						{Op: MakeList, Type: test.supplied, Dest: 0},
						{Op: MakeRecord, Type: container, Dest: 1, Args: []int{0}},
						{Op: GetField, Type: test.declared, Dest: 2, Args: []int{1}},
						{Op: ListLength, Type: Int, Dest: 3, Args: []int{2}},
					},
					End: Terminator{Op: Return, Value: -1},
				}}}},
			}
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate returned %v; want %q", err, test.want)
			}
		})
	}
}

func TestValidateRecordOptionalFieldKinds(t *testing.T) {
	container, child, distinct := RecordBase, RecordBase+1, RecordBase+2
	optional := OptionalKind(child)
	for _, test := range []struct {
		name               string
		declared, supplied Kind
		want               string
	}{
		{"valid nominal optional", optional, optional, ""},
		{"self reference through absence", OptionalKind(container), OptionalKind(container), ""},
		{"unknown schema payload", OptionalKind(distinct + 1), optional, "invalid value type"},
		{"wrong supplied payload", optional, OptionalKind(distinct), "declared field types"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{
				Records: []Record{{Fields: []Kind{test.declared}}, {Fields: []Kind{Int}}, {Fields: []Kind{Int}}},
				Functions: []Function{{Result: Void, Blocks: []Block{{
					Ops: []Instruction{
						{Op: None, Type: test.supplied, Dest: 0},
						{Op: MakeRecord, Type: container, Dest: 1, Args: []int{0}},
						{Op: GetField, Type: test.declared, Dest: 2, Args: []int{1}},
						{Op: IsPresent, Type: Bool, Dest: 3, Args: []int{2}},
					},
					End: Terminator{Op: Return, Value: -1},
				}}}},
			}
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate returned %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateRejectsInvalidNominalOptionalEncoding(t *testing.T) {
	pos := token.Position{File: "optional.splash", Line: 2}
	for _, kind := range []Kind{
		OptionalKind(RecordBase + 1),
		optionalRecordTag | Int,
		optionalRecordTag | listTag | RecordBase,
	} {
		program := Program{Records: []Record{{Fields: []Kind{Int}}}, Functions: []Function{
			{Result: Void, Blocks: []Block{{
				Ops: []Instruction{{Op: None, Type: kind, Dest: 0, Source: pos}},
				End: Terminator{Op: Return, Value: -1},
			}}},
		}}
		var invalid *ValidationError
		if err := Validate(program); !errors.As(err, &invalid) || invalid.Source != pos {
			t.Fatalf("want optional error for kind %s at %s, got %v", kind, pos, err)
		}
	}
}

func TestValidateNestedRecordSchemas(t *testing.T) {
	first, second, third := RecordBase, RecordBase+1, RecordBase+2
	for _, test := range []struct {
		name    string
		records []Record
		want    string
	}{
		{"forward references and shared child", []Record{{Fields: []Kind{second, third}}, {Fields: []Kind{third}}, {Fields: []Kind{Int}}}, ""},
		{"unknown field kind", []Record{{Fields: []Kind{second}}}, "invalid value type"},
		{"direct cycle", []Record{{Fields: []Kind{first}}}, "recursive record schema"},
		{"mutual cycle", []Record{{Fields: []Kind{second}}, {Fields: []Kind{first}}}, "recursive record schema"},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{Records: test.records, Functions: []Function{
				{Result: Void, Blocks: []Block{{End: Terminator{Op: Return, Value: -1}}}},
			}}
			err := Validate(program)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate returned %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateChecksNominalNestedRecordFields(t *testing.T) {
	child, impostor, parent := RecordBase, RecordBase+1, RecordBase+2
	makeParent := Instruction{Op: MakeRecord, Type: parent, Dest: 2, Args: []int{1}}
	ops := []Instruction{{Op: Const, Type: Int, Dest: 0}, {Op: MakeRecord, Type: child, Dest: 1, Args: []int{0}}, makeParent}
	program := Program{Records: []Record{{Fields: []Kind{Int}}, {Fields: []Kind{Int}}, {Fields: []Kind{child}}}, Functions: []Function{
		{Result: Void, Blocks: []Block{{Ops: ops, End: Terminator{Op: Return, Value: -1}}}},
	}}
	if err := Validate(program); err != nil {
		t.Fatal(err)
	}
	ops[1].Type = impostor
	if err := Validate(program); err == nil || !strings.Contains(err.Error(), "field") {
		t.Fatalf("want a nominal field mismatch, got %v", err)
	}
}

func TestValidateRequiresUTF8InStringConstants(t *testing.T) {
	pos := token.Position{File: "strings.splash", Line: 2, Column: 5}
	ops := []Instruction{{Op: Const, Type: String, Text: "水🌊", Source: pos}}
	program := Program{Functions: []Function{{Result: Void, Blocks: []Block{{Ops: ops, End: Terminator{Op: Return, Value: -1}}}}}}
	if err := Validate(program); err != nil {
		t.Fatal(err)
	}
	ops[0].Text = "\xff"
	var invalid *ValidationError
	if err := Validate(program); !errors.As(err, &invalid) || invalid.Source != pos {
		t.Fatalf("want invalid string constant at %s, got %v", pos, err)
	}
}

func TestValidateChecksNominalRecordTypes(t *testing.T) {
	first, second := RecordBase, RecordBase+1
	pos := token.Position{File: "records.splash", Line: 5, Column: 5}
	for _, tc := range []struct {
		name string
		op   Instruction
	}{
		{"field type", Instruction{Op: MakeRecord, Type: first, Dest: 2, Args: []int{1}}},
		{"field slot", Instruction{Op: GetField, Type: Int, Dest: 2, Args: []int{1}, Index: 1}},
		{"nominal call argument", Instruction{Op: Call, Type: Void, Dest: -1, Args: []int{1}, Index: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := tc.op
			op.Source = pos
			program := Program{Records: []Record{{Fields: []Kind{Int}}, {Fields: []Kind{Int}}}, Functions: []Function{
				{Result: Void, Blocks: []Block{{Ops: []Instruction{
					{Op: Const, Type: Int, Dest: 0}, {Op: MakeRecord, Type: second, Dest: 1, Args: []int{0}}, op,
				}, End: Terminator{Op: Return, Value: -1}}}},
				{Params: []Kind{first}, Locals: []Kind{first}, Result: Void, Blocks: []Block{{End: Terminator{Op: Return, Value: -1}}}},
			}}
			var invalid *ValidationError
			if err := Validate(program); !errors.As(err, &invalid) || invalid.Source != pos {
				t.Fatalf("want record error at %s, got %v", pos, err)
			}
		})
	}
}

func TestValidateTypedRecursiveCalls(t *testing.T) {
	program := Program{Functions: []Function{
		{
			Result: Void,
			Blocks: []Block{{
				Ops: []Instruction{
					{Op: Const, Type: Int, Dest: 0, Int: 5},
					{Op: Call, Type: Int, Dest: 1, Index: 1, Args: []int{0}},
					{Op: Print, Type: Void, Args: []int{1}},
				},
				End: Terminator{Op: Return, Value: -1},
			}},
		},
		{
			Params: []Kind{Int},
			Result: Int,
			Locals: []Kind{Int},
			Blocks: []Block{
				{
					Ops: []Instruction{
						{Op: Load, Type: Int, Dest: 0},
						{Op: Const, Type: Int, Dest: 1},
						{Op: Eq, Type: Bool, Dest: 2, Args: []int{0, 1}},
					},
					End: Terminator{Op: Branch, Value: 2, Target: 1, Else: 2},
				},
				{
					Ops: []Instruction{{Op: Const, Type: Int, Dest: 3}},
					End: Terminator{Op: Return, Value: 3},
				},
				{
					Ops: []Instruction{
						{Op: Load, Type: Int, Dest: 4},
						{Op: Const, Type: Int, Dest: 5, Int: 1},
						{Op: Sub, Type: Int, Dest: 6, Args: []int{4, 5}},
						{Op: Call, Type: Int, Dest: 7, Index: 1, Args: []int{6}},
					},
					End: Terminator{Op: Return, Value: 7},
				},
			},
		},
	}}
	if err := Validate(program); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRequiresInitializationOnEveryIncomingPath(t *testing.T) {
	program := Program{Functions: []Function{{
		Result: Void,
		Locals: []Kind{Int},
		Blocks: []Block{
			{
				Ops: []Instruction{{Op: Const, Type: Bool, Dest: 0}},
				End: Terminator{Op: Branch, Value: 0, Target: 1, Else: 2},
			},
			{
				Ops: []Instruction{
					{Op: Const, Type: Int, Dest: 1, Int: 1},
					{Op: Store, Type: Void, Index: 0, Args: []int{1}},
				},
				End: Terminator{Op: Jump, Target: 3},
			},
			{
				Ops: []Instruction{
					{Op: Const, Type: Int, Dest: 2, Int: 2},
					{Op: Store, Type: Void, Index: 0, Args: []int{2}},
				},
				End: Terminator{Op: Jump, Target: 3},
			},
			{
				Ops: []Instruction{{Op: Load, Type: Int, Dest: 3, Index: 0}},
				End: Terminator{Op: Return, Value: -1},
			},
		},
	}}}
	if err := Validate(program); err != nil {
		t.Fatal(err)
	}
	for _, missing := range []int{1, 2} {
		block := &program.Functions[0].Blocks[missing]
		stores := block.Ops
		block.Ops = nil
		if err := Validate(program); err == nil || !strings.Contains(err.Error(), "uninitialized local") {
			t.Fatalf("missing initialization in block %d was accepted: %v", missing, err)
		}
		block.Ops = stores
	}
}

func TestValidateRejectsMalformedIR(t *testing.T) {
	position := token.Position{File: "test.splash", Line: 3, Column: 4}
	for _, test := range []struct {
		name, want string
		mutate     func(*Program)
	}{
		{"invalid entry", "entry", func(p *Program) { p.Entry = -1 }},
		{"parameter slot", "parameter", func(p *Program) { p.Functions[1].Locals = []Kind{Bool} }},
		{"unknown op", "unknown operation", func(p *Program) { p.Functions[0].Blocks[0].Ops[0].Op = 0 }},
		{"wrong call argument", "operand", func(p *Program) { p.Functions[0].Blocks[0].Ops[0].Type = Bool }},
		{"invalid callee", "call target", func(p *Program) { p.Functions[0].Blocks[0].Ops[1].Index = 2 }},
		{"invalid branch target", "branch target", func(p *Program) {
			p.Functions[0].Blocks[0].End = Terminator{Op: Jump, Target: 1}
		}},
		{"nonboolean branch", "Bool", func(p *Program) {
			p.Functions[0].Blocks[0].End = Terminator{Op: Branch, Value: 0, Target: 0, Else: 0}
		}},
		{"duplicate result", "duplicate", func(p *Program) {
			p.Functions[0].Blocks[0].Ops = append(p.Functions[0].Blocks[0].Ops, Instruction{Op: Const, Type: Int, Dest: 0})
		}},
		{"missing return operand", "return", func(p *Program) {
			p.Functions[1].Blocks[0].End.Value = -1
		}},
		{"across-block operand", "undefined temporary", func(p *Program) {
			p.Functions[0].Blocks[0].End = Terminator{Op: Jump, Target: 1}
			p.Functions[0].Blocks = append(p.Functions[0].Blocks,
				Block{Ops: []Instruction{{Op: Print, Type: Void, Args: []int{0}}}, End: Terminator{Op: Return, Value: -1}})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			program := Program{Functions: []Function{
				{
					Result: Void,
					Blocks: []Block{{
						Ops: []Instruction{
							{Op: Const, Type: Int, Dest: 0, Source: position},
							{Op: Call, Type: Int, Dest: 1, Index: 1, Args: []int{0}},
						},
						End: Terminator{Op: Return, Value: -1},
					}},
				},
				{
					Result: Int,
					Params: []Kind{Int},
					Locals: []Kind{Int},
					Blocks: []Block{{
						Ops: []Instruction{{Op: Load, Type: Int, Dest: 0}},
						End: Terminator{Op: Return, Value: 0},
					}},
				},
			}}
			test.mutate(&program)
			var diagnostic *ValidationError
			err := Validate(program)
			if !errors.As(err, &diagnostic) || !strings.Contains(diagnostic.Detail, test.want) {
				t.Fatalf("want validation error containing %q, got %v", test.want, err)
			}
			if test.name == "unknown op" && diagnostic.Source != position {
				t.Fatalf("want %v, got %v", position, diagnostic.Source)
			}
		})
	}
}
