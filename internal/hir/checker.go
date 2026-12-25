package hir

import (
	"fmt"
	"strconv"
	"strings"

	"silica/internal/ast"
	"silica/internal/pat"
	"silica/internal/span"
)

type varEntry struct {
	name    string
	typ     *Type
	mutable bool
	isSelf  bool
	isLocal bool // true for local let/var or non-pointer value parameters
}

type scope struct {
	parent *scope
	vars   map[string]*varEntry
}

func newScope(parent *scope) *scope {
	return &scope{
		parent: parent,
		vars:   make(map[string]*varEntry),
	}
}

func (s *scope) define(name string, typ *Type, mutable, isSelf bool) {
	s.vars[name] = &varEntry{
		name:    name,
		typ:     typ,
		mutable: mutable,
		isSelf:  isSelf,
		isLocal: true,
	}
}

func (s *scope) lookup(name string) *varEntry {
	for cur := s; cur != nil; cur = cur.parent {
		if v, ok := cur.vars[name]; ok {
			return v
		}
	}
	return nil
}

type builtinSig struct {
	params []*ParamDef
	ret    *Type
}

var builtinRuntimeFuncs = map[string]builtinSig{
	"print_u64": {
		params: []*ParamDef{{Name: "v", Mode: ModeIn, Type: IntType(64, false)}},
		ret:    VoidType(),
	},
	"print_i64": {
		params: []*ParamDef{{Name: "v", Mode: ModeIn, Type: IntType(64, true)}},
		ret:    VoidType(),
	},
	"print_hex": {
		params: []*ParamDef{{Name: "v", Mode: ModeIn, Type: IntType(64, false)}},
		ret:    VoidType(),
	},
	"assert_eq": {
		params: []*ParamDef{
			{Name: "got", Mode: ModeIn, Type: IntType(64, false)},
			{Name: "want", Mode: ModeIn, Type: IntType(64, false)},
		},
		ret: VoidType(),
	},
	"assert_true": {
		params: []*ParamDef{{Name: "cond", Mode: ModeIn, Type: BoolType()}},
		ret:    VoidType(),
	},
}

type checker struct {
	prog  *Program
	diags *span.DiagBag

	astStructs    []*ast.StructDecl
	astEnums      []*ast.EnumDecl
	astBitStructs []*ast.BitStructDecl
	astViews      []*ast.ViewDecl
	astInterfaces []*ast.InterfaceDecl
	astImpls      []*ast.ImplDecl
	astFuncs      []*ast.FnDecl
	astExterns    []*ast.ExternBlock

	genericFuncs   map[string]*funcTemplate
	genericMethods map[string]map[string]*funcTemplate // ownerType -> methodName -> template
	monoCache      map[string]*FuncDef

	concreteFuncDecls   []pendingFunc
	concreteMethodDecls []pendingFunc

	typeSubst   map[string]*Type
	curSelfType *Type
	curFunc     *FuncDef
	scope       *scope
	loopDepth   int
	inUnsafe    bool
}

type pendingFunc struct {
	fn   *FuncDef
	decl *ast.FnDecl
}

// Check type-checks file, validates bitstructs, views, interfaces, and bit-pattern
// matches, monomorphizes reachable generic instantiations, and returns a typed HIR Program.
func Check(file *ast.File, diags *span.DiagBag) *Program {
	if diags == nil {
		diags = &span.DiagBag{}
	}
	pkg := ""
	if file != nil {
		pkg = file.Package
	}
	c := &checker{
		prog:           newProgram(pkg),
		diags:          diags,
		genericFuncs:   make(map[string]*funcTemplate),
		genericMethods: make(map[string]map[string]*funcTemplate),
		monoCache:      make(map[string]*FuncDef),
	}
	if file == nil {
		return c.prog
	}

	c.collectDecls(file)
	c.resolveStructs()
	c.resolveEnums()
	c.resolveBitStructs()
	c.resolveViews()
	c.resolveInterfaces()
	c.resolveExterns()
	c.registerFuncsAndImpls()
	c.checkAllBodies()

	return c.prog
}

func (c *checker) errorf(code string, sp span.Span, msg string) {
	c.diags.Errorf(code, sp, msg)
}

func convertParamMode(m ast.ParamMode) ParamMode {
	switch m {
	case ast.ModeIn:
		return ModeIn
	case ast.ModeInout:
		return ModeInout
	case ast.ModeMove:
		return ModeMove
	default:
		return ModeIn
	}
}

func convertAssignOp(op ast.AssignOp) AssignOp {
	switch op {
	case ast.AssignEq:
		return AssignEq
	case ast.AssignPlusPercentEq:
		return AssignPlusPercentEq
	case ast.AssignMinusPercentEq:
		return AssignMinusPercentEq
	case ast.AssignPlusEq:
		return AssignPlusEq
	case ast.AssignMinusEq:
		return AssignMinusEq
	case ast.AssignPipeEq:
		return AssignPipeEq
	case ast.AssignAmpEq:
		return AssignAmpEq
	case ast.AssignCaretEq:
		return AssignCaretEq
	default:
		return AssignEq
	}
}

func convertUnaryOp(op ast.UnaryOp) UnaryOp {
	switch op {
	case ast.UnaryNeg:
		return UnaryNeg
	case ast.UnaryNot:
		return UnaryNot
	case ast.UnaryBitNot:
		return UnaryBitNot
	case ast.UnaryAddrOf:
		return UnaryAddrOf
	case ast.UnaryAddrOfMut:
		return UnaryAddrOfMut
	case ast.UnaryDeref:
		return UnaryDeref
	default:
		return UnaryNeg
	}
}

func convertBinaryOp(op ast.BinaryOp) BinaryOp {
	switch op {
	case ast.BinMul:
		return BinMul
	case ast.BinDiv:
		return BinDiv
	case ast.BinMod:
		return BinMod
	case ast.BinMulWrap:
		return BinMulWrap
	case ast.BinAdd:
		return BinAdd
	case ast.BinSub:
		return BinSub
	case ast.BinAddWrap:
		return BinAddWrap
	case ast.BinSubWrap:
		return BinSubWrap
	case ast.BinAddSat:
		return BinAddSat
	case ast.BinSubSat:
		return BinSubSat
	case ast.BinShl:
		return BinShl
	case ast.BinShr:
		return BinShr
	case ast.BinShlWrap:
		return BinShlWrap
	case ast.BinShrWrap:
		return BinShrWrap
	case ast.BinBitAnd:
		return BinBitAnd
	case ast.BinBitXor:
		return BinBitXor
	case ast.BinBitOr:
		return BinBitOr
	case ast.BinEq:
		return BinEq
	case ast.BinNe:
		return BinNe
	case ast.BinLt:
		return BinLt
	case ast.BinLe:
		return BinLe
	case ast.BinGt:
		return BinGt
	case ast.BinGe:
		return BinGe
	case ast.BinLogAnd:
		return BinLogAnd
	case ast.BinLogOr:
		return BinLogOr
	default:
		return BinAdd
	}
}

func convertAsmDir(d ast.AsmDir) AsmDir {
	switch d {
	case ast.AsmIn:
		return AsmIn
	case ast.AsmOut:
		return AsmOut
	case ast.AsmInOut:
		return AsmInOut
	case ast.AsmLateOut:
		return AsmLateOut
	default:
		return AsmIn
	}
}

func convertAttrs(raw []ast.Attr) []Attr {
	if len(raw) == 0 {
		return nil
	}
	out := make([]Attr, 0, len(raw))
	for _, a := range raw {
		var args []string
		for _, arg := range a.Args {
			switch e := arg.(type) {
			case *ast.StringLitExpr:
				args = append(args, e.Value)
			case *ast.IdentExpr:
				args = append(args, e.Name)
			case *ast.IntLitExpr:
				args = append(args, e.Raw)
			}
		}
		out = append(out, Attr{Name: a.Name, Args: args, Span: a.Span})
	}
	return out
}

func hasAttr(attrs []Attr, name string) bool {
	for _, a := range attrs {
		if a.Name == name {
			return true
		}
	}
	return false
}

func attrArg(attrs []Attr, name string) (string, bool) {
	for _, a := range attrs {
		if a.Name == name && len(a.Args) > 0 {
			return a.Args[0], true
		}
	}
	return "", false
}

func convertTypeParams(raw []ast.TypeParam) []TypeParamDef {
	if len(raw) == 0 {
		return nil
	}
	out := make([]TypeParamDef, 0, len(raw))
	for _, tp := range raw {
		out = append(out, TypeParamDef{Name: tp.Name, Bound: tp.Bound, Span: tp.Span})
	}
	return out
}

// --- Pass 1: Collect Declarations ---

func (c *checker) collectDecls(file *ast.File) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.StructDecl:
			c.astStructs = append(c.astStructs, d)
			if _, exists := c.prog.Structs[d.Name]; exists {
				c.errorf("E0201", d.Span, fmt.Sprintf("duplicate struct declaration `%s`", d.Name))
				continue
			}
			attrs := convertAttrs(d.Attrs)
			c.prog.Structs[d.Name] = &StructDef{
				Name:        d.Name,
				TypeParams:  convertTypeParams(d.TypeParams),
				Fields:      make(map[string]*FieldDef),
				Attrs:       attrs,
				IsReprC:     hasAttr(attrs, "repr"),
				IsSaveState: hasAttr(attrs, "savestate"),
				IsNonCopy:   hasAttr(attrs, "noncopy"),
				Pub:         d.Pub,
				Span:        d.Span,
			}
			c.prog.StructOrder = append(c.prog.StructOrder, d.Name)

		case *ast.EnumDecl:
			c.astEnums = append(c.astEnums, d)
			if _, exists := c.prog.Enums[d.Name]; exists {
				c.errorf("E0201", d.Span, fmt.Sprintf("duplicate enum declaration `%s`", d.Name))
				continue
			}
			c.prog.Enums[d.Name] = &EnumDef{
				Name:       d.Name,
				VariantMap: make(map[string]*EnumVariantDef),
				Attrs:      convertAttrs(d.Attrs),
				Pub:        d.Pub,
				Span:       d.Span,
			}
			c.prog.EnumOrder = append(c.prog.EnumOrder, d.Name)

		case *ast.BitStructDecl:
			c.astBitStructs = append(c.astBitStructs, d)
			if _, exists := c.prog.BitStructs[d.Name]; exists {
				c.errorf("E0205", d.Span, fmt.Sprintf("duplicate bitstruct declaration `%s`", d.Name))
				continue
			}
			c.prog.BitStructs[d.Name] = &BitStructDef{
				Name:   d.Name,
				Fields: make(map[string]*BitFieldDef),
				Attrs:  convertAttrs(d.Attrs),
				Pub:    d.Pub,
				Span:   d.Span,
			}
			c.prog.BitStructOrder = append(c.prog.BitStructOrder, d.Name)

		case *ast.ViewDecl:
			c.astViews = append(c.astViews, d)
			if _, exists := c.prog.Views[d.Name]; exists {
				c.errorf("E0206", d.Span, fmt.Sprintf("duplicate view declaration `%s`", d.Name))
				continue
			}
			c.prog.Views[d.Name] = &ViewDef{
				Name:   d.Name,
				Target: d.Target,
				Fields: make(map[string]*ViewFieldDef),
				Attrs:  convertAttrs(d.Attrs),
				Pub:    d.Pub,
				Span:   d.Span,
			}
			c.prog.ViewOrder = append(c.prog.ViewOrder, d.Name)

		case *ast.InterfaceDecl:
			c.astInterfaces = append(c.astInterfaces, d)
			if _, exists := c.prog.Interfaces[d.Name]; exists {
				c.errorf("E0201", d.Span, fmt.Sprintf("duplicate interface declaration `%s`", d.Name))
				continue
			}
			c.prog.Interfaces[d.Name] = &InterfaceDef{
				Name:    d.Name,
				Methods: make(map[string]*FuncSig),
				Attrs:   convertAttrs(d.Attrs),
				Pub:     d.Pub,
				Span:    d.Span,
			}

		case *ast.ImplDecl:
			c.astImpls = append(c.astImpls, d)

		case *ast.FnDecl:
			c.astFuncs = append(c.astFuncs, d)

		case *ast.ExternBlock:
			c.astExterns = append(c.astExterns, d)
		}
	}
}

// --- Type Expression Resolution ---

func (c *checker) resolveNominalType(name string, sp span.Span) *Type {
	if name == "Self" && c.curSelfType != nil {
		return c.curSelfType
	}
	if rep, ok := c.typeSubst[name]; ok {
		return rep
	}
	if pt, ok := parsePrimitiveType(name); ok {
		return pt
	}
	if _, ok := c.prog.Structs[name]; ok {
		return StructType(name)
	}
	if _, ok := c.prog.Enums[name]; ok {
		return EnumType(name)
	}
	if _, ok := c.prog.BitStructs[name]; ok {
		return BitStructType(name)
	}
	if _, ok := c.prog.Views[name]; ok {
		return ViewType(name)
	}
	c.errorf("E0201", sp, fmt.Sprintf("unknown type `%s`", name))
	return ErrorType()
}

