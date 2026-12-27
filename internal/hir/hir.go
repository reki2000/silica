package hir

import (
	"silica/internal/ast"
	"silica/internal/pat"
	"silica/internal/span"
)

// ParamMode specifies the borrow or ownership mode of a parameter, view field, or call argument.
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

// AssignOp identifies the operator in an AssignStmt or CascadeStep.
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

// Attr represents a resolved declaration attribute such as `@repr(c)` or `@export(flutter)`.
type Attr struct {
	Name string
	Args []string
	Span span.Span
}

// Program is the root typed HIR container consumed by borrowck and codegen.
type Program struct {
	Package        string
	UsesGpu        bool
	UsesThreads    bool
	UsesState      bool
	Consts         map[string]*ConstDef
	ConstOrder     []string
	Structs        map[string]*StructDef
	StructOrder    []string
	Enums          map[string]*EnumDef
	EnumOrder      []string
	BitStructs     map[string]*BitStructDef
	BitStructOrder []string
	Views          map[string]*ViewDef
	ViewOrder      []string
	Interfaces     map[string]*InterfaceDef
	Impls          []*ImplDef
	ExternFuncs    map[string]*FuncSig
	ExternOrder    []string
	Funcs          []*FuncDef // concrete functions and monomorphized generic instantiations
	FuncByMangled  map[string]*FuncDef
	Methods        map[string]map[string]*FuncDef // ownerType -> methodName -> *FuncDef
	ViewImpls      map[string]map[string]*FuncDef // viewName -> methodName -> *FuncDef

	implInterfaces map[string]map[string]bool // targetName -> ifaceName -> true
}

func newProgram(pkg string) *Program {
	return &Program{
		Package:        pkg,
		Consts:         make(map[string]*ConstDef),
		Structs:        make(map[string]*StructDef),
		Enums:          make(map[string]*EnumDef),
		BitStructs:     make(map[string]*BitStructDef),
		Views:          make(map[string]*ViewDef),
		Interfaces:     make(map[string]*InterfaceDef),
		ExternFuncs:    make(map[string]*FuncSig),
		FuncByMangled:  make(map[string]*FuncDef),
		Methods:        make(map[string]map[string]*FuncDef),
		ViewImpls:      make(map[string]map[string]*FuncDef),
		implInterfaces: make(map[string]map[string]bool),
	}
}

// LookupConst returns the ConstDef with the given name, or nil if absent.
func (p *Program) LookupConst(name string) *ConstDef {
	if p == nil {
		return nil
	}
	return p.Consts[name]
}

// LookupFunc finds a concrete or monomorphized function by its mangled name.
func (p *Program) LookupFunc(mangled string) *FuncDef {
	if p == nil {
		return nil
	}
	return p.FuncByMangled[mangled]
}

// LookupMethod finds a non-generic method defined on ownerType (struct, view, enum, or bitstruct).
func (p *Program) LookupMethod(ownerType, methodName string) *FuncDef {
	if p == nil {
		return nil
	}
	if m := p.Methods[ownerType]; m != nil {
		if fn := m[methodName]; fn != nil {
			return fn
		}
	}
	if m := p.ViewImpls[ownerType]; m != nil {
		return m[methodName]
	}
	return nil
}

// LookupView returns the ViewDef with the given name, or nil if absent.
func (p *Program) LookupView(name string) *ViewDef {
	if p == nil {
		return nil
	}
	return p.Views[name]
}

// TypeImplements reports whether typeName (struct, enum, bitstruct, or view) implements ifaceName.
func (p *Program) TypeImplements(typeName, ifaceName string) bool {
	if p == nil {
		return false
	}
	m := p.implInterfaces[typeName]
	return m != nil && m[ifaceName]
}

// ViewImplements reports whether viewName implements ifaceName.
func (p *Program) ViewImplements(viewName, ifaceName string) bool {
	if p == nil || p.Views[viewName] == nil {
		return false
	}
	return p.TypeImplements(viewName, ifaceName)
}

// ConstDef describes a top-level constant declaration `const NAME Type = expr`.
type ConstDef struct {
	Name  string
	Pub   bool
	Type  *Type
	Value Expr
	Span  span.Span
}

// StructDef describes a resolved struct declaration (including synthetic AluFlags_*
// and monomorphized generic structs).
type StructDef struct {
	Name        string
	TypeParams  []TypeParamDef
	TypeArgs    []*Type
	Fields      map[string]*FieldDef
	Order       []string
	Attrs       []Attr
	IsReprC     bool
	IsState     bool
	IsNonCopy   bool
	IsLinear    bool
	IsSynthetic bool
	OrigGeneric bool
	GpuLayout   string
	GpuPodMode  string
	DropFunc    string
	Pub         bool
	Span        span.Span
}

// FieldDef describes a single struct field.
type FieldDef struct {
	Name  string
	Type  *Type
	Index int
	Span  span.Span
}

// EnumDef describes a resolved enum declaration (C-style, tagged sum type, or `error` type).
type EnumDef struct {
	Name        string
	HasPayloads bool
	IsError     bool
	IsState     bool
	Variants    []*EnumVariantDef
	VariantMap  map[string]*EnumVariantDef
	Attrs       []Attr
	Pub         bool
	Span        span.Span
}

// EnumVariantDef describes a single enum variant and its resolved tag/value/payload types.
type EnumVariantDef struct {
	Name     string
	Tag      int
	Payloads []*Type
	Value    int64
	HasValue bool
	Span     span.Span
}

