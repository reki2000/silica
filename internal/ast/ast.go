// Package ast defines the Abstract Syntax Tree nodes for Silica v0.2 and v0.3.
package ast

import "silica/internal/span"

// Node is implemented by all AST nodes.
type Node interface {
	NodeSpan() span.Span
}

// Decl is implemented by all top-level declarations.
type Decl interface {
	Node
	declNode()
}

// TypeExpr is implemented by all type syntax nodes.
type TypeExpr interface {
	Node
	typeNode()
}

// Stmt is implemented by all statement nodes.
type Stmt interface {
	Node
	stmtNode()
}

// Expr is implemented by all expression nodes.
type Expr interface {
	Node
	exprNode()
}

// Pattern is implemented by all switch pattern nodes.
type Pattern interface {
	Node
	patternNode()
}

// File represents a parsed Silica source file.
type File struct {
	Package     string
	PackageSpan span.Span
	Imports     []ImportDecl
	Decls       []Decl
	Span        span.Span
}

func (f *File) NodeSpan() span.Span { return f.Span }

// ImportDecl represents `import a.b.c`.
type ImportDecl struct {
	Path []string
	Span span.Span
}

func (d *ImportDecl) NodeSpan() span.Span { return d.Span }

// Attr represents a declaration attribute such as `@repr(c)`, `@export(flutter)`, or `@interp`.
type Attr struct {
	Name string
	Args []Expr
	Span span.Span
}

func (a *Attr) NodeSpan() span.Span { return a.Span }

// ParamMode specifies the borrow/ownership mode of a parameter, view field, or call argument.
type ParamMode uint8

const (
	ModeRead ParamMode = iota
	ModeMut
	ModeMove
)

// String returns the Silica keyword representation of the parameter mode.
func (m ParamMode) String() string {
	switch m {
	case ModeRead:
		return "read"
	case ModeMut:
		return "mut"
	case ModeMove:
		return "move"
	default:
		return "read"
	}
}

// --- Top-Level Declarations ---

// ConstDecl represents `const NAME Type = expr`.
type ConstDecl struct {
	Pub   bool
	Name  string
	Type  TypeExpr
	Value Expr
	Span  span.Span
}

func (d *ConstDecl) NodeSpan() span.Span { return d.Span }
func (d *ConstDecl) declNode()           {}

// StructDecl represents `struct Name { ... }` (optionally generic, e.g. `struct Arena[T] { ... }`).
type StructDecl struct {
	Attrs      []Attr
	Pub        bool
	Name       string
	TypeParams []string
	// TypeParamTypes is nil when every parameter is a type; otherwise it is parallel to
	// TypeParams and holds the integer type of each constant parameter (`[N usize]`).
	TypeParamTypes []TypeExpr
	Fields         []FieldDecl
	Span           span.Span
}

func (d *StructDecl) NodeSpan() span.Span { return d.Span }
func (d *StructDecl) declNode()           {}

// FieldDecl represents a colon-free struct field `name Type`.
type FieldDecl struct {
	Name string
	Type TypeExpr
	Span span.Span
}

func (f *FieldDecl) NodeSpan() span.Span { return f.Span }

// EnumDecl represents `enum Name { ... }` or `error Name { ... }`.
type EnumDecl struct {
	Attrs    []Attr
	Pub      bool
	IsError  bool
	Name     string
	Variants []EnumVariant
	Span     span.Span
}

func (d *EnumDecl) NodeSpan() span.Span { return d.Span }
func (d *EnumDecl) declNode()           {}

// EnumVariant represents an enum variant `Name`, `Name(T1, T2)`, or `Name = IntLit`.
type EnumVariant struct {
	Name     string
	Payloads []TypeExpr
	Value    Expr
	HasValue bool
	Span     span.Span
}

func (v *EnumVariant) NodeSpan() span.Span { return v.Span }

// BitStructDecl represents `bitstruct Name : UnderlyingType { ... }`.
type BitStructDecl struct {
	Attrs          []Attr
	Pub            bool
	Name           string
	UnderlyingType TypeExpr
	Fields         []BitField
	Span           span.Span
}

func (d *BitStructDecl) NodeSpan() span.Span { return d.Span }
func (d *BitStructDecl) declNode()           {}

