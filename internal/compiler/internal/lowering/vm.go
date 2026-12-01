// Package lowering translates admitted, typed Splash source into semantic IR.
package lowering

import (
	"fmt"
	"math"
	"slices"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/effects"
	"gosplash.dev/splash/internal/hostops"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/token"
	"gosplash.dev/splash/internal/typechecker"
	"gosplash.dev/splash/internal/types"
)

const vmSubset = "SPLASH_VM_UNSUPPORTED_SOURCE"

type AdmissionError struct {
	Source token.Position
	Detail string
}

func (e *AdmissionError) Error() string {
	if e.Source.File == "" {
		return fmt.Sprintf("%s: %s", vmSubset, e.Detail)
	}
	return fmt.Sprintf("%s: %s: %s", e.Source, vmSubset, e.Detail)
}

func unsupported(source token.Position, detail string) *AdmissionError {
	return &AdmissionError{Source: source, Detail: detail}
}

// VMToolBinding identifies the one verified declaration exposed by a tool artifact.
type VMToolBinding struct {
	Function    *ast.FunctionDecl
	Declaration ir.ToolDeclaration
	ABI         ir.ToolABI
}

// VMSourceApprovalCapture provides the verified capture and declaration paths
// for ordinary VM lowering.
type VMSourceApprovalCapture struct {
	Identity   func() string
	SourcePath func(string) string
}