// BitStructDef describes a validated bitstruct declaration.
type BitStructDef struct {
	Name           string
	UnderlyingType *Type
	Width          uint8
	Fields         map[string]*BitFieldDef // named fields only (excludes "_")
	AllFields      []*BitFieldDef          // all fields including "_" padding in declaration order
	Order          []string                // named field names in declaration order
	FixedMask      uint64                  // mask of all fixed (= val) bits
	FixedVal       uint64                  // normalized values shifted into position
	IsState        bool
	Attrs          []Attr
	Pub            bool
	Span           span.Span
}

// BitFieldDef describes a single bit range field inside a bitstruct.
type BitFieldDef struct {
	Name        string
	Type        *Type
	MSB         uint8
	LSB         uint8
	Width       uint8
	HasFixedVal bool
	FixedVal    uint64
	Span        span.Span
}

// ViewDef describes a validated `view V of S` declaration.
type ViewDef struct {
	Name   string
	Target string
	Fields map[string]*ViewFieldDef
	Order  []string
	Attrs  []Attr
	Pub    bool
	Span   span.Span
}

// ViewFieldDef describes a single field exposed by a view.
type ViewFieldDef struct {
	Mode      ParamMode // ModeRead or ModeMut
	Name      string
	SubView   string // non-empty if `as SubView`
	FieldType *Type  // declared type of the field in Target struct
	Span      span.Span
}

// AccessType returns the type seen when accessing this field through the view.
func (vf *ViewFieldDef) AccessType() *Type {
	if vf.SubView != "" {
		return ViewType(vf.SubView)
	}
	return vf.FieldType
}

// InterfaceDef describes a resolved interface declaration.
type InterfaceDef struct {
	Name    string
	Methods map[string]*FuncSig
	Order   []string
	Attrs   []Attr
	Pub     bool
	Span    span.Span
}

// FuncSig describes a function signature in an interface or extern block.
type FuncSig struct {
	Name       string
	ABI        string
	Params     []*ParamDef
	ReturnType *Type
	Span       span.Span
}

// ImplDef describes an inherent or interface impl block.
type ImplDef struct {
	InterfaceName string
	TargetName    string
	Methods       []*FuncDef
	Span          span.Span
}

// TypeParamDef describes a generic type parameter (`[T]` or synthesized `__T0` with interface bound).
type TypeParamDef struct {
	Name      string
	Bound     string
	ConstType *Type // integer type of a constant parameter such as `N usize`; nil for a type parameter
	Span      span.Span
}

// ParamDef describes a function or method parameter.
type ParamDef struct {
	Name   string
	Mode   ParamMode
	Type   *Type
	IsSelf bool
	Span   span.Span
}

// FuncDef describes a concrete or monomorphized function or method.
type FuncDef struct {
	Name            string
	MangledName     string
	OwnerType       string
	InterfaceName   string
	IsMethod        bool
	IsUnsafe        bool
	IsExportC       bool
	IsExportFlutter bool
	IsExportWasm    bool
	CC              string // "c" or "interp"
	InlineMode      string // "", "always", or "never"
	Pub             bool
	Attrs           []Attr
	TypeParams      []TypeParamDef
	TypeSubst       map[string]*Type
	Params          []*ParamDef
	ReturnType      *Type
	Body            *Block
	StateGenKind    string // "", "size", "save", or "load" for `@state` generated methods
	StateWireSize   uint64
	HasBecome       bool
	OrigGeneric     bool // true if produced from a generic or implicit-interface template
	Span            span.Span
}

// --- Statements ---

// Stmt is implemented by all HIR statement nodes.
type Stmt interface {
	StmtSpan() span.Span
	stmtNode()
}

// LetStmt represents both `let` (Mutable == false) and `var` (Mutable == true).
// Init may be nil for uninitialized `var name Type`.
type LetStmt struct {
	Name    string
	Type    *Type
	Init    Expr
	Mutable bool
	Span    span.Span
}

func (s *LetStmt) StmtSpan() span.Span { return s.Span }
func (s *LetStmt) stmtNode()           {}

// LetTupleStmt represents `let (a, b) = expr` or `var (a, b) = expr`.
type LetTupleStmt struct {
	Names   []string
	Types   []*Type
	Mutable bool
	Init    Expr
	Span    span.Span
}

func (s *LetTupleStmt) StmtSpan() span.Span { return s.Span }
func (s *LetTupleStmt) stmtNode()           {}

// ReturnStmt represents `return expr?`.
type ReturnStmt struct {
	Value Expr // nil for bare return
	Span  span.Span
}

func (s *ReturnStmt) StmtSpan() span.Span { return s.Span }
func (s *ReturnStmt) stmtNode()           {}

// BecomeStmt represents `become callee(args...)`.
type BecomeStmt struct {
	Call *CallExpr
	Span span.Span
}

func (s *BecomeStmt) StmtSpan() span.Span { return s.Span }
func (s *BecomeStmt) stmtNode()           {}

// BreakStmt represents `break`.
type BreakStmt struct {
	Span span.Span
}

func (s *BreakStmt) StmtSpan() span.Span { return s.Span }
func (s *BreakStmt) stmtNode()           {}

// ContinueStmt represents `continue`.
type ContinueStmt struct {
	Span span.Span
}

func (s *ContinueStmt) StmtSpan() span.Span { return s.Span }
func (s *ContinueStmt) stmtNode()           {}