// BitField represents a field inside a bitstruct:
// `(Ident | "_") Type ("[" MSB (":" LSB)? "]")? ("=" FixedVal)?`.
// MSB == "" when `[...]` is omitted (auto-packed from MSB down to LSB).
type BitField struct {
	Name        string // field name or "_"
	Type        TypeExpr
	MSB         string
	LSB         string
	HasRange    bool
	FixedVal    string
	HasFixedVal bool
	Span        span.Span
}

func (f *BitField) NodeSpan() span.Span { return f.Span }

// ViewDecl represents `view Name of Target { ... }`.
type ViewDecl struct {
	Attrs  []Attr
	Pub    bool
	Name   string
	Target string
	Fields []ViewField
	Span   span.Span
}

func (d *ViewDecl) NodeSpan() span.Span { return d.Span }
func (d *ViewDecl) declNode()           {}

// ViewField represents `field`, `mut field`, or `mut sub as SubView`.
type ViewField struct {
	Mode    ParamMode // ModeRead or ModeMut
	Name    string
	SubView string // empty if no `as SubView`
	Span    span.Span
}

func (f *ViewField) NodeSpan() span.Span { return f.Span }

// InterfaceDecl represents `interface Name { fn ... }`.
type InterfaceDecl struct {
	Attrs   []Attr
	Pub     bool
	Name    string
	Methods []FnSig
	Span    span.Span
}

func (d *InterfaceDecl) NodeSpan() span.Span { return d.Span }
func (d *InterfaceDecl) declNode()           {}

// FnSig represents a function signature in an interface or extern block.
type FnSig struct {
	Name       string
	Params     []Param
	ReturnType TypeExpr // nil if omitted
	Span       span.Span
}

func (s *FnSig) NodeSpan() span.Span { return s.Span }

// ImplDecl represents `impl Target { ... }`, `impl Interface for Target { ... }`,
// or generic `impl[T] Target[T] { ... }` / `impl Target[T] { ... }`.
type ImplDecl struct {
	Attrs          []Attr
	Pub            bool
	TypeParams     []string
	TypeParamTypes []TypeExpr // see StructDecl.TypeParamTypes
	InterfaceName  string     // empty for inherent impl
	TargetName     string
	TargetTypeArgs []TypeArg
	Methods        []*FnDecl
	Span           span.Span
}

func (d *ImplDecl) NodeSpan() span.Span { return d.Span }
func (d *ImplDecl) declNode()           {}

// FnDecl represents a function or method declaration.
// For expression-bodied functions `fn name(...) T = expr`, Body is
// `&BlockExpr{TailExpr: expr}` and IsExprBody is true.
type FnDecl struct {
	Attrs          []Attr
	Pub            bool
	Unsafe         bool
	Name           string
	TypeParams     []string
	TypeParamTypes []TypeExpr // see StructDecl.TypeParamTypes
	Params         []Param
	ReturnType     TypeExpr // nil if omitted
	Body           *BlockExpr
	IsExprBody     bool
	Span           span.Span
}

func (d *FnDecl) NodeSpan() span.Span { return d.Span }
func (d *FnDecl) declNode()           {}

// Param represents a function parameter or `self` receiver.
type Param struct {
	Name            string
	Mode            ParamMode
	Type            TypeExpr // may be nil for `self` / `mut self`
	IsSelf          bool
	HasExplicitMode bool
	Span            span.Span
}

func (p *Param) NodeSpan() span.Span { return p.Span }

// ExternBlock represents `extern "C" { fn ... }`.
type ExternBlock struct {
	Attrs []Attr
	Pub   bool
	ABI   string
	Sigs  []FnSig
	Span  span.Span
}

func (d *ExternBlock) NodeSpan() span.Span { return d.Span }
func (d *ExternBlock) declNode()           {}

// --- Type Expressions ---

// TypeArg represents a bracketed type argument `[T]`.
type TypeArg struct {
	Type TypeExpr
	Span span.Span
}

func (a *TypeArg) NodeSpan() span.Span { return a.Span }

// NamedType represents a named or primitive type with optional bracketed type arguments,
// e.g. `u8`, `Own[u64]`, `List[Expr]`, `Map[String, u64]`.
type NamedType struct {
	Name     string
	TypeArgs []TypeArg
	Span     span.Span
}

func (t *NamedType) NodeSpan() span.Span { return t.Span }
func (t *NamedType) typeNode()           {}

