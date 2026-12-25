// Package ast defines the Abstract Syntax Tree nodes for Silica v0.1.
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

// Pattern is implemented by all match pattern nodes.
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

// Attr represents an attribute such as `@repr(c)`, `@export("C")`, or `@cc(interp)`.
type Attr struct {
	Name string
	Args []Expr
	Span span.Span
}

func (a *Attr) NodeSpan() span.Span { return a.Span }

// ParamMode specifies the borrow/ownership mode of a parameter, view field, or call argument.
type ParamMode uint8

const (
	ModeIn ParamMode = iota
	ModeInout
	ModeMove
)

// String returns the Silica keyword representation of the parameter mode.
func (m ParamMode) String() string {
	switch m {
	case ModeIn:
		return "in"
	case ModeInout:
		return "inout"
	case ModeMove:
		return "move"
	default:
		return "in"
	}
}

// --- Top-Level Declarations ---

// StructDecl represents `struct Name { ... }` (optionally generic, e.g. `AluFlags<T>`).
type StructDecl struct {
	Attrs      []Attr
	Pub        bool
	Name       string
	TypeParams []TypeParam
	Fields     []FieldDecl
	Span       span.Span
}

func (d *StructDecl) NodeSpan() span.Span { return d.Span }
func (d *StructDecl) declNode()           {}

// FieldDecl represents a struct field `name: Type`.
type FieldDecl struct {
	Name string
	Type TypeExpr
	Span span.Span
}

func (f *FieldDecl) NodeSpan() span.Span { return f.Span }

// EnumDecl represents `enum Name { ... }`.
type EnumDecl struct {
	Attrs    []Attr
	Pub      bool
	Name     string
	Variants []EnumVariant
	Span     span.Span
}

func (d *EnumDecl) NodeSpan() span.Span { return d.Span }
func (d *EnumDecl) declNode()           {}

// EnumVariant represents an enum variant `Name` or `Name = IntLit`.
type EnumVariant struct {
	Name     string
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
// `(Ident | "_") ":" Type "[" MSB (":" LSB)? "]" ("=" FixedVal)?`.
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

// ViewField represents `in field`, `inout field`, or `inout sub as SubView`.
type ViewField struct {
	Mode    ParamMode // ModeIn or ModeInout
	Name    string
	SubView string // empty if no `as SubView`
	Span    span.Span
}

func (f *ViewField) NodeSpan() span.Span { return f.Span }

// InterfaceDecl represents `interface Name { fn ...; }`.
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
	TypeParams []TypeParam
	Params     []Param
	ReturnType TypeExpr // nil if omitted
	Span       span.Span
}

func (s *FnSig) NodeSpan() span.Span { return s.Span }

// ImplDecl represents `impl Target { ... }` or `impl Interface for Target { ... }`.
type ImplDecl struct {
	Attrs         []Attr
	Pub           bool
	InterfaceName string // empty for inherent impl
	TargetName    string
	Methods       []*FnDecl
	Span          span.Span
}

func (d *ImplDecl) NodeSpan() span.Span { return d.Span }
func (d *ImplDecl) declNode()           {}

// FnDecl represents a function or method declaration.
type FnDecl struct {
	Attrs      []Attr
	Pub        bool
	Unsafe     bool
	Name       string
	TypeParams []TypeParam
	Params     []Param
	ReturnType TypeExpr // nil if omitted
	Body       *BlockExpr
	Span       span.Span
}

func (d *FnDecl) NodeSpan() span.Span { return d.Span }
func (d *FnDecl) declNode()           {}

// TypeParam represents a generic type parameter `T` or `T: Bound`.
type TypeParam struct {
	Name  string
	Bound string
	Span  span.Span
}

func (t *TypeParam) NodeSpan() span.Span { return t.Span }

// Param represents a function parameter or `self` receiver.
type Param struct {
	Name            string
	Mode            ParamMode
	Type            TypeExpr // may be nil for bare `self`
	IsSelf          bool
	HasExplicitMode bool
	Span            span.Span
}

func (p *Param) NodeSpan() span.Span { return p.Span }

// ExternBlock represents `extern "C" { fn ...; }`.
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

// TypeArg represents either a type argument or a constant integer argument (e.g. N in vec<T, N>).
type TypeArg struct {
	Type   TypeExpr
	IntLit string
	IsInt  bool
	Span   span.Span
}

func (a *TypeArg) NodeSpan() span.Span { return a.Span }

// NamedType represents a named or primitive type with optional type/const arguments,
// including `Own<T>` and `vec<T, N>`.
type NamedType struct {
	Name     string
	TypeArgs []TypeArg
	Span     span.Span
}

func (t *NamedType) NodeSpan() span.Span { return t.Span }
func (t *NamedType) typeNode()           {}