func (c *checker) resolveType(te ast.TypeExpr) *Type {
	if te == nil {
		return VoidType()
	}
	switch t := te.(type) {
	case *ast.NamedType:
		switch t.Name {
		case "Own":
			if len(t.TypeArgs) != 1 || t.TypeArgs[0].IsInt {
				c.errorf("E0201", t.Span, "`Own<T>` expects exactly one type argument")
				return ErrorType()
			}
			return OwnType(c.resolveType(t.TypeArgs[0].Type))
		case "vec":
			if len(t.TypeArgs) != 2 || t.TypeArgs[0].IsInt || !t.TypeArgs[1].IsInt {
				c.errorf("E0201", t.Span, "`vec<T, N>` expects a scalar element type and an integer lane count")
				return ErrorType()
			}
			elem := c.resolveType(t.TypeArgs[0].Type)
			if elem.Kind != TypeInt && elem.Kind != TypeFloat && elem.Kind != TypeError {
				c.errorf("E0201", t.TypeArgs[0].Span, fmt.Sprintf("unsupported vector element type `%s`", elem.String()))
				return ErrorType()
			}
			n, err := parseUintLit(t.TypeArgs[1].IntLit)
			if err != nil || n == 0 {
				c.errorf("E0201", t.TypeArgs[1].Span, fmt.Sprintf("invalid vector lane count `%s`", t.TypeArgs[1].IntLit))
				return ErrorType()
			}
			return VecType(elem, n)
		default:
			if len(t.TypeArgs) > 0 {
				// Allow generic AluFlags<T> if written explicitly.
				if t.Name == "AluFlags" && len(t.TypeArgs) == 1 && !t.TypeArgs[0].IsInt {
					elem := c.resolveType(t.TypeArgs[0].Type)
					sd := c.ensureAluFlagsStruct(elem)
					return StructType(sd.Name)
				}
				c.errorf("E0201", t.Span, fmt.Sprintf("type `%s` does not take type arguments", t.Name))
				return ErrorType()
			}
			return c.resolveNominalType(t.Name, t.Span)
		}

	case *ast.ArrayType:
		elem := c.resolveType(t.Elem)
		n, err := parseUintLit(t.Len)
		if err != nil {
			c.errorf("E0201", t.Span, fmt.Sprintf("invalid array length `%s`", t.Len))
			return ErrorType()
		}
		return ArrayType(elem, n)

	case *ast.SliceType:
		return SliceType(c.resolveType(t.Elem), t.Mutable)

	case *ast.PtrType:
		return PtrType(c.resolveType(t.Elem), t.Mutable)

	case *ast.TupleType:
		c.errorf("E0201", t.Span, "tuple types are not yet supported")
		return ErrorType()

	default:
		c.errorf("E0201", te.NodeSpan(), "unsupported type syntax")
		return ErrorType()
	}
}

// --- Pass 2: Resolve Type & Interface Definitions ---

func (c *checker) resolveStructs() {
	for _, d := range c.astStructs {
		sd := c.prog.Structs[d.Name]
		if sd == nil {
			continue
		}
		for i, f := range d.Fields {
			if _, dup := sd.Fields[f.Name]; dup {
				c.errorf("E0201", f.Span, fmt.Sprintf("duplicate field `%s` in struct `%s`", f.Name, d.Name))
				continue
			}
			ft := c.resolveType(f.Type)
			// NOTE: Do NOT reject second-class types (`[]T`, `mut []T`, `view`) here;
			// internal/borrowck enforces E0301.
			sd.Fields[f.Name] = &FieldDef{
				Name:  f.Name,
				Type:  ft,
				Index: i,
				Span:  f.Span,
			}
			sd.Order = append(sd.Order, f.Name)
		}
	}
}

func (c *checker) resolveEnums() {
	for _, d := range c.astEnums {
		ed := c.prog.Enums[d.Name]
		if ed == nil {
			continue
		}
		var nextVal int64
		for _, v := range d.Variants {
			if _, dup := ed.VariantMap[v.Name]; dup {
				c.errorf("E0201", v.Span, fmt.Sprintf("duplicate variant `%s` in enum `%s`", v.Name, d.Name))
				continue
			}
			val := nextVal
			if v.HasValue {
				parsed, ok := c.evalConstInt(v.Value)
				if !ok {
					c.errorf("E0201", v.Value.NodeSpan(), "enum variant value must be a constant integer")
				} else {
					val = parsed
				}
			}
			nextVal = val + 1
			vd := &EnumVariantDef{Name: v.Name, Value: val, Span: v.Span}
			ed.Variants = append(ed.Variants, vd)
			ed.VariantMap[v.Name] = vd
		}
	}
}

func (c *checker) evalConstInt(e ast.Expr) (int64, bool) {
	switch x := e.(type) {
	case *ast.IntLitExpr:
		mag, err := parseUintLit(x.Raw)
		if err != nil {
			return 0, false
		}
		return int64(mag), true
	case *ast.UnaryExpr:
		if x.Op == ast.UnaryNeg {
			if lit, ok := x.Operand.(*ast.IntLitExpr); ok {
				mag, err := parseUintLit(lit.Raw)
				if err != nil {
					return 0, false
				}
				return -int64(mag), true
			}
		}
	}
	return 0, false
}

func (c *checker) resolveBitStructs() {
	for _, d := range c.astBitStructs {
		bs := c.prog.BitStructs[d.Name]
		if bs == nil {
			continue
		}
		underlying := c.resolveType(d.UnderlyingType)
		if underlying.Kind != TypeInt && underlying.Kind != TypeEndian {
			if underlying.Kind != TypeError {
				c.errorf("E0205", d.UnderlyingType.NodeSpan(),
					fmt.Sprintf("bitstruct `%s` underlying type must be an integer or endian type, got `%s`", d.Name, underlying.String()))
			}
			continue
		}
		w := underlying.Width
		if w == 0 || w > 64 {
			c.errorf("E0205", d.UnderlyingType.NodeSpan(),
				fmt.Sprintf("bitstruct `%s` underlying width %d must be in 1..64", d.Name, w))
			continue
		}
		bs.UnderlyingType = underlying
		bs.Width = w

		var covered uint64
		for _, f := range d.Fields {
			ft := c.resolveType(f.Type)
			var fw uint8
			switch ft.Kind {
			case TypeInt:
				fw = ft.Width
			case TypeBool:
				fw = 1
			case TypeError:
				continue
			default:
				c.errorf("E0205", f.Type.NodeSpan(),
					fmt.Sprintf("bitstruct field `%s` type must be an integer type, got `%s`", f.Name, ft.String()))
				continue
			}

			msb, err := parseUintLit(f.MSB)
			if err != nil {
				c.errorf("E0205", f.Span, fmt.Sprintf("invalid bit index `%s` in bitstruct `%s`", f.MSB, d.Name))
				continue
			}
			lsb := msb
			if f.HasRange {
				lsb, err = parseUintLit(f.LSB)
				if err != nil {
					c.errorf("E0205", f.Span, fmt.Sprintf("invalid bit index `%s` in bitstruct `%s`", f.LSB, d.Name))
					continue
				}
			}
			if msb < lsb {
				c.errorf("E0205", f.Span,
					fmt.Sprintf("bitstruct field `%s` has inverted bit range [%d:%d]", f.Name, msb, lsb))
				continue
			}
			if msb >= uint64(w) {
				c.errorf("E0205", f.Span,
					fmt.Sprintf("bitstruct field `%s` bit index %d out of range for %d-bit `%s`", f.Name, msb, w, d.Name))
				continue
			}
			rangeWidth := uint8(msb - lsb + 1)
			if rangeWidth != fw {
				c.errorf("E0205", f.Span,
					fmt.Sprintf("bitstruct field `%s` range [%d:%d] has width %d, but type `%s` has width %d",
						f.Name, msb, lsb, rangeWidth, ft.String(), fw))
				continue
			}

			fmask := pat.FullMask(rangeWidth) << lsb
			if covered&fmask != 0 {
				c.errorf("E0205", f.Span,
					fmt.Sprintf("bitstruct field `%s` [%d:%d] overlaps a previously declared field", f.Name, msb, lsb))
				continue
			}
			covered |= fmask

			var fixedVal uint64
			if f.HasFixedVal {
				fv, err := parseUintLit(f.FixedVal)
				if err != nil {
					c.errorf("E0205", f.Span, fmt.Sprintf("invalid fixed value `%s` on bitstruct field `%s`", f.FixedVal, f.Name))
				} else if fv > pat.FullMask(rangeWidth) {
					c.errorf("E0205", f.Span, fmt.Sprintf("fixed value %d does not fit in %d-bit field `%s`", fv, rangeWidth, f.Name))
				} else {
					fixedVal = fv
					bs.FixedMask |= fmask
					bs.FixedVal |= (fv & pat.FullMask(rangeWidth)) << lsb
				}
			}

			bf := &BitFieldDef{
				Name:        f.Name,
				Type:        ft,
				MSB:         uint8(msb),
				LSB:         uint8(lsb),
				Width:       rangeWidth,
				HasFixedVal: f.HasFixedVal,
				FixedVal:    fixedVal,
				Span:        f.Span,
			}
			bs.AllFields = append(bs.AllFields, bf)
			if f.Name != "_" {
				if _, dup := bs.Fields[f.Name]; dup {
					c.errorf("E0205", f.Span, fmt.Sprintf("duplicate field `%s` in bitstruct `%s`", f.Name, d.Name))
					continue
				}
				bs.Fields[f.Name] = bf
				bs.Order = append(bs.Order, f.Name)
			}
		}

		full := pat.FullMask(w)
		if covered != full {
			missing := full &^ covered
			c.errorf("E0205", d.Span,
				fmt.Sprintf("bitstruct `%s` does not cover all %d bits of `%s` (uncovered mask: 0x%X)",
					d.Name, w, underlying.String(), missing))
		}
	}
}

func (c *checker) resolveViews() {
	for _, d := range c.astViews {
		vd := c.prog.Views[d.Name]
		if vd == nil {
			continue
		}
		target := c.prog.Structs[d.Target]
		if target == nil {
			c.errorf("E0206", d.Span, fmt.Sprintf("view `%s` target `%s` is not a struct", d.Name, d.Target))
			continue
		}
		for _, vf := range d.Fields {
			if _, dup := vd.Fields[vf.Name]; dup {
				c.errorf("E0206", vf.Span, fmt.Sprintf("duplicate field `%s` in view `%s`", vf.Name, d.Name))
				continue
			}
			tf := target.Fields[vf.Name]
			if tf == nil {
				c.errorf("E0206", vf.Span, fmt.Sprintf("view `%s` references unknown field `%s` on struct `%s`", d.Name, vf.Name, d.Target))
				continue
			}
			mode := convertParamMode(vf.Mode)
			if vf.SubView != "" {
				sub := c.prog.Views[vf.SubView]
				if sub == nil {
					c.errorf("E0206", vf.Span, fmt.Sprintf("view `%s` field `%s` references unknown sub-view `%s`", d.Name, vf.Name, vf.SubView))
					continue
				}
				if tf.Type.Kind != TypeStruct || tf.Type.Name != sub.Target {
					c.errorf("E0206", vf.Span,
						fmt.Sprintf("sub-view `%s` targets `%s`, but field `%s.%s` has type `%s`",
							vf.SubView, sub.Target, d.Target, vf.Name, tf.Type.String()))
					continue
				}
				if mode == ModeIn {
					for _, sfName := range sub.Order {
						sf := sub.Fields[sfName]
						if sf.Mode == ModeInout {
							c.errorf("E0206", vf.Span,
								fmt.Sprintf("`in` view field `%s` in `%s` cannot expose sub-view `%s` with `inout` field `%s`",
									vf.Name, d.Name, vf.SubView, sf.Name))
							break
						}
					}
				}
			}
			vd.Fields[vf.Name] = &ViewFieldDef{
				Mode:      mode,
				Name:      vf.Name,
				SubView:   vf.SubView,
				FieldType: tf.Type,
				Span:      vf.Span,
			}
			vd.Order = append(vd.Order, vf.Name)
		}
	}
}

func (c *checker) resolveInterfaces() {
	for _, d := range c.astInterfaces {
		iface := c.prog.Interfaces[d.Name]
		if iface == nil {
			continue
		}
		for _, ms := range d.Methods {
			if _, dup := iface.Methods[ms.Name]; dup {
				c.errorf("E0201", ms.Span, fmt.Sprintf("duplicate method `%s` in interface `%s`", ms.Name, d.Name))
				continue
			}
			savedSelf := c.curSelfType
			c.curSelfType = TypeParamType("Self", "")
			sig := c.resolveFuncSig(ms, "")
			c.curSelfType = savedSelf
			iface.Methods[ms.Name] = sig
			iface.Order = append(iface.Order, ms.Name)
		}
	}
}

func (c *checker) resolveExterns() {
	for _, d := range c.astExterns {
		for _, s := range d.Sigs {
			if _, dup := c.prog.ExternFuncs[s.Name]; dup {
				c.errorf("E0201", s.Span, fmt.Sprintf("duplicate extern function `%s`", s.Name))
				continue
			}
			sig := c.resolveFuncSig(s, d.ABI)
			c.prog.ExternFuncs[s.Name] = sig
			c.prog.ExternOrder = append(c.prog.ExternOrder, s.Name)
		}
	}
}

func (c *checker) resolveFuncSig(s ast.FnSig, abi string) *FuncSig {
	tps := convertTypeParams(s.TypeParams)
	savedSubst := c.typeSubst
	if len(tps) > 0 {
		subst := make(map[string]*Type, len(savedSubst)+len(tps))
		for k, v := range savedSubst {
			subst[k] = v
		}
		for _, tp := range tps {
			subst[tp.Name] = TypeParamType(tp.Name, tp.Bound)
		}
		c.typeSubst = subst
	}
	params := make([]*ParamDef, 0, len(s.Params))
	for _, rp := range s.Params {
		var pt *Type
		if rp.IsSelf && rp.Type == nil {
			if c.curSelfType != nil {
				pt = c.curSelfType
			} else {
				pt = ErrorType()
			}
		} else {
			pt = c.resolveType(rp.Type)
		}
		pname := rp.Name
		if rp.IsSelf {
			pname = "self"
		}
		params = append(params, &ParamDef{
			Name:   pname,
			Mode:   convertParamMode(rp.Mode),
			Type:   pt,
			IsSelf: rp.IsSelf,
			Span:   rp.Span,
		})
	}
	ret := VoidType()
	if s.ReturnType != nil {
		ret = c.resolveType(s.ReturnType)
	}
	c.typeSubst = savedSubst
	return &FuncSig{
		Name:       s.Name,
		ABI:        abi,
		TypeParams: tps,
		Params:     params,
		ReturnType: ret,
		Span:       s.Span,
	}
}

