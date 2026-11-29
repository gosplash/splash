// Package parser implements a Pratt parser for the Splash language.
package parser

import (
	"strconv"
	"strings"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/diagnostic"
	"gosplash.dev/splash/internal/token"
)

// precedence levels for Pratt parsing
type precedence int

const (
	precLowest  precedence = iota
	precAssign             // =
	precOr                 // ||
	precAnd                // &&
	precEqual              // == !=
	precCompare            // < <= > >=
	precAdd                // + - ??
	precMul                // * / %
	precUnary              // ! -
	precCall               // f()
	precMember             // . ?.
)

var tokenPrecedence = map[token.Kind]precedence{
	token.ASSIGN:    precAssign,
	token.OR_OR:     precOr,
	token.AND_AND:   precAnd,
	token.EQ:        precEqual,
	token.NEQ:       precEqual,
	token.LT:        precCompare,
	token.LTE:       precCompare,
	token.GT:        precCompare,
	token.GTE:       precCompare,
	token.NULL_COAL: precAdd,
	token.PLUS:      precAdd,
	token.MINUS:     precAdd,
	token.STAR:      precMul,
	token.SLASH:     precMul,
	token.PERCENT:   precMul,
	token.LPAREN:    precCall,
	token.LBRACKET:  precCall,
	token.DOT:       precMember,
	token.OPT_CHAIN: precMember,
}

// Parser holds state for parsing a token stream into an AST.
type Parser struct {
	filename      string
	tokens        []token.Token
	pos           int
	diags         []diagnostic.Diagnostic
	matchArmAhead []int
}

// New creates a new Parser for the given token stream.
func New(filename string, tokens []token.Token) *Parser {
	return &Parser{
		filename: filename,
		tokens:   tokens,
		pos:      0,
	}
}

// current returns the token at the current position.
func (p *Parser) current() token.Token {
	if p.pos < len(p.tokens) {
		return p.tokens[p.pos]
	}
	return token.Token{Kind: token.EOF}
}

func isNameKind(k token.Kind) bool {
	switch k {
	case token.IDENT, token.REDLINE, token.TOOL, token.APPROVE, token.AGENT:
		return true
	default:
		return false
	}
}

func (p *Parser) eatName() token.Token {
	if isNameKind(p.current().Kind) {
		return p.advance()
	}
	cur := p.current()
	p.errorf(cur.Pos, "expected identifier, got %v (%q)", cur.Kind, cur.Literal)
	p.advance()
	return cur
}

// peek returns the token one position ahead.
func (p *Parser) peek() token.Token {
	if p.pos+1 < len(p.tokens) {
		return p.tokens[p.pos+1]
	}
	return token.Token{Kind: token.EOF}
}

// advance moves to the next token and returns the previous one.
func (p *Parser) advance() token.Token {
	tok := p.current()
	p.pos++
	return tok
}

// check returns true if the current token is of the given kind.
func (p *Parser) check(k token.Kind) bool {
	return p.current().Kind == k
}

// eat advances if the current token matches and returns it; otherwise emits an error.
func (p *Parser) eat(k token.Kind) token.Token {
	if p.check(k) {
		return p.advance()
	}
	cur := p.current()
	p.errorf(cur.Pos, "expected %v, got %v (%q)", k, cur.Kind, cur.Literal)
	p.advance() // always advance to prevent infinite loops
	return cur
}

// errorf records a parse error diagnostic.
func (p *Parser) errorf(pos token.Position, format string, args ...any) {
	p.diags = append(p.diags, diagnostic.Errorf(pos, format, args...).WithCode(diagnostic.ParseError))
}

// sync advances past tokens until a top-level declaration keyword or EOF is found.
func (p *Parser) sync() {
	for {
		switch p.current().Kind {
		case token.FN, token.TYPE, token.ENUM, token.CONSTRAINT,
			token.MODULE, token.EXPOSE, token.USE, token.AT, token.ASYNC, token.REDLINE, token.TOOL, token.APPROVE, token.AGENT, token.RBRACE, token.SEMICOLON, token.EOF:
			return
		}
		p.advance()
	}
}

// isTopLevelKeyword returns true if the token starts a top-level construct.
func isTopLevelKeyword(k token.Kind) bool {
	switch k {
	case token.FN, token.TYPE, token.ENUM, token.CONSTRAINT,
		token.MODULE, token.EXPOSE, token.USE, token.AT, token.ASYNC, token.REDLINE, token.TOOL, token.APPROVE, token.AGENT, token.EOF:
		return true
	}
	return false
}

// ParseFile parses a full Splash file and returns the AST and any diagnostics.
func (p *Parser) ParseFile() (*ast.File, []diagnostic.Diagnostic) {
	file := &ast.File{}

	// collect any annotations that precede the module declaration
	var moduleAnnots []ast.Annotation
	for p.check(token.AT) {
		moduleAnnots = append(moduleAnnots, p.parseAnnotation())
	}

	// module declaration (required, must come first)
	if p.check(token.MODULE) {
		file.Module = p.parseModuleDecl()
		if file.Module != nil {
			file.Module.Annotations = moduleAnnots
		}
	} else if len(moduleAnnots) > 0 {
		// annotations were collected but no module keyword followed
		for _, ann := range moduleAnnots {
			p.errorf(ann.Pos, "annotation before non-module declaration")
		}
	}

	// expose list
	if p.check(token.EXPOSE) {
		file.Exposes = p.parseExposeList()
	}

	// use declarations
	for p.check(token.USE) {
		file.Uses = append(file.Uses, p.parseUseDecl())
	}

	// top-level declarations
	for !p.check(token.EOF) {
		decl := p.parseTopLevelDecl()
		if decl != nil {
			file.Declarations = append(file.Declarations, decl)
		}
	}

	return file, p.diags
}