// ArrayType represents a fixed-size array `[N]T`.
type ArrayType struct {
	Len         string
	LenExpr     Expr
	InferredLen bool
	Elem        TypeExpr
	Span        span.Span
}

func (t *ArrayType) NodeSpan() span.Span { return t.Span }
func (t *ArrayType) typeNode()           {}

// SliceType represents `[]T` or `mut []T`.
type SliceType struct {
	Mutable bool
	Elem    TypeExpr
	Span    span.Span
}

func (t *SliceType) NodeSpan() span.Span { return t.Span }
func (t *SliceType) typeNode()           {}

// PtrType represents `*const T` or `*mut T`.
type PtrType struct {
	Mutable bool
	Elem    TypeExpr
	Span    span.Span
}

func (t *PtrType) NodeSpan() span.Span { return t.Span }
func (t *PtrType) typeNode()           {}

// TupleType represents `(T1, T2, ...)`.
type TupleType struct {
	Elems []TypeExpr
	Span  span.Span
}

func (t *TupleType) NodeSpan() span.Span { return t.Span }
func (t *TupleType) typeNode()           {}

// FnType represents `fn(T1, mut T2, move T3) R`. Return is nil for no value.
type FnType struct {
	Params []TypeExpr
	Modes  []ParamMode
	Return TypeExpr
	Span   span.Span
}

func (t *FnType) NodeSpan() span.Span { return t.Span }
func (t *FnType) typeNode()           {}

// UnionType represents `T1 | T2 | ...`.
type UnionType struct {
	Members []TypeExpr
	Span    span.Span
}

func (t *UnionType) NodeSpan() span.Span { return t.Span }
func (t *UnionType) typeNode()           {}

// --- Statements ---

// LetStmt represents `let name (Type)? = expr`.
type LetStmt struct {
	Name string
	Type TypeExpr // nil if omitted
	Init Expr
	Span span.Span
}

func (s *LetStmt) NodeSpan() span.Span { return s.Span }
func (s *LetStmt) stmtNode()           {}

// VarStmt represents `var name (Type)? (= expr)?` (`Init` may be nil for `var cpu Allegrex`).
type VarStmt struct {
	Name string
	Type TypeExpr // nil if omitted
	Init Expr     // nil if omitted
	Span span.Span
}

func (s *VarStmt) NodeSpan() span.Span { return s.Span }
func (s *VarStmt) stmtNode()           {}

// LetTupleStmt represents `let (a, b) = expr` or `var (a, b) = expr`.
type LetTupleStmt struct {
	Names   []string
	Mutable bool
	Init    Expr
	Span    span.Span
}

func (s *LetTupleStmt) NodeSpan() span.Span { return s.Span }
func (s *LetTupleStmt) stmtNode()           {}

// ReturnStmt represents `return expr?`.
type ReturnStmt struct {
	Value Expr // nil if omitted
	Span  span.Span
}

func (s *ReturnStmt) NodeSpan() span.Span { return s.Span }
func (s *ReturnStmt) stmtNode()           {}

// BecomeStmt represents `become CallExpr`.
type BecomeStmt struct {
	Call Expr
	Span span.Span
}

func (s *BecomeStmt) NodeSpan() span.Span { return s.Span }
func (s *BecomeStmt) stmtNode()           {}

// BreakStmt represents `break`.
type BreakStmt struct {
	Span span.Span
}

func (s *BreakStmt) NodeSpan() span.Span { return s.Span }
func (s *BreakStmt) stmtNode()           {}

// ContinueStmt represents `continue`.
type ContinueStmt struct {
	Span span.Span
}

func (s *ContinueStmt) NodeSpan() span.Span { return s.Span }
func (s *ContinueStmt) stmtNode()           {}

// DeferStmt represents `defer expr` or `defer { ... }`.
type DeferStmt struct {
	Body *BlockExpr
	Span span.Span
}

func (s *DeferStmt) NodeSpan() span.Span { return s.Span }
func (s *DeferStmt) stmtNode()           {}

// WhileStmt represents `for cond { ... }` and `for { ... }`.
type WhileStmt struct {
	Cond Expr
	Body *BlockExpr
	Span span.Span
}

func (s *WhileStmt) NodeSpan() span.Span { return s.Span }
func (s *WhileStmt) stmtNode()           {}