// DeferStmt represents `defer expr` or `defer { ... }`.
type DeferStmt struct {
	Body *Block
	Span span.Span
}

func (s *DeferStmt) StmtSpan() span.Span { return s.Span }
func (s *DeferStmt) stmtNode()           {}

// WhileStmt represents `for cond { body }` and `for { body }`.
type WhileStmt struct {
	Cond Expr
	Body *Block
	Span span.Span
}

func (s *WhileStmt) StmtSpan() span.Span { return s.Span }
func (s *WhileStmt) stmtNode()           {}

// ForIterKind classifies the iterable of a `for ... in ...` loop.
type ForIterKind uint8

const (
	ForIterRange ForIterKind = iota
	ForIterArray
	ForIterSlice
	ForIterList
	ForIterString
)

// ForInStmt represents `for x in iter { ... }` or `for i, x in iter { ... }`.
type ForInStmt struct {
	IterKind  ForIterKind
	KeyVar    string // empty for 1-variable form
	ValVar    string
	ValType   *Type
	Lo        Expr // populated when IterKind == ForIterRange
	Hi        Expr // populated when IterKind == ForIterRange
	Inclusive bool // populated when IterKind == ForIterRange
	Coll      Expr // populated when IterKind != ForIterRange
	Body      *Block
	Span      span.Span
}

func (s *ForInStmt) StmtSpan() span.Span { return s.Span }
func (s *ForInStmt) stmtNode()           {}

// ForClauseStmt represents `for init; cond; post { body }`.
type ForClauseStmt struct {
	Init Stmt // may be nil
	Cond Expr // may be nil
	Post Stmt // may be nil
	Body *Block
	Span span.Span
}

func (s *ForClauseStmt) StmtSpan() span.Span { return s.Span }
func (s *ForClauseStmt) stmtNode()           {}

// AssignStmt represents `lhs op rhs`.
type AssignStmt struct {
	LHS  Expr
	Op   AssignOp
	RHS  Expr
	Span span.Span
}

func (s *AssignStmt) StmtSpan() span.Span { return s.Span }
func (s *AssignStmt) stmtNode()           {}

// ExprStmt represents an expression evaluated as a statement.
type ExprStmt struct {
	Expr Expr
	Span span.Span
}

func (s *ExprStmt) StmtSpan() span.Span { return s.Span }
func (s *ExprStmt) stmtNode()           {}

// Block represents a sequence of statements with an optional trailing value expression.
type Block struct {
	Stmts    []Stmt
	TailExpr Expr
	Type     *Type
	Diverges bool
	Span     span.Span
}

// --- Expressions ---

// Expr is implemented by all typed HIR expression nodes.
type Expr interface {
	ExprType() *Type
	ExprSpan() span.Span
	exprNode()
}

// IntLitExpr represents an integer literal.
type IntLitExpr struct {
	Value    uint64
	Negative bool
	Raw      string
	Type     *Type
	Span     span.Span
}

func (e *IntLitExpr) ExprType() *Type     { return e.Type }
func (e *IntLitExpr) ExprSpan() span.Span { return e.Span }
func (e *IntLitExpr) exprNode()           {}

// FloatLitExpr represents a floating-point literal.
type FloatLitExpr struct {
	Value float64
	Raw   string
	Type  *Type
	Span  span.Span
}

func (e *FloatLitExpr) ExprType() *Type     { return e.Type }
func (e *FloatLitExpr) ExprSpan() span.Span { return e.Span }
func (e *FloatLitExpr) exprNode()           {}

// StringLitExpr represents a string literal (type `Str`).
type StringLitExpr struct {
	Value string
	Raw   string
	Type  *Type
	Span  span.Span
}

func (e *StringLitExpr) ExprType() *Type     { return e.Type }
func (e *StringLitExpr) ExprSpan() span.Span { return e.Span }
func (e *StringLitExpr) exprNode()           {}

// FStringPart represents a literal or formatted expression segment inside `f"..."`.
type FStringPart struct {
	IsExpr bool
	Lit    string
	Expr   Expr
	Spec   ast.FmtSpec
	Span   span.Span
}

// FStringExpr represents `f"..."` string interpolation (evaluates to owned `String`).
type FStringExpr struct {
	Parts []FStringPart
	Type  *Type
	Span  span.Span
}

func (e *FStringExpr) ExprType() *Type     { return e.Type }
func (e *FStringExpr) ExprSpan() span.Span { return e.Span }
func (e *FStringExpr) exprNode()           {}

// CharLitExpr represents a character literal.
type CharLitExpr struct {
	Value rune
	Raw   string
	Type  *Type
	Span  span.Span
}

func (e *CharLitExpr) ExprType() *Type     { return e.Type }
func (e *CharLitExpr) ExprSpan() span.Span { return e.Span }
func (e *CharLitExpr) exprNode()           {}

// BoolLitExpr represents `true` or `false`.
type BoolLitExpr struct {
	Value bool
	Type  *Type
	Span  span.Span
}

func (e *BoolLitExpr) ExprType() *Type     { return e.Type }
func (e *BoolLitExpr) ExprSpan() span.Span { return e.Span }
func (e *BoolLitExpr) exprNode()           {}

// NoneExpr represents the `none` literal of type `None`.
type NoneExpr struct {
	Type *Type
	Span span.Span
}