// parseModuleDecl parses: module <name>
func (p *Parser) parseModuleDecl() *ast.ModuleDecl {
	pos := p.current().Pos
	p.eat(token.MODULE)
	name := p.eatName()
	return &ast.ModuleDecl{
		Name:     name.Literal,
		Position: pos,
	}
}

// parseExposeList parses: expose name1, name2, ...
func (p *Parser) parseExposeList() []string {
	p.eat(token.EXPOSE)
	var names []string
	for {
		if !isNameKind(p.current().Kind) {
			break
		}
		names = append(names, p.advance().Literal)
		if !p.check(token.COMMA) {
			break
		}
		p.advance() // consume comma
	}
	return names
}

// parseUseDecl parses: use path/to/module [as alias]
func (p *Parser) parseUseDecl() *ast.UseDecl {
	pos := p.current().Pos
	p.eat(token.USE)

	// path is slash-separated identifiers
	var parts []string
	if isNameKind(p.current().Kind) {
		parts = append(parts, p.advance().Literal)
		for p.check(token.SLASH) {
			p.advance() // consume /
			if isNameKind(p.current().Kind) {
				parts = append(parts, p.advance().Literal)
			}
		}
	}
	path := strings.Join(parts, "/")

	var alias string
	if isNameKind(p.current().Kind) && p.current().Literal == "as" {
		p.advance() // consume "as"
		if isNameKind(p.current().Kind) {
			alias = p.advance().Literal
		}
	}

	return &ast.UseDecl{
		Path:     path,
		Alias:    alias,
		Position: pos,
	}
}

// parseTopLevelDecl parses annotations then dispatches to the right declaration parser.
func (p *Parser) parseTopLevelDecl() ast.Decl {
	// collect leading doc comment (/// lines)
	var docLines []string
	for p.check(token.DOC_COMMENT) {
		docLines = append(docLines, p.advance().Literal)
	}
	doc := strings.Join(docLines, "\n")

	// collect leading annotations
	var annots []ast.Annotation
	for p.check(token.AT) {
		annots = append(annots, p.parseDeclarationAnnotation())
	}

	switch p.current().Kind {
	case token.FN:
		return p.parseFunctionDecl(annots, false, false, doc)
	case token.ASYNC:
		isAsync, isAgent, annots := p.parseFunctionModifiers(annots)
		return p.parseFunctionDecl(annots, isAsync, isAgent, doc)
	case token.REDLINE, token.TOOL, token.APPROVE, token.AGENT:
		isAsync, isAgent, annots := p.parseFunctionModifiers(annots)
		return p.parseFunctionDecl(annots, isAsync, isAgent, doc)
	case token.TYPE:
		return p.parseTypeDecl(annots)
	case token.ENUM:
		return p.parseEnumDecl(annots)
	case token.CONSTRAINT:
		return p.parseConstraintDecl(annots)
	case token.EOF:
		return nil
	default:
		cur := p.current()
		p.errorf(cur.Pos, "unexpected token %q at top level", cur.Literal)
		before := p.pos
		p.sync()
		if p.pos == before {
			p.advance() // sync didn't move; force past the stuck token
		}
		return nil
	}
}

// parseAnnotation parses: @name or @name(key: value, ...)
func (p *Parser) parseAnnotation() ast.Annotation {
	pos := p.current().Pos
	p.eat(token.AT)

	nameTok := p.current()
	if nameTok.Kind == token.EOF {
		p.errorf(nameTok.Pos, "expected annotation name, got EOF")
		return ast.Annotation{Args: map[string]ast.Expr{}, Pos: pos}
	}
	p.advance()

	kind, ok := ast.LookupAnnotation(nameTok.Literal)
	if !ok {
		p.errorf(nameTok.Pos, "unknown annotation %q", nameTok.Literal)
	}

	args := p.parseAnnotationArgs(kind)
	if kind == ast.AnnotReason && len(args) == 0 && p.check(token.STRING) {
		lit := p.advance()
		args["value"] = &ast.StringLiteral{Value: lit.Literal, Position: lit.Pos}
	}

	return ast.Annotation{
		Kind: kind,
		Args: args,
		Pos:  pos,
	}
}

func (p *Parser) parseDeclarationAnnotation() ast.Annotation {
	annotation := p.parseAnnotation()
	if annotation.Kind == ast.AnnotContainment {
		p.errorf(annotation.Pos, "@containment only applies to a module declaration")
	}
	return annotation
}