// ForInStmt represents `for x in iter { ... }` or `for i, x in iter { ... }`.
type ForInStmt struct {
	KeyVar string // empty for 1-variable form
	ValVar string
	Iter   Expr
	Body   *BlockExpr
	Span   span.Span
}

func (s *ForInStmt) NodeSpan() span.Span { return s.Span }
func (s *ForInStmt) stmtNode()           {}

// ForClauseStmt represents `for init; cond; post { ... }`.
type ForClauseStmt struct {
	Init Stmt // may be nil
	Cond Expr // may be nil
	Post Stmt // may be nil
	Body *BlockExpr
	Span span.Span
}

func (s *ForClauseStmt) NodeSpan() span.Span { return s.Span }
func (s *ForClauseStmt) stmtNode()           {}

// AssignOp identifies the assignment operator in an AssignStmt or CascadeStep.
type AssignOp uint8

const (
	AssignEq AssignOp = iota
	AssignPlusEq
	AssignMinusEq
	AssignPipeEq
	AssignAmpEq
	AssignCaretEq
	AssignShlEq
	AssignShrEq
)

// String returns the operator text.
func (op AssignOp) String() string {
	switch op {
	case AssignEq:
		return "="
	case AssignPlusEq:
		return "+="
	case AssignMinusEq:
		return "-="
	case AssignPipeEq:
		return "|="
	case AssignAmpEq:
		return "&="
	case AssignCaretEq:
		return "^="
	case AssignShlEq:
		return "<<="
	case AssignShrEq:
		return ">>="
	default:
		return "="
	}
}

// AssignStmt represents `lhs op rhs`.
type AssignStmt struct {
	LHS  Expr
	Op   AssignOp
	RHS  Expr
	Span span.Span
}

func (s *AssignStmt) NodeSpan() span.Span { return s.Span }
func (s *AssignStmt) stmtNode()           {}

// ExprStmt represents an expression evaluated as a statement.
type ExprStmt struct {
	Expr Expr
	Span span.Span
}

func (s *ExprStmt) NodeSpan() span.Span { return s.Span }
func (s *ExprStmt) stmtNode()           {}

// --- Expressions ---

// IdentExpr represents a bare identifier.
type IdentExpr struct {
	Name string
	Span span.Span
}

func (e *IdentExpr) NodeSpan() span.Span { return e.Span }
func (e *IdentExpr) exprNode()           {}

// SelfExpr represents `self`.
type SelfExpr struct {
	Span span.Span
}

func (e *SelfExpr) NodeSpan() span.Span { return e.Span }
func (e *SelfExpr) exprNode()           {}

// IntLitExpr represents an integer literal.
type IntLitExpr struct {
	Raw  string
	Span span.Span
}

func (e *IntLitExpr) NodeSpan() span.Span { return e.Span }
func (e *IntLitExpr) exprNode()           {}

// FloatLitExpr represents a floating-point literal.
type FloatLitExpr struct {
	Raw  string
	Span span.Span
}

func (e *FloatLitExpr) NodeSpan() span.Span { return e.Span }
func (e *FloatLitExpr) exprNode()           {}

// StringLitExpr represents a string literal.
type StringLitExpr struct {
	Value string
	Raw   string
	Span  span.Span
}

func (e *StringLitExpr) NodeSpan() span.Span { return e.Span }
func (e *StringLitExpr) exprNode()           {}

// FmtSpec represents a compile-time parsed format specifier `[<|>][0][width][.prec][x|X|b]`.
type FmtSpec struct {
	Align   byte // 0 (default), '<' (left), '>' (right)
	ZeroPad bool
	Width   int
	HasPrec bool
	Prec    int
	Base    byte // 0 (decimal/default), 'x', 'X', 'b'
	Raw     string
}

// FStringPart represents either a literal text segment or an interpolated `{expr[:spec]}` segment.
type FStringPart struct {
	IsExpr bool
	Lit    string
	Expr   Expr
	Spec   FmtSpec
	Span   span.Span
}

// FStringExpr represents `f"..."` string interpolation (evaluates to `String`).
type FStringExpr struct {
	Parts []FStringPart
	Span  span.Span
}

func (e *FStringExpr) NodeSpan() span.Span { return e.Span }
func (e *FStringExpr) exprNode()           {}

// CharLitExpr represents a character literal.
type CharLitExpr struct {
	Value rune
	Raw   string
	Span  span.Span
}