func (e *NoneExpr) ExprType() *Type     { return e.Type }
func (e *NoneExpr) ExprSpan() span.Span { return e.Span }
func (e *NoneExpr) exprNode()           {}

// UnionWrapExpr wraps a value into a member slot of a tagged union type.
type UnionWrapExpr struct {
	Value     Expr
	MemberIdx int
	Type      *Type
	Span      span.Span
}

func (e *UnionWrapExpr) ExprType() *Type     { return e.Type }
func (e *UnionWrapExpr) ExprSpan() span.Span { return e.Span }
func (e *UnionWrapExpr) exprNode()           {}

// TypeTestExpr tests whether a union value currently holds one of TargetIndices.
type TypeTestExpr struct {
	Value         Expr
	TargetType    *Type
	TargetIndices []int
	Negated       bool
	Type          *Type
	Span          span.Span
}

func (e *TypeTestExpr) ExprType() *Type     { return e.Type }
func (e *TypeTestExpr) ExprSpan() span.Span { return e.Span }
func (e *TypeTestExpr) exprNode()           {}

// NarrowMemberExpr accesses member MemberIdx of a flow-narrowed union variable.
type NarrowMemberExpr struct {
	Base      Expr
	MemberIdx int
	Type      *Type
	Span      span.Span
}

func (e *NarrowMemberExpr) ExprType() *Type     { return e.Type }
func (e *NarrowMemberExpr) ExprSpan() span.Span { return e.Span }
func (e *NarrowMemberExpr) exprNode()           {}

// UnionSubsetExpr projects a flow-narrowed union variable to a smaller union type.
type UnionSubsetExpr struct {
	Base     Expr
	OrigType *Type
	Type     *Type
	Span     span.Span
}

func (e *UnionSubsetExpr) ExprType() *Type     { return e.Type }
func (e *UnionSubsetExpr) ExprSpan() span.Span { return e.Span }
func (e *UnionSubsetExpr) exprNode()           {}

// CoalesceExpr represents `left ?? right`.
type CoalesceExpr struct {
	Left  Expr
	Right Expr
	Type  *Type
	Span  span.Span
}

func (e *CoalesceExpr) ExprType() *Type     { return e.Type }
func (e *CoalesceExpr) ExprSpan() span.Span { return e.Span }
func (e *CoalesceExpr) exprNode()           {}

// TryExpr represents `expr?` (early-return propagation of Error / None union members).
type TryExpr struct {
	Expr       Expr
	OrigType   *Type
	ErrIndices []int
	ErrMembers []*Type
	ReturnType *Type
	Type       *Type
	Span       span.Span
}

func (e *TryExpr) ExprType() *Type     { return e.Type }
func (e *TryExpr) ExprSpan() span.Span { return e.Span }
func (e *TryExpr) exprNode()           {}

// DivergeExpr represents `return [expr]`, `break`, `continue`, or `os.exit(code)` in expression position.
type DivergeExpr struct {
	Stmt Stmt // *ReturnStmt, *BreakStmt, or *ContinueStmt
	Type *Type
	Span span.Span
}

func (e *DivergeExpr) ExprType() *Type     { return e.Type }
func (e *DivergeExpr) ExprSpan() span.Span { return e.Span }
func (e *DivergeExpr) exprNode()           {}

// IdentExpr represents a variable, constant, or `self` reference.
type IdentExpr struct {
	Name    string
	IsSelf  bool
	IsLocal bool
	IsConst bool
	Type    *Type
	Span    span.Span
}

func (e *IdentExpr) ExprType() *Type     { return e.Type }
func (e *IdentExpr) ExprSpan() span.Span { return e.Span }
func (e *IdentExpr) exprNode()           {}

// FnRefExpr represents taking a function pointer via `&f`.
type FnRefExpr struct {
	Name        string
	MangledName string
	IsExtern    bool
	Type        *Type
	Span        span.Span
}

func (e *FnRefExpr) ExprType() *Type     { return e.Type }
func (e *FnRefExpr) ExprSpan() span.Span { return e.Span }
func (e *FnRefExpr) exprNode()           {}

// MoveExpr represents an explicit `move expr` ownership transfer.
type MoveExpr struct {
	Value Expr
	Type  *Type
	Span  span.Span
}

func (e *MoveExpr) ExprType() *Type     { return e.Type }
func (e *MoveExpr) ExprSpan() span.Span { return e.Span }
func (e *MoveExpr) exprNode()           {}

// EnumLitExpr represents a payload-free `EnumName.VariantName` literal.
type EnumLitExpr struct {
	EnumName    string
	VariantName string
	Value       int64
	Type        *Type
	Span        span.Span
}

func (e *EnumLitExpr) ExprType() *Type     { return e.Type }
func (e *EnumLitExpr) ExprSpan() span.Span { return e.Span }
func (e *EnumLitExpr) exprNode()           {}

// EnumCtorExpr represents constructing a tagged enum variant (with or without payloads).
type EnumCtorExpr struct {
	EnumName    string
	VariantName string
	Tag         int
	Args        []Expr
	ArgModes    []ParamMode
	Type        *Type
	Span        span.Span
}

func (e *EnumCtorExpr) ExprType() *Type     { return e.Type }
func (e *EnumCtorExpr) ExprSpan() span.Span { return e.Span }
func (e *EnumCtorExpr) exprNode()           {}

// UnaryExpr represents a prefix unary operation.
type UnaryExpr struct {
	Op          UnaryOp
	Operand     Expr
	IsLocalAddr bool // true for `&local` / `&mut local`
	Type        *Type
	Span        span.Span
}