func (p *Parser) parseAnnotationArgs(kind ast.AnnotationKind) map[string]ast.Expr {
	args := map[string]ast.Expr{}
	if p.check(token.LPAREN) {
		p.advance() // consume (
		for !p.check(token.RPAREN) && !p.check(token.EOF) {
			keyTok := p.eatName()
			p.eat(token.COLON)
			val := p.parseExpr(precLowest)
			if kind == ast.AnnotSandbox {
				if keyTok.Literal != "allow" && keyTok.Literal != "deny" {
					p.errorf(keyTok.Pos, "unknown @sandbox argument %q", keyTok.Literal)
				} else if _, duplicate := args[keyTok.Literal]; duplicate {
					p.errorf(keyTok.Pos, "duplicate @sandbox argument %q", keyTok.Literal)
				}
			}
			if kind == ast.AnnotContainment {
				if _, duplicate := args[keyTok.Literal]; duplicate {
					p.errorf(keyTok.Pos, "duplicate @containment argument %q", keyTok.Literal)
				}
			}
			args[keyTok.Literal] = val
			if !p.check(token.COMMA) {
				break
			}
			p.advance() // consume ,
		}
		p.eat(token.RPAREN)
	}
	return args
}

func popReasonAnnotation(annots []ast.Annotation) (string, []ast.Annotation) {
	for i := len(annots) - 1; i >= 0; i-- {
		if annots[i].Kind != ast.AnnotReason {
			continue
		}
		if lit, ok := annots[i].Args["value"].(*ast.StringLiteral); ok {
			out := append([]ast.Annotation{}, annots[:i]...)
			out = append(out, annots[i+1:]...)
			return lit.Value, out
		}
		break
	}
	return "", annots
}

func (p *Parser) parseFunctionModifiers(annots []ast.Annotation) (bool, bool, []ast.Annotation) {
	isAsync := false
	isAgent := false
	for {
		switch p.current().Kind {
		case token.ASYNC:
			p.advance()
			isAsync = true
		case token.REDLINE:
			pos := p.current().Pos
			p.advance()
			args := p.parseAnnotationArgs(ast.AnnotRedline)
			if reason, rest := popReasonAnnotation(annots); reason != "" {
				annots = rest
				if len(args) == 0 {
					args = map[string]ast.Expr{}
				}
				if _, ok := args["reason"]; !ok {
					args["reason"] = &ast.StringLiteral{Value: reason, Position: pos}
				}
			}
			annots = append(annots, ast.Annotation{Kind: ast.AnnotRedline, Args: args, Pos: pos})
		case token.TOOL:
			annots = append(annots, ast.Annotation{Kind: ast.AnnotTool, Args: map[string]ast.Expr{}, Pos: p.current().Pos})
			p.advance()
		case token.APPROVE:
			annots = append(annots, ast.Annotation{Kind: ast.AnnotApprove, Args: map[string]ast.Expr{}, Pos: p.current().Pos})
			p.advance()
		case token.AGENT:
			p.advance()
			isAgent = true
		default:
			return isAsync, isAgent, annots
		}
	}
}

// parseFunctionDecl parses: fn name[<TypeParams>](params) [needs Effects] [-> ReturnType] Block
func (p *Parser) parseFunctionDecl(annots []ast.Annotation, isAsync bool, isAgent bool, doc string) *ast.FunctionDecl {
	pos := p.current().Pos
	p.eat(token.FN)

	name := p.eatName()

	// optional type params
	typeParams := p.parseTypeParams()

	// params
	p.eat(token.LPAREN)
	params := p.parseParams()
	p.eat(token.RPAREN)

	// optional needs clause (effects come before return type)
	var effects []ast.EffectExpr
	if p.check(token.NEEDS) {
		effects = p.parseEffects()
	}
	if isAgent && !hasEffect(effects, "Agent") {
		effects = append(effects, ast.EffectExpr{Name: "Agent", Pos: pos})
	}

	// optional return type
	var returnType ast.TypeExpr
	if p.check(token.ARROW) {
		p.advance() // consume ->
		returnType = p.parseTypeExpr()
	}

	// body
	body := p.parseBlockStmt()

	return &ast.FunctionDecl{
		Doc:         doc,
		Name:        name.Literal,
		TypeParams:  typeParams,
		Params:      params,
		ReturnType:  returnType,
		Effects:     effects,
		Body:        body,
		Annotations: annots,
		IsAsync:     isAsync,
		Position:    pos,
	}
}

func hasEffect(effects []ast.EffectExpr, name string) bool {
	for _, effect := range effects {
		if effect.Name == name {
			return true
		}
	}
	return false
}

// parseTypeParams parses optional generic type parameters: <T, U: Constraint>
func (p *Parser) parseTypeParams() []ast.TypeParam {
	if !p.check(token.LT) {
		return nil
	}
	p.advance() // consume <

	var params []ast.TypeParam
	for !p.check(token.GT) && !p.check(token.EOF) {
		pos := p.current().Pos
		name := p.eatName()
		var constraints []string
		if p.check(token.COLON) {
			p.advance() // consume :
			constraints = append(constraints, p.eatName().Literal)
			for p.check(token.PLUS) {
				p.advance()
				constraints = append(constraints, p.eatName().Literal)
			}
		}
		params = append(params, ast.TypeParam{
			Name:        name.Literal,
			Constraints: constraints,
			Pos:         pos,
		})
		if !p.check(token.COMMA) {
			break
		}
		p.advance()
	}
	p.eat(token.GT)
	return params
}