func (e *CharLitExpr) NodeSpan() span.Span { return e.Span }
func (e *CharLitExpr) exprNode()           {}

// BoolLitExpr represents `true` or `false`.
type BoolLitExpr struct {
	Value bool
	Span  span.Span
}

func (e *BoolLitExpr) NodeSpan() span.Span { return e.Span }
func (e *BoolLitExpr) exprNode()           {}

// NoneExpr represents `none`.
type NoneExpr struct {
	Span span.Span
}

func (e *NoneExpr) NodeSpan() span.Span { return e.Span }
func (e *NoneExpr) exprNode()           {}

// TypeArgExpr wraps a TypeExpr passed as a value-level argument, e.g. `bitcast(DstType, src)`.
type TypeArgExpr struct {
	Type TypeExpr
	Span span.Span
}

func (e *TypeArgExpr) NodeSpan() span.Span { return e.Span }
func (e *TypeArgExpr) exprNode()           {}

// UnaryOp identifies a unary prefix operator.
type UnaryOp uint8

const (
	UnaryNeg UnaryOp = iota
	UnaryNot
	UnaryBitNot
	UnaryAddrOf
	UnaryAddrOfMut
	UnaryDeref
	UnaryMove
)

// String returns the operator text.
func (op UnaryOp) String() string {
	switch op {
	case UnaryNeg:
		return "-"
	case UnaryNot:
		return "!"
	case UnaryBitNot:
		return "~"
	case UnaryAddrOf:
		return "&"
	case UnaryAddrOfMut:
		return "&mut"
	case UnaryDeref:
		return "*"
	case UnaryMove:
		return "move"
	default:
		return ""
	}
}

// UnaryExpr represents a prefix unary operation.
type UnaryExpr struct {
	Op      UnaryOp
	Operand Expr
	Span    span.Span
}

func (e *UnaryExpr) NodeSpan() span.Span { return e.Span }
func (e *UnaryExpr) exprNode()           {}

// BinaryOp identifies a binary infix operator.
type BinaryOp uint8

const (
	BinMul BinaryOp = iota
	BinDiv
	BinMod
	BinAdd
	BinSub
	BinShl
	BinShr
	BinBitAnd
	BinBitXor
	BinBitOr
	BinEq
	BinNe
	BinLt
	BinLe
	BinGt
	BinGe
	BinLogAnd
	BinLogOr
)

// String returns the operator text.
func (op BinaryOp) String() string {
	switch op {
	case BinMul:
		return "*"
	case BinDiv:
		return "/"
	case BinMod:
		return "%"
	case BinAdd:
		return "+"
	case BinSub:
		return "-"
	case BinShl:
		return "<<"
	case BinShr:
		return ">>"
	case BinBitAnd:
		return "&"
	case BinBitXor:
		return "^"
	case BinBitOr:
		return "|"
	case BinEq:
		return "=="
	case BinNe:
		return "!="
	case BinLt:
		return "<"
	case BinLe:
		return "<="
	case BinGt:
		return ">"
	case BinGe:
		return ">="
	case BinLogAnd:
		return "&&"
	case BinLogOr:
		return "||"
	default:
		return ""
	}
}

// BinaryExpr represents a binary infix expression.
type BinaryExpr struct {
	Op    BinaryOp
	Left  Expr
	Right Expr
	Span  span.Span
}

func (e *BinaryExpr) NodeSpan() span.Span { return e.Span }
func (e *BinaryExpr) exprNode()           {}

// CoalesceExpr represents `left ?? right` (right-associative optional coalescing).
type CoalesceExpr struct {
	Left  Expr
	Right Expr
	Span  span.Span
}

func (e *CoalesceExpr) NodeSpan() span.Span { return e.Span }
func (e *CoalesceExpr) exprNode()           {}

// TypeTestExpr represents `value is TargetType`.
type TypeTestExpr struct {
	Value  Expr
	Target TypeExpr
	Span   span.Span
}

func (e *TypeTestExpr) NodeSpan() span.Span { return e.Span }
func (e *TypeTestExpr) exprNode()           {}

// RangeExpr represents `lo..<hi` or `lo..=hi`.
type RangeExpr struct {
	Lo        Expr
	Hi        Expr
	Inclusive bool
	Span      span.Span
}

