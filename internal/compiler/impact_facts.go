package compiler

import (
	"cmp"
	"maps"
	"slices"
	"unicode/utf8"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/effects"
	"gosplash.dev/splash/internal/token"
	"gosplash.dev/splash/internal/typechecker"
	"gosplash.dev/splash/internal/types"
)

type impactCapture struct {
	analysis     *analysis
	declarations map[ImpactDeclarationID]*impactDeclaration
	sources      map[string]*impactSource
	reverse      map[ImpactDeclarationID][]impactDependency
	importers    map[string][]string
	gaps         []ImpactGap
}

type impactDeclaration struct {
	id        ImpactDeclarationID
	location  AuthorityDeclarationLocation
	text      string
	repeated  []string
	body      string
	signature *authorityPublicFunction
	effects   *effects.Summary
	edges     map[impactDependency]struct{}
}

type impactSource struct {
	module  string
	exports []string
	imports []impactImport
	order   []ImpactDeclarationID
	between []string
}

type impactImport struct{ use, alias, path string }

type impactDependency struct {
	declaration ImpactDeclarationID
	kind        string
}

func buildImpactCapture(a *analysis) *impactCapture {
	capture := &impactCapture{
		analysis: a, declarations: make(map[ImpactDeclarationID]*impactDeclaration),
		sources: make(map[string]*impactSource, len(a.modules)), reverse: make(map[ImpactDeclarationID][]impactDependency),
		importers: make(map[string][]string), gaps: []ImpactGap{},
	}
	ids := make(map[ast.Decl]ImpactDeclarationID)
	for _, owner := range a.modules {
		file := owner.File
		path := a.sourcePath(file.SourcePath)
		module := ""
		if file.Module != nil {
			module = file.Module.Name
		}
		source := &impactSource{module: module, exports: file.Exposes}
		capture.sources[path] = source
		for _, use := range file.Uses {
			imported := impactImport{use: use.Path, alias: use.Alias}
			if target := owner.SourceImports[use]; target != nil {
				imported.path = a.sourcePath(target.File.SourcePath)
				capture.importers[imported.path] = append(capture.importers[imported.path], path)
			}
			source.imports = append(source.imports, imported)
		}

		text := a.sources[file.SourcePath]
		// Lexer positions use rune offsets. Map them back to the exact captured
		// bytes, including spelling and trivia absent from the AST.
		var offsets []int
		if count := utf8.RuneCountInString(text); count != len(text) {
			offsets = make([]int, 0, count+1)
			for offset := range text {
				offsets = append(offsets, offset)
			}
			offsets = append(offsets, len(text))
		}
		byteOffset := func(runeOffset int) int {
			if offsets == nil {
				return runeOffset
			}
			return offsets[runeOffset]
		}
		end := 0
		for i, node := range file.Declarations {
			id := ImpactDeclarationID{AuthorityFunctionID: AuthorityFunctionID{Path: path, Module: module}}
			offset := file.DeclarationSpans[i]
			start, stop := byteOffset(offset.Start), byteOffset(offset.End)
			source.between = append(source.between, text[end:start])
			end = stop
			decl := &impactDeclaration{location: impactLocation(node.Pos()), text: text[start:stop]}
			switch node := node.(type) {
			case *ast.FunctionDecl:
				id.Kind, id.Name = "function", node.Name
				body := byteOffset(node.Body.Pos().Offset)
				decl.text, decl.body = text[start:body], text[body:stop]
				checked := checkedFunctionType(owner, node)
				decl.signature = &authorityPublicFunction{
					checkedType: checked, declaration: node, shape: a.functionSignatureShape(checked, node),
				}
			case *ast.TypeDecl:
				id.Kind, id.Name = "record", node.Name
			case *ast.EnumDecl:
				id.Kind, id.Name = "enum", node.Name
			case *ast.ConstraintDecl:
				id.Kind, id.Name = "constraint", node.Name
			}
			decl.id = id
			ids[node] = id
			source.order = append(source.order, id)
			if existing := capture.declarations[id]; existing != nil {
				// The checker currently permits repeated constraint names.
				// Keep their source changes visible within one ambiguous identity.
				existing.repeated = append(existing.repeated, decl.text)
				capture.addGap(existing, "source_structure", "module_and_importers", node.Pos(), "multiple declarations share the same checked identity")
				continue
			}
			capture.declarations[id] = decl
			if id.Kind == "constraint" {
				capture.addGap(decl, "type_dependency", "module_and_importers", node.Pos(), "constraint consumer bindings are not retained")
			}
			if record, ok := node.(*ast.TypeDecl); ok {
				for _, field := range record.Fields {
					if field.Default != nil && owner.Types[field.Default] == nil {
						capture.addGap(decl, "unmodeled_source_dependency", "entry_closure", field.Default.Pos(), "record initializer dependency is not checked at its declaration")
					}
				}
			}
		}
		source.between = append(source.between, text[end:])
	}
	for _, importers := range capture.importers {
		slices.Sort(importers)
	}
	// Read checked calls from the dependency index. Other consumers add
	// their own edges without changing the shared borrowed index.
	for function, node := range a.indexDependencies().nodes {
		decl := capture.declarations[ids[function]]
		for _, edge := range node.out {
			decl.addDependency(ids[edge.node.declaration], "call_dependency")
		}
	}
	for _, summary := range a.effects {
		decl := capture.declarations[ids[summary.Function]]
		decl.effects = summary
		for _, gap := range summary.DirectGaps {
			switch {
			case gap.ApprovalBoundary:
				// Injected host behavior is outside the modeled source closure.
			case gap.UnresolvedCall:
				capture.addGap(decl, "unresolved_call", "entry_closure", gap.Position, gap.Reason)
			default:
				capture.addGap(decl, "unmodeled_source_dependency", "entry_closure", gap.Position, gap.Reason)
			}
		}
	}
	for _, owner := range a.modules {
		capture.collectTypeAndReferenceEdges(owner, ids)
	}
	for _, decl := range capture.declarations {
		for edge := range decl.edges {
			capture.reverse[edge.declaration] = append(capture.reverse[edge.declaration], impactDependency{decl.id, edge.kind})
		}
	}
	for _, edges := range capture.reverse {
		slices.SortFunc(edges, func(a, b impactDependency) int {
			return cmp.Or(compareImpactIDs(a.declaration, b.declaration), cmp.Compare(a.kind, b.kind))
		})
	}
	return capture
}