// parseParams parses a comma-separated list of function parameters.
func (p *Parser) parseParams() []ast.Param {
	var params []ast.Param
	for !p.check(token.RPAREN) && !p.check(token.EOF) {
		param := p.parseParam()
		params = append(params, param)
		if !p.check(token.COMMA) {
			break
		}
		p.advance()
	}
	return params
}

// parseParam parses a single parameter: [...]name: Type [= default]
func (p *Parser) parseParam() ast.Param {
	// collect leading doc comment
	var docLines []string
	for p.check(token.DOC_COMMENT) {
		docLines = append(docLines, p.advance().Literal)
	}
	doc := strings.Join(docLines, "\n")

	pos := p.current().Pos
	variadic := false
	if p.check(token.DOT) && p.peek().Kind == token.DOT {
		// variadic: ...name
		p.advance()
		p.advance()
		if p.check(token.DOT) {
			p.advance()
		}
		variadic = true
	}

	name := p.eatName()
	p.eat(token.COLON)
	typ := p.parseTypeExpr()

	var def ast.Expr
	if p.check(token.ASSIGN) {
		p.advance()
		def = p.parseExpr(precLowest)
	}

	return ast.Param{
		Doc:      doc,
		Name:     name.Literal,
		Type:     typ,
		Default:  def,
		Variadic: variadic,
		Pos:      pos,
	}
}

// parseEffects parses: needs Effect1, Effect2.sub, ...
func (p *Parser) parseEffects() []ast.EffectExpr {
	p.eat(token.NEEDS)
	var effects []ast.EffectExpr
	for {
		pos := p.current().Pos
		nameTok := p.eatName()
		name := nameTok.Literal
		// optional dotted suffix: DB.read, DB.admin
		for p.check(token.DOT) {
			p.advance()
			sub := p.eatName()
			name = name + "." + sub.Literal
		}
		effects = append(effects, ast.EffectExpr{Name: name, Pos: pos})
		if !p.check(token.COMMA) {
			break
		}
		p.advance()
	}
	return effects
}

// parseTypeExpr parses a type expression.
func (p *Parser) parseTypeExpr() ast.TypeExpr {
	pos := p.current().Pos

	// fn type: fn(A, B) -> C
	if p.check(token.FN) {
		p.advance()
		p.eat(token.LPAREN)
		var paramTypes []ast.TypeExpr
		for !p.check(token.RPAREN) && !p.check(token.EOF) {
			paramTypes = append(paramTypes, p.parseTypeExpr())
			if !p.check(token.COMMA) {
				break
			}
			p.advance()
		}
		p.eat(token.RPAREN)
		var ret ast.TypeExpr
		if p.check(token.ARROW) {
			p.advance()
			ret = p.parseTypeExpr()
		}
		return &ast.FnTypeExpr{
			Params:     paramTypes,
			ReturnType: ret,
			Position:   pos,
		}
	}

	// named type (possibly with generics)
	name := p.parseQualifiedIdent()
	var typeArgs []ast.TypeExpr
	if p.check(token.LT) {
		p.advance()
		if p.check(token.GT) {
			p.errorf(p.current().Pos, "type application requires at least one type argument")
		}
		for !p.check(token.GT) && !p.check(token.EOF) {
			typeArgs = append(typeArgs, p.parseTypeExpr())
			if !p.check(token.COMMA) {
				break
			}
			p.advance()
		}
		p.eat(token.GT)
	}
	var te ast.TypeExpr = &ast.NamedTypeExpr{
		Name:     name,
		TypeArgs: typeArgs,
		Position: pos,
	}

	// optional type: T?
	for p.check(token.QUESTION) {
		qpos := p.current().Pos
		p.advance()
		te = &ast.OptionalTypeExpr{Inner: te, Position: qpos}
	}

	return te
}

// parseTypeDecl parses: type Name [<TypeParams>] { fields }
func (p *Parser) parseTypeDecl(annots []ast.Annotation) *ast.TypeDecl {
	pos := p.current().Pos
	p.eat(token.TYPE)
	name := p.eatName()
	typeParams := p.parseTypeParams()

	p.eat(token.LBRACE)
	var fields []ast.FieldDecl
	for !p.check(token.RBRACE) && !p.check(token.EOF) {
		// collect field annotations
		var fieldAnnots []ast.Annotation
		for p.check(token.AT) {
			fieldAnnots = append(fieldAnnots, p.parseDeclarationAnnotation())
		}

		fieldPos := p.current().Pos
		fieldName := p.eatName()
		p.eat(token.COLON)
		fieldType := p.parseTypeExpr()

		var def ast.Expr
		if p.check(token.ASSIGN) {
			p.advance()
			def = p.parseExpr(precLowest)
		}

		fields = append(fields, ast.FieldDecl{
			Name:        fieldName.Literal,
			Type:        fieldType,
			Default:     def,
			Annotations: fieldAnnots,
			Position:    fieldPos,
		})
	}
	p.eat(token.RBRACE)

	return &ast.TypeDecl{
		Name:        name.Literal,
		TypeParams:  typeParams,
		Fields:      fields,
		Annotations: annots,
		Position:    pos,
	}
}