func (e *RangeExpr) NodeSpan() span.Span { return e.Span }
func (e *RangeExpr) exprNode()           {}

// CallArg represents an argument at a function/method call site.
type CallArg struct {
	Mode  ParamMode
	Value Expr
	Span  span.Span
}

func (a *CallArg) NodeSpan() span.Span { return a.Span }

// CallExpr represents a function call `callee(args...)`.
type CallExpr struct {
	Callee Expr
	Args   []CallArg
	Span   span.Span
}

func (e *CallExpr) NodeSpan() span.Span { return e.Span }
func (e *CallExpr) exprNode()           {}

// FieldExpr represents field access `target.field` (or 0-arg method/UFCS/conversion).
type FieldExpr struct {
	Target Expr
	Field  string
	Free   string // see MethodCallExpr.Free
	Span   span.Span
}

func (e *FieldExpr) NodeSpan() span.Span { return e.Span }
func (e *FieldExpr) exprNode()           {}

// PtrFieldExpr represents raw pointer field access `ptr->field`.
type PtrFieldExpr struct {
	Ptr       Expr
	Field     string
	FieldSpan span.Span
	Span      span.Span
}

func (e *PtrFieldExpr) NodeSpan() span.Span { return e.Span }
func (e *PtrFieldExpr) exprNode()           {}

// MethodCallExpr represents `receiver.method(args...)`.
type MethodCallExpr struct {
	Receiver Expr
	Method   string
	Args     []CallArg
	// Free is the function that the call means when the receiver has no such method, or "-" for
	// none. It is empty before packages are linked, and then the function is Method.
	Free string
	Span span.Span
}

func (e *MethodCallExpr) NodeSpan() span.Span { return e.Span }
func (e *MethodCallExpr) exprNode()           {}

// TypeAssocExpr represents type-associated access or calls such as
// `List[Expr].new`, `Map[String, u64].new`, `List[u8].with_cap(16)`, `u8x16.load(arr)`, or `String.from(s)`.
type TypeAssocExpr struct {
	Type      TypeExpr
	Member    string
	HasParens bool
	Args      []CallArg
	Span      span.Span
}

func (e *TypeAssocExpr) NodeSpan() span.Span { return e.Span }
func (e *TypeAssocExpr) exprNode()           {}

// IndexExpr represents `target[index]`.
type IndexExpr struct {
	Target Expr
	Index  Expr
	Span   span.Span
}

func (e *IndexExpr) NodeSpan() span.Span { return e.Span }
func (e *IndexExpr) exprNode()           {}

// SliceExpr represents `target[lo..<hi]`.
type SliceExpr struct {
	Target Expr
	Lo     Expr // may be nil
	Hi     Expr // may be nil
	Span   span.Span
}

func (e *SliceExpr) NodeSpan() span.Span { return e.Span }
func (e *SliceExpr) exprNode()           {}

// TupleIndexExpr represents `target.0`, `target.1`, etc.
type TupleIndexExpr struct {
	Target    Expr
	Index     int
	IndexText string
	Span      span.Span
}

func (e *TupleIndexExpr) NodeSpan() span.Span { return e.Span }
func (e *TupleIndexExpr) exprNode()           {}

// CascadeStepKind classifies a single `..` step inside a CascadeExpr.
type CascadeStepKind uint8

const (
	CascadeFieldAssign CascadeStepKind = iota
	CascadeIndexAssign
	CascadeCall
)

// CascadeStep represents one step of a `..` cascade expression.
type CascadeStep struct {
	Kind      CascadeStepKind
	Name      string // for CascadeFieldAssign / CascadeCall
	Free      string // for CascadeCall, see MethodCallExpr.Free
	Index     Expr   // for CascadeIndexAssign
	Op        AssignOp
	Args      []CallArg // for CascadeCall when HasParens is true
	HasParens bool
	Value     Expr // RHS for CascadeFieldAssign / CascadeIndexAssign
	Span      span.Span
}

func (s *CascadeStep) NodeSpan() span.Span { return s.Span }

// CascadeExpr represents `target ..step1 ..step2 ...`.
type CascadeExpr struct {
	Target Expr
	Steps  []CascadeStep
	Span   span.Span
}

func (e *CascadeExpr) NodeSpan() span.Span { return e.Span }
func (e *CascadeExpr) exprNode()           {}