func impactLocation(pos token.Position) AuthorityDeclarationLocation {
	return AuthorityDeclarationLocation{Line: pos.Line, Column: pos.Column}
}

func (c *impactCapture) addGap(declaration *impactDeclaration, kind, scope string, pos token.Position, reason string) {
	location := impactLocation(pos)
	c.gaps = append(c.gaps, ImpactGap{
		Kind: kind, Scope: scope, Path: declaration.id.Path, Declaration: &declaration.id,
		Location: &location, Reason: reason,
	})
}

func (d *impactDeclaration) addDependency(target ImpactDeclarationID, kind string) {
	if target == (ImpactDeclarationID{}) {
		return
	}
	if d.edges == nil {
		d.edges = make(map[impactDependency]struct{})
	}
	d.edges[impactDependency{target, kind}] = struct{}{}
}

func (c *impactCapture) collectTypeAndReferenceEdges(owner *typechecker.TypedFile, ids map[ast.Decl]ImpactDeclarationID) {
	file := owner.File
	declarationAt := func(node ast.Node) *impactDeclaration {
		pos := node.Pos()
		if pos.File != file.SourcePath {
			return nil
		}
		index, found := slices.BinarySearchFunc(file.DeclarationSpans, pos.Offset, func(span ast.SourceSpan, offset int) int {
			if span.End <= offset {
				return -1
			}
			if span.Start > offset {
				return 1
			}
			return 0
		})
		if !found {
			return nil
		}
		return c.declarations[ids[file.Declarations[index]]]
	}

	// Keep one deterministic type-gap witness per owning declaration.
	missing := make(map[*impactDeclaration]token.Position)
	recordMissing := func(decl *impactDeclaration, node ast.Node) {
		pos := node.Pos()
		if first, exists := missing[decl]; !exists || pos.Offset < first.Offset {
			missing[decl] = pos
		}
	}
	for node, checked := range owner.Types {
		if node == nil {
			continue
		}
		if _, declaration := node.(ast.Decl); declaration {
			continue // checked fields, parameters and results are retained separately.
		}
		decl := declarationAt(node)
		if decl == nil {
			continue
		}
		syntax, explicit := node.(ast.TypeExpr)
		complete := decl.collectTypeEdges(checked, ids, explicit)
		if explicit {
			complete = complete && types.RetainsTypeArguments(syntax, checked)
		}
		if !complete {
			recordMissing(decl, node)
		}
		if call, ok := node.(*ast.CallExpr); ok {
			for _, argument := range call.TypeArgs {
				if owner.Types[argument] == nil {
					recordMissing(decl, argument)
				}
			}
		}
	}
	for node, reference := range owner.EnumVariants {
		if decl := declarationAt(node); decl != nil {
			decl.addDependency(ids[reference.Declaration], "type_dependency")
		}
	}
	for node, function := range owner.FunctionReferences {
		if decl := declarationAt(node); decl != nil {
			target := ids[function]
			if _, called := decl.edges[impactDependency{target, "call_dependency"}]; !called {
				decl.addDependency(target, "function_reference")
			}
		}
	}
	for decl, pos := range missing {
		c.addGap(decl, "type_dependency", "module_and_importers", pos, "checked type evidence lacks a source dependency identity")
	}
}