// parseEnumDecl parses: enum Name { variant1 variant2(Type) ... }
func (p *Parser) parseEnumDecl(annots []ast.Annotation) *ast.EnumDecl {
	pos := p.current().Pos
	p.eat(token.ENUM)
	name := p.eatName()

	p.eat(token.LBRACE)
	var variants []ast.EnumVariant
	for !p.check(token.RBRACE) && !p.check(token.EOF) {
		vpos := p.current().Pos
		vname := p.eatName()
		var payload ast.TypeExpr
		if p.check(token.LPAREN) {
			p.advance()
			payload = p.parseTypeExpr()
			p.eat(token.RPAREN)
		}
		variants = append(variants, ast.EnumVariant{
			Name:    vname.Literal,
			Payload: payload,
			Pos:     vpos,
		})
	}
	p.eat(token.RBRACE)

	return &ast.EnumDecl{
		Name:        name.Literal,
		Variants:    variants,
		Annotations: annots,
		Position:    pos,
	}
}

// parseConstraintDecl parses: constraint Name [<TypeParams>] { methods }
func (p *Parser) parseConstraintDecl(annots []ast.Annotation) *ast.ConstraintDecl {
	pos := p.current().Pos
	p.eat(token.CONSTRAINT)
	name := p.eatName()
	typeParams := p.parseTypeParams()

	p.eat(token.LBRACE)
	var methods []ast.ConstraintMethod
	for !p.check(token.RBRACE) && !p.check(token.EOF) {
		mpos := p.current().Pos
		isStatic := false
		if p.check(token.STATIC) {
			p.advance()
			isStatic = true
		}
		p.eat(token.FN)
		mname := p.eatName()
		p.eat(token.LPAREN)
		params := p.parseParams()
		p.eat(token.RPAREN)

		var retType ast.TypeExpr
		if p.check(token.ARROW) {
			p.advance()
			retType = p.parseTypeExpr()
		}

		methods = append(methods, ast.ConstraintMethod{
			Name:       mname.Literal,
			Params:     params,
			ReturnType: retType,
			IsStatic:   isStatic,
			Pos:        mpos,
		})
	}
	p.eat(token.RBRACE)

	return &ast.ConstraintDecl{
		Name:        name.Literal,
		TypeParams:  typeParams,
		Methods:     methods,
		Annotations: annots,
		Position:    pos,
	}
}

// parseBlockStmt parses: { stmts }
func (p *Parser) parseBlockStmt() *ast.BlockStmt {
	pos := p.current().Pos
	p.eat(token.LBRACE)

	var stmts []ast.Stmt
	for !p.check(token.RBRACE) && !p.check(token.EOF) {
		s := p.parseStmt()
		if s != nil {
			stmts = append(stmts, s)
		}
	}
	p.eat(token.RBRACE)

	return &ast.BlockStmt{
		Stmts:    stmts,
		Position: pos,
	}
}

// parseStmt parses a single statement.
func (p *Parser) parseStmt() ast.Stmt {
	// consume optional semicolons
	for p.check(token.SEMICOLON) {
		p.advance()
	}

	switch p.current().Kind {
	case token.RETURN:
		return p.parseReturnStmt()
	case token.LET:
		return p.parseLetStmt()
	case token.IF:
		return p.parseIfStmt()
	case token.GUARD:
		return p.parseGuardStmt()
	case token.FOR:
		return p.parseForStmt()
	case token.RBRACE, token.EOF:
		return nil
	default:
		return p.parseExprOrAssignStmt()
	}
}

func (p *Parser) parseReturnStmt() *ast.ReturnStmt {
	pos := p.current().Pos
	p.eat(token.RETURN)
	var val ast.Expr
	if !p.check(token.RBRACE) && !p.check(token.SEMICOLON) && !p.check(token.EOF) {
		val = p.parseExpr(precLowest)
	}
	return &ast.ReturnStmt{Value: val, Position: pos}
}

func (p *Parser) parseLetStmt() *ast.LetStmt {
	pos := p.current().Pos
	p.eat(token.LET)
	name := p.eatName()

	var typ ast.TypeExpr
	if p.check(token.COLON) {
		p.advance()
		typ = p.parseTypeExpr()
	}

	p.eat(token.ASSIGN)
	val := p.parseExpr(precLowest)

	return &ast.LetStmt{
		Name:     name.Literal,
		Type:     typ,
		Value:    val,
		Position: pos,
	}
}

func (p *Parser) parseIfStmt() *ast.IfStmt {
	pos := p.current().Pos
	p.eat(token.IF)
	cond := p.parseExpr(precLowest)
	then := p.parseBlockStmt()

	var elseBranch ast.Stmt
	if p.check(token.ELSE) {
		p.advance()
		if p.check(token.IF) {
			elseBranch = p.parseIfStmt()
		} else {
			elseBranch = p.parseBlockStmt()
		}
	}

	return &ast.IfStmt{
		Cond:     cond,
		Then:     then,
		Else:     elseBranch,
		Position: pos,
	}
}