// StructLitField represents `field: expr` inside a struct literal.
type StructLitField struct {
	Name  string
	Value Expr
	Span  span.Span
}

func (f *StructLitField) NodeSpan() span.Span { return f.Span }

// StructLitExpr represents `Name { field: value, ... }`.
type StructLitExpr struct {
	Name   string
	Fields []StructLitField
	Span   span.Span
}

func (e *StructLitExpr) NodeSpan() span.Span { return e.Span }
func (e *StructLitExpr) exprNode()           {}

// ArrayLitExpr represents `[e1, e2, ...]`.
type ArrayLitExpr struct {
	Elems []Expr
	Span  span.Span
}

func (e *ArrayLitExpr) NodeSpan() span.Span { return e.Span }
func (e *ArrayLitExpr) exprNode()           {}

// TupleLitExpr represents `(e1, e2, ...)`.
type TupleLitExpr struct {
	Elems []Expr
	Span  span.Span
}

func (e *TupleLitExpr) NodeSpan() span.Span { return e.Span }
func (e *TupleLitExpr) exprNode()           {}

// BlockExpr represents `{ stmt* tailExpr? }`.
type BlockExpr struct {
	Stmts    []Stmt
	TailExpr Expr // nil if no trailing expression
	Span     span.Span
}

func (e *BlockExpr) NodeSpan() span.Span { return e.Span }
func (e *BlockExpr) exprNode()           {}

// IfExpr represents `if cond { ... } (else (if ... | { ... }))?`.
type IfExpr struct {
	Cond Expr
	Then *BlockExpr
	Else Expr // nil, *BlockExpr, or *IfExpr
	Span span.Span
}

func (e *IfExpr) NodeSpan() span.Span { return e.Span }
func (e *IfExpr) exprNode()           {}

// SwitchExpr represents `if scrutinee? { arms... }` (`Scrutinee == nil` for the tagless form).
type SwitchExpr struct {
	Scrutinee Expr // nil for tagless switch
	Arms      []SwitchArm
	Span      span.Span
}

func (e *SwitchExpr) NodeSpan() span.Span { return e.Span }
func (e *SwitchExpr) exprNode()           {}

// SwitchArm represents `case ...: body` or `else: body`.
type SwitchArm struct {
	IsDefault bool
	Patterns  []Pattern // populated for tagged switch
	Conds     []Expr    // populated for tagless switch
	Body      *BlockExpr
	Span      span.Span
}

func (a *SwitchArm) NodeSpan() span.Span { return a.Span }

// TryExpr represents `expr?` (early-return propagation of Error / None union members).
type TryExpr struct {
	Expr Expr
	Span span.Span
}

func (e *TryExpr) NodeSpan() span.Span { return e.Span }
func (e *TryExpr) exprNode()           {}

// SpawnExpr represents `spawn callee(args...)`, which runs the call on a new thread.
type SpawnExpr struct {
	Call Expr
	Span span.Span
}

func (e *SpawnExpr) NodeSpan() span.Span { return e.Span }
func (e *SpawnExpr) exprNode()           {}

// ScopeExpr represents `thread.scope { ... }`, a lexical block whose spawned
// threads may borrow outer variables and are joined before the block exits.
type ScopeExpr struct {
	Body *BlockExpr
	Span span.Span
}

func (e *ScopeExpr) NodeSpan() span.Span { return e.Span }
func (e *ScopeExpr) exprNode()           {}

// ClosureExpr represents a closure literal `|x u32| expr` or `|| { ... }`.
type ClosureExpr struct {
	Params []Param
	Body   *BlockExpr
	Span   span.Span
}

func (e *ClosureExpr) NodeSpan() span.Span { return e.Span }
func (e *ClosureExpr) exprNode()           {}

// DivergeExpr represents `return [expr]`, `break`, or `continue` in expression position.
type DivergeExpr struct {
	Stmt Stmt // *ReturnStmt, *BreakStmt, or *ContinueStmt
	Span span.Span
}

func (e *DivergeExpr) NodeSpan() span.Span { return e.Span }
func (e *DivergeExpr) exprNode()           {}

// UnsafeExpr represents `unsafe { ... }`.
type UnsafeExpr struct {
	Body *BlockExpr
	Span span.Span
}

func (e *UnsafeExpr) NodeSpan() span.Span { return e.Span }
func (e *UnsafeExpr) exprNode()           {}