// LowerVM consumes the captured typed modules and their resolved bindings.
func LowerVM(modules []*typechecker.TypedFile, summaries []*effects.Summary, tool *VMToolBinding, approvalCapture *VMSourceApprovalCapture) (ir.Program, error) {
	readEffect, _ := effects.Lookup(string(hostops.InventoryLookup().Capability))
	writeEffect, _ := effects.Lookup(string(hostops.InventoryReserveBatch().Capability))
	toolEffect, toolEffectName := readEffect, "inventory read"
	supportedHostEffects := readEffect | writeEffect
	if tool != nil {
		if tool.ABI == ir.InventoryBatchOrderTool {
			toolEffect, toolEffectName = writeEffect, "inventory batch write"
		}
		supportedHostEffects = toolEffect
	}
	hostEffects := make(map[*ast.FunctionDecl]effects.EffectSet)
	for _, summary := range summaries {
		// The synthetic Go adapter gap does not describe VM source work.
		covered := summary.Gap == nil || approvalCapture != nil && summary.Gap.ApprovalBoundary
		if covered && supportedHostEffects.Has(summary.Inferred) {
			hostEffects[summary.Function] = summary.Inferred
		}
	}
	if len(modules) == 0 {
		return ir.Program{}, unsupported(token.Position{}, "VM requires a checked entry module")
	}
	entry := modules[len(modules)-1]
	program := ir.Program{Entry: -1}
	kinds := &valueKinds{records: make(map[*ast.TypeDecl]ir.Kind)}
	targets := make(map[*ast.FunctionDecl]int)
	type ownedFunction struct {
		module   *typechecker.TypedFile
		decl     *ast.FunctionDecl
		approved bool
	}
	type ownedRecord struct {
		module *typechecker.TypedFile
		decl   *ast.TypeDecl
	}
	type ownedEnum struct {
		module *typechecker.TypedFile
		decl   *ast.EnumDecl
	}
	var declarations []ownedFunction
	var recordDeclarations []ownedRecord
	var enumDeclarations []ownedEnum

	for _, module := range modules {
		if module == nil || module.File == nil || module.File.Module == nil {
			return ir.Program{}, unsupported(token.Position{}, "VM requires checked module declarations")
		}
		file := module.File
		toolContainment := tool != nil && len(file.Module.Annotations) == 1 && file.Module.Annotations[0].Kind == ast.AnnotContainment
		if len(file.Module.Annotations) != 0 && !toolContainment {
			return ir.Program{}, unsupported(file.Module.Pos(), "VM does not support module annotations")
		}
		for _, use := range file.Uses {
			if use.Path == "std/ai" {
				return ir.Program{}, unsupported(use.Pos(), "VM does not support host adapter imports")
			}
		}
		for _, decl := range file.Declarations {
			switch d := decl.(type) {
			case *ast.TypeDecl:
				kinds.records[d] = ir.RecordBase + ir.Kind(len(recordDeclarations))
				recordDeclarations = append(recordDeclarations, ownedRecord{module: module, decl: d})
			case *ast.EnumDecl:
				kind := ir.EnumKind(len(enumDeclarations))
				if kind == 0 || len(d.Variants) == 0 || uint64(len(d.Variants)) > math.MaxUint32 || len(d.Annotations) != 0 {
					return ir.Program{}, unsupported(d.Pos(), "VM requires an unannotated enum with variants")
				}
				if kinds.enums == nil {
					kinds.enums = make(map[*ast.EnumDecl]ir.Kind)
				}
				kinds.enums[d] = kind
				enumDeclarations = append(enumDeclarations, ownedEnum{module: module, decl: d})
			case *ast.FunctionDecl:
				// A checked inventory operation requires both a static declaration
				// and a separately supplied runtime grant for dispatch.
				annotations := d.Annotations
				declared := effects.Parse(d.Effects)
				if tool != nil {
					if index := slices.IndexFunc(annotations, func(ann ast.Annotation) bool { return ann.Kind == ast.AnnotTool }); index >= 0 {
						annotations = slices.Delete(slices.Clone(annotations), index, index+1)
					}
				}
				approvalIndex := slices.IndexFunc(annotations, func(ann ast.Annotation) bool { return ann.Kind == ast.AnnotApprove })
				if approvalIndex >= 0 {
					if tool != nil || approvalCapture == nil {
						return ir.Program{}, unsupported(d.Pos(), "source approval requires an ordinary VM artifact")
					}
					annotations = slices.Delete(slices.Clone(annotations), approvalIndex, approvalIndex+1)
				}
				if tool != nil && tool.Function == d && (len(annotations) != len(d.Annotations)-1 || declared != toolEffect || hostEffects[d] != toolEffect) {
					return ir.Program{}, unsupported(d.Pos(), "VM tool requires a complete checked "+toolEffectName)
				}
				staticSandbox := len(annotations) == 1 && annotations[0].Kind == ast.AnnotSandbox && len(annotations[0].Args) != 0
				supportedEffects := len(d.Effects) == 0 || declared != effects.None && hostEffects[d] == declared
				if len(d.TypeParams) != 0 || !supportedEffects || (len(annotations) != 0 && !staticSandbox) || d.IsAsync || d.Body == nil {
					return ir.Program{}, unsupported(d.Pos(), "VM supports ordinary, non-generic functions with bodies")
				}
				targets[d] = len(declarations)
				declarations = append(declarations, ownedFunction{module: module, decl: d, approved: approvalIndex >= 0})
			default:
				return ir.Program{}, unsupported(decl.Pos(), "declaration is outside the VM subset")
			}
		}
	}

	// All nominal kinds are available before lowering fields, including later
	// declarations in the same module and qualified imports.
	for _, owned := range recordDeclarations {
		record, err := recordFor(owned.module, owned.decl, kinds)
		if err != nil {
			return ir.Program{}, err
		}
		program.Records = append(program.Records, record)
	}

	for _, owned := range enumDeclarations {
		enum, err := enumFor(owned.module, owned.decl, kinds)
		if err != nil {
			return ir.Program{}, err
		}
		kinds.enumSchemas = append(kinds.enumSchemas, enum)
	}

	for id, owned := range declarations {
		fn := owned.decl
		signature, err := signatureFor(owned.module, fn, kinds)
		if err != nil {
			return ir.Program{}, err
		}
		if tool != nil && tool.Function == fn {
			checked, ok := owned.module.Types[fn].(*types.FunctionType)
			if !ok || !slices.EqualFunc(checked.Params, signature.Params, func(param types.Type, kind ir.Kind) bool {
				return kinds.value(param) == kind
			}) || kinds.value(checked.Return) != signature.Result || !tool.ABI.Matches(signature.Params, signature.Result) {
				expected := "Int to Int?"
				if tool.ABI == ir.InventoryBatchOrderTool {
					expected = "(Int, Int, Int, Int) to Int?"
				}
				return ir.Program{}, unsupported(fn.Pos(), "VM tool requires the checked signature "+expected)
			}
			signature.Tool = tool.Declaration
			program.ToolExports = append(program.ToolExports, ir.ToolExport{
				Declaration: tool.Declaration, Function: id, ABI: tool.ABI, Parameter: ir.Int, Result: ir.IntOptional,
			})
		}
		if owned.approved {
			checked, ok := owned.module.Types[fn].(*types.FunctionType)
			if !ok || !ir.IsSourceApprovalSignature(signature.Params, signature.Result) ||
				!slices.EqualFunc(checked.Params, signature.Params, func(param types.Type, kind ir.Kind) bool {
					return kinds.value(param) == kind
				}) || kinds.value(checked.Return) != signature.Result {
				return ir.Program{}, unsupported(fn.Pos(), "source approval requires checked scalar parameters and a checked scalar result")
			}
			if program.SourceApprovalCapture == "" {
				program.SourceApprovalCapture = approvalCapture.Identity()
			}
			signature.SourceApproval = ir.SourceDeclaration{
				Path: approvalCapture.SourcePath(fn.Pos().File), Module: owned.module.File.Module.Name, Name: fn.Name,
			}
			program.SourceApprovalGates = append(program.SourceApprovalGates, ir.SourceApprovalGate{
				Declaration: signature.SourceApproval, Function: id, Parameters: slices.Clone(signature.Params), Result: signature.Result,
			})
		}
		if tool == nil && owned.module == entry && fn.Name == "main" {
			if signature.Result != ir.Void || len(signature.Params) != 0 {
				return ir.Program{}, unsupported(fn.Pos(), "main must have no parameters and return Void")
			}
			program.Entry = id
		}
		program.Functions = append(program.Functions, signature)
	}
	if program.Entry < 0 && len(program.ToolExports) == 0 {
		return ir.Program{}, unsupported(entry.File.Module.Pos(), "VM requires a main function")
	}

	for id, owned := range declarations {
		fn := owned.decl
		builder := functionBuilder{
			module: owned.module, targets: targets, kinds: kinds, recordSchemas: program.Records, functions: program.Functions,
			fn: &program.Functions[id], slots: make(map[typechecker.LocalBinding]int),
		}
		for i := range fn.Params {
			builder.slots[typechecker.LocalBinding{Param: &fn.Params[i]}] = i
		}
		builder.current = builder.addBlock()
		if err := builder.lowerBlock(fn.Body); err != nil {
			return ir.Program{}, err
		}
		if builder.current >= 0 {
			if builder.fn.Result != ir.Void {
				return ir.Program{}, unsupported(fn.Pos(), "non-Void function can reach its end without returning")
			}
			builder.terminate(ir.Terminator{Op: ir.Return, Value: -1, Source: fn.Pos()})
		}
	}
	program.Enums = kinds.enumSchemas
	program.Composites = kinds.composites
	program.HostImports = kinds.hostImports
	return program, nil
}