func (p *Parser) parseGuardStmt() *ast.GuardStmt {
	pos := p.current().Pos
	p.eat(token.GUARD)
	cond := p.parseExpr(precLowest)
	p.eat(token.ELSE)
	els := p.parseBlockStmt()
	return &ast.GuardStmt{Cond: cond, Else: els, Position: pos}
}

func (p *Parser) parseForStmt() *ast.ForStmt {
	pos := p.current().Pos
	p.eat(token.FOR)
	binding := p.eatName()
	p.eat(token.IN)
	iter := p.parseExpr(precLowest)
	body := p.parseBlockStmt()
	return &ast.ForStmt{
		Binding:  binding.Literal,
		Iter:     iter,
		Body:     body,
		Position: pos,
	}
}

// parseExprOrAssignStmt parses an expression statement or assignment.
func (p *Parser) parseExprOrAssignStmt() ast.Stmt {
	pos := p.current().Pos
	expr := p.parseExpr(precLowest)

	if p.check(token.ASSIGN) {
		p.advance()
		val := p.parseExpr(precLowest)
		return &ast.AssignStmt{Target: expr, Value: val, Position: pos}
	}

	return &ast.ExprStmt{Expr: expr, Position: pos}
}

// parseExpr implements Pratt (top-down operator precedence) parsing.
func (p *Parser) parseExpr(minPrec precedence) ast.Expr {
	return p.parseExprInContext(minPrec, false)
}

func (p *Parser) parseExprInContext(minPrec precedence, matchSubject bool) ast.Expr {
	left := p.parsePrefix(matchSubject)

	for {
		cur := p.current()
		prec, ok := tokenPrecedence[cur.Kind]
		if !ok || prec <= minPrec {
			break
		}

		switch cur.Kind {
		case token.DOT, token.OPT_CHAIN:
			left = p.parseMemberExpr(left)
		case token.LPAREN:
			left = p.parseCallExpr(left, nil)
		case token.LBRACKET:
			left = p.parseIndexExpr(left)
		case token.NULL_COAL:
			left = p.parseNullCoalesceExpr(left, matchSubject)
		case token.ASSIGN:
			// assignment handled at statement level; treat as right-assoc binary
			p.advance()
			right := p.parseExprInContext(prec-1, matchSubject)
			left = &ast.BinaryExpr{Left: left, Op: cur.Kind, Right: right, Position: cur.Pos}
		case token.LT:
			if p.isGenericCallAhead() {
				// Generic call: callee<TypeArgs>(args)
				p.advance() // past <
				var typeArgs []ast.TypeExpr
				for !p.check(token.GT) && !p.check(token.EOF) {
					typeArgs = append(typeArgs, p.parseTypeExpr())
					if !p.check(token.COMMA) {
						break
					}
					p.advance()
				}
				p.eat(token.GT)
				left = p.parseCallExpr(left, typeArgs)
			} else {
				// Comparison: left < right
				p.advance()
				right := p.parseExprInContext(prec, matchSubject)
				left = &ast.BinaryExpr{Left: left, Op: cur.Kind, Right: right, Position: cur.Pos}
			}
		default:
			p.advance()
			// The Pratt loop already stops at equal precedence.
			right := p.parseExprInContext(prec, matchSubject)
			left = &ast.BinaryExpr{Left: left, Op: cur.Kind, Right: right, Position: cur.Pos}
		}
	}

	return left
}

// parsePrefix parses a prefix expression (literal, ident, unary op, grouped).
func (p *Parser) parsePrefix(matchSubject bool) ast.Expr {
	cur := p.current()
	switch cur.Kind {
	case token.INT:
		p.advance()
		v, err := strconv.ParseInt(cur.Literal, 10, 64)
		if err != nil {
			p.errorf(cur.Pos, "integer literal is outside the signed 64-bit range")
		}
		return &ast.IntLiteral{Value: v, Position: cur.Pos}

	case token.FLOAT:
		p.advance()
		v, _ := strconv.ParseFloat(cur.Literal, 64)
		return &ast.FloatLiteral{Value: v, Position: cur.Pos}

	case token.STRING:
		p.advance()
		// strip surrounding quotes
		s := cur.Literal
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			s = s[1 : len(s)-1]
		}
		return &ast.StringLiteral{Value: s, Position: cur.Pos}

	case token.TRUE:
		p.advance()
		return &ast.BoolLiteral{Value: true, Position: cur.Pos}

	case token.FALSE:
		p.advance()
		return &ast.BoolLiteral{Value: false, Position: cur.Pos}

	case token.NONE:
		p.advance()
		return &ast.NoneLiteral{Position: cur.Pos}

	case token.IDENT, token.TOOL, token.APPROVE, token.AGENT:
		// Struct literal: TypeName { field: expr, ... }
		if p.isStructLiteralAhead(matchSubject) {
			return p.parseStructLiteral()
		}
		p.advance()
		return &ast.Ident{Name: cur.Literal, Position: cur.Pos}

	case token.BANG, token.MINUS:
		p.advance()
		// The minimum signed Int has a magnitude that cannot be represented
		// as a positive Int literal. Consume it together with the minus sign.
		if cur.Kind == token.MINUS && p.check(token.INT) &&
			strings.TrimLeft(p.current().Literal, "0") == "9223372036854775808" {
			p.advance()
			return &ast.IntLiteral{Value: -1 << 63, Position: cur.Pos}
		}
		operand := p.parseExprInContext(precUnary, matchSubject)
		return &ast.UnaryExpr{Op: cur.Kind, Operand: operand, Position: cur.Pos}

	case token.LPAREN:
		p.advance()
		inner := p.parseExpr(precLowest)
		p.eat(token.RPAREN)
		return inner

	case token.LBRACKET:
		return p.parseListLiteral()

	case token.MATCH:
		return p.parseMatchExpr()

	default:
		p.errorf(cur.Pos, "unexpected token %q in expression", cur.Literal)
		p.advance()
		return &ast.Ident{Name: "_error_", Position: cur.Pos}
	}
}