func (d *impactDeclaration) collectTypeEdges(checked types.Type, ids map[ast.Decl]ImpactDeclarationID, explicit bool) bool {
	switch t := checked.(type) {
	case nil:
		return !explicit
	case *types.PrimitiveType:
		// Inference can leave holes for none and empty list literals.
		// An unknown leaf in an explicit type may hide a source dependency.
		return !explicit || t != types.Unknown
	case *types.NamedType:
		d.addDependency(ids[t.Declaration], "type_dependency")
		complete := !t.ErasedTypeArguments
		for _, arg := range t.TypeArgs {
			complete = d.collectTypeEdges(arg, ids, explicit) && complete
		}
		return complete
	case *types.EnumType:
		d.addDependency(ids[t.Declaration], "type_dependency")
	case *types.ListType:
		return d.collectTypeEdges(t.Element, ids, explicit)
	case *types.OptionalType:
		return d.collectTypeEdges(t.Inner, ids, explicit)
	case *types.ResultType:
		ok := d.collectTypeEdges(t.Ok, ids, explicit)
		return d.collectTypeEdges(t.Err, ids, explicit) && ok
	case *types.FunctionType:
		complete := d.collectTypeEdges(t.Return, ids, explicit)
		for _, arg := range t.Params {
			complete = d.collectTypeEdges(arg, ids, explicit) && complete
		}
		return complete
	}
	return true
}

func impactDeclarationChanges(before, after *impactCapture) []ImpactChange {
	ids := make(map[ImpactDeclarationID]*impactDeclaration, len(before.declarations)+len(after.declarations))
	maps.Copy(ids, before.declarations)
	maps.Copy(ids, after.declarations)
	ordered := slices.SortedFunc(maps.Keys(ids), compareImpactIDs)
	changes := make([]ImpactChange, 0)
	for _, id := range ordered {
		old, next := before.declarations[id], after.declarations[id]
		change := ImpactChange{Declaration: id, Kind: "modified"}
		if old != nil {
			change.Before = &old.location
		}
		if next != nil {
			change.After = &next.location
		}
		switch {
		case old == nil:
			change.Kind, change.Reasons = "added", []string{"declaration_added"}
		case next == nil:
			change.Kind, change.Reasons = "removed", []string{"declaration_removed"}
		default:
			if old.signature != nil && (knownSignatureDifference(before.analysis, after.analysis, old.signature, next.signature) ||
				!slices.EqualFunc(old.signature.shape.TypeParameters, next.signature.shape.TypeParameters, func(a, b TypeParameter) bool {
					return a.Name == b.Name && slices.Equal(a.Constraints, b.Constraints)
				})) {
				change.Reasons = append(change.Reasons, "signature")
			}
			if old.effects != nil && old.effects.Declared != next.effects.Declared {
				change.Reasons = append(change.Reasons, "declared_effects")
			}
			if old.effects != nil && old.effects.Inferred != next.effects.Inferred {
				change.Reasons = append(change.Reasons, "inferred_effects")
			}
			if old.text != next.text || !slices.Equal(old.repeated, next.repeated) {
				change.Reasons = append(change.Reasons, "declaration_source")
			}
			if old.body != next.body {
				change.Reasons = append(change.Reasons, "body")
			}
			if !maps.Equal(old.edges, next.edges) {
				change.Reasons = append(change.Reasons, "dependency_binding")
			}
		}
		if len(change.Reasons) != 0 {
			changes = append(changes, change)
		}
	}
	return changes
}