func recordFor(module *typechecker.TypedFile, decl *ast.TypeDecl, kinds *valueKinds) (ir.Record, error) {
	if len(decl.TypeParams) != 0 || len(decl.Annotations) != 0 {
		return ir.Record{}, unsupported(decl.Pos(), "VM requires plain, non-generic record declarations")
	}
	var record ir.Record
	seen := make(map[string]bool, len(decl.Fields))
	for _, field := range decl.Fields {
		if _, result := module.Types[field.Type].(*types.ResultType); result {
			return ir.Record{}, unsupported(field.Pos(), "VM does not support Result record fields")
		}
		kind := kinds.annotation(module, field.Type)
		fieldKind := ir.IsPrimitiveValue(kind) || kind >= ir.RecordBase
		if !fieldKind || field.Default != nil || len(field.Annotations) != 0 {
			return ir.Record{}, unsupported(field.Pos(), "VM requires supported record field types without defaults or annotations")
		}
		if seen[field.Name] {
			return ir.Record{}, unsupported(field.Pos(), "VM requires distinct record field names")
		}
		seen[field.Name] = true
		record.Fields = append(record.Fields, kind)
	}
	return record, nil
}

func signatureFor(module *typechecker.TypedFile, fn *ast.FunctionDecl, kinds *valueKinds) (ir.Function, error) {
	result := ir.Function{Result: ir.Void, Source: fn.Pos()}
	if fn.ReturnType != nil {
		result.Result = kinds.annotation(module, fn.ReturnType)
		if result.Result == 0 {
			return ir.Function{}, unsupported(fn.ReturnType.Pos(), "VM requires a resolved result type in the supported subset")
		}
	}
	for _, param := range fn.Params {
		kind := kinds.annotation(module, param.Type)
		if kind == 0 || kind == ir.Void || param.Default != nil || param.Variadic {
			return ir.Function{}, unsupported(param.Pos, "VM requires supported parameter types without defaults or variadics")
		}
		result.Params = append(result.Params, kind)
		result.Locals = append(result.Locals, kind)
	}
	return result, nil
}

type valueKinds struct {
	records     map[*ast.TypeDecl]ir.Kind
	enums       map[*ast.EnumDecl]ir.Kind
	enumSchemas []ir.Enum
	hostImports []ir.HostImport
	results     map[[2]ir.Kind]ir.Kind
	composites  ir.CompositeTypes
	interned    map[ir.CompositeType]ir.Kind
}

func (kinds *valueKinds) annotation(module *typechecker.TypedFile, expr ast.TypeExpr) ir.Kind {
	if result, ok := module.Types[expr].(*types.ResultType); ok {
		if !types.RetainsTypeArguments(expr, result) {
			return 0
		}
		return kinds.result(result)
	}
	// The checked type establishes identity. The syntax rules out erased type
	// arguments except for list nesting, where the checker preserves them.
	for payload := expr; ; {
		switch part := payload.(type) {
		case *ast.OptionalTypeExpr:
			payload = part.Inner
		case *ast.NamedTypeExpr:
			if len(part.TypeArgs) == 0 {
				return kinds.value(module.Types[expr])
			}
			if part.Name != "List" || len(part.TypeArgs) != 1 {
				return 0
			}
			payload = part.TypeArgs[0]
		default:
			return 0
		}
	}
}

func (kinds *valueKinds) value(typ types.Type) ir.Kind {
	switch typ {
	case types.Void:
		return ir.Void
	case types.String:
		return ir.String
	case types.Int:
		return ir.Int
	case types.Bool:
		return ir.Bool
	}
	switch typ := typ.(type) {
	case *types.OptionalType:
		payload := kinds.value(typ.Inner)
		if kinds.composites.ListElement(payload) != 0 {
			return kinds.intern(ir.CompositeType{Form: ir.CompositeOptional, Payload: payload})
		}
		return ir.OptionalKind(payload)
	case *types.ListType:
		element := kinds.value(typ.Element)
		if kinds.composites.ListElement(element) != 0 {
			return kinds.intern(ir.CompositeType{Form: ir.CompositeList, Payload: element})
		}
		return ir.ListKind(element)
	case *types.NamedType:
		return kinds.records[typ.Declaration]
	case *types.EnumType:
		return kinds.enums[typ.Declaration]
	case *types.ResultType:
		return kinds.result(typ)
	default:
		return 0
	}
}