// AsmDir specifies the direction of an inline assembly operand.
type AsmDir uint8

const (
	AsmIn AsmDir = iota
	AsmOut
	AsmInOut
	AsmLateOut
)

// String returns the operand direction keyword.
func (d AsmDir) String() string {
	switch d {
	case AsmIn:
		return "in"
	case AsmOut:
		return "out"
	case AsmInOut:
		return "inout"
	case AsmLateOut:
		return "lateout"
	default:
		return "in"
	}
}

// AsmOperand represents `in("reg") expr` or `out("reg") expr` inside `asm(...)`.
type AsmOperand struct {
	Dir        AsmDir
	Constraint string
	Expr       Expr
	Span       span.Span
}

func (o *AsmOperand) NodeSpan() span.Span { return o.Span }

// AsmExpr represents `asm("template", operands..., options(...))`.
type AsmExpr struct {
	Template string
	Operands []AsmOperand
	Options  []string
	Span     span.Span
}

func (e *AsmExpr) NodeSpan() span.Span { return e.Span }
func (e *AsmExpr) exprNode()           {}

// SizeOfExpr represents `size_of(Type)`.
type SizeOfExpr struct {
	Type TypeExpr
	Span span.Span
}

func (e *SizeOfExpr) NodeSpan() span.Span { return e.Span }
func (e *SizeOfExpr) exprNode()           {}

// OffsetOfExpr represents `offset_of(Type, field)`.
type OffsetOfExpr struct {
	Type  TypeExpr
	Field string
	Span  span.Span
}

func (e *OffsetOfExpr) NodeSpan() span.Span { return e.Span }
func (e *OffsetOfExpr) exprNode()           {}

// --- Switch Patterns ---

// BitSegKind classifies a segment inside a `bits(...)` bit pattern.
type BitSegKind uint8

const (
	BitSegLit BitSegKind = iota
	BitSegWild
	BitSegBind
)

// BitSeg represents one comma-separated segment in `bits(...)`.
type BitSeg struct {
	Kind BitSegKind
	Bits string   // populated when Kind == BitSegLit (e.g. "01", "01??")
	Name string   // "_" for BitSegWild, binding ident for BitSegBind
	Type TypeExpr // populated for BitSegWild and BitSegBind (e.g. u3, i8)
	Span span.Span
}

func (s *BitSeg) NodeSpan() span.Span { return s.Span }

// BitPattern represents `bits(seg1, seg2, ...)`.
type BitPattern struct {
	Segments []BitSeg
	Span     span.Span
}

func (p *BitPattern) NodeSpan() span.Span { return p.Span }
func (p *BitPattern) patternNode()        {}

// IntPattern represents `lo`, `lo..=hi`, or `lo..<hi`, where each bound is an integer
// literal (optionally negated), a character literal, or a constant name. Val and EndVal
// hold the source text of the bounds.
type IntPattern struct {
	Val      string
	Lo       Expr
	HasRange bool
	HalfOpen bool
	EndVal   string
	Hi       Expr
	Span     span.Span
}

func (p *IntPattern) NodeSpan() span.Span { return p.Span }
func (p *IntPattern) patternNode()        {}

// EnumPattern represents `EnumName.VariantName` or `EnumName.VariantName(b1, b2)`.
// EnumName is empty for the shorthand `.VariantName`.
type EnumPattern struct {
	EnumName    string
	VariantName string
	Bindings    []string
	Span        span.Span
}

func (p *EnumPattern) NodeSpan() span.Span { return p.Span }
func (p *EnumPattern) patternNode()        {}

// NonePattern represents `none`.
type NonePattern struct {
	Span span.Span
}

func (p *NonePattern) NodeSpan() span.Span { return p.Span }
func (p *NonePattern) patternNode()        {}

// TypePattern represents `Type` or `binding Type` in an arm over a union.
type TypePattern struct {
	Binding string // empty if no binding
	Type    TypeExpr
	Span    span.Span
}

func (p *TypePattern) NodeSpan() span.Span { return p.Span }
func (p *TypePattern) patternNode()        {}

// WildcardPattern represents `_` in a switch case.
type WildcardPattern struct {
	Span span.Span
}

func (p *WildcardPattern) NodeSpan() span.Span { return p.Span }
func (p *WildcardPattern) patternNode()        {}