func (p *Parser) parseMemberExpr(obj ast.Expr) ast.Expr {
	tok := p.advance()
	optional := tok.Kind == token.OPT_CHAIN
	member := p.eatName()
	return &ast.MemberExpr{
		Object:   obj,
		Member:   member.Literal,
		Optional: optional,
		Position: tok.Pos,
	}
}

func (p *Parser) parseCallExpr(callee ast.Expr, typeArgs []ast.TypeExpr) ast.Expr {
	pos := p.current().Pos
	p.eat(token.LPAREN)
	var args []ast.Expr
	for !p.check(token.RPAREN) && !p.check(token.EOF) {
		args = append(args, p.parseExpr(precLowest))
		if !p.check(token.COMMA) {
			break
		}
		p.advance()
	}
	close := p.eat(token.RPAREN)
	var end token.Position
	if close.Kind == token.RPAREN {
		end = close.Pos
		end.Column++
		end.Offset++
	}
	return &ast.CallExpr{Callee: callee, Args: args, TypeArgs: typeArgs, Position: pos, End: end}
}

// isGenericCallAhead returns true if the token sequence from the current position
// matches a generic call's type-argument list: < TypeIdent[?] [, TypeIdent[?]]* > (
// This scan is non-mutating — it reads p.tokens by index without changing p.pos.
// Note: nested generic type args (e.g. Result<T, E>) are not recognized by this scan;
// extend it if nested generics are needed.
func (p *Parser) isGenericCallAhead() bool {
	i := p.pos
	if i >= len(p.tokens) || p.tokens[i].Kind != token.LT {
		return false
	}
	i++ // past <
	if i >= len(p.tokens) || !isNameKind(p.tokens[i].Kind) {
		return false
	}
	i++ // past first type arg ident
	// optional ? for optional type (e.g. <Foo?>)
	if i < len(p.tokens) && p.tokens[i].Kind == token.QUESTION {
		i++
	}
	// optional comma-separated additional type args
	for i < len(p.tokens) && p.tokens[i].Kind == token.COMMA {
		i++ // past comma
		if i >= len(p.tokens) || !isNameKind(p.tokens[i].Kind) {
			return false
		}
		i++ // past type arg ident
		if i < len(p.tokens) && p.tokens[i].Kind == token.QUESTION {
			i++
		}
	}
	// must be > then (
	if i >= len(p.tokens) || p.tokens[i].Kind != token.GT {
		return false
	}
	i++
	return i < len(p.tokens) && p.tokens[i].Kind == token.LPAREN
}

func (p *Parser) parseIndexExpr(obj ast.Expr) ast.Expr {
	pos := p.current().Pos
	p.advance() // consume [
	idx := p.parseExpr(precLowest)
	p.eat(token.RBRACKET)
	return &ast.IndexExpr{Object: obj, Index: idx, Position: pos}
}

func (p *Parser) parseNullCoalesceExpr(left ast.Expr, matchSubject bool) ast.Expr {
	pos := p.current().Pos
	p.advance() // consume ??
	right := p.parseExprInContext(precAdd-1, matchSubject)
	return &ast.NullCoalesceExpr{Left: left, Right: right, Position: pos}
}

func (p *Parser) parseStructLiteral() *ast.StructLiteral {
	pos := p.current().Pos
	typeName := p.parseQualifiedIdent()
	p.eat(token.LBRACE)
	var fields []ast.StructField
	for !p.check(token.RBRACE) && !p.check(token.EOF) {
		fpos := p.current().Pos
		name := p.eatName()
		p.eat(token.COLON)
		val := p.parseExpr(precLowest)
		fields = append(fields, ast.StructField{Name: name.Literal, Value: val, Pos: fpos})
		if !p.check(token.COMMA) {
			break
		}
		p.advance()
	}
	p.eat(token.RBRACE)
	return &ast.StructLiteral{TypeName: typeName, Fields: fields, Position: pos}
}

func (p *Parser) parseQualifiedIdent() string {
	name := p.eatName().Literal
	for p.check(token.DOT) && isNameKind(p.peek().Kind) {
		p.advance()
		name += "." + p.eatName().Literal
	}
	return name
}