func (e *UnaryExpr) ExprType() *Type     { return e.Type }
func (e *UnaryExpr) ExprSpan() span.Span { return e.Span }
func (e *UnaryExpr) exprNode()           {}

// BinaryExpr represents a binary infix operation.
type BinaryExpr struct {
	Op    BinaryOp
	Left  Expr
	Right Expr
	Type  *Type
	Span  span.Span
}

func (e *BinaryExpr) ExprType() *Type     { return e.Type }
func (e *BinaryExpr) ExprSpan() span.Span { return e.Span }
func (e *BinaryExpr) exprNode()           {}

// CallExpr represents a resolved function, method, extern, or built-in runtime call.
type CallExpr struct {
	CalleeName            string
	Callee                Expr // the function pointer of an indirect call, or nil
	CalleeMangled         string
	Receiver              Expr // non-nil for method calls
	ReceiverMode          ParamMode
	ReceiverViewProjected bool
	ReceiverViewName      string
	IsMethod              bool
	IsExtern              bool
	IsBuiltinRuntime      bool
	Args                  []Expr
	ArgModes              []ParamMode
	IsViewProjection      []bool
	ViewNames             []string
	SpawnResult           *Type // the result of the callee when `spawn` runs it, else nil
	InScope               bool  // true when `spawn` occurs inside `thread.scope { ... }`
	Type                  *Type
	Span                  span.Span
}

func (e *CallExpr) ExprType() *Type     { return e.Type }
func (e *CallExpr) ExprSpan() span.Span { return e.Span }
func (e *CallExpr) exprNode()           {}

// BuiltinExpr represents bit/alu/sat/bitcast/bit built-in operations.
// Supported Name values:
// "bitcast", "concat", "alu_add", "alu_sub", "carry_at", "extract",
// "rol", "ror", "rcl", "rcr", "clz", "popcnt", "rev",
// "sat_add", "sat_sub", "bit".
type BuiltinExpr struct {
	Name      string
	TypeArg   *Type  // destination type for bitcast
	ConstArg  uint64 // bit position for carry_at, or hi for extract
	ConstArg2 uint64 // lo for extract
	Args      []Expr
	Type      *Type
	Span      span.Span
}

func (e *BuiltinExpr) ExprType() *Type     { return e.Type }
func (e *BuiltinExpr) ExprSpan() span.Span { return e.Span }
func (e *BuiltinExpr) exprNode()           {}

// ConvertKind identifies explicit numeric/endian conversion calls.
type ConvertKind uint8

const (
	ConvertZX ConvertKind = iota
	ConvertSX
	ConvertTrunc
	ConvertBitcast
	ConvertFloat
	ConvertEndianNative
	ConvertEndianFrom
)

// ConvertExpr represents explicit numeric or endian conversions such as
// `x.u8`, `i16(x)`, `rel.i8.i16`, `x.native`, or `u16be.from(v)`.
type ConvertExpr struct {
	Kind       ConvertKind
	TargetType *Type
	Src        Expr
	Type       *Type
	Span       span.Span
}

func (e *ConvertExpr) ExprType() *Type     { return e.Type }
func (e *ConvertExpr) ExprSpan() span.Span { return e.Span }
func (e *ConvertExpr) exprNode()           {}

// VecOpKind identifies SIMD vector intrinsic operations.
type VecOpKind uint8

const (
	VecSplat VecOpKind = iota
	VecLoad
	VecStore
	VecSwizzleDyn
	VecNew
	VecEq
	VecNe
	VecLt
	VecLe
	VecGt
	VecGe
	VecSelect
	VecMin
	VecMax
	VecClamp
	VecAbs
	VecAny
	VecAll
	VecBitmask
	VecConvert
	VecPackU16Sat
	VecPackI16Sat
	VecPackU8Sat
	VecPackI8Sat
	VecWidenLo
	VecWidenHi
)

// VecOpExpr represents SIMD vector operations including splat, load, store,
// swizzle_dyn, scalar construction, comparisons, select, min/max/clamp/abs,
// mask reductions, element conversions, saturating packs, and widening.
type VecOpExpr struct {
	Op       VecOpKind
	Receiver Expr // non-nil for store / swizzle_dyn
	Args     []Expr
	ArgModes []ParamMode
	Type     *Type
	Span     span.Span
}

func (e *VecOpExpr) ExprType() *Type     { return e.Type }
func (e *VecOpExpr) ExprSpan() span.Span { return e.Span }
func (e *VecOpExpr) exprNode()           {}

// CollOpKind identifies built-in `List[T]` and `Map[K, V]` operations.
type CollOpKind uint8

const (
	ListNew CollOpKind = iota
	ListWithCap
	ListPush
	ListPop
	ListLen
	ListIsEmpty
	ListClear
	ListAsSlice
	MapNew
	MapSet
	MapGet
	MapHas
	MapRemove
	MapLen
	MapClear
	ValueClone      // copy of an array or a struct of plain data
	SliceCopyFrom   // dst.copy_from(src)
	SliceCopyWithin // s.copy_within(from, to, count)
	SliceSplitAt    // s.split_at(mid) -> ([]T, []T)
	SliceSplitAtMut // s.split_at_mut(mid) -> (mut []T, mut []T)
	SliceSwapAt     // s.swap_at(i, j)
	SliceAsEndian   // s.as_u16le / s.as_u16le_mut / ...
)