func (c *checker) ownerTypeOf(name string, sp span.Span) *Type {
	if _, ok := c.prog.Structs[name]; ok {
		return StructType(name)
	}
	if _, ok := c.prog.Enums[name]; ok {
		return EnumType(name)
	}
	if _, ok := c.prog.BitStructs[name]; ok {
		return BitStructType(name)
	}
	if _, ok := c.prog.Views[name]; ok {
		return ViewType(name)
	}
	c.errorf("E0201", sp, fmt.Sprintf("unknown impl target type `%s`", name))
	return ErrorType()
}

func parseCC(attrs []Attr) string {
	if v, ok := attrArg(attrs, "cc"); ok {
		return v
	}
	return "c"
}

func hasExport(attrs []Attr, target string) bool {
	for _, a := range attrs {
		if a.Name == "export" && len(a.Args) > 0 && a.Args[0] == target {
			return true
		}
	}
	return false
}

func (c *checker) registerFuncsAndImpls() {
	// Free functions.
	for _, d := range c.astFuncs {
		attrs := convertAttrs(d.Attrs)
		tps := convertTypeParams(d.TypeParams)
		if len(tps) > 0 {
			if _, dup := c.genericFuncs[d.Name]; dup {
				c.errorf("E0201", d.Span, fmt.Sprintf("duplicate generic function `%s`", d.Name))
				continue
			}
			c.genericFuncs[d.Name] = &funcTemplate{
				decl:       d,
				typeParams: tps,
				rawParams:  d.Params,
				rawRet:     d.ReturnType,
				attrs:      attrs,
				cc:         parseCC(attrs),
			}
			continue
		}
		fn := c.buildConcreteFunc(d, "", "", false, attrs)
		if _, dup := c.prog.FuncByMangled[fn.MangledName]; dup {
			c.errorf("E0201", d.Span, fmt.Sprintf("duplicate function `%s`", d.Name))
			continue
		}
		c.prog.FuncByMangled[fn.MangledName] = fn
		c.prog.Funcs = append(c.prog.Funcs, fn)
		c.concreteFuncDecls = append(c.concreteFuncDecls, pendingFunc{fn: fn, decl: d})
	}

	// Impl blocks.
	for _, imp := range c.astImpls {
		targetType := c.ownerTypeOf(imp.TargetName, imp.Span)
		if targetType.Kind == TypeError {
			continue
		}
		var iface *InterfaceDef
		if imp.InterfaceName != "" {
			iface = c.prog.Interfaces[imp.InterfaceName]
			if iface == nil {
				c.errorf("E0201", imp.Span, fmt.Sprintf("unknown interface `%s`", imp.InterfaceName))
			} else {
				if c.prog.implInterfaces[imp.TargetName] == nil {
					c.prog.implInterfaces[imp.TargetName] = make(map[string]bool)
				}
				c.prog.implInterfaces[imp.TargetName][imp.InterfaceName] = true
			}
		}

		implDef := &ImplDef{
			InterfaceName: imp.InterfaceName,
			TargetName:    imp.TargetName,
			Span:          imp.Span,
		}

		savedSelf := c.curSelfType
		c.curSelfType = targetType
		implMethods := make(map[string]*FuncDef)

		for _, md := range imp.Methods {
			attrs := convertAttrs(md.Attrs)
			tps := convertTypeParams(md.TypeParams)
			if len(tps) > 0 {
				if c.genericMethods[imp.TargetName] == nil {
					c.genericMethods[imp.TargetName] = make(map[string]*funcTemplate)
				}
				if _, dup := c.genericMethods[imp.TargetName][md.Name]; dup {
					c.errorf("E0201", md.Span, fmt.Sprintf("duplicate generic method `%s` on `%s`", md.Name, imp.TargetName))
					continue
				}
				c.genericMethods[imp.TargetName][md.Name] = &funcTemplate{
					ownerType:     imp.TargetName,
					interfaceName: imp.InterfaceName,
					isMethod:      true,
					decl:          md,
					typeParams:    tps,
					rawParams:     md.Params,
					rawRet:        md.ReturnType,
					attrs:         attrs,
					cc:            parseCC(attrs),
				}
				continue
			}

			fn := c.buildConcreteFunc(md, imp.TargetName, imp.InterfaceName, true, attrs)
			if _, dup := c.prog.FuncByMangled[fn.MangledName]; dup {
				c.errorf("E0201", md.Span, fmt.Sprintf("duplicate method `%s` on `%s`", md.Name, imp.TargetName))
				continue
			}
			c.prog.FuncByMangled[fn.MangledName] = fn
			c.prog.Funcs = append(c.prog.Funcs, fn)
			if c.prog.Methods[imp.TargetName] == nil {
				c.prog.Methods[imp.TargetName] = make(map[string]*FuncDef)
			}
			c.prog.Methods[imp.TargetName][md.Name] = fn
			if targetType.Kind == TypeView {
				if c.prog.ViewImpls[imp.TargetName] == nil {
					c.prog.ViewImpls[imp.TargetName] = make(map[string]*FuncDef)
				}
				c.prog.ViewImpls[imp.TargetName][md.Name] = fn
			}
			implDef.Methods = append(implDef.Methods, fn)
			implMethods[md.Name] = fn
			c.concreteMethodDecls = append(c.concreteMethodDecls, pendingFunc{fn: fn, decl: md})
		}

		// Verify interface conformance.
		if iface != nil {
			for _, mname := range iface.Order {
				req := iface.Methods[mname]
				got := implMethods[mname]
				if got == nil {
					// Check generic method match too.
					if gm := c.genericMethods[imp.TargetName]; gm == nil || gm[mname] == nil {
						c.errorf("E0201", imp.Span, fmt.Sprintf("`%s` is missing method `%s` required by interface `%s`",
							imp.TargetName, mname, iface.Name))
					}
					continue
				}
				c.checkInterfaceMethodMatch(iface.Name, targetType, req, got)
			}
		}

		c.curSelfType = savedSelf
		c.prog.Impls = append(c.prog.Impls, implDef)
	}
}

func (c *checker) checkInterfaceMethodMatch(ifaceName string, targetType *Type, req *FuncSig, got *FuncDef) {
	subst := map[string]*Type{"Self": targetType}
	if len(req.Params) != len(got.Params) {
		c.errorf("E0201", got.Span, fmt.Sprintf("method `%s.%s` has %d parameter(s), interface `%s` requires %d",
			targetType.Name, got.Name, len(got.Params), ifaceName, len(req.Params)))
		return
	}
	for i := range req.Params {
		rp := req.Params[i]
		gp := got.Params[i]
		if rp.Mode != gp.Mode {
			c.errorf("E0201", gp.Span, fmt.Sprintf("method `%s.%s` param %d mode `%s` does not match interface `%s` mode `%s`",
				targetType.Name, got.Name, i+1, gp.Mode.String(), ifaceName, rp.Mode.String()))
		}
		rt := substType(rp.Type, subst)
		if !rt.Equal(gp.Type) && rt.Kind != TypeError && gp.Type.Kind != TypeError {
			c.errorf("E0201", gp.Span, fmt.Sprintf("method `%s.%s` param %d type `%s` does not match interface `%s` type `%s`",
				targetType.Name, got.Name, i+1, gp.Type.String(), ifaceName, rt.String()))
		}
	}
	reqRet := substType(req.ReturnType, subst)
	if !reqRet.Equal(got.ReturnType) && reqRet.Kind != TypeError && got.ReturnType.Kind != TypeError {
		c.errorf("E0201", got.Span, fmt.Sprintf("method `%s.%s` return type `%s` does not match interface `%s` return type `%s`",
			targetType.Name, got.Name, got.ReturnType.String(), ifaceName, reqRet.String()))
	}
}

func (c *checker) buildConcreteFunc(d *ast.FnDecl, owner, iface string, isMethod bool, attrs []Attr) *FuncDef {
	params := make([]*ParamDef, 0, len(d.Params))
	for _, rp := range d.Params {
		var pt *Type
		if rp.IsSelf && rp.Type == nil {
			if c.curSelfType != nil {
				pt = c.curSelfType
			} else {
				c.errorf("E0201", rp.Span, "`self` is only valid inside an impl method")
				pt = ErrorType()
			}
		} else {
			pt = c.resolveType(rp.Type)
		}
		pname := rp.Name
		if rp.IsSelf {
			pname = "self"
		}
		params = append(params, &ParamDef{
			Name:   pname,
			Mode:   convertParamMode(rp.Mode),
			Type:   pt,
			IsSelf: rp.IsSelf,
			Span:   rp.Span,
		})
	}
	ret := VoidType()
	if d.ReturnType != nil {
		ret = c.resolveType(d.ReturnType)
	}
	mangled := d.Name
	if isMethod {
		mangled = mangleFuncName(owner, d.Name, nil)
	}
	return &FuncDef{
		Name:            d.Name,
		MangledName:     mangled,
		OwnerType:       owner,
		InterfaceName:   iface,
		IsMethod:        isMethod,
		IsUnsafe:        d.Unsafe,
		IsExportC:       hasExport(attrs, "C"),
		IsExportFlutter: hasExport(attrs, "flutter"),
		CC:              parseCC(attrs),
		Pub:             d.Pub,
		Attrs:           attrs,
		Params:          params,
		ReturnType:      ret,
		Span:            d.Span,
	}
}

// --- Pass 3: Check Function & Method Bodies ---

func (c *checker) checkAllBodies() {
	for _, pf := range c.concreteFuncDecls {
		c.checkPendingFunc(pf)
	}
	for _, pf := range c.concreteMethodDecls {
		c.checkPendingFunc(pf)
	}
}

func (c *checker) checkPendingFunc(pf pendingFunc) {
	fn := pf.fn
	c.curFunc = fn
	c.typeSubst = nil
	c.curSelfType = nil
	if fn.OwnerType != "" {
		c.curSelfType = c.ownerTypeOf(fn.OwnerType, fn.Span)
	}
	c.scope = newScope(nil)
	c.loopDepth = 0
	c.inUnsafe = fn.IsUnsafe
	for _, p := range fn.Params {
		c.scope.define(p.Name, p.Type, p.Mode == ModeInout, p.IsSelf)
	}
	if pf.decl.Body != nil {
		fn.Body = c.checkFuncBody(pf.decl.Body, fn.ReturnType)
	}
	c.curFunc = nil
	c.curSelfType = nil
	c.scope = nil
}

func (c *checker) checkFuncBody(body *ast.BlockExpr, retType *Type) *Block {
	var exp *Type
	if retType != nil && retType.Kind != TypeVoid {
		exp = retType
	}
	blk := c.checkBlock(body, exp)
	if retType != nil && retType.Kind != TypeVoid && !blk.Diverges {
		if body.TailExpr != nil {
			blk.TailExpr = c.unifyAssign(retType, blk.TailExpr, blk.TailExpr.ExprSpan())
		} else if blk.Type.Kind != TypeError && !retType.Equal(blk.Type) {
			c.errorf("E0201", body.Span, fmt.Sprintf("function `%s` expects return type `%s`, but body evaluates to `%s`",
				c.curFunc.Name, retType.String(), blk.Type.String()))
		}
	}
	return blk
}

// --- Blocks & Statements ---

func (c *checker) checkBlock(b *ast.BlockExpr, expected *Type) *Block {
	if b == nil {
		return &Block{Type: VoidType()}
	}
	saved := c.scope
	c.scope = newScope(saved)
	defer func() { c.scope = saved }()

	var stmts []Stmt
	diverges := false
	for _, st := range b.Stmts {
		hs, div := c.checkStmt(st)
		if hs != nil {
			stmts = append(stmts, hs)
		}
		if div {
			diverges = true
		}
	}

	var tail Expr
	resType := VoidType()
	if b.TailExpr != nil {
		tail = c.checkExpr(b.TailExpr, expected)
		resType = tail.ExprType()
		if exprDiverges(tail) {
			diverges = true
		}
	}
	return &Block{
		Stmts:    stmts,
		TailExpr: tail,
		Type:     resType,
		Diverges: diverges,
		Span:     b.Span,
	}
}

func exprDiverges(e Expr) bool {
	switch x := e.(type) {
	case *IfExpr:
		return x.Diverges
	case *MatchExpr:
		return x.Diverges
	case *BlockExpr:
		return x.Block != nil && x.Block.Diverges
	case *UnsafeExpr:
		return x.Diverges
	default:
		return false
	}
}

func (c *checker) checkStmt(st ast.Stmt) (Stmt, bool) {
	switch s := st.(type) {
	case *ast.LetStmt:
		return c.checkLetVar(s.Name, s.Type, s.Init, false, s.Span), false

	case *ast.VarStmt:
		return c.checkLetVar(s.Name, s.Type, s.Init, true, s.Span), false

	case *ast.ReturnStmt:
		retType := VoidType()
		if c.curFunc != nil {
			retType = c.curFunc.ReturnType
		}
		if s.Value == nil {
			if retType.Kind != TypeVoid && retType.Kind != TypeError {
				c.errorf("E0201", s.Span, fmt.Sprintf("missing return value of type `%s`", retType.String()))
			}
			return &ReturnStmt{Span: s.Span}, true
		}
		val := c.checkExpr(s.Value, retType)
		val = c.unifyAssign(retType, val, s.Value.NodeSpan())
		return &ReturnStmt{Value: val, Span: s.Span}, true

	case *ast.BecomeStmt:
		if c.curFunc != nil {
			c.curFunc.HasBecome = true
		}
		if s.Call == nil {
			c.errorf("E0201", s.Span, "`become` requires a call expression")
			return &BecomeStmt{Span: s.Span}, true
		}
		calleeExpr := c.checkExpr(s.Call, nil)
		call, ok := calleeExpr.(*CallExpr)
		if !ok {
			c.errorf("E0201", s.Call.NodeSpan(), "`become` target must be a direct function or method call")
			return &BecomeStmt{Span: s.Span}, true
		}
		if c.curFunc != nil && call.Type.Kind != TypeError && c.curFunc.ReturnType.Kind != TypeError {
			if !call.Type.Equal(c.curFunc.ReturnType) {
				c.errorf("E0201", s.Span, fmt.Sprintf("`become` call returns `%s`, but enclosing function `%s` returns `%s`",
					call.Type.String(), c.curFunc.Name, c.curFunc.ReturnType.String()))
			}
		}
		return &BecomeStmt{Call: call, Span: s.Span}, true

	case *ast.BreakStmt:
		if c.loopDepth == 0 {
			c.errorf("E0201", s.Span, "`break` outside of loop")
		}
		return &BreakStmt{Span: s.Span}, true

	case *ast.ContinueStmt:
		if c.loopDepth == 0 {
			c.errorf("E0201", s.Span, "`continue` outside of loop")
		}
		return &ContinueStmt{Span: s.Span}, true

	case *ast.WhileStmt:
		cond := c.checkExpr(s.Cond, BoolType())
		if cond.ExprType().Kind != TypeBool && cond.ExprType().Kind != TypeError {
			c.errorf("E0201", s.Cond.NodeSpan(), fmt.Sprintf("`while` condition must be `bool`, got `%s`", cond.ExprType().String()))
		}
		c.loopDepth++
		body := c.checkBlock(s.Body, nil)
		c.loopDepth--
		return &WhileStmt{Cond: cond, Body: body, Span: s.Span}, false

	case *ast.AssignStmt:
		lhs := c.checkExpr(s.LHS, nil)
		op := convertAssignOp(s.Op)
		lhsType := lhs.ExprType()
		rhs := c.checkExpr(s.RHS, lhsType)
		if op == AssignEq {
			rhs = c.unifyAssign(lhsType, rhs, s.RHS.NodeSpan())
		} else {
			rhs = c.checkCompoundAssign(op, lhsType, rhs, s.Span)
		}
		return &AssignStmt{LHS: lhs, Op: op, RHS: rhs, Span: s.Span}, false

	case *ast.ExprStmt:
		e := c.checkExpr(s.Expr, nil)
		return &ExprStmt{Expr: e, Span: s.Span}, exprDiverges(e)

	default:
		return nil, false
	}
}