func (p *Parser) isStructLiteralAhead(matchSubject bool) bool {
	name := p.pos
	if p.peek().Kind == token.DOT && name+2 < len(p.tokens) && isNameKind(p.tokens[name+2].Kind) {
		name += 2
	}
	brace := name + 1
	if brace+1 >= len(p.tokens) || !startsUpper(p.tokens[name].Literal) || p.tokens[brace].Kind != token.LBRACE {
		return false
	}
	// A nonempty record literal starts with a field and colon. Match arms
	// can follow a qualified constructor without being part of it.
	first := p.tokens[brace+1].Kind
	if first == token.RBRACE && matchSubject {
		// An empty record subject has a separate arm block, possibly
		// after a postfix or operator continues the subject expression.
		if brace+2 >= len(p.tokens) {
			return false
		}
		following := p.tokens[brace+2].Kind
		_, continues := tokenPrecedence[following]
		return following == token.LBRACE || continues && p.hasFollowingMatchArmBlock(brace+2)
	}
	return first == token.RBRACE ||
		isNameKind(first) && brace+2 < len(p.tokens) && p.tokens[brace+2].Kind == token.COLON
}

// An empty block followed by an operator belongs to the subject only when a
// separate arm block can follow at this delimiter depth. Index the token
// stream once so nested expressions need no speculative reparsing.
func (p *Parser) hasFollowingMatchArmBlock(start int) bool {
	if p.matchArmAhead == nil {
		ends := make([]int, len(p.tokens))
		var opens []int
		for index, tok := range p.tokens {
			var expected token.Kind
			switch tok.Kind {
			case token.LPAREN, token.LBRACKET, token.LBRACE:
				opens = append(opens, index)
				continue
			case token.RPAREN:
				expected = token.LPAREN
			case token.RBRACKET:
				expected = token.LBRACKET
			case token.RBRACE:
				expected = token.LBRACE
			default:
				continue
			}
			if len(opens) != 0 {
				open := opens[len(opens)-1]
				opens = opens[:len(opens)-1]
				if p.tokens[open].Kind == expected {
					ends[open] = index + 1
				}
			}
		}
		// Use one-based token indices so zero means there is no arm block.
		ahead := make([]int, len(p.tokens)+1)
		for index := len(p.tokens) - 1; index >= 0; index-- {
			switch p.tokens[index].Kind {
			case token.RPAREN, token.RBRACKET, token.RBRACE, token.COMMA, token.SEMICOLON,
				token.FAT_ARROW, token.EOF, token.LET, token.RETURN, token.ELSE, token.FN:
				continue
			case token.LPAREN, token.LBRACKET:
				if ends[index] != 0 {
					ahead[index] = ahead[ends[index]]
				}
			case token.MATCH:
				if arms := ahead[index+1]; arms != 0 && ends[arms-1] != 0 {
					ahead[index] = ahead[ends[arms-1]]
				}
			case token.LBRACE:
				// Record initializers begin with a field and colon.
				if index+2 < len(p.tokens) && isNameKind(p.tokens[index+1].Kind) && p.tokens[index+2].Kind == token.COLON {
					if ends[index] != 0 {
						ahead[index] = ahead[ends[index]]
					}
					continue
				}
				end := ends[index]
				if index > 0 && end > 0 && end < len(p.tokens) && p.tokens[index+1].Kind == token.RBRACE &&
					startsUpper(p.tokens[index-1].Literal) && ahead[end] != 0 {
					following := p.tokens[end].Kind
					_, continues := tokenPrecedence[following]
					if following == token.LBRACE || continues {
						ahead[index] = ahead[end]
						continue
					}
				}
				ahead[index] = index + 1
			default:
				ahead[index] = ahead[index+1]
			}
		}
		p.matchArmAhead = ahead
	}
	return p.matchArmAhead[start] != 0
}

func startsUpper(s string) bool {
	if len(s) == 0 {
		return false
	}
	return s[0] >= 'A' && s[0] <= 'Z'
}

func (p *Parser) parseListLiteral() *ast.ListLiteral {
	pos := p.current().Pos
	p.eat(token.LBRACKET)
	var elems []ast.Expr
	for !p.check(token.RBRACKET) && !p.check(token.EOF) {
		elems = append(elems, p.parseExpr(precLowest))
		if !p.check(token.COMMA) {
			break
		}
		p.advance()
	}
	p.eat(token.RBRACKET)
	return &ast.ListLiteral{Elements: elems, Position: pos}
}

func (p *Parser) parseMatchExpr() *ast.MatchExpr {
	pos := p.current().Pos
	p.eat(token.MATCH)
	subject := p.parseExprInContext(precLowest, true)
	p.eat(token.LBRACE)
	var arms []ast.MatchArm
	for !p.check(token.RBRACE) && !p.check(token.EOF) {
		apos := p.current().Pos
		pat := p.parseExpr(precLowest)
		p.eat(token.FAT_ARROW)
		body := p.parseExpr(precLowest)
		arms = append(arms, ast.MatchArm{Pattern: pat, Body: body, Pos: apos})
		if p.check(token.COMMA) {
			p.advance()
		}
	}
	p.eat(token.RBRACE)
	return &ast.MatchExpr{Subject: subject, Arms: arms, Position: pos}
}