// CollOpExpr represents a built-in associated function or method of `List[T]` and
// `Map[K, V]`, or a built-in copy of an array, a struct or a slice.
type CollOpExpr struct {
	Op         CollOpKind
	TargetType *Type // type of the receiver
	Receiver   Expr  // nil for ListNew/ListWithCap/MapNew
	Args       []Expr
	ArgModes   []ParamMode
	Type       *Type
	Span       span.Span
}

func (e *CollOpExpr) ExprType() *Type     { return e.Type }
func (e *CollOpExpr) ExprSpan() span.Span { return e.Span }
func (e *CollOpExpr) exprNode()           {}

// ViewProjExpr projects a struct value into a named `view` (e.g. `return self`
// in a method returning `CpuBus`, or `let bus CpuBus = gb`).
type ViewProjExpr struct {
	Target   Expr
	ViewName string
	Type     *Type
	Span     span.Span
}

func (e *ViewProjExpr) ExprType() *Type     { return e.Type }
func (e *ViewProjExpr) ExprSpan() span.Span { return e.Span }
func (e *ViewProjExpr) exprNode()           {}

// StringOpKind identifies built-in `String` and `Str` operations.
type StringOpKind uint8

const (
	StrNew StringOpKind = iota
	StrFrom
	StrToString
	StrFromSlice
	StrClone
	StrPushByte
	StrPushStr
	StrPushString
	StrPushU64
	StrPushI64
	StrPushHex
	StrLen
	StrIsEmpty
	StrByteAt
	StrAsBytes
	StrCStr
	StrEq
	StrEqStr
	StrClear
)

// StringOpExpr represents a built-in `String` or `Str` associated function or method.
type StringOpExpr struct {
	Op       StringOpKind
	Receiver Expr // nil for StrNew/StrFrom/StrFromSlice
	Args     []Expr
	ArgModes []ParamMode
	Type     *Type
	Span     span.Span
}

func (e *StringOpExpr) ExprType() *Type     { return e.Type }
func (e *StringOpExpr) ExprSpan() span.Span { return e.Span }
func (e *StringOpExpr) exprNode()           {}

// EndianMemOpKind identifies unaligned endian memory read/write helpers on byte containers.
type EndianMemOpKind uint8

const (
	MemReadU16LE EndianMemOpKind = iota
	MemReadU32LE
	MemReadU16BE
	MemReadU32BE
	MemWriteU16LE
	MemWriteU32LE
	MemWriteU16BE
	MemWriteU32BE
)

// EndianMemOpExpr represents `buf.read_u32le(off)` / `buf.write_u32le(off, v)` etc.
type EndianMemOpExpr struct {
	Op       EndianMemOpKind
	Receiver Expr
	Args     []Expr
	Type     *Type
	Span     span.Span
}

func (e *EndianMemOpExpr) ExprType() *Type     { return e.Type }
func (e *EndianMemOpExpr) ExprSpan() span.Span { return e.Span }
func (e *EndianMemOpExpr) exprNode()           {}

// MathOpKind identifies floating-point math helpers (UFCS or `math.*`).
type MathOpKind uint8

const (
	MathSqrt MathOpKind = iota
	MathAbs
	MathFloor
	MathCeil
	MathTrunc
	MathRound
	MathIsNan
	MathIsInf
	MathClamp
)

// MathOpExpr represents floating-point math helpers on `f32`/`f64`.
type MathOpExpr struct {
	Op   MathOpKind
	Args []Expr // 1 arg for unary ops; [x, lo, hi] for MathClamp
	Type *Type
	Span span.Span
}

func (e *MathOpExpr) ExprType() *Type     { return e.Type }
func (e *MathOpExpr) ExprSpan() span.Span { return e.Span }
func (e *MathOpExpr) exprNode()           {}

// OsOpKind identifies safe `os.*` built-in operations.
type OsOpKind uint8

const (
	OsArgc OsOpKind = iota
	OsArgv
	OsReadFile
	OsWriteFile
	OsExec
	OsExecArgs
	OsPrint
	OsPrintln
	OsEprint
	OsEprintln
	OsExit
	OsIsDir
	OsListDir
	OsRemoveFile
	OsMkdirAll
	OsPid
)

// OsOpExpr represents safe `os.*` built-in operations.
type OsOpExpr struct {
	Op       OsOpKind
	Args     []Expr
	ArgModes []ParamMode
	Diverges bool
	Type     *Type
	Span     span.Span
}

func (e *OsOpExpr) ExprType() *Type     { return e.Type }
func (e *OsOpExpr) ExprSpan() span.Span { return e.Span }
func (e *OsOpExpr) exprNode()           {}

// FieldExpr represents field access `target.field` (struct field, bitstruct field, `.raw`, or view field).
type FieldExpr struct {
	Target      Expr
	Field       string
	IsBitField  bool
	BitField    *BitFieldDef
	IsRaw       bool
	IsViewField bool
	ViewField   *ViewFieldDef
	Type        *Type
	Span        span.Span
}

func (e *FieldExpr) ExprType() *Type     { return e.Type }
func (e *FieldExpr) ExprSpan() span.Span { return e.Span }
func (e *FieldExpr) exprNode()           {}

// PtrFieldExpr represents raw pointer field access `ptr->field` (checked for unsafe in borrowck).
type PtrFieldExpr struct {
	Ptr        Expr
	Field      string
	IsBitField bool
	BitField   *BitFieldDef
	IsRaw      bool
	Type       *Type
	Span       span.Span
}