func (c *checker) checkLetVar(name string, typeAnn ast.TypeExpr, init ast.Expr, mutable bool, sp span.Span) *LetStmt {
	var annType *Type
	if typeAnn != nil {
		annType = c.resolveType(typeAnn)
	}
	initExpr := c.checkExpr(init, annType)
	varType := initExpr.ExprType()
	if annType != nil {
		initExpr = c.unifyAssign(annType, initExpr, init.NodeSpan())
		varType = annType
	} else {
		varType = materializeUntypedExpr(initExpr)
	}
	c.scope.define(name, varType, mutable, false)
	return &LetStmt{
		Name:    name,
		Type:    varType,
		Init:    initExpr,
		Mutable: mutable,
		Span:    sp,
	}
}

func (c *checker) checkCompoundAssign(op AssignOp, lhsType *Type, rhs Expr, sp span.Span) Expr {
	rhsType := rhs.ExprType()
	if lhsType.Kind == TypeError || rhsType.Kind == TypeError {
		return rhs
	}
	if lhsType.Kind == TypeEndian {
		c.errorf("E0201", sp, fmt.Sprintf("direct arithmetic on endian type `%s` is forbidden; call `.native()` first", lhsType.String()))
		return rhs
	}
	if lhsType.Kind == TypeVec {
		if !lhsType.Equal(rhsType) {
			c.errorf("E0201", sp, fmt.Sprintf("operator `%s` type mismatch: `%s` vs `%s`", op.String(), lhsType.String(), rhsType.String()))
		}
		return rhs
	}
	switch op {
	case AssignPlusPercentEq, AssignMinusPercentEq, AssignPipeEq, AssignAmpEq, AssignCaretEq:
		if !lhsType.IsInt() {
			c.errorf("E0201", sp, fmt.Sprintf("operator `%s` requires an integer operand, got `%s`", op.String(), lhsType.String()))
			return rhs
		}
		return c.unifyAssign(lhsType, rhs, rhs.ExprSpan())
	case AssignPlusEq, AssignMinusEq:
		if !lhsType.IsInt() && !lhsType.IsFloat() {
			c.errorf("E0201", sp, fmt.Sprintf("operator `%s` requires a numeric operand, got `%s`", op.String(), lhsType.String()))
			return rhs
		}
		return c.unifyAssign(lhsType, rhs, rhs.ExprSpan())
	default:
		return c.unifyAssign(lhsType, rhs, rhs.ExprSpan())
	}
}

// --- Expressions ---