// ArrayType represents a fixed-size array `[T; N]`.
type ArrayType struct {
	Elem TypeExpr
	Len  string
	Span span.Span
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

// --- Statements ---

// LetStmt represents `let name (: Type)? = expr;`.
type LetStmt struct {
	Name string
	Type TypeExpr // nil if omitted
	Init Expr
	Span span.Span
}

func (s *LetStmt) NodeSpan() span.Span { return s.Span }
func (s *LetStmt) stmtNode()           {}

// VarStmt represents `var name (: Type)? = expr;`.
type VarStmt struct {
	Name string
	Type TypeExpr // nil if omitted
	Init Expr
	Span span.Span
}

func (s *VarStmt) NodeSpan() span.Span { return s.Span }
func (s *VarStmt) stmtNode()           {}

// ReturnStmt represents `return expr?;`.
type ReturnStmt struct {
	Value Expr // nil if omitted
	Span  span.Span
}

func (s *ReturnStmt) NodeSpan() span.Span { return s.Span }
func (s *ReturnStmt) stmtNode()           {}

// BecomeStmt represents `become CallExpr;`.
type BecomeStmt struct {
	Call Expr // *CallExpr or *MethodCallExpr
	Span span.Span
}

func (s *BecomeStmt) NodeSpan() span.Span { return s.Span }
func (s *BecomeStmt) stmtNode()           {}

// BreakStmt represents `break;`.
type BreakStmt struct {
	Span span.Span
}

func (s *BreakStmt) NodeSpan() span.Span { return s.Span }
func (s *BreakStmt) stmtNode()           {}

// ContinueStmt represents `continue;`.
type ContinueStmt struct {
	Span span.Span
}

func (s *ContinueStmt) NodeSpan() span.Span { return s.Span }
func (s *ContinueStmt) stmtNode()           {}

// WhileStmt represents `while cond { ... }`.
type WhileStmt struct {
	Cond Expr
	Body *BlockExpr
	Span span.Span
}

func (s *WhileStmt) NodeSpan() span.Span { return s.Span }
func (s *WhileStmt) stmtNode()           {}

// AssignOp identifies the assignment operator in an AssignStmt.
type AssignOp uint8

const (
	AssignEq AssignOp = iota
	AssignPlusPercentEq
	AssignMinusPercentEq
	AssignPlusEq
	AssignMinusEq
	AssignPipeEq
	AssignAmpEq
	AssignCaretEq
)

// String returns the operator text.
func (op AssignOp) String() string {
	switch op {
	case AssignEq:
		return "="
	case AssignPlusPercentEq:
		return "+%="
	case AssignMinusPercentEq:
		return "-%="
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
	default:
		return "="
	}
}

// AssignStmt represents `lhs op rhs;`.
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

// UnaryOp identifies a unary prefix operator.
type UnaryOp uint8

const (
	UnaryNeg UnaryOp = iota
	UnaryNot
	UnaryBitNot
	UnaryAddrOf
	UnaryAddrOfMut
	UnaryDeref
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
	BinMulWrap
	BinAdd
	BinSub
	BinAddWrap
	BinSubWrap
	BinAddSat
	BinSubSat
	BinShl
	BinShr
	BinShlWrap
	BinShrWrap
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
	case BinMulWrap:
		return "*%"
	case BinAdd:
		return "+"
	case BinSub:
		return "-"
	case BinAddWrap:
		return "+%"
	case BinSubWrap:
		return "-%"
	case BinAddSat:
		return "+|"
	case BinSubSat:
		return "-|"
	case BinShl:
		return "<<"
	case BinShr:
		return ">>"
	case BinShlWrap:
		return "<<%"
	case BinShrWrap:
		return ">>%"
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

// CallArg represents an argument at a function/method/builtin call site.
type CallArg struct {
	Mode  ParamMode
	Value Expr
	Span  span.Span
}

func (a *CallArg) NodeSpan() span.Span { return a.Span }

// CallExpr represents a function call `callee<TypeArgs>(args...)`.
type CallExpr struct {
	Callee   Expr
	TypeArgs []TypeArg
	Args     []CallArg
	Span     span.Span
}

func (e *CallExpr) NodeSpan() span.Span { return e.Span }
func (e *CallExpr) exprNode()           {}

// FieldExpr represents field access `target.field`.
type FieldExpr struct {
	Target Expr
	Field  string
	Span   span.Span
}

func (e *FieldExpr) NodeSpan() span.Span { return e.Span }
func (e *FieldExpr) exprNode()           {}

// MethodCallExpr represents `receiver.method<TypeArgs>(args...)`.
type MethodCallExpr struct {
	Receiver Expr
	Method   string
	TypeArgs []TypeArg
	Args     []CallArg
	Span     span.Span
}

func (e *MethodCallExpr) NodeSpan() span.Span { return e.Span }
func (e *MethodCallExpr) exprNode()           {}

// TypeAssocCallExpr represents type-associated calls such as
// `vec<u8, 16>.splat(v)`, `vec<u8, 16>.load(arr)`, or `u16be.from(v)`.
type TypeAssocCallExpr struct {
	Type     TypeExpr
	Method   string
	TypeArgs []TypeArg
	Args     []CallArg
	Span     span.Span
}

func (e *TypeAssocCallExpr) NodeSpan() span.Span { return e.Span }
func (e *TypeAssocCallExpr) exprNode()           {}

// IndexExpr represents `target[index]`.
type IndexExpr struct {
	Target Expr
	Index  Expr
	Span   span.Span
}

func (e *IndexExpr) NodeSpan() span.Span { return e.Span }
func (e *IndexExpr) exprNode()           {}

// SliceExpr represents `target[hi:lo]`.
type SliceExpr struct {
	Target Expr
	Hi     Expr
	Lo     Expr
	Span   span.Span
}

func (e *SliceExpr) NodeSpan() span.Span { return e.Span }
func (e *SliceExpr) exprNode()           {}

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

// MatchExpr represents `match scrutinee { arms... }`.
type MatchExpr struct {
	Scrutinee Expr
	Arms      []MatchArm
	Span      span.Span
}

func (e *MatchExpr) NodeSpan() span.Span { return e.Span }
func (e *MatchExpr) exprNode()           {}

// MatchArm represents `pattern => body`.
type MatchArm struct {
	Pattern Pattern
	Body    Expr // *BlockExpr or any Expr
	Span    span.Span
}

func (a *MatchArm) NodeSpan() span.Span { return a.Span }

// UnsafeExpr represents `unsafe { ... }`.
type UnsafeExpr struct {
	Body *BlockExpr
	Span span.Span
}

func (e *UnsafeExpr) NodeSpan() span.Span { return e.Span }
func (e *UnsafeExpr) exprNode()           {}

// BuiltinExpr represents `@name<TypeArgs>(args...)`, e.g., `@bitcast<u16>(v)`,
// `@concat(a, b)`, `@alu_add(a, b, cin)`, `@alu_sub(a, b, bin)`, `@carry_at<3>(a, b, cin)`.
type BuiltinExpr struct {
	Name     string
	TypeArgs []TypeArg
	Args     []CallArg
	Span     span.Span
}

func (e *BuiltinExpr) NodeSpan() span.Span { return e.Span }
func (e *BuiltinExpr) exprNode()           {}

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

// AsmOperand represents `in("reg") expr` or `out("reg") expr` inside `asm!(...)`.
type AsmOperand struct {
	Dir        AsmDir
	Constraint string
	Expr       Expr
	Span       span.Span
}

func (o *AsmOperand) NodeSpan() span.Span { return o.Span }

// AsmExpr represents `asm!("template", operands..., options(...))`.
type AsmExpr struct {
	Template string
	Operands []AsmOperand
	Options  []string
	Span     span.Span
}

func (e *AsmExpr) NodeSpan() span.Span { return e.Span }
func (e *AsmExpr) exprNode()           {}

// --- Match Patterns ---

// BitSegKind classifies a segment inside a `0b[...]` bit pattern.
type BitSegKind uint8

const (
	BitSegLit BitSegKind = iota
	BitSegWild
	BitSegBind
)

// BitSeg represents one comma-separated segment in `0b[...]`.
type BitSeg struct {
	Kind BitSegKind
	Bits string   // populated when Kind == BitSegLit (e.g. "01", "10??")
	Name string   // "_" for BitSegWild, binding ident for BitSegBind
	Type TypeExpr // populated for BitSegWild and BitSegBind (e.g. u3, i8)
	Span span.Span
}

func (s *BitSeg) NodeSpan() span.Span { return s.Span }

// BitPattern represents `0b[seg1, seg2, ...]`.
type BitPattern struct {
	Segments []BitSeg
	Span     span.Span
}

func (p *BitPattern) NodeSpan() span.Span { return p.Span }
func (p *BitPattern) patternNode()        {}

// IntPattern represents `val` or `val..=endVal` (supports optional leading `-`).
type IntPattern struct {
	Val      string
	HasRange bool
	EndVal   string
	Span     span.Span
}

func (p *IntPattern) NodeSpan() span.Span { return p.Span }
func (p *IntPattern) patternNode()        {}

// EnumPattern represents `EnumName.VariantName`.
type EnumPattern struct {
	EnumName    string
	VariantName string
	Span        span.Span
}

func (p *EnumPattern) NodeSpan() span.Span { return p.Span }
func (p *EnumPattern) patternNode()        {}

// WildcardPattern represents `_` or `else` in a match arm.
type WildcardPattern struct {
	IsElse bool
	Span   span.Span
}

func (p *WildcardPattern) NodeSpan() span.Span { return p.Span }
func (p *WildcardPattern) patternNode()        {}
