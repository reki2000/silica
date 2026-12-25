package hir

import (
	"silica/internal/pat"
	"silica/internal/span"
)

// ParamMode specifies the borrow or ownership mode of a parameter, view field, or call argument.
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

// AssignOp identifies the operator in an AssignStmt.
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

// Attr represents a resolved declaration attribute such as `@repr(c)` or `@export("flutter")`.
type Attr struct {
	Name string
	Args []string
	Span span.Span
}

// Program is the root typed HIR container consumed by borrowck and codegen.
type Program struct {
	Package        string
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

// StructDef describes a resolved struct declaration (including synthetic AluFlags_* structs).
type StructDef struct {
	Name        string
	TypeParams  []TypeParamDef
	Fields      map[string]*FieldDef
	Order       []string
	Attrs       []Attr
	IsReprC     bool
	IsSaveState bool
	IsNonCopy   bool
	IsSynthetic bool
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

// EnumDef describes a resolved enum declaration.
type EnumDef struct {
	Name       string
	Variants   []*EnumVariantDef
	VariantMap map[string]*EnumVariantDef
	Attrs      []Attr
	Pub        bool
	Span       span.Span
}

// EnumVariantDef describes a single enum variant and its resolved numeric value.
type EnumVariantDef struct {
	Name  string
	Value int64
	Span  span.Span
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
	Mode      ParamMode // ModeIn or ModeInout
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
	TypeParams []TypeParamDef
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

// TypeParamDef describes a generic type parameter `<T>` or `<B: Bus>`.
type TypeParamDef struct {
	Name  string
	Bound string
	Span  span.Span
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
	CC              string // "c" or "interp"
	Pub             bool
	Attrs           []Attr
	TypeParams      []TypeParamDef
	TypeSubst       map[string]*Type
	Params          []*ParamDef
	ReturnType      *Type
	Body            *Block
	HasBecome       bool
	OrigGeneric     bool // true if produced from a generic template via monomorphization
	Span            span.Span
}

// --- Statements ---

// Stmt is implemented by all HIR statement nodes.
type Stmt interface {
	StmtSpan() span.Span
	stmtNode()
}

// LetStmt represents both `let` (Mutable == false) and `var` (Mutable == true).
type LetStmt struct {
	Name    string
	Type    *Type
	Init    Expr
	Mutable bool
	Span    span.Span
}

func (s *LetStmt) StmtSpan() span.Span { return s.Span }
func (s *LetStmt) stmtNode()           {}

// ReturnStmt represents `return expr?;`.
type ReturnStmt struct {
	Value Expr // nil for bare return
	Span  span.Span
}

func (s *ReturnStmt) StmtSpan() span.Span { return s.Span }
func (s *ReturnStmt) stmtNode()           {}

// BecomeStmt represents `become callee(args...);`.
type BecomeStmt struct {
	Call *CallExpr
	Span span.Span
}

func (s *BecomeStmt) StmtSpan() span.Span { return s.Span }
func (s *BecomeStmt) stmtNode()           {}

// BreakStmt represents `break;`.
type BreakStmt struct {
	Span span.Span
}

func (s *BreakStmt) StmtSpan() span.Span { return s.Span }
func (s *BreakStmt) stmtNode()           {}

// ContinueStmt represents `continue;`.
type ContinueStmt struct {
	Span span.Span
}

func (s *ContinueStmt) StmtSpan() span.Span { return s.Span }
func (s *ContinueStmt) stmtNode()           {}

// WhileStmt represents `while cond { body }`.
type WhileStmt struct {
	Cond Expr
	Body *Block
	Span span.Span
}

func (s *WhileStmt) StmtSpan() span.Span { return s.Span }
func (s *WhileStmt) stmtNode()           {}

// AssignStmt represents `lhs op rhs;`.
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

// StringLitExpr represents a string literal.
type StringLitExpr struct {
	Value string
	Raw   string
	Type  *Type
	Span  span.Span
}

func (e *StringLitExpr) ExprType() *Type     { return e.Type }
func (e *StringLitExpr) ExprSpan() span.Span { return e.Span }
func (e *StringLitExpr) exprNode()           {}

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

// IdentExpr represents a variable or `self` reference.
type IdentExpr struct {
	Name    string
	IsSelf  bool
	IsLocal bool
	Type    *Type
	Span    span.Span
}

func (e *IdentExpr) ExprType() *Type     { return e.Type }
func (e *IdentExpr) ExprSpan() span.Span { return e.Span }
func (e *IdentExpr) exprNode()           {}

// EnumLitExpr represents `EnumName.VariantName`.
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

// UnaryExpr represents a prefix unary operation.
type UnaryExpr struct {
	Op          UnaryOp
	Operand     Expr
	IsLocalAddr bool // true for `&local` / `&mut local` (including indexing/fields of a local variable)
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
	Type                  *Type
	Span                  span.Span
}

func (e *CallExpr) ExprType() *Type     { return e.Type }
func (e *CallExpr) ExprSpan() span.Span { return e.Span }
func (e *CallExpr) exprNode()           {}

// BuiltinExpr represents `@bitcast`, `@concat`, `@alu_add`, `@alu_sub`, or `@carry_at`.
type BuiltinExpr struct {
	Name     string
	TypeArg  *Type  // destination type for @bitcast
	ConstArg uint64 // bit position for @carry_at
	Args     []Expr
	Type     *Type
	Span     span.Span
}

func (e *BuiltinExpr) ExprType() *Type     { return e.Type }
func (e *BuiltinExpr) ExprSpan() span.Span { return e.Span }
func (e *BuiltinExpr) exprNode()           {}

// ConvertKind identifies explicit width/endian conversion calls.
type ConvertKind uint8

const (
	ConvertZX ConvertKind = iota
	ConvertSX
	ConvertTrunc
	ConvertEndianNative
	ConvertEndianFrom
)

// ConvertExpr represents `.zx<T>()`, `.sx<T>()`, `.trunc<T>()`, `.native()`, or `u16be.from(v)`.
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
)

// VecOpExpr represents `vec<T, N>.splat(v)`, `vec<T, N>.load(a)`, `v.store(inout a)`, or `lut.swizzle_dyn(idx)`.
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

// IndexExpr represents array/slice/pointer indexing or single-bit integer indexing `x[b]`.
type IndexExpr struct {
	Target     Expr
	Index      Expr
	IsBitIndex bool
	Type       *Type
	Span       span.Span
}

func (e *IndexExpr) ExprType() *Type     { return e.Type }
func (e *IndexExpr) ExprSpan() span.Span { return e.Span }
func (e *IndexExpr) exprNode()           {}

// BitSliceExpr represents constant integer bit-slicing `x[hi:lo]`.
type BitSliceExpr struct {
	Target Expr
	Hi     uint8
	Lo     uint8
	Type   *Type
	Span   span.Span
}

func (e *BitSliceExpr) ExprType() *Type     { return e.Type }
func (e *BitSliceExpr) ExprSpan() span.Span { return e.Span }
func (e *BitSliceExpr) exprNode()           {}

// SliceRangeExpr represents array/slice sub-slicing `arr[hi:lo]`.
type SliceRangeExpr struct {
	Target Expr
	Hi     Expr
	Lo     Expr
	Type   *Type
	Span   span.Span
}

func (e *SliceRangeExpr) ExprType() *Type     { return e.Type }
func (e *SliceRangeExpr) ExprSpan() span.Span { return e.Span }
func (e *SliceRangeExpr) exprNode()           {}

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

// MatchArmKind classifies a match arm pattern.
type MatchArmKind uint8

const (
	ArmBitPat MatchArmKind = iota
	ArmInt
	ArmEnum
	ArmWildcard
)

// MatchBinding describes a bound variable extracted from a `0b[...]` pattern segment.
type MatchBinding struct {
	Name   string
	Type   *Type
	MSB    uint8
	LSB    uint8
	Signed bool
	Span   span.Span
}

// MatchArm describes a single typed match arm.
type MatchArm struct {
	Kind        MatchArmKind
	Index       int
	Mask        uint64
	Value       uint64
	Lo          int64
	Hi          int64
	IsRange     bool
	EnumName    string
	EnumVariant string
	EnumValue   int64
	Bindings    []MatchBinding
	Body        *Block
	Span        span.Span
}

// MatchExpr represents a typed match expression with optional bit-pattern lowering plan.
type MatchExpr struct {
	Scrutinee Expr
	PatPlan   *pat.Plan
	Arms      []*MatchArm
	Type      *Type
	Diverges  bool
	Span      span.Span
}

func (e *MatchExpr) ExprType() *Type     { return e.Type }
func (e *MatchExpr) ExprSpan() span.Span { return e.Span }
func (e *MatchExpr) exprNode()           {}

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

// AsmOperand represents a single inline assembly operand.
type AsmOperand struct {
	Dir        AsmDir
	Constraint string
	Expr       Expr
	Span       span.Span
}

// AsmExpr represents `asm!("template", operands..., options(...))`.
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