func (c *checker) checkExpr(expr ast.Expr, expected *Type) Expr {
	if expr == nil {
		return &ErrorExpr{Type: ErrorType()}
	}
	switch e := expr.(type) {
	case *ast.IntLitExpr:
		return c.checkIntLit(e, false, expected)

	case *ast.FloatLitExpr:
		v, err := strconv.ParseFloat(strings.ReplaceAll(e.Raw, "_", ""), 64)
		if err != nil {
			c.errorf("E0201", e.Span, fmt.Sprintf("invalid float literal `%s`", e.Raw))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		t := UntypedFloatType()
		if expected != nil && expected.Kind == TypeFloat && !expected.Untyped {
			t = expected
		}
		return &FloatLitExpr{Value: v, Raw: e.Raw, Type: t, Span: e.Span}

	case *ast.StringLitExpr:
		return &StringLitExpr{Value: e.Value, Raw: e.Raw, Type: SliceType(IntType(8, false), false), Span: e.Span}

	case *ast.CharLitExpr:
		t := UntypedIntType(false)
		if expected != nil && expected.Kind == TypeInt && !expected.Untyped && fitsIntLiteral(uint64(e.Value), false, expected) {
			t = expected
		}
		return &CharLitExpr{Value: e.Value, Raw: e.Raw, Type: t, Span: e.Span}

	case *ast.BoolLitExpr:
		return &BoolLitExpr{Value: e.Value, Type: BoolType(), Span: e.Span}

	case *ast.IdentExpr:
		v := c.scope.lookup(e.Name)
		if v == nil {
			c.errorf("E0201", e.Span, fmt.Sprintf("undefined identifier `%s`", e.Name))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &IdentExpr{Name: e.Name, IsSelf: v.isSelf, IsLocal: v.isLocal, Type: v.typ, Span: e.Span}

	case *ast.SelfExpr:
		v := c.scope.lookup("self")
		if v == nil {
			c.errorf("E0201", e.Span, "`self` is not defined in this scope")
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &IdentExpr{Name: "self", IsSelf: true, IsLocal: v.isLocal, Type: v.typ, Span: e.Span}

	case *ast.UnaryExpr:
		return c.checkUnary(e, expected)

	case *ast.BinaryExpr:
		return c.checkBinary(e, expected)

	case *ast.CallExpr:
		return c.checkCall(e)

	case *ast.FieldExpr:
		return c.checkField(e)

	case *ast.MethodCallExpr:
		return c.checkMethodCall(e)

	case *ast.TypeAssocCallExpr:
		return c.checkTypeAssocCall(e)

	case *ast.IndexExpr:
		return c.checkIndex(e)

	case *ast.SliceExpr:
		return c.checkSlice(e)

	case *ast.StructLitExpr:
		return c.checkStructLit(e)

	case *ast.ArrayLitExpr:
		return c.checkArrayLit(e, expected)

	case *ast.BlockExpr:
		blk := c.checkBlock(e, expected)
		return &BlockExpr{Block: blk, Type: blk.Type, Span: e.Span}

	case *ast.IfExpr:
		return c.checkIf(e, expected)

	case *ast.MatchExpr:
		return c.checkMatch(e, expected)

	case *ast.UnsafeExpr:
		saved := c.inUnsafe
		c.inUnsafe = true
		blk := c.checkBlock(e.Body, expected)
		c.inUnsafe = saved
		return &UnsafeExpr{Body: blk, Type: blk.Type, Diverges: blk.Diverges, Span: e.Span}

	case *ast.BuiltinExpr:
		return c.checkBuiltin(e)

	case *ast.AsmExpr:
		return c.checkAsm(e)

	default:
		c.errorf("E0201", expr.NodeSpan(), "unsupported expression")
		return &ErrorExpr{Type: ErrorType(), Span: expr.NodeSpan()}
	}
}

func (c *checker) checkIntLit(e *ast.IntLitExpr, neg bool, expected *Type) Expr {
	mag, err := parseUintLit(e.Raw)
	if err != nil {
		c.errorf("E0201", e.Span, fmt.Sprintf("invalid integer literal `%s`", e.Raw))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	t := UntypedIntType(neg)
	if expected != nil && expected.Kind == TypeInt && !expected.Untyped {
		if !fitsIntLiteral(mag, neg, expected) {
			c.errorf("E0201", e.Span, fmt.Sprintf("integer literal `%s` overflows type `%s`", e.Raw, expected.String()))
		}
		t = expected
	}
	return &IntLitExpr{Value: mag, Negative: neg, Raw: e.Raw, Type: t, Span: e.Span}
}

func (c *checker) checkUnary(e *ast.UnaryExpr, expected *Type) Expr {
	op := convertUnaryOp(e.Op)
	switch op {
	case UnaryNeg:
		if lit, ok := e.Operand.(*ast.IntLitExpr); ok {
			return c.checkIntLit(lit, true, expected)
		}
		operand := c.checkExpr(e.Operand, expected)
		ot := operand.ExprType()
		if ot.Kind != TypeError && !ot.IsInt() && !ot.IsFloat() {
			c.errorf("E0201", e.Span, fmt.Sprintf("unary `-` requires numeric operand, got `%s`", ot.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if ot.Kind == TypeInt && !ot.Untyped && !ot.Signed {
			c.errorf("E0201", e.Span, fmt.Sprintf("unary `-` cannot be applied to unsigned type `%s`", ot.String()))
		}
		return &UnaryExpr{Op: op, Operand: operand, Type: ot, Span: e.Span}

	case UnaryNot:
		operand := c.checkExpr(e.Operand, BoolType())
		ot := operand.ExprType()
		if ot.Kind != TypeError && ot.Kind != TypeBool {
			c.errorf("E0201", e.Span, fmt.Sprintf("unary `!` requires `bool` operand, got `%s`", ot.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &UnaryExpr{Op: op, Operand: operand, Type: BoolType(), Span: e.Span}

	case UnaryBitNot:
		operand := c.checkExpr(e.Operand, expected)
		ot := operand.ExprType()
		if ot.Kind != TypeError && !ot.IsInt() && ot.Kind != TypeVec {
			c.errorf("E0201", e.Span, fmt.Sprintf("unary `~` requires integer or vector operand, got `%s`", ot.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &UnaryExpr{Op: op, Operand: operand, Type: ot, Span: e.Span}

	case UnaryAddrOf:
		operand := c.checkExpr(e.Operand, nil)
		ot := operand.ExprType()
		return &UnaryExpr{
			Op:          op,
			Operand:     operand,
			IsLocalAddr: isLocalAddress(operand),
			Type:        PtrType(ot, false),
			Span:        e.Span,
		}

	case UnaryAddrOfMut:
		operand := c.checkExpr(e.Operand, nil)
		ot := operand.ExprType()
		return &UnaryExpr{
			Op:          op,
			Operand:     operand,
			IsLocalAddr: isLocalAddress(operand),
			Type:        PtrType(ot, true),
			Span:        e.Span,
		}

	case UnaryDeref:
		operand := c.checkExpr(e.Operand, nil)
		ot := operand.ExprType()
		if ot.Kind == TypeError {
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if ot.Kind != TypePtr {
			c.errorf("E0201", e.Span, fmt.Sprintf("cannot dereference non-pointer type `%s`", ot.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		// NOTE: Do NOT emit E0308 here; internal/borrowck enforces unsafe boundaries.
		return &UnaryExpr{Op: op, Operand: operand, Type: ot.Elem, Span: e.Span}

	default:
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
}

// isLocalAddress reports whether taking the address of expr produces a pointer into local stack storage.
func isLocalAddress(expr Expr) bool {
	switch e := expr.(type) {
	case *IdentExpr:
		return e.IsLocal && !e.IsSelf
	case *FieldExpr:
		return isLocalAddress(e.Target)
	case *IndexExpr:
		// Indexing a raw pointer or slice points outside the local frame.
		if e.Target.ExprType().Kind == TypePtr || e.Target.ExprType().Kind == TypeSlice {
			return false
		}
		return isLocalAddress(e.Target)
	default:
		return false
	}
}

func (c *checker) checkBinary(e *ast.BinaryExpr, expected *Type) Expr {
	op := convertBinaryOp(e.Op)

	// Logical ops.
	if op == BinLogAnd || op == BinLogOr {
		left := c.checkExpr(e.Left, BoolType())
		right := c.checkExpr(e.Right, BoolType())
		if left.ExprType().Kind != TypeBool && left.ExprType().Kind != TypeError {
			c.errorf("E0201", e.Left.NodeSpan(), fmt.Sprintf("operator `%s` requires `bool` operands, got `%s`", op.String(), left.ExprType().String()))
		}
		if right.ExprType().Kind != TypeBool && right.ExprType().Kind != TypeError {
			c.errorf("E0201", e.Right.NodeSpan(), fmt.Sprintf("operator `%s` requires `bool` operands, got `%s`", op.String(), right.ExprType().String()))
		}
		return &BinaryExpr{Op: op, Left: left, Right: right, Type: BoolType(), Span: e.Span}
	}

	// Shift ops: right operand is shift count (independent integer width).
	if op == BinShl || op == BinShr || op == BinShlWrap || op == BinShrWrap {
		left := c.checkExpr(e.Left, expected)
		right := c.checkExpr(e.Right, nil)
		lt, rt := left.ExprType(), right.ExprType()
		if lt.Kind == TypeError || rt.Kind == TypeError {
			return &BinaryExpr{Op: op, Left: left, Right: right, Type: lt, Span: e.Span}
		}
		if lt.Kind == TypeEndian {
			c.errorf("E0201", e.Span, fmt.Sprintf("direct shift on endian type `%s` is forbidden; call `.native()` first", lt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if lt.Kind == TypeVec {
			if !lt.Equal(rt) && !(rt.IsInt() && rt.Untyped) {
				if !rt.IsInt() {
					c.errorf("E0201", e.Right.NodeSpan(), fmt.Sprintf("invalid vector shift count type `%s`", rt.String()))
				}
			}
			return &BinaryExpr{Op: op, Left: left, Right: right, Type: lt, Span: e.Span}
		}
		if !lt.IsInt() {
			c.errorf("E0201", e.Left.NodeSpan(), fmt.Sprintf("shift operator `%s` requires integer LHS, got `%s`", op.String(), lt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if !rt.IsInt() {
			c.errorf("E0201", e.Right.NodeSpan(), fmt.Sprintf("shift operator `%s` requires integer shift count, got `%s`", op.String(), rt.String()))
		} else if rt.Untyped {
			coerceUntyped(right, lt)
		}
		return &BinaryExpr{Op: op, Left: left, Right: right, Type: lt, Span: e.Span}
	}

	// Comparison ops.
	if op == BinEq || op == BinNe || op == BinLt || op == BinLe || op == BinGt || op == BinGe {
		left := c.checkExpr(e.Left, nil)
		right := c.checkExpr(e.Right, nil)
		lt, rt := left.ExprType(), right.ExprType()
		if lt.Kind == TypeError || rt.Kind == TypeError {
			return &BinaryExpr{Op: op, Left: left, Right: right, Type: BoolType(), Span: e.Span}
		}
		lt, rt, ok := c.unifyPair(lt, rt, left, right)
		if !ok {
			c.errorf("E0201", e.Span, fmt.Sprintf("mismatched types in comparison `%s`: `%s` vs `%s`", op.String(), lt.String(), rt.String()))
			return &BinaryExpr{Op: op, Left: left, Right: right, Type: BoolType(), Span: e.Span}
		}
		if op == BinLt || op == BinLe || op == BinGt || op == BinGe {
			if lt.Kind == TypeEndian {
				c.errorf("E0201", e.Span, fmt.Sprintf("direct comparison on endian type `%s` is forbidden; call `.native()` first", lt.String()))
			} else if !lt.IsInt() && !lt.IsFloat() {
				c.errorf("E0201", e.Span, fmt.Sprintf("ordering operator `%s` requires numeric operands, got `%s`", op.String(), lt.String()))
			}
		}
		return &BinaryExpr{Op: op, Left: left, Right: right, Type: BoolType(), Span: e.Span}
	}

	// Arithmetic and bitwise ops.
	var exp *Type
	if expected != nil && (expected.IsInt() || expected.IsFloat() || expected.Kind == TypeVec) {
		exp = expected
	}
	left := c.checkExpr(e.Left, exp)
	right := c.checkExpr(e.Right, exp)
	lt, rt := left.ExprType(), right.ExprType()
	if lt.Kind == TypeError || rt.Kind == TypeError {
		return &BinaryExpr{Op: op, Left: left, Right: right, Type: ErrorType(), Span: e.Span}
	}
	if lt.Kind == TypeEndian || rt.Kind == TypeEndian {
		bad := lt
		if lt.Kind != TypeEndian {
			bad = rt
		}
		c.errorf("E0201", e.Span, fmt.Sprintf("direct arithmetic on endian type `%s` is forbidden; call `.native()` first", bad.String()))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	lt, rt, ok := c.unifyPair(lt, rt, left, right)
	if !ok {
		c.errorf("E0201", e.Span, fmt.Sprintf("mismatched types for operator `%s`: `%s` vs `%s`", op.String(), lt.String(), rt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	switch op {
	case BinBitAnd, BinBitOr, BinBitXor:
		if !lt.IsInt() && lt.Kind != TypeVec {
			c.errorf("E0201", e.Span, fmt.Sprintf("bitwise operator `%s` requires integer or vector operands, got `%s`", op.String(), lt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
	case BinMulWrap, BinAddWrap, BinSubWrap, BinAddSat, BinSubSat:
		if !lt.IsInt() && lt.Kind != TypeVec {
			c.errorf("E0201", e.Span, fmt.Sprintf("operator `%s` requires integer or vector operands, got `%s`", op.String(), lt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
	default:
		if !lt.IsInt() && !lt.IsFloat() && lt.Kind != TypeVec {
			c.errorf("E0201", e.Span, fmt.Sprintf("operator `%s` requires numeric or vector operands, got `%s`", op.String(), lt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
	}
	return &BinaryExpr{Op: op, Left: left, Right: right, Type: lt, Span: e.Span}
}

func (c *checker) unifyPair(lt, rt *Type, left, right Expr) (*Type, *Type, bool) {
	if lt.Equal(rt) {
		return lt, rt, true
	}
	if lt.Kind == TypeInt && lt.Untyped && rt.Kind == TypeInt && !rt.Untyped {
		if ok := coerceUntyped(left, rt); !ok {
			c.errorf("E0201", left.ExprSpan(), fmt.Sprintf("integer literal does not fit in type `%s`", rt.String()))
		}
		return rt, rt, true
	}
	if rt.Kind == TypeInt && rt.Untyped && lt.Kind == TypeInt && !lt.Untyped {
		if ok := coerceUntyped(right, lt); !ok {
			c.errorf("E0201", right.ExprSpan(), fmt.Sprintf("integer literal does not fit in type `%s`", lt.String()))
		}
		return lt, lt, true
	}
	if lt.Kind == TypeInt && lt.Untyped && rt.Kind == TypeInt && rt.Untyped {
		res := UntypedIntType(lt.Signed || rt.Signed)
		return res, res, true
	}
	if lt.Kind == TypeFloat && lt.Untyped && rt.Kind == TypeFloat && !rt.Untyped {
		coerceUntyped(left, rt)
		return rt, rt, true
	}
	if rt.Kind == TypeFloat && rt.Untyped && lt.Kind == TypeFloat && !lt.Untyped {
		coerceUntyped(right, lt)
		return lt, lt, true
	}
	return lt, rt, false
}

func (c *checker) unifyAssign(expected *Type, expr Expr, sp span.Span) Expr {
	if expected == nil || expected.Kind == TypeError {
		return expr
	}
	actual := expr.ExprType()
	if actual == nil || actual.Kind == TypeError {
		return expr
	}
	if expected.Equal(actual) {
		return expr
	}
	// Allow safe weakening coercion from *mut T to *const T.
	if expected.Kind == TypePtr && !expected.Mutable && actual.Kind == TypePtr && actual.Mutable && expected.Elem.Equal(actual.Elem) {
		return expr
	}
	if actual.Kind == TypeInt && actual.Untyped && expected.Kind == TypeInt {
		if !coerceUntyped(expr, expected) {
			c.errorf("E0201", sp, fmt.Sprintf("integer literal does not fit in type `%s`", expected.String()))
		}
		return expr
	}
	if actual.Kind == TypeFloat && actual.Untyped && expected.Kind == TypeFloat {
		coerceUntyped(expr, expected)
		return expr
	}
	c.errorf("E0201", sp, fmt.Sprintf("type mismatch: expected `%s`, got `%s`", expected.String(), actual.String()))
	return expr
}

func coerceUntyped(expr Expr, target *Type) bool {
	if expr == nil || target == nil {
		return true
	}
	switch e := expr.(type) {
	case *IntLitExpr:
		if !e.Type.Untyped {
			return e.Type.Equal(target)
		}
		e.Type = target
		return fitsIntLiteral(e.Value, e.Negative, target)
	case *CharLitExpr:
		if !e.Type.Untyped {
			return e.Type.Equal(target)
		}
		e.Type = target
		return fitsIntLiteral(uint64(e.Value), false, target)
	case *FloatLitExpr:
		if e.Type.Untyped {
			e.Type = target
		}
		return true
	case *UnaryExpr:
		if e.Type.Untyped {
			e.Type = target
			return coerceUntyped(e.Operand, target)
		}
		return true
	case *BinaryExpr:
		if e.Type.Untyped {
			e.Type = target
			okL := coerceUntyped(e.Left, target)
			okR := coerceUntyped(e.Right, target)
			return okL && okR
		}
		return true
	default:
		return true
	}
}

func materializeUntyped(t *Type) *Type {
	if t == nil {
		return VoidType()
	}
	if t.Kind == TypeInt && t.Untyped {
		if t.Signed {
			return IntType(64, true)
		}
		return IntType(64, false)
	}
	if t.Kind == TypeFloat && t.Untyped {
		return FloatType(64)
	}
	return t
}

func materializeUntypedExpr(expr Expr) *Type {
	t := expr.ExprType()
	if t != nil && t.Untyped {
		mat := materializeUntyped(t)
		coerceUntyped(expr, mat)
		return mat
	}
	return t
}

// --- Calls, Methods, View Auto-Projection ---

func (c *checker) coerceCallArg(paramType *Type, arg Expr, argMode ParamMode, sp span.Span) (Expr, bool, string) {
	at := arg.ExprType()
	if paramType == nil || paramType.Kind == TypeError || at == nil || at.Kind == TypeError {
		return arg, false, ""
	}
	if paramType.Equal(at) {
		return arg, false, ""
	}
	// Allow safe weakening coercion from *mut T to *const T.
	if paramType.Kind == TypePtr && !paramType.Mutable && at.Kind == TypePtr && at.Mutable && paramType.Elem.Equal(at.Elem) {
		return arg, false, ""
	}
	// Auto-project `S` -> `view V of S`.
	if paramType.Kind == TypeView && at.Kind == TypeStruct {
		vd := c.prog.Views[paramType.Name]
		if vd != nil && vd.Target == at.Name {
			return arg, true, paramType.Name
		}
	}
	if at.Kind == TypeInt && at.Untyped && paramType.Kind == TypeInt {
		if !coerceUntyped(arg, paramType) {
			c.errorf("E0201", sp, fmt.Sprintf("integer literal does not fit in type `%s`", paramType.String()))
		}
		return arg, false, ""
	}
	if at.Kind == TypeFloat && at.Untyped && paramType.Kind == TypeFloat {
		coerceUntyped(arg, paramType)
		return arg, false, ""
	}
	c.errorf("E0201", sp, fmt.Sprintf("argument type mismatch: expected `%s`, got `%s`", paramType.String(), at.String()))
	return arg, false, ""
}

func (c *checker) checkConcreteCall(
	name string,
	mangled string,
	params []*ParamDef,
	ret *Type,
	receiver Expr,
	receiverMode ParamMode,
	isMethod bool,
	isExtern bool,
	isBuiltinRuntime bool,
	args []ast.CallArg,
	callSpan span.Span,
) *CallExpr {
	paramOffset := 0
	if isMethod && len(params) > 0 && params[0].IsSelf {
		paramOffset = 1
	}
	expected := len(params) - paramOffset
	if len(args) != expected {
		c.errorf("E0201", callSpan, fmt.Sprintf("function `%s` expects %d argument(s), got %d", name, expected, len(args)))
		return &CallExpr{
			CalleeName:       name,
			CalleeMangled:    mangled,
			Receiver:         receiver,
			ReceiverMode:     receiverMode,
			IsMethod:         isMethod,
			IsExtern:         isExtern,
			IsBuiltinRuntime: isBuiltinRuntime,
			Type:             ret,
			Span:             callSpan,
		}
	}

	hirArgs := make([]Expr, expected)
	argModes := make([]ParamMode, expected)
	isViewProj := make([]bool, expected)
	viewNames := make([]string, expected)

	for i, arg := range args {
		pd := params[i+paramOffset]
		am := convertParamMode(arg.Mode)
		argModes[i] = am
		if am != pd.Mode {
			c.errorf("E0201", arg.Span, fmt.Sprintf("argument %d mode mismatch in call to `%s`: expected `%s`, got `%s`",
				i+1, name, pd.Mode.String(), am.String()))
		}
		var ae Expr
		if pd.Type != nil && pd.Type.Kind == TypeView {
			ae = c.checkExpr(arg.Value, nil)
		} else {
			ae = c.checkExpr(arg.Value, pd.Type)
		}
		ae, isViewProj[i], viewNames[i] = c.coerceCallArg(pd.Type, ae, am, arg.Span)
		hirArgs[i] = ae
	}

	return &CallExpr{
		CalleeName:       name,
		CalleeMangled:    mangled,
		Receiver:         receiver,
		ReceiverMode:     receiverMode,
		IsMethod:         isMethod,
		IsExtern:         isExtern,
		IsBuiltinRuntime: isBuiltinRuntime,
		Args:             hirArgs,
		ArgModes:         argModes,
		IsViewProjection: isViewProj,
		ViewNames:        viewNames,
		Type:             ret,
		Span:             callSpan,
	}
}

func (c *checker) checkCall(e *ast.CallExpr) Expr {
	ident, ok := e.Callee.(*ast.IdentExpr)
	if !ok {
		c.errorf("E0201", e.Callee.NodeSpan(), "indirect function calls are not supported")
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	name := ident.Name

	if br, ok := builtinRuntimeFuncs[name]; ok {
		return c.checkConcreteCall(name, name, br.params, br.ret, nil, ModeIn, false, false, true, e.Args, e.Span)
	}
	if ext, ok := c.prog.ExternFuncs[name]; ok {
		return c.checkConcreteCall(name, name, ext.Params, ext.ReturnType, nil, ModeIn, false, true, false, e.Args, e.Span)
	}
	if tpl, ok := c.genericFuncs[name]; ok {
		return c.checkGenericCall(tpl, nil, ModeIn, e.TypeArgs, e.Args, e.Span)
	}
	if fn := c.prog.FuncByMangled[name]; fn != nil && !fn.IsMethod {
		return c.checkConcreteCall(fn.Name, fn.MangledName, fn.Params, fn.ReturnType, nil, ModeIn, false, false, false, e.Args, e.Span)
	}

	c.errorf("E0201", e.Callee.NodeSpan(), fmt.Sprintf("undefined function `%s`", name))
	return &ErrorExpr{Type: ErrorType(), Span: e.Span}
}

func (c *checker) checkMethodCall(e *ast.MethodCallExpr) Expr {
	// Support `u16be.from(v)` if parsed as a MethodCallExpr.
	if id, ok := e.Receiver.(*ast.IdentExpr); ok && c.scope.lookup(id.Name) == nil {
		if pt, isPrim := parsePrimitiveType(id.Name); isPrim && pt.Kind == TypeEndian && e.Method == "from" {
			return c.checkEndianFrom(pt, e.Args, e.Span)
		}
	}

	recv := c.checkExpr(e.Receiver, nil)
	rt := recv.ExprType()
	if rt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}

	// Explicit integer conversions: .zx<T>(), .sx<T>(), .trunc<T>().
	switch e.Method {
	case "zx", "sx", "trunc":
		return c.checkIntConvert(e.Method, recv, e.TypeArgs, e.Args, e.Span)
	case "native":
		if rt.Kind == TypeEndian {
			if len(e.Args) != 0 {
				c.errorf("E0201", e.Span, "`.native()` takes no arguments")
			}
			native := rt.NativeInt()
			return &ConvertExpr{
				Kind:       ConvertEndianNative,
				TargetType: native,
				Src:        recv,
				Type:       native,
				Span:       e.Span,
			}
		}
	}

	// Vector methods.
	if rt.Kind == TypeVec {
		switch e.Method {
		case "store":
			if len(e.Args) != 1 {
				c.errorf("E0201", e.Span, "`vec.store` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			am := convertParamMode(e.Args[0].Mode)
			if am != ModeInout {
				c.errorf("E0201", e.Args[0].Span, "`vec.store` argument must use `inout`")
			}
			dst := c.checkExpr(e.Args[0].Value, nil)
			dt := dst.ExprType()
			valid := false
			if dt.Kind == TypeArray && dt.Elem.Equal(rt.Elem) && dt.Len == rt.Len {
				valid = true
			} else if dt.Kind == TypeSlice && dt.Mutable && dt.Elem.Equal(rt.Elem) {
				valid = true
			} else if dt.Kind == TypeError {
				valid = true
			}
			if !valid {
				c.errorf("E0201", e.Args[0].Span, fmt.Sprintf("`%s.store` expects `inout [%s; %d]` or `mut []%s`, got `%s`",
					rt.String(), rt.Elem.String(), rt.Len, rt.Elem.String(), dt.String()))
			}
			return &VecOpExpr{
				Op:       VecStore,
				Receiver: recv,
				Args:     []Expr{dst},
				ArgModes: []ParamMode{am},
				Type:     VoidType(),
				Span:     e.Span,
			}

		case "swizzle_dyn":
			if len(e.Args) != 1 {
				c.errorf("E0201", e.Span, "`vec.swizzle_dyn` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			idx := c.checkExpr(e.Args[0].Value, nil)
			it := idx.ExprType()
			if it.Kind != TypeError && (it.Kind != TypeVec || !it.Elem.IsInt() || it.Len != rt.Len) {
				c.errorf("E0201", e.Args[0].Span, fmt.Sprintf("`%s.swizzle_dyn` expects integer index vector of length %d, got `%s`",
					rt.String(), rt.Len, it.String()))
			}
			return &VecOpExpr{
				Op:       VecSwizzleDyn,
				Receiver: recv,
				Args:     []Expr{idx},
				ArgModes: []ParamMode{convertParamMode(e.Args[0].Mode)},
				Type:     rt,
				Span:     e.Span,
			}
		}
	}

	// Nominal method dispatch (struct, enum, bitstruct, view).
	ownerName := ""
	switch rt.Kind {
	case TypeStruct, TypeEnum, TypeBitStruct, TypeView:
		ownerName = rt.Name
	default:
		c.errorf("E0201", e.Span, fmt.Sprintf("type `%s` has no method `%s`", rt.String(), e.Method))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}

	if gm := c.genericMethods[ownerName]; gm != nil {
		if tpl := gm[e.Method]; tpl != nil {
			rm := ModeIn
			if len(tpl.rawParams) > 0 && tpl.rawParams[0].IsSelf {
				rm = convertParamMode(tpl.rawParams[0].Mode)
			}
			return c.checkGenericCall(tpl, recv, rm, e.TypeArgs, e.Args, e.Span)
		}
	}
	if fn := c.prog.LookupMethod(ownerName, e.Method); fn != nil {
		rm := ModeIn
		if len(fn.Params) > 0 && fn.Params[0].IsSelf {
			rm = fn.Params[0].Mode
		}
		return c.checkConcreteCall(fn.Name, fn.MangledName, fn.Params, fn.ReturnType, recv, rm, true, false, false, e.Args, e.Span)
	}

	c.errorf("E0201", e.Span, fmt.Sprintf("no method `%s` found on type `%s`", e.Method, rt.String()))
	return &ErrorExpr{Type: ErrorType(), Span: e.Span}
}

func (c *checker) checkIntConvert(method string, recv Expr, typeArgs []ast.TypeArg, args []ast.CallArg, sp span.Span) Expr {
	st := recv.ExprType()
	if len(args) != 0 {
		c.errorf("E0201", sp, fmt.Sprintf("`.%s<T>()` takes no value arguments", method))
	}
	if len(typeArgs) != 1 || typeArgs[0].IsInt {
		c.errorf("E0201", sp, fmt.Sprintf("`.%s<T>()` requires exactly one integer type argument", method))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	dst := c.resolveType(typeArgs[0].Type)
	if dst.Kind == TypeError || st.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if !st.IsInt() {
		c.errorf("E0201", sp, fmt.Sprintf("`.%s<%s>()` requires an integer receiver, got `%s`", method, dst.String(), st.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if !dst.IsInt() {
		c.errorf("E0201", sp, fmt.Sprintf("`.%s<%s>()` target must be an integer type", method, dst.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	var kind ConvertKind
	switch method {
	case "zx":
		kind = ConvertZX
		if !st.Untyped && dst.Width < st.Width {
			c.errorf("E0201", sp, fmt.Sprintf("cannot zero-extend `%s` to narrower type `%s`", st.String(), dst.String()))
		}
	case "sx":
		kind = ConvertSX
		if !st.Untyped && dst.Width < st.Width {
			c.errorf("E0201", sp, fmt.Sprintf("cannot sign-extend `%s` to narrower type `%s`", st.String(), dst.String()))
		}
	case "trunc":
		kind = ConvertTrunc
		if !st.Untyped && dst.Width > st.Width {
			c.errorf("E0201", sp, fmt.Sprintf("cannot truncate `%s` to wider type `%s`", st.String(), dst.String()))
		}
	}
	return &ConvertExpr{
		Kind:       kind,
		TargetType: dst,
		Src:        recv,
		Type:       dst,
		Span:       sp,
	}
}

func (c *checker) checkTypeAssocCall(e *ast.TypeAssocCallExpr) Expr {
	t := c.resolveType(e.Type)
	if t.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	if t.Kind == TypeEndian && e.Method == "from" {
		return c.checkEndianFrom(t, e.Args, e.Span)
	}
	if t.Kind == TypeVec {
		switch e.Method {
		case "splat":
			if len(e.Args) != 1 {
				c.errorf("E0201", e.Span, "`vec.splat` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			val := c.checkExpr(e.Args[0].Value, t.Elem)
			val = c.unifyAssign(t.Elem, val, e.Args[0].Span)
			return &VecOpExpr{
				Op:       VecSplat,
				Args:     []Expr{val},
				ArgModes: []ParamMode{convertParamMode(e.Args[0].Mode)},
				Type:     t,
				Span:     e.Span,
			}
		case "load":
			if len(e.Args) != 1 {
				c.errorf("E0201", e.Span, "`vec.load` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			src := c.checkExpr(e.Args[0].Value, nil)
			st := src.ExprType()
			valid := false
			if st.Kind == TypeArray && st.Elem.Equal(t.Elem) && st.Len == t.Len {
				valid = true
			} else if st.Kind == TypeSlice && st.Elem.Equal(t.Elem) {
				valid = true
			} else if st.Kind == TypeError {
				valid = true
			}
			if !valid {
				c.errorf("E0201", e.Args[0].Span, fmt.Sprintf("`%s.load` expects `[%s; %d]` or `[]%s`, got `%s`",
					t.String(), t.Elem.String(), t.Len, t.Elem.String(), st.String()))
			}
			return &VecOpExpr{
				Op:       VecLoad,
				Args:     []Expr{src},
				ArgModes: []ParamMode{convertParamMode(e.Args[0].Mode)},
				Type:     t,
				Span:     e.Span,
			}
		}
	}
	c.errorf("E0201", e.Span, fmt.Sprintf("type `%s` has no associated function `%s`", t.String(), e.Method))
	return &ErrorExpr{Type: ErrorType(), Span: e.Span}
}

func (c *checker) checkEndianFrom(endianType *Type, args []ast.CallArg, sp span.Span) Expr {
	if len(args) != 1 {
		c.errorf("E0201", sp, fmt.Sprintf("`%s.from` expects 1 argument", endianType.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	native := endianType.NativeInt()
	val := c.checkExpr(args[0].Value, native)
	val = c.unifyAssign(native, val, args[0].Span)
	return &ConvertExpr{
		Kind:       ConvertEndianFrom,
		TargetType: endianType,
		Src:        val,
		Type:       endianType,
		Span:       sp,
	}
}

// --- Fields, Indexing, Bit-Slicing ---

func (c *checker) checkField(e *ast.FieldExpr) Expr {
	// Handle `Enum.Variant` literals before resolving Target as a variable.
	if id, ok := e.Target.(*ast.IdentExpr); ok && c.scope.lookup(id.Name) == nil {
		if ed := c.prog.Enums[id.Name]; ed != nil {
			vd := ed.VariantMap[e.Field]
			if vd == nil {
				c.errorf("E0201", e.Span, fmt.Sprintf("enum `%s` has no variant `%s`", ed.Name, e.Field))
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			return &EnumLitExpr{
				EnumName:    ed.Name,
				VariantName: vd.Name,
				Value:       vd.Value,
				Type:        EnumType(ed.Name),
				Span:        e.Span,
			}
		}
	}

	target := c.checkExpr(e.Target, nil)
	tt := target.ExprType()
	if tt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	switch tt.Kind {
	case TypeStruct:
		sd := c.prog.Structs[tt.Name]
		if sd == nil {
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		fd := sd.Fields[e.Field]
		if fd == nil {
			c.errorf("E0201", e.Span, fmt.Sprintf("struct `%s` has no field `%s`", tt.Name, e.Field))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &FieldExpr{Target: target, Field: e.Field, Type: fd.Type, Span: e.Span}

	case TypeBitStruct:
		bs := c.prog.BitStructs[tt.Name]
		if bs == nil {
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if e.Field == "raw" {
			return &FieldExpr{Target: target, Field: "raw", IsRaw: true, Type: bs.UnderlyingType, Span: e.Span}
		}
		bf := bs.Fields[e.Field]
		if bf == nil {
			c.errorf("E0201", e.Span, fmt.Sprintf("bitstruct `%s` has no field `%s`", tt.Name, e.Field))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &FieldExpr{Target: target, Field: e.Field, IsBitField: true, BitField: bf, Type: bf.Type, Span: e.Span}

	case TypeView:
		vd := c.prog.Views[tt.Name]
		if vd == nil {
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		vf := vd.Fields[e.Field]
		if vf == nil {
			c.errorf("E0201", e.Span, fmt.Sprintf("view `%s` does not expose field `%s`", tt.Name, e.Field))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &FieldExpr{
			Target:      target,
			Field:       e.Field,
			IsViewField: true,
			ViewField:   vf,
			Type:        vf.AccessType(),
			Span:        e.Span,
		}

	default:
		c.errorf("E0201", e.Span, fmt.Sprintf("type `%s` has no field `%s`", tt.String(), e.Field))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
}

func (c *checker) checkIndex(e *ast.IndexExpr) Expr {
	target := c.checkExpr(e.Target, nil)
	tt := target.ExprType()
	if tt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	switch tt.Kind {
	case TypeArray, TypeSlice, TypePtr:
		idx := c.checkExpr(e.Index, UsizeType())
		it := idx.ExprType()
		if it.Kind != TypeError && !it.IsInt() {
			c.errorf("E0201", e.Index.NodeSpan(), fmt.Sprintf("index must be an integer, got `%s`", it.String()))
		}
		return &IndexExpr{Target: target, Index: idx, Type: tt.Elem, Span: e.Span}

	case TypeInt:
		idx := c.checkExpr(e.Index, nil)
		it := idx.ExprType()
		if it.Kind != TypeError && !it.IsInt() {
			c.errorf("E0201", e.Index.NodeSpan(), fmt.Sprintf("bit index must be an integer, got `%s`", it.String()))
		}
		if lit, ok := idx.(*IntLitExpr); ok && !tt.Untyped && lit.Value >= uint64(tt.Width) {
			c.errorf("E0201", e.Index.NodeSpan(), fmt.Sprintf("bit index %d out of range for `%s`", lit.Value, tt.String()))
		}
		return &IndexExpr{Target: target, Index: idx, IsBitIndex: true, Type: IntType(1, false), Span: e.Span}

	default:
		c.errorf("E0201", e.Span, fmt.Sprintf("cannot index value of type `%s`", tt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
}

func (c *checker) checkSlice(e *ast.SliceExpr) Expr {
	target := c.checkExpr(e.Target, nil)
	tt := target.ExprType()
	if tt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	if tt.Kind == TypeInt {
		hi, okHi := c.evalConstInt(e.Hi)
		lo, okLo := c.evalConstInt(e.Lo)
		if !okHi || !okLo || hi < 0 || lo < 0 {
			c.errorf("E0201", e.Span, "integer bit-slice bounds `[hi:lo]` must be non-negative integer constants")
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if hi < lo {
			c.errorf("E0201", e.Span, fmt.Sprintf("bit-slice `[%d:%d]` has hi < lo", hi, lo))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if !tt.Untyped && uint64(hi) >= uint64(tt.Width) {
			c.errorf("E0201", e.Span, fmt.Sprintf("bit-slice `[%d:%d]` out of range for `%s`", hi, lo, tt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		w := uint8(hi - lo + 1)
		return &BitSliceExpr{
			Target: target,
			Hi:     uint8(hi),
			Lo:     uint8(lo),
			Type:   IntType(w, false),
			Span:   e.Span,
		}
	}
	if tt.Kind == TypeArray || tt.Kind == TypeSlice {
		hi := c.checkExpr(e.Hi, UsizeType())
		lo := c.checkExpr(e.Lo, UsizeType())
		return &SliceRangeExpr{
			Target: target,
			Hi:     hi,
			Lo:     lo,
			Type:   SliceType(tt.Elem, tt.Kind == TypeSlice && tt.Mutable),
			Span:   e.Span,
		}
	}
	c.errorf("E0201", e.Span, fmt.Sprintf("cannot slice value of type `%s`", tt.String()))
	return &ErrorExpr{Type: ErrorType(), Span: e.Span}
}

// --- Literals, Control Flow, Builtins, Inline Asm ---

func (c *checker) checkStructLit(e *ast.StructLitExpr) Expr {
	if sd := c.prog.Structs[e.Name]; sd != nil {
		seen := make(map[string]bool, len(e.Fields))
		var fields []StructLitField
		for _, sf := range e.Fields {
			if seen[sf.Name] {
				c.errorf("E0201", sf.Span, fmt.Sprintf("duplicate field `%s` in `%s` literal", sf.Name, e.Name))
				continue
			}
			seen[sf.Name] = true
			fd := sd.Fields[sf.Name]
			if fd == nil {
				c.errorf("E0201", sf.Span, fmt.Sprintf("struct `%s` has no field `%s`", e.Name, sf.Name))
				continue
			}
			val := c.checkExpr(sf.Value, fd.Type)
			val = c.unifyAssign(fd.Type, val, sf.Value.NodeSpan())
			fields = append(fields, StructLitField{Name: sf.Name, Value: val, Span: sf.Span})
		}
		for _, fname := range sd.Order {
			if !seen[fname] {
				c.errorf("E0201", e.Span, fmt.Sprintf("missing field `%s` in `%s` literal", fname, e.Name))
			}
		}
		return &StructLitExpr{
			Name:   e.Name,
			Fields: fields,
			Type:   StructType(e.Name),
			Span:   e.Span,
		}
	}

	if bs := c.prog.BitStructs[e.Name]; bs != nil {
		seen := make(map[string]bool, len(e.Fields))
		var fields []StructLitField
		for _, sf := range e.Fields {
			if seen[sf.Name] {
				c.errorf("E0205", sf.Span, fmt.Sprintf("duplicate field `%s` in bitstruct `%s` literal", sf.Name, e.Name))
				continue
			}
			seen[sf.Name] = true
			bf := bs.Fields[sf.Name]
			if bf == nil {
				c.errorf("E0205", sf.Span, fmt.Sprintf("bitstruct `%s` has no field `%s`", e.Name, sf.Name))
				continue
			}
			val := c.checkExpr(sf.Value, bf.Type)
			val = c.unifyAssign(bf.Type, val, sf.Value.NodeSpan())
			fields = append(fields, StructLitField{Name: sf.Name, Value: val, BitField: bf, Span: sf.Span})
		}
		for _, fname := range bs.Order {
			bf := bs.Fields[fname]
			if !seen[fname] && !bf.HasFixedVal {
				c.errorf("E0205", e.Span, fmt.Sprintf("missing field `%s` in bitstruct `%s` literal", fname, e.Name))
			}
		}
		return &StructLitExpr{
			Name:        e.Name,
			IsBitStruct: true,
			Fields:      fields,
			FixedVal:    bs.FixedVal,
			Type:        BitStructType(e.Name),
			Span:        e.Span,
		}
	}

	c.errorf("E0201", e.Span, fmt.Sprintf("unknown struct or bitstruct `%s`", e.Name))
	return &ErrorExpr{Type: ErrorType(), Span: e.Span}
}

func (c *checker) checkArrayLit(e *ast.ArrayLitExpr, expected *Type) Expr {
	var elemExp *Type
	if expected != nil && expected.Kind == TypeArray {
		elemExp = expected.Elem
		if uint64(len(e.Elems)) != expected.Len {
			c.errorf("E0201", e.Span, fmt.Sprintf("array literal has %d element(s), expected %d", len(e.Elems), expected.Len))
		}
	}
	elems := make([]Expr, len(e.Elems))
	inferred := elemExp
	for i, ae := range e.Elems {
		he := c.checkExpr(ae, inferred)
		if inferred == nil && he.ExprType().Kind != TypeError && !he.ExprType().Untyped {
			inferred = he.ExprType()
		}
		elems[i] = he
	}
	if inferred == nil {
		if len(elems) > 0 {
			inferred = materializeUntyped(elems[0].ExprType())
		} else {
			inferred = ErrorType()
		}
	}
	for i, he := range elems {
		elems[i] = c.unifyAssign(inferred, he, e.Elems[i].NodeSpan())
	}
	return &ArrayLitExpr{
		Elems: elems,
		Type:  ArrayType(inferred, uint64(len(elems))),
		Span:  e.Span,
	}
}

func (c *checker) checkIf(e *ast.IfExpr, expected *Type) Expr {
	cond := c.checkExpr(e.Cond, BoolType())
	if cond.ExprType().Kind != TypeBool && cond.ExprType().Kind != TypeError {
		c.errorf("E0201", e.Cond.NodeSpan(), fmt.Sprintf("`if` condition must be `bool`, got `%s`", cond.ExprType().String()))
	}
	thenBlk := c.checkBlock(e.Then, expected)
	if e.Else == nil {
		return &IfExpr{Cond: cond, Then: thenBlk, Type: VoidType(), Diverges: false, Span: e.Span}
	}

	var elseExpr Expr
	var elseType *Type
	elseDiv := false
	switch el := e.Else.(type) {
	case *ast.BlockExpr:
		eb := c.checkBlock(el, expected)
		elseType = eb.Type
		elseDiv = eb.Diverges
		elseExpr = &BlockExpr{Block: eb, Type: eb.Type, Span: el.Span}
	case *ast.IfExpr:
		ei := c.checkIf(el, expected).(*IfExpr)
		elseType = ei.Type
		elseDiv = ei.Diverges
		elseExpr = ei
	default:
		elseExpr = c.checkExpr(e.Else, expected)
		elseType = elseExpr.ExprType()
		elseDiv = exprDiverges(elseExpr)
	}

	resType := thenBlk.Type
	diverges := thenBlk.Diverges && elseDiv
	switch {
	case thenBlk.Diverges && !elseDiv:
		resType = elseType
	case !thenBlk.Diverges && elseDiv:
		resType = thenBlk.Type
	case thenBlk.Diverges && elseDiv:
		resType = VoidType()
	default:
		if !thenBlk.Type.Equal(elseType) && thenBlk.Type.Kind != TypeError && elseType.Kind != TypeError {
			if thenBlk.Type.IsInt() && thenBlk.Type.Untyped && elseType.IsInt() {
				resType = elseType
			} else if elseType.IsInt() && elseType.Untyped && thenBlk.Type.IsInt() {
				resType = thenBlk.Type
			} else {
				c.errorf("E0201", e.Span, fmt.Sprintf("`if`/`else` branches have incompatible types: `%s` vs `%s`",
					thenBlk.Type.String(), elseType.String()))
			}
		}
	}
	return &IfExpr{Cond: cond, Then: thenBlk, Else: elseExpr, Type: resType, Diverges: diverges, Span: e.Span}
}

func (c *checker) checkMatch(e *ast.MatchExpr, expected *Type) Expr {
	scrut := c.checkExpr(e.Scrutinee, nil)
	st := scrut.ExprType()
	if st.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}

	if st.Kind == TypeEnum {
		return c.checkEnumMatch(e, scrut, st, expected)
	}

	var width uint8
	switch st.Kind {
	case TypeInt:
		if st.Untyped {
			width = 64
		} else {
			width = st.Width
		}
	case TypeBitStruct:
		width = c.prog.TypeBitWidth(st)
	default:
		c.errorf("E0201", e.Scrutinee.NodeSpan(), fmt.Sprintf("cannot match on type `%s`", st.String()))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}

	hasWildcard := false
	var patterns []pat.Pattern
	rangeArmCount := make(map[int]int)
	arms := make([]*MatchArm, len(e.Arms))

	for i, arm := range e.Arms {
		ma := &MatchArm{Index: i, Span: arm.Span}
		afterWild := hasWildcard

		switch p := arm.Pattern.(type) {
		case *ast.WildcardPattern:
			ma.Kind = ArmWildcard
			if afterWild {
				c.errorf("E0409", p.Span, "unreachable wildcard arm: shadowed by preceding wildcard")
			}
			hasWildcard = true

		case *ast.BitPattern:
			ma.Kind = ArmBitPat
			if afterWild {
				c.errorf("E0409", p.Span, "unreachable bit-pattern arm: shadowed by preceding wildcard")
			}
			segs, bindings, ok := c.convertBitPattern(p, width)
			ma.Bindings = bindings
			if ok {
				pw, mask, val, errMsg := pat.CompileSegments(segs)
				if errMsg == "" && pw == width {
					ma.Mask = mask
					ma.Value = val
				}
				if !afterWild {
					patterns = append(patterns, pat.Pattern{
						ArmIndex: i,
						Segments: segs,
						Span:     p.Span,
					})
				}
			}

		case *ast.IntPattern:
			ma.Kind = ArmInt
			if afterWild {
				c.errorf("E0409", p.Span, "unreachable arm: shadowed by preceding wildcard")
			}
			loVal, err := parseSignedLit(p.Val)
			if err != nil {
				c.errorf("E0201", p.Span, fmt.Sprintf("invalid integer pattern `%s`", p.Val))
			} else if !p.HasRange {
				fm := pat.FullMask(width)
				uval := uint64(loVal) & fm
				ma.Lo = loVal
				ma.Hi = loVal
				ma.Mask = fm
				ma.Value = uval
				if !afterWild {
					patterns = append(patterns, pat.Pattern{
						ArmIndex: i,
						Segments: []pat.Segment{{Width: width, Mask: fm, Value: uval, Span: p.Span}},
						Span:     p.Span,
					})
				}
			} else {
				hiVal, err := parseSignedLit(p.EndVal)
				if err != nil {
					c.errorf("E0201", p.Span, fmt.Sprintf("invalid integer range end `%s`", p.EndVal))
				} else if hiVal < loVal {
					c.errorf("E0201", p.Span, fmt.Sprintf("empty match range %d..=%d", loVal, hiVal))
				} else {
					ma.IsRange = true
					ma.Lo = loVal
					ma.Hi = hiVal
					if !afterWild {
						fm := pat.FullMask(width)
						var sub []pat.Pattern
						if loVal < 0 && hiVal >= 0 {
							sub = append(sub, decomposeRangeToPatterns(uint64(loVal)&fm, fm, width, i, p.Span)...)
							sub = append(sub, decomposeRangeToPatterns(0, uint64(hiVal)&fm, width, i, p.Span)...)
						} else {
							sub = decomposeRangeToPatterns(uint64(loVal)&fm, uint64(hiVal)&fm, width, i, p.Span)
						}
						rangeArmCount[i] = len(sub)
						patterns = append(patterns, sub...)
					}
				}
			}

		case *ast.EnumPattern:
			c.errorf("E0201", p.Span, fmt.Sprintf("enum pattern `%s.%s` cannot match `%s`", p.EnumName, p.VariantName, st.String()))
		}

		// Check arm body in a child scope containing pattern bindings.
		saved := c.scope
		c.scope = newScope(saved)
		for _, b := range ma.Bindings {
			c.scope.define(b.Name, b.Type, false, false)
		}
		ma.Body = c.checkArmBody(arm.Body, expected)
		c.scope = saved
		arms[i] = ma
	}

	res := pat.Analyze(width, patterns, hasWildcard, e.Span)
	rangeShadowed := make(map[int]int)
	for _, d := range res.Diagnostics {
		if d.Code == "E0409" && rangeArmCount[d.ArmIdx] > 1 {
			rangeShadowed[d.ArmIdx]++
			if rangeShadowed[d.ArmIdx] < rangeArmCount[d.ArmIdx] {
				continue
			}
		}
		c.errorf(d.Code, d.Span, d.Message)
	}

	resType, diverges := c.unifyMatchArms(arms, expected, e.Span)
	return &MatchExpr{
		Scrutinee: scrut,
		PatPlan:   res.Plan,
		Arms:      arms,
		Type:      resType,
		Diverges:  diverges,
		Span:      e.Span,
	}
}

func (c *checker) checkEnumMatch(e *ast.MatchExpr, scrut Expr, st *Type, expected *Type) Expr {
	ed := c.prog.Enums[st.Name]
	hasWildcard := false
	covered := make(map[string]bool)
	arms := make([]*MatchArm, len(e.Arms))

	for i, arm := range e.Arms {
		ma := &MatchArm{Index: i, Span: arm.Span}
		switch p := arm.Pattern.(type) {
		case *ast.WildcardPattern:
			ma.Kind = ArmWildcard
			if hasWildcard {
				c.errorf("E0409", p.Span, "unreachable wildcard arm")
			}
			hasWildcard = true

		case *ast.EnumPattern:
			ma.Kind = ArmEnum
			if p.EnumName != ed.Name {
				c.errorf("E0201", p.Span, fmt.Sprintf("enum pattern `%s.%s` does not match scrutinee enum `%s`", p.EnumName, p.VariantName, ed.Name))
			} else if vd := ed.VariantMap[p.VariantName]; vd == nil {
				c.errorf("E0201", p.Span, fmt.Sprintf("enum `%s` has no variant `%s`", ed.Name, p.VariantName))
			} else {
				ma.EnumName = ed.Name
				ma.EnumVariant = vd.Name
				ma.EnumValue = vd.Value
				if hasWildcard || covered[vd.Name] {
					c.errorf("E0409", p.Span, fmt.Sprintf("unreachable enum pattern `%s.%s`", ed.Name, vd.Name))
				}
				covered[vd.Name] = true
			}

		default:
			c.errorf("E0201", arm.Pattern.NodeSpan(), fmt.Sprintf("expected enum variant pattern for `%s`", ed.Name))
		}
		ma.Body = c.checkArmBody(arm.Body, expected)
		arms[i] = ma
	}

	if !hasWildcard && ed != nil {
		for _, v := range ed.Variants {
			if !covered[v.Name] {
				c.errorf("E0410", e.Span, fmt.Sprintf("non-exhaustive match on enum `%s`: variant `%s.%s` is not covered", ed.Name, ed.Name, v.Name))
				break
			}
		}
	}

	resType, diverges := c.unifyMatchArms(arms, expected, e.Span)
	return &MatchExpr{
		Scrutinee: scrut,
		Arms:      arms,
		Type:      resType,
		Diverges:  diverges,
		Span:      e.Span,
	}
}

func (c *checker) checkArmBody(body ast.Expr, expected *Type) *Block {
	if blk, ok := body.(*ast.BlockExpr); ok {
		return c.checkBlock(blk, expected)
	}
	he := c.checkExpr(body, expected)
	return &Block{
		TailExpr: he,
		Type:     he.ExprType(),
		Diverges: exprDiverges(he),
		Span:     body.NodeSpan(),
	}
}

func (c *checker) unifyMatchArms(arms []*MatchArm, expected *Type, sp span.Span) (*Type, bool) {
	if len(arms) == 0 {
		return VoidType(), false
	}
	allDiv := true
	var resType *Type
	for _, a := range arms {
		if a.Body.Diverges {
			continue
		}
		allDiv = false
		bt := a.Body.Type
		if bt.Kind == TypeError {
			continue
		}
		if resType == nil {
			resType = bt
			continue
		}
		if !resType.Equal(bt) {
			if resType.IsInt() && resType.Untyped && bt.IsInt() {
				resType = bt
			} else if bt.IsInt() && bt.Untyped && resType.IsInt() {
				// keep resType
			} else if expected != nil && expected.Kind != TypeVoid {
				c.errorf("E0201", a.Span, fmt.Sprintf("match arm type `%s` does not match `%s`", bt.String(), resType.String()))
			} else {
				resType = VoidType()
			}
		}
	}
	if allDiv {
		return VoidType(), true
	}
	if resType == nil {
		return VoidType(), false
	}
	return resType, false
}

func (c *checker) convertBitPattern(p *ast.BitPattern, scrutWidth uint8) ([]pat.Segment, []MatchBinding, bool) {
	segs := make([]pat.Segment, 0, len(p.Segments))
	var bindings []MatchBinding
	seenBind := make(map[string]bool)

	for _, seg := range p.Segments {
		switch seg.Kind {
		case ast.BitSegLit:
			clean := strings.ReplaceAll(seg.Bits, "_", "")
			if len(clean) == 0 || len(clean) > 64 {
				c.errorf("E0401", seg.Span, fmt.Sprintf("invalid bit-pattern literal `%s`", seg.Bits))
				return nil, nil, false
			}
			var mask, val uint64
			allWild := true
			for i := 0; i < len(clean); i++ {
				mask <<= 1
				val <<= 1
				switch clean[i] {
				case '0':
					mask |= 1
					allWild = false
				case '1':
					mask |= 1
					val |= 1
					allWild = false
				case '?':
					// wildcard bit
				default:
					c.errorf("E0401", seg.Span, fmt.Sprintf("invalid character `%c` in bit pattern", clean[i]))
					return nil, nil, false
				}
			}
			segs = append(segs, pat.Segment{
				Width:  uint8(len(clean)),
				Mask:   mask,
				Value:  val,
				IsWild: allWild,
				Span:   seg.Span,
			})

		case ast.BitSegWild:
			t := c.resolveType(seg.Type)
			if t.Kind != TypeInt || t.Untyped || t.Width == 0 {
				c.errorf("E0401", seg.Span, "wildcard segment width must be an explicit integer type (`uN`/`iN`)")
				return nil, nil, false
			}
			segs = append(segs, pat.Segment{
				Width:  t.Width,
				IsWild: true,
				Span:   seg.Span,
			})

		case ast.BitSegBind:
			t := c.resolveType(seg.Type)
			if t.Kind != TypeInt || t.Untyped || t.Width == 0 {
				c.errorf("E0401", seg.Span, fmt.Sprintf("binding `%s` width must be an explicit integer type (`uN`/`iN`)", seg.Name))
				return nil, nil, false
			}
			if seenBind[seg.Name] {
				c.errorf("E0201", seg.Span, fmt.Sprintf("duplicate binding `%s` in bit pattern", seg.Name))
			}
			seenBind[seg.Name] = true
			segs = append(segs, pat.Segment{
				Width:   t.Width,
				Binding: seg.Name,
				Signed:  t.Signed,
				Span:    seg.Span,
			})
		}
	}

	totalW, _, _, errMsg := pat.CompileSegments(segs)
	if errMsg == "" && totalW == scrutWidth {
		pos := int(totalW)
		for _, seg := range segs {
			pos -= int(seg.Width)
			if seg.Binding != "" {
				bindings = append(bindings, MatchBinding{
					Name:   seg.Binding,
					Type:   IntType(seg.Width, seg.Signed),
					MSB:    uint8(pos + int(seg.Width) - 1),
					LSB:    uint8(pos),
					Signed: seg.Signed,
					Span:   seg.Span,
				})
			}
		}
	}
	return segs, bindings, true
}

// decomposeRangeToPatterns splits an unsigned inclusive range [lo, hi] within width bits
// into minimal power-of-two aligned bit-prefix patterns for pat.Analyze.
func decomposeRangeToPatterns(lo, hi uint64, width uint8, armIdx int, sp span.Span) []pat.Pattern {
	var out []pat.Pattern
	fm := pat.FullMask(width)
	cur := lo & fm
	end := hi & fm
	if cur > end {
		return nil
	}
	for {
		// Largest aligned power-of-two block starting at cur that stays <= end.
		shift := uint8(0)
		for shift < width {
			bit := uint64(1) << shift
			if cur&bit != 0 {
				break
			}
			blockEnd := cur | ((uint64(1) << (shift + 1)) - 1)
			if blockEnd > end {
				break
			}
			shift++
		}
		blockMask := fm &^ pat.FullMask(shift)
		out = append(out, pat.Pattern{
			ArmIndex: armIdx,
			Segments: []pat.Segment{{Width: width, Mask: blockMask, Value: cur & blockMask, Span: sp}},
			Span:     sp,
		})
		blockEnd := cur | pat.FullMask(shift)
		if blockEnd == end || blockEnd == fm {
			break
		}
		cur = blockEnd + 1
	}
	return out
}

// --- Builtins ---

func (c *checker) ensureAluFlagsStruct(elem *Type) *StructDef {
	name := "AluFlags_" + typeMangleName(elem)
	if sd := c.prog.Structs[name]; sd != nil {
		return sd
	}
	u1 := IntType(1, false)
	sd := &StructDef{
		Name:        name,
		IsSynthetic: true,
		Fields: map[string]*FieldDef{
			"val": {Name: "val", Type: elem, Index: 0},
			"c":   {Name: "c", Type: u1, Index: 1},
			"v":   {Name: "v", Type: u1, Index: 2},
			"z":   {Name: "z", Type: u1, Index: 3},
			"n":   {Name: "n", Type: u1, Index: 4},
			"h":   {Name: "h", Type: u1, Index: 5},
		},
		Order: []string{"val", "c", "v", "z", "n", "h"},
	}
	c.prog.Structs[name] = sd
	c.prog.StructOrder = append(c.prog.StructOrder, name)
	return sd
}

func (c *checker) checkBuiltin(e *ast.BuiltinExpr) Expr {
	switch e.Name {
	case "bitcast":
		if len(e.TypeArgs) != 1 || e.TypeArgs[0].IsInt {
			c.errorf("E0201", e.Span, "`@bitcast<Dst>(src)` requires exactly one type argument")
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if len(e.Args) != 1 {
			c.errorf("E0201", e.Span, "`@bitcast<Dst>(src)` requires exactly one value argument")
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		dst := c.resolveType(e.TypeArgs[0].Type)
		src := c.checkExpr(e.Args[0].Value, nil)
		st := src.ExprType()
		if dst.Kind == TypeError || st.Kind == TypeError {
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if st.Kind == TypeInt && st.Untyped && dst.IsInt() {
			coerceUntyped(src, dst)
			st = dst
		}
		dw := c.prog.TypeBitWidth(dst)
		sw := c.prog.TypeBitWidth(st)
		if dw == 0 || sw == 0 || dw != sw {
			c.errorf("E0201", e.Span, fmt.Sprintf("`@bitcast` width mismatch: cannot cast `%s` (%d bits) to `%s` (%d bits)",
				st.String(), sw, dst.String(), dw))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &BuiltinExpr{
			Name:    "bitcast",
			TypeArg: dst,
			Args:    []Expr{src},
			Type:    dst,
			Span:    e.Span,
		}

	case "concat":
		if len(e.Args) < 2 {
			c.errorf("E0201", e.Span, "`@concat` requires at least 2 arguments")
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		args := make([]Expr, len(e.Args))
		var totalWidth uint16
		for i, a := range e.Args {
			he := c.checkExpr(a.Value, nil)
			args[i] = he
			at := he.ExprType()
			if at.Kind == TypeError {
				continue
			}
			if !at.IsInt() || at.Untyped {
				c.errorf("E0201", a.Span, fmt.Sprintf("`@concat` operand must be a typed integer, got `%s`", at.String()))
				continue
			}
			totalWidth += uint16(at.Width)
		}
		if totalWidth == 0 || totalWidth > 64 {
			c.errorf("E0201", e.Span, fmt.Sprintf("`@concat` result width %d must be in 1..64", totalWidth))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &BuiltinExpr{
			Name: "concat",
			Args: args,
			Type: IntType(uint8(totalWidth), false),
			Span: e.Span,
		}

	case "alu_add", "alu_sub":
		if len(e.Args) != 3 {
			c.errorf("E0201", e.Span, fmt.Sprintf("`@%s(a, b, c)` expects 3 arguments", e.Name))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		a := c.checkExpr(e.Args[0].Value, nil)
		b := c.checkExpr(e.Args[1].Value, nil)
		cin := c.checkExpr(e.Args[2].Value, IntType(1, false))
		at, bt, ok := c.unifyPair(a.ExprType(), b.ExprType(), a, b)
		if !ok {
			c.errorf("E0201", e.Span, fmt.Sprintf("`@%s` operand type mismatch: `%s` vs `%s`", e.Name, at.String(), bt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if at.Kind == TypeError {
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if !at.IsInt() {
			c.errorf("E0201", e.Span, fmt.Sprintf("`@%s` operands must be integers, got `%s`", e.Name, at.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if at.Untyped {
			at = materializeUntyped(at)
			coerceUntyped(a, at)
			coerceUntyped(b, at)
		}
		cin = c.unifyAssign(IntType(1, false), cin, e.Args[2].Span)
		sd := c.ensureAluFlagsStruct(at)
		return &BuiltinExpr{
			Name: e.Name,
			Args: []Expr{a, b, cin},
			Type: StructType(sd.Name),
			Span: e.Span,
		}

	case "carry_at":
		if len(e.TypeArgs) != 1 || !e.TypeArgs[0].IsInt {
			c.errorf("E0201", e.Span, "`@carry_at<BIT>(a, b, cin)` requires one integer bit index argument")
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		bit, err := parseUintLit(e.TypeArgs[0].IntLit)
		if err != nil {
			c.errorf("E0201", e.TypeArgs[0].Span, fmt.Sprintf("invalid bit index `%s`", e.TypeArgs[0].IntLit))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if len(e.Args) != 3 {
			c.errorf("E0201", e.Span, "`@carry_at<BIT>(a, b, cin)` expects 3 arguments")
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		a := c.checkExpr(e.Args[0].Value, nil)
		b := c.checkExpr(e.Args[1].Value, nil)
		cin := c.checkExpr(e.Args[2].Value, IntType(1, false))
		at, bt, ok := c.unifyPair(a.ExprType(), b.ExprType(), a, b)
		if !ok || !at.IsInt() {
			c.errorf("E0201", e.Span, fmt.Sprintf("`@carry_at` operands must be matching integers, got `%s` and `%s`", at.String(), bt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if !at.Untyped && bit >= uint64(at.Width) {
			c.errorf("E0201", e.TypeArgs[0].Span, fmt.Sprintf("`@carry_at<%d>` out of range for `%s`", bit, at.String()))
		}
		cin = c.unifyAssign(IntType(1, false), cin, e.Args[2].Span)
		return &BuiltinExpr{
			Name:     "carry_at",
			ConstArg: bit,
			Args:     []Expr{a, b, cin},
			Type:     IntType(1, false),
			Span:     e.Span,
		}

	default:
		c.errorf("E0201", e.Span, fmt.Sprintf("unknown builtin `@%s`", e.Name))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
}

func (c *checker) checkAsm(e *ast.AsmExpr) Expr {
	ops := make([]AsmOperand, 0, len(e.Operands))
	for _, o := range e.Operands {
		he := c.checkExpr(o.Expr, nil)
		ops = append(ops, AsmOperand{
			Dir:        convertAsmDir(o.Dir),
			Constraint: o.Constraint,
			Expr:       he,
			Span:       o.Span,
		})
	}
	return &AsmExpr{
		Template: e.Template,
		Operands: ops,
		Options:  e.Options,
		Type:     VoidType(),
		Span:     e.Span,
	}
}

// --- Literal Parsing Helpers ---

func parseUintLit(raw string) (uint64, error) {
	clean := strings.ReplaceAll(raw, "_", "")
	return strconv.ParseUint(clean, 0, 64)
}

func parseSignedLit(raw string) (int64, error) {
	clean := strings.ReplaceAll(raw, "_", "")
	if strings.HasPrefix(clean, "-") {
		mag, err := strconv.ParseUint(clean[1:], 0, 64)
		if err != nil {
			return 0, err
		}
		return -int64(mag), nil
	}
	mag, err := strconv.ParseUint(clean, 0, 64)
	if err != nil {
		return 0, err
	}
	return int64(mag), nil
}
