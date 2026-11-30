package ast

import "gosplash.dev/splash/internal/token"

type Node interface {
	Pos() token.Position
	String() string
}

type Decl interface {
	Node
	declNode()
}

type Expr interface {
	Node
	exprNode()
}

type Stmt interface {
	Node
	stmtNode()
}

type File struct {
	Module       *ModuleDecl
	Exposes      []string
	Uses         []*UseDecl
	Declarations []Decl
	Position     token.Position
	SourcePath   string
	// DeclarationSpans correspond to Declarations and use lexer rune offsets.
	DeclarationSpans []SourceSpan
}

// SourceSpan is a half-open interval in the parsed source.
type SourceSpan struct{ Start, End int }

func (f *File) Pos() token.Position { return f.Position }
func (f *File) String() string      { return "File" }