func (e *PtrFieldExpr) ExprType() *Type     { return e.Type }
func (e *PtrFieldExpr) ExprSpan() span.Span { return e.Span }
func (e *PtrFieldExpr) exprNode()           {}

// IndexExpr represents array, slice, pointer, or `List[T]` indexing.
type IndexExpr struct {
	Target Expr
	Index  Expr
	IsList bool
	Type   *Type
	Span   span.Span
}

func (e *IndexExpr) ExprType() *Type     { return e.Type }
func (e *IndexExpr) ExprSpan() span.Span { return e.Span }
func (e *IndexExpr) exprNode()           {}

// SliceRangeExpr represents array/slice sub-slicing `arr[lo:hi]`.
type SliceRangeExpr struct {
	Target Expr
	Lo     Expr // may be nil
	Hi     Expr // may be nil
	Type   *Type
	Span   span.Span
}

func (e *SliceRangeExpr) ExprType() *Type     { return e.Type }
func (e *SliceRangeExpr) ExprSpan() span.Span { return e.Span }
func (e *SliceRangeExpr) exprNode()           {}

// TupleLitExpr represents `(e1, e2, ...)`.
type TupleLitExpr struct {
	Elems []Expr
	Type  *Type
	Span  span.Span
}

func (e *TupleLitExpr) ExprType() *Type     { return e.Type }
func (e *TupleLitExpr) ExprSpan() span.Span { return e.Span }
func (e *TupleLitExpr) exprNode()           {}

// TupleIndexExpr represents `target.0`, `target.1`, etc.
type TupleIndexExpr struct {
	Target Expr
	Index  int
	Type   *Type
	Span   span.Span
}

func (e *TupleIndexExpr) ExprType() *Type     { return e.Type }
func (e *TupleIndexExpr) ExprSpan() span.Span { return e.Span }
func (e *TupleIndexExpr) exprNode()           {}

// CascadeStepKind classifies a single `..` step inside a CascadeExpr.
type CascadeStepKind uint8

const (
	CascadeFieldAssign CascadeStepKind = iota
	CascadeIndexAssign
	CascadeCall
)

// CascadeStep describes one typed step inside a `..` cascade expression.
type CascadeStep struct {
	Kind  CascadeStepKind
	Name  string
	Field *FieldExpr // populated for CascadeFieldAssign
	Index *IndexExpr // populated for CascadeIndexAssign
	Call  Expr       // populated for CascadeCall
	Op    AssignOp
	Value Expr
	Span  span.Span
}

// CascadeExpr represents `target ..step1 ..step2 ...`.
type CascadeExpr struct {
	Target  Expr
	InPlace bool // true for LValue targets, false for RValue temporaries
	Steps   []CascadeStep
	Type    *Type
	Span    span.Span
}

func (e *CascadeExpr) ExprType() *Type     { return e.Type }
func (e *CascadeExpr) ExprSpan() span.Span { return e.Span }
func (e *CascadeExpr) exprNode()           {}

// StructLitField represents one initialized field in a struct or bitstruct literal.
type StructLitField struct {
	Name     string
	Value    Expr
	BitField *BitFieldDef
	Span     span.Span
}

// StructLitExpr represents `Name { field: expr, ... }` for structs and bitstructs.
type StructLitExpr struct {
	Name        string
	IsBitStruct bool
	Fields      []StructLitField
	FixedVal    uint64 // pre-shifted fixed field values for bitstructs
	Type        *Type
	Span        span.Span
}

func (e *StructLitExpr) ExprType() *Type     { return e.Type }
func (e *StructLitExpr) ExprSpan() span.Span { return e.Span }
func (e *StructLitExpr) exprNode()           {}

// ArrayLitExpr represents `[e1, e2, ...]`.
type ArrayLitExpr struct {
	Elems []Expr
	Type  *Type
	Span  span.Span
}

func (e *ArrayLitExpr) ExprType() *Type     { return e.Type }
func (e *ArrayLitExpr) ExprSpan() span.Span { return e.Span }
func (e *ArrayLitExpr) exprNode()           {}

// BlockExpr wraps a *Block as an expression.
type BlockExpr struct {
	Block *Block
	Type  *Type
	Span  span.Span
}

func (e *BlockExpr) ExprType() *Type     { return e.Type }
func (e *BlockExpr) ExprSpan() span.Span { return e.Span }
func (e *BlockExpr) exprNode()           {}

// IfExpr represents `if cond { ... } (else ...)?`.
type IfExpr struct {
	Cond     Expr
	Then     *Block
	Else     Expr // nil, *BlockExpr, or *IfExpr
	Type     *Type
	Diverges bool
	Span     span.Span
}

func (e *IfExpr) ExprType() *Type     { return e.Type }
func (e *IfExpr) ExprSpan() span.Span { return e.Span }
func (e *IfExpr) exprNode()           {}

// SwitchArmKind classifies a single pattern or condition item inside a SwitchArm.
type SwitchArmKind uint8

const (
	ArmBitPat SwitchArmKind = iota
	ArmInt
	ArmEnum
	ArmType
	ArmWildcard
	ArmCond
)

// SwitchBinding describes a bound variable extracted from a `bits(...)`, enum payload, or union type pattern.
type SwitchBinding struct {
	Name   string
	Type   *Type
	MSB    uint8 // for ArmBitPat
	LSB    uint8 // for ArmBitPat
	Signed bool  // for ArmBitPat
	Index  int   // payload index for ArmEnum (0-based) or member index for ArmType
	Span   span.Span
}