func (kinds *valueKinds) intern(composite ir.CompositeType) ir.Kind {
	if kind := kinds.interned[composite]; kind != 0 {
		return kind
	}
	kind := ir.CompositeKind(len(kinds.composites))
	if kind == 0 {
		return 0
	}
	if kinds.interned == nil {
		kinds.interned = make(map[ir.CompositeType]ir.Kind)
	}
	kinds.interned[composite] = kind
	kinds.composites = append(kinds.composites, composite)
	return kind
}

type functionBuilder struct {
	module        *typechecker.TypedFile
	kinds         *valueKinds
	recordSchemas []ir.Record
	targets       map[*ast.FunctionDecl]int
	functions     []ir.Function
	fn            *ir.Function
	slots         map[typechecker.LocalBinding]int
	current       int
	nextValue     int
}

func (b *functionBuilder) addBlock() int {
	b.fn.Blocks = append(b.fn.Blocks, ir.Block{})
	return len(b.fn.Blocks) - 1
}

func (b *functionBuilder) terminate(end ir.Terminator) {
	b.fn.Blocks[b.current].End = end
	b.current = -1
}

func (b *functionBuilder) emit(op ir.Instruction) int {
	op.Dest = -1
	if op.Type != ir.Void {
		op.Dest = b.nextValue
		b.nextValue++
	}
	block := &b.fn.Blocks[b.current]
	block.Ops = append(block.Ops, op)
	return op.Dest
}