// SwitchItem describes one comma-separated pattern or condition in a `case` arm.
type SwitchItem struct {
	Kind        SwitchArmKind
	Mask        uint64
	Value       uint64
	Lo          int64
	Hi          int64
	IsRange     bool
	EnumName    string
	EnumVariant string
	EnumTag     int
	EnumValue   int64
	MatchType   *Type // for ArmType
	MemberIdx   int   // member index in scrutinee union for ArmType
	Cond        Expr  // for ArmCond (tagless switch)
	Bindings    []SwitchBinding
	Span        span.Span
}

// SwitchArm describes a single typed arm (`case a, b: ...` or `else: ...`).
type SwitchArm struct {
	Index     int
	IsDefault bool
	Items     []SwitchItem
	Body      *Block
	Span      span.Span
}

// SwitchExpr represents a typed `if x { case ... }` or `if { case ... }` expression.
type SwitchExpr struct {
	Scrutinee          Expr // nil for tagless switch
	Tagless            bool
	PatPlan            *pat.Plan // populated for int / bitstruct switches
	UnionScrutOrigType *Type     // physical union type when switching on a narrowed union
	Exhaustive         bool      // true when switch covers all possible values/members
	Arms               []*SwitchArm
	Type               *Type
	Diverges           bool
	Span               span.Span
}

func (e *SwitchExpr) ExprType() *Type     { return e.Type }
func (e *SwitchExpr) ExprSpan() span.Span { return e.Span }
func (e *SwitchExpr) exprNode()           {}

// UnsafeExpr represents `unsafe { ... }`.
type UnsafeExpr struct {
	Body     *Block
	Type     *Type
	Diverges bool
	Span     span.Span
}

func (e *UnsafeExpr) ExprType() *Type     { return e.Type }
func (e *UnsafeExpr) ExprSpan() span.Span { return e.Span }
func (e *UnsafeExpr) exprNode()           {}

// ScopeExpr represents a checked `thread.scope { ... }` block.
type ScopeExpr struct {
	Body *Block
	Type *Type
	Span span.Span
}

func (e *ScopeExpr) ExprType() *Type     { return e.Type }
func (e *ScopeExpr) ExprSpan() span.Span { return e.Span }
func (e *ScopeExpr) exprNode()           {}

// ClosureCapture records one outer local variable captured by a second-class closure.
type ClosureCapture struct {
	Name  string
	Type  *Type
	IsMut bool
	Span  span.Span
}

// ClosureExpr represents a checked closure literal `|...| ...`.
// Non-capturing closures lower to a plain function pointer; capturing closures
// are second-class and specialize direct call sites with a stack env struct.
type ClosureExpr struct {
	Params        []*ParamDef
	ReturnType    *Type
	Captures      []ClosureCapture
	Body          *Block
	Type          *Type
	MangledName   string
	EnvStructName string // non-empty iff capturing
	Specialized   bool   // true when consumed as a direct call argument
	Span          span.Span
}

func (e *ClosureExpr) ExprType() *Type     { return e.Type }
func (e *ClosureExpr) ExprSpan() span.Span { return e.Span }
func (e *ClosureExpr) exprNode()           {}

// AsmOperand represents a single inline assembly operand.
type AsmOperand struct {
	Dir        AsmDir
	Constraint string
	Expr       Expr
	Span       span.Span
}

// AsmExpr represents `asm("template", operands..., options(...))`.
type AsmExpr struct {
	Template string
	Operands []AsmOperand
	Options  []string
	Type     *Type
	Span     span.Span
}

func (e *AsmExpr) ExprType() *Type     { return e.Type }
func (e *AsmExpr) ExprSpan() span.Span { return e.Span }
func (e *AsmExpr) exprNode()           {}

// ErrorExpr represents a failed expression for error recovery.
type ErrorExpr struct {
	Type *Type
	Span span.Span
}

func (e *ErrorExpr) ExprType() *Type     { return e.Type }
func (e *ErrorExpr) ExprSpan() span.Span { return e.Span }
func (e *ErrorExpr) exprNode()           {}

// SizeOfExpr represents `size_of(T)`.
type SizeOfExpr struct {
	TargetType *Type
	Type       *Type
	Span       span.Span
}

func (e *SizeOfExpr) ExprType() *Type     { return e.Type }
func (e *SizeOfExpr) ExprSpan() span.Span { return e.Span }
func (e *SizeOfExpr) exprNode()           {}

// OffsetOfExpr represents `offset_of(T, field)`.
type OffsetOfExpr struct {
	TargetType *Type
	Field      string
	Type       *Type
	Span       span.Span
}

func (e *OffsetOfExpr) ExprType() *Type     { return e.Type }
func (e *OffsetOfExpr) ExprSpan() span.Span { return e.Span }
func (e *OffsetOfExpr) exprNode()           {}

// SliceFromRawExpr represents `slice_from_raw(ptr, count)`.
type SliceFromRawExpr struct {
	Ptr   Expr
	Count Expr
	Type  *Type
	Span  span.Span
}

func (e *SliceFromRawExpr) ExprType() *Type     { return e.Type }
func (e *SliceFromRawExpr) ExprSpan() span.Span { return e.Span }
func (e *SliceFromRawExpr) exprNode()           {}