func (b *functionBuilder) lowerBlock(block *ast.BlockStmt) error {
	for _, stmt := range block.Stmts {
		if err := b.statement(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (b *functionBuilder) statement(stmt ast.Stmt) error {
	if b.current < 0 {
		return unsupported(stmt.Pos(), "VM does not lower statements after termination")
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		return b.lowerBlock(s)
	case *ast.LetStmt:
		kind := b.kinds.value(b.module.Types[s.Value])
		if s.Type != nil {
			declared := b.kinds.annotation(b.module, s.Type)
			if declared == 0 {
				return unsupported(s.Type.Pos(), "VM requires a resolved local type in the supported subset")
			}
			if b.kinds.composites.OptionalPayload(declared) == 0 && declared != kind {
				return unsupported(s.Pos(), "local binding requires the exact declared type")
			}
			kind = declared
		}
		value, err := b.valueAs(s.Value, kind)
		if err != nil {
			return err
		}
		slot := len(b.fn.Locals)
		b.fn.Locals = append(b.fn.Locals, kind)
		b.slots[typechecker.LocalBinding{Let: s}] = slot
		b.emit(ir.Instruction{Op: ir.Store, Type: ir.Void, Index: slot, Args: []int{value}, Source: s.Pos()})
	case *ast.ReturnStmt:
		value := -1
		if s.Value != nil {
			var err error
			value, err = b.valueAs(s.Value, b.fn.Result)
			if err != nil {
				return err
			}
		}
		b.terminate(ir.Terminator{Op: ir.Return, Value: value, Source: s.Pos()})
	case *ast.ExprStmt:
		_, call := s.Expr.(*ast.CallExpr)
		unary, _ := s.Expr.(*ast.UnaryExpr)
		if !call && !b.module.ResultPropagations[unary] {
			return unsupported(s.Pos(), "VM supports calls and checked try expressions as statements")
		}
		_, err := b.expression(s.Expr)
		return err
	case *ast.IfStmt:
		return b.conditional(s)
	case *ast.ForStmt:
		return b.iterate(s)
	default:
		return unsupported(stmt.Pos(), "statement is outside the VM subset")
	}
	return nil
}

func (b *functionBuilder) conditional(stmt *ast.IfStmt) error {
	test, err := b.valueAs(stmt.Cond, ir.Bool)
	if err != nil {
		return err
	}
	thenBlock, elseBlock := b.addBlock(), b.addBlock()
	b.terminate(ir.Terminator{Op: ir.Branch, Value: test, Target: thenBlock, Else: elseBlock, Source: stmt.Pos()})
	b.current = thenBlock
	if err := b.lowerBlock(stmt.Then); err != nil {
		return err
	}
	thenEnd := b.current
	b.current = elseBlock
	if stmt.Else != nil {
		if err := b.statement(stmt.Else); err != nil {
			return err
		}
	}
	elseEnd := b.current
	if thenEnd < 0 && elseEnd < 0 {
		return nil
	}
	join := b.addBlock()
	for _, predecessor := range []int{thenEnd, elseEnd} {
		if predecessor >= 0 {
			b.fn.Blocks[predecessor].End = ir.Terminator{Op: ir.Jump, Target: join, Source: stmt.Pos()}
		}
	}
	b.current = join
	return nil
}

func (b *functionBuilder) iterate(stmt *ast.ForStmt) error {
	listKind := b.kinds.value(b.module.Types[stmt.Iter])
	elementKind := b.kinds.composites.ListElement(listKind)
	if elementKind == 0 {
		return unsupported(stmt.Iter.Pos(), "VM iteration requires a supported list")
	}
	list, err := b.valueAs(stmt.Iter, listKind)
	if err != nil {
		return err
	}
	source := stmt.Pos()
	newSlot := func(kind ir.Kind) int {
		slot := len(b.fn.Locals)
		b.fn.Locals = append(b.fn.Locals, kind)
		return slot
	}
	store := func(slot, value int) {
		b.emit(ir.Instruction{Op: ir.Store, Type: ir.Void, Index: slot, Args: []int{value}, Source: source})
	}
	load := func(slot int) int {
		return b.emit(ir.Instruction{Op: ir.Load, Type: b.fn.Locals[slot], Index: slot, Source: source})
	}

	listSlot := newSlot(listKind)
	lengthSlot := newSlot(ir.Int)
	indexSlot := newSlot(ir.Int)
	bindingSlot := newSlot(elementKind)
	b.slots[typechecker.LocalBinding{For: stmt}] = bindingSlot
	length := b.emit(ir.Instruction{Op: ir.ListLength, Type: ir.Int, Args: []int{list}, Source: source})
	start := b.emit(ir.Instruction{Op: ir.Const, Type: ir.Int, Source: source})
	store(listSlot, list)
	store(lengthSlot, length)
	store(indexSlot, start)

	test, body, exit := b.addBlock(), b.addBlock(), b.addBlock()
	b.terminate(ir.Terminator{Op: ir.Jump, Target: test, Source: source})
	b.current = test
	cond := b.emit(ir.Instruction{Op: ir.Lt, Type: ir.Bool, Args: []int{load(indexSlot), load(lengthSlot)}, Source: source})
	b.terminate(ir.Terminator{Op: ir.Branch, Value: cond, Target: body, Else: exit, Source: source})
	b.current = body
	item := b.emit(ir.Instruction{Op: ir.ListAt, Type: elementKind, Args: []int{load(listSlot), load(indexSlot)}, Source: source})
	store(bindingSlot, item)
	if err := b.lowerBlock(stmt.Body); err != nil {
		return err
	}
	if b.current >= 0 {
		one := b.emit(ir.Instruction{Op: ir.Const, Type: ir.Int, Int: 1, Source: source})
		next := b.emit(ir.Instruction{Op: ir.Add, Type: ir.Int, Args: []int{load(indexSlot), one}, Source: source})
		store(indexSlot, next)
		b.terminate(ir.Terminator{Op: ir.Jump, Target: test, Source: source})
	}
	b.current = exit
	return nil
}

// valueAs admits payload-to-optional injection only at a typed boundary.
// A zero expected kind leaves the expression's checked type unchanged.
func (b *functionBuilder) valueAs(expr ast.Expr, expected ir.Kind) (int, error) {
	kind := b.kinds.value(b.module.Types[expr])
	if kind == ir.Void {
		return -1, unsupported(expr.Pos(), "VM requires a resolved value type in the supported subset")
	}
	payload := b.kinds.composites.OptionalPayload(expected)
	if expected != 0 && kind != expected && (ir.IsEnumKind(expected) || ir.IsEnumKind(kind)) {
		return -1, unsupported(expr.Pos(), "enum value boundary requires the exact declared enum")
	}
	if expected != 0 && kind != expected && (payload == 0 || kind != payload) &&
		(b.kinds.composites.ListElement(expected) != 0 || b.kinds.composites.ListElement(kind) != 0) {
		return -1, unsupported(expr.Pos(), fmt.Sprintf("list value boundary requires %s", expected))
	}
	if expected != 0 && kind != expected && (payload == 0 || kind != payload) &&
		(payload != 0 || b.kinds.composites.OptionalPayload(kind) != 0) {
		return -1, unsupported(expr.Pos(), fmt.Sprintf("optional value boundary requires %s", expected))
	}
	value, err := b.expression(expr)
	if err == nil && payload != 0 && kind == payload {
		value = b.emit(ir.Instruction{Op: ir.Some, Type: expected, Args: []int{value}, Source: expr.Pos()})
	}
	return value, err
}

func (b *functionBuilder) expression(expr ast.Expr) (int, error) {
	op := ir.Instruction{Type: b.kinds.value(b.module.Types[expr]), Source: expr.Pos()}
	switch expr := expr.(type) {
	case *ast.NoneLiteral:
		if b.kinds.composites.OptionalPayload(op.Type) == 0 {
			return -1, unsupported(expr.Pos(), "none requires a supported optional type")
		}
		op.Op = ir.None
		return b.emit(op), nil
	case *ast.NullCoalesceExpr:
		return b.coalesce(expr, op.Type)
	case *ast.MatchExpr:
		return b.matchVariants(expr, op.Type)
	case *ast.MemberExpr:
		if expr.Optional {
			return -1, unsupported(expr.Pos(), "VM does not support optional member access")
		}
		if variant, ok := b.module.EnumVariants[expr]; ok {
			if variant.Payload != nil || op.Type == 0 || op.Type != b.kinds.enums[variant.Declaration] {
				return -1, unsupported(expr.Pos(), "VM requires a checked unit enum variant")
			}
			op.Op, op.Index = ir.EnumConst, variant.Index
			return b.emit(op), nil
		}
	}
	if op.Type == 0 {
		return -1, unsupported(expr.Pos(), "VM requires a resolved value type in the supported subset")
	}
	switch e := expr.(type) {
	case *ast.IntLiteral:
		op.Op, op.Int = ir.Const, e.Value
	case *ast.BoolLiteral:
		op.Op, op.Bool = ir.Const, e.Value
	case *ast.StringLiteral:
		op.Op, op.Text = ir.Const, e.Value
	case *ast.Ident:
		slot, ok := b.slots[b.module.LocalReferences[e]]
		if !ok {
			return -1, unsupported(e.Pos(), "only bound local values are supported as identifiers")
		}
		op.Op, op.Index = ir.Load, slot
	case *ast.UnaryExpr:
		if e.Op == token.TRY {
			return b.tryResult(e, op.Type)
		}
		var ok bool
		op.Op, ok = unaryOps[e.Op]
		if !ok {
			return -1, unsupported(e.Pos(), "unary operation is outside the VM subset")
		}
		expected := ir.Int
		if op.Op == ir.Not {
			expected = ir.Bool
		}
		arg, err := b.valueAs(e.Operand, expected)
		if err != nil {
			return -1, err
		}
		op.Args = []int{arg}
	case *ast.BinaryExpr:
		if e.Op == token.AND_AND || e.Op == token.OR_OR {
			return b.shortCircuit(e)
		}
		var ok bool
		op.Op, ok = binaryOps[e.Op]
		if !ok {
			return -1, unsupported(e.Pos(), "binary operation is outside the VM subset")
		}
		leftKind := b.kinds.value(b.module.Types[e.Left])
		rightKind := b.kinds.value(b.module.Types[e.Right])
		if ir.IsEnumKind(leftKind) || ir.IsEnumKind(rightKind) {
			return -1, unsupported(e.Pos(), "VM enum variants are compared through match")
		}
		if b.kinds.composites.OptionalPayload(leftKind) != 0 || b.kinds.composites.OptionalPayload(rightKind) != 0 {
			return -1, unsupported(e.Pos(), "VM does not support binary operators on optionals other than coalescing")
		}
		if b.kinds.composites.ListElement(leftKind) != 0 || b.kinds.composites.ListElement(rightKind) != 0 {
			return -1, unsupported(e.Pos(), "VM does not support binary operators on lists")
		}
		left, err := b.capture(e.Left, 0)
		if err != nil {
			return -1, err
		}
		right, err := b.valueAs(e.Right, 0)
		if err != nil {
			return -1, err
		}
		op.Args = []int{b.use(left), right}
	case *ast.StructLiteral:
		return b.constructRecord(e, op)
	case *ast.ListLiteral:
		return b.constructList(e, op)
	case *ast.IndexExpr:
		list, err := b.capture(e.Object, 0)
		if err != nil {
			return -1, err
		}
		if b.kinds.composites.ListElement(list.kind) != op.Type {
			return -1, unsupported(e.Pos(), "VM requires a resolved list element type for indexing")
		}
		if b.module.Types[e.Index] != types.Int {
			return -1, unsupported(e.Index.Pos(), "VM list index must be Int")
		}
		index, err := b.valueAs(e.Index, ir.Int)
		if err != nil {
			return -1, err
		}
		op.Op, op.Args = ir.ListAt, []int{b.use(list), index}
	case *ast.MemberExpr:
		named, ok := b.module.Types[e.Object].(*types.NamedType)
		if !ok || b.kinds.records[named.Declaration] == 0 {
			return -1, unsupported(e.Pos(), "VM requires a resolved record field projection")
		}
		field := slices.IndexFunc(named.Declaration.Fields, func(field ast.FieldDecl) bool { return field.Name == e.Member })
		if field < 0 {
			return -1, unsupported(e.Pos(), "VM requires a declared record field")
		}
		object, err := b.valueAs(e.Object, 0)
		if err != nil {
			return -1, err
		}
		op.Op, op.Index, op.Args = ir.GetField, field, []int{object}
	case *ast.CallExpr:
		return b.call(e, op)
	default:
		return -1, unsupported(expr.Pos(), "expression is outside the VM subset")
	}
	return b.emit(op), nil
}

type operand struct {
	value, block int
	kind         ir.Kind
	source       token.Position
}

func (b *functionBuilder) capture(expr ast.Expr, expected ir.Kind) (operand, error) {
	value, err := b.valueAs(expr, expected)
	kind := b.kinds.value(b.module.Types[expr])
	if b.kinds.composites.OptionalPayload(expected) != 0 {
		kind = expected // valueAs injects the payload when needed.
	}
	return operand{value: value, block: b.current, kind: kind, source: expr.Pos()}, err
}

// Temporaries are block-local. If a later operand introduced control flow,
// carry the earlier value through an initialized local.
func (b *functionBuilder) use(arg operand) int {
	if arg.block == b.current {
		return arg.value
	}
	slot := len(b.fn.Locals)
	b.fn.Locals = append(b.fn.Locals, arg.kind)
	block := &b.fn.Blocks[arg.block]
	block.Ops = append(block.Ops, ir.Instruction{
		Op: ir.Store, Type: ir.Void, Dest: -1, Index: slot, Args: []int{arg.value}, Source: arg.source,
	})
	return b.emit(ir.Instruction{Op: ir.Load, Type: arg.kind, Index: slot, Source: arg.source})
}

func (b *functionBuilder) coalesce(expr *ast.NullCoalesceExpr, result ir.Kind) (int, error) {
	leftKind := b.kinds.value(b.module.Types[expr.Left])
	payload := b.kinds.composites.OptionalPayload(leftKind)
	if payload == 0 || payload != result {
		if member, ok := expr.Left.(*ast.MemberExpr); ok && member.Optional {
			return -1, unsupported(member.Pos(), "VM does not support optional member access")
		}
		return -1, unsupported(expr.Left.Pos(), "coalescing requires a typed optional left operand")
	}
	if b.kinds.value(b.module.Types[expr.Right]) != payload {
		return -1, unsupported(expr.Right.Pos(), "coalescing fallback must have the payload type")
	}
	left, err := b.capture(expr.Left, leftKind)
	if err != nil {
		return -1, err
	}
	source := expr.Pos()
	present := b.emit(ir.Instruction{Op: ir.IsPresent, Type: ir.Bool, Args: []int{left.value}, Source: source})
	some, none := b.addBlock(), b.addBlock()
	b.terminate(ir.Terminator{Op: ir.Branch, Value: present, Target: some, Else: none, Source: source})

	slot := len(b.fn.Locals)
	b.fn.Locals = append(b.fn.Locals, payload)
	b.current = some
	unwrapped := b.emit(ir.Instruction{Op: ir.Unwrap, Type: payload, Args: []int{b.use(left)}, Source: source})
	b.emit(ir.Instruction{Op: ir.Store, Type: ir.Void, Index: slot, Args: []int{unwrapped}, Source: source})

	b.current = none
	fallback, err := b.valueAs(expr.Right, payload)
	if err != nil {
		return -1, err
	}
	b.emit(ir.Instruction{Op: ir.Store, Type: ir.Void, Index: slot, Args: []int{fallback}, Source: source})
	join := b.addBlock()
	b.terminate(ir.Terminator{Op: ir.Jump, Target: join, Source: source})
	b.fn.Blocks[some].End = ir.Terminator{Op: ir.Jump, Target: join, Source: source}
	b.current = join
	return b.emit(ir.Instruction{Op: ir.Load, Type: payload, Index: slot, Source: source}), nil
}

func (b *functionBuilder) shortCircuit(expr *ast.BinaryExpr) (int, error) {
	if b.module.Types[expr.Left] != types.Bool || b.module.Types[expr.Right] != types.Bool {
		return -1, unsupported(expr.Pos(), "short-circuit operators require Bool operands")
	}
	left, err := b.valueAs(expr.Left, ir.Bool)
	if err != nil {
		return -1, err
	}
	result := len(b.fn.Locals)
	b.fn.Locals = append(b.fn.Locals, ir.Bool)
	b.emit(ir.Instruction{Op: ir.Store, Type: ir.Void, Index: result, Args: []int{left}, Source: expr.Pos()})
	readRight, join := b.addBlock(), b.addBlock()
	branch := ir.Terminator{Op: ir.Branch, Value: left, Target: readRight, Else: join, Source: expr.Pos()}
	if expr.Op == token.OR_OR {
		branch.Target, branch.Else = branch.Else, branch.Target
	}
	b.terminate(branch)
	b.current = readRight
	right, err := b.valueAs(expr.Right, ir.Bool)
	if err != nil {
		return -1, err
	}
	b.emit(ir.Instruction{Op: ir.Store, Type: ir.Void, Index: result, Args: []int{right}, Source: expr.Pos()})
	b.terminate(ir.Terminator{Op: ir.Jump, Target: join, Source: expr.Pos()})
	b.current = join
	return b.emit(ir.Instruction{Op: ir.Load, Type: ir.Bool, Index: result, Source: expr.Pos()}), nil
}

func (b *functionBuilder) constructRecord(expr *ast.StructLiteral, op ir.Instruction) (int, error) {
	named, ok := b.module.Types[expr].(*types.NamedType)
	if !ok || b.kinds.records[named.Declaration] == 0 {
		return -1, unsupported(expr.Pos(), "VM requires a resolved record declaration")
	}
	declaration := named.Declaration
	if len(expr.Fields) != len(declaration.Fields) {
		return -1, unsupported(expr.Pos(), "VM requires one initializer for each record field")
	}
	schema, _ := ir.RecordFor(b.recordSchemas, op.Type)
	var optionalFields map[string]ir.Kind
	for index, kind := range schema.Fields {
		if b.kinds.composites.OptionalPayload(kind) != 0 {
			if optionalFields == nil {
				optionalFields = make(map[string]ir.Kind)
			}
			optionalFields[declaration.Fields[index].Name] = kind
		}
	}
	values := make(map[string]operand, len(expr.Fields))
	// Capture temporaries in source order before packing fields by slot.
	for _, field := range expr.Fields {
		if _, exists := values[field.Name]; exists {
			return -1, unsupported(field.Pos, "duplicate record field initializer")
		}
		expected := optionalFields[field.Name]
		value, err := b.capture(field.Value, expected)
		if err != nil {
			return -1, err
		}
		if expected == 0 && b.kinds.composites.OptionalPayload(value.kind) != 0 {
			return -1, unsupported(field.Pos, "VM does not support optional record field values")
		}
		values[field.Name] = value
	}
	for index, field := range declaration.Fields {
		value, ok := values[field.Name]
		if !ok {
			return -1, unsupported(expr.Pos(), fmt.Sprintf("missing initializer for record field %q", field.Name))
		}
		expected := schema.Fields[index]
		if (b.kinds.composites.ListElement(expected) != 0 || b.kinds.composites.ListElement(value.kind) != 0) && value.kind != expected {
			declared := field.Type.String()
			if annotation, ok := field.Type.(*ast.NamedTypeExpr); ok && len(annotation.TypeArgs) == 1 {
				declared += "<" + annotation.TypeArgs[0].String() + ">"
			}
			return -1, unsupported(value.source, fmt.Sprintf("record field %q requires %s", field.Name, declared))
		}
		op.Args = append(op.Args, b.use(value))
	}
	op.Op = ir.MakeRecord
	return b.emit(op), nil
}

func (b *functionBuilder) constructList(expr *ast.ListLiteral, op ir.Instruction) (int, error) {
	element := b.kinds.composites.ListElement(op.Type)
	if len(expr.Elements) > ir.MaxListElements {
		return -1, unsupported(expr.Pos(), fmt.Sprintf("VM lists support at most %d elements", ir.MaxListElements))
	}
	values := make([]operand, 0, len(expr.Elements))
	for _, expr := range expr.Elements {
		value, err := b.capture(expr, element)
		if err != nil {
			return -1, err
		}
		if value.kind != element {
			return -1, unsupported(expr.Pos(), "VM list construction requires the declared element type")
		}
		values = append(values, value)
	}
	for _, value := range values {
		op.Args = append(op.Args, b.use(value))
	}
	op.Op = ir.MakeList
	return b.emit(op), nil
}

var unaryOps = map[token.Kind]ir.Op{token.MINUS: ir.Neg, token.BANG: ir.Not}

var binaryOps = map[token.Kind]ir.Op{
	token.PLUS: ir.Add, token.MINUS: ir.Sub, token.STAR: ir.Mul, token.SLASH: ir.Div,
	token.PERCENT: ir.Mod, token.EQ: ir.Eq, token.NEQ: ir.Ne,
	token.LT: ir.Lt, token.LTE: ir.Le, token.GT: ir.Gt, token.GTE: ir.Ge,
}

func (b *functionBuilder) call(call *ast.CallExpr, op ir.Instruction) (int, error) {
	if len(call.TypeArgs) != 0 {
		return -1, unsupported(call.Pos(), "VM does not support explicit type arguments")
	}
	if variant, ok := b.module.EnumConstructors[call]; ok {
		if op.Type == 0 || op.Type != b.kinds.enums[variant.Declaration] {
			return -1, unsupported(call.Pos(), "VM requires the exact enum constructor type")
		}
		return b.makeVariant(call, op, variant.Index, b.kinds.value(variant.Payload))
	}
	if index, ok := b.module.ResultConstructors[call]; ok {
		schema, found := ir.EnumFor(b.kinds.enumSchemas, op.Type)
		if !found || !schema.HasVariant(index) {
			return -1, unsupported(call.Pos(), "VM requires supported Result payload types")
		}
		return b.makeVariant(call, op, index, schema.VariantPayload(index))
	}
	if descriptor, ok := b.module.HostCalls[call]; ok {
		return b.hostCall(call, op, descriptor)
	}
	var params []ir.Kind
	if b.module.PrintlnCalls[call] {
		if len(call.Args) != 1 || op.Type != ir.Void {
			return -1, unsupported(call.Pos(), "VM requires builtin println with one argument")
		}
		op.Op = ir.Print
		argumentKind := b.kinds.value(b.module.Types[call.Args[0]])
		if ir.IsEnumKind(argumentKind) {
			return -1, unsupported(call.Args[0].Pos(), "VM does not support printing enum values")
		}
		if b.kinds.composites.OptionalPayload(argumentKind) != 0 {
			return -1, unsupported(call.Args[0].Pos(), "VM does not support printing optional values")
		}
		if b.kinds.composites.ListElement(argumentKind) != 0 {
			return -1, unsupported(call.Args[0].Pos(), "VM does not support printing list values")
		}
	} else {
		id, ok := b.targets[b.module.FunctionReferences[call.Callee]]
		if !ok || op.Type != b.functions[id].Result {
			return -1, unsupported(call.Pos(), "VM requires a resolved call to an admitted named function")
		}
		op.Op, op.Index = ir.Call, id
		params = b.functions[id].Params
		if len(call.Args) != len(params) {
			listOrEnum := func(kind ir.Kind) bool {
				if payload := b.kinds.composites.OptionalPayload(kind); payload != 0 {
					kind = payload
				}
				return ir.IsEnumKind(kind) || b.kinds.composites.ListElement(kind) != 0
			}
			hasListOrEnumParam := slices.ContainsFunc(params, listOrEnum)
			hasListOrEnumArg := slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
				return listOrEnum(b.kinds.value(b.module.Types[arg]))
			})
			if ir.IsEnumKind(op.Type) || hasListOrEnumParam || hasListOrEnumArg {
				return -1, unsupported(call.Pos(), "VM call argument count must match the checked signature")
			}
		}
	}
	args := make([]operand, 0, len(call.Args))
	for i, arg := range call.Args {
		var expected ir.Kind
		if i < len(params) {
			expected = params[i]
		}
		value, err := b.capture(arg, expected)
		if err != nil {
			return -1, err
		}
		args = append(args, value)
	}
	for _, arg := range args {
		op.Args = append(op.Args, b.use(arg))
	}
	return b.emit(op), nil
}
