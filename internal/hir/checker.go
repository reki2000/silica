package hir

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"silica/internal/ast"
	"silica/internal/parser"
	"silica/internal/pat"
	"silica/internal/span"
	"silica/internal/stdlib"
)

type varEntry struct {
	name    string
	typ     *Type
	mutable bool
	isSelf  bool
	isLocal bool // true for local let/var or non-const parameters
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
		params: []*ParamDef{{Name: "v", Mode: ModeRead, Type: IntType(64, false)}},
		ret:    VoidType(),
	},
	"print_i64": {
		params: []*ParamDef{{Name: "v", Mode: ModeRead, Type: IntType(64, true)}},
		ret:    VoidType(),
	},
	"print_hex": {
		params: []*ParamDef{{Name: "v", Mode: ModeRead, Type: IntType(64, false)}},
		ret:    VoidType(),
	},
	"assert_eq": {
		params: []*ParamDef{
			{Name: "got", Mode: ModeRead, Type: IntType(64, false)},
			{Name: "want", Mode: ModeRead, Type: IntType(64, false)},
		},
		ret: VoidType(),
	},
	"assert_true": {
		params: []*ParamDef{{Name: "cond", Mode: ModeRead, Type: BoolType()}},
		ret:    VoidType(),
	},
	"debug_assert": {
		params: []*ParamDef{{Name: "cond", Mode: ModeRead, Type: BoolType()}},
		ret:    VoidType(),
	},
	"debug_assert_eq": {
		params: []*ParamDef{
			{Name: "got", Mode: ModeRead, Type: IntType(64, false)},
			{Name: "want", Mode: ModeRead, Type: IntType(64, false)},
		},
		ret: VoidType(),
	},
}

type checker struct {
	messageTypes []messageType

	stmtExpr ast.Expr // expression currently checked directly as a statement
	prog     *Program
	diags    *span.DiagBag

	astConsts     []*ast.ConstDecl
	astConstMap   map[string]*ast.ConstDecl
	astStructs    []*ast.StructDecl
	astEnums      []*ast.EnumDecl
	astBitStructs []*ast.BitStructDecl
	astViews      []*ast.ViewDecl
	astInterfaces []*ast.InterfaceDecl
	astImpls      []*ast.ImplDecl
	astFuncs      []*ast.FnDecl
	astExterns    []*ast.ExternBlock

	genericStructs       map[string]*ast.StructDecl
	structInstMeta       map[string]*structInstInfo
	genericStructMethods map[string]map[string]*funcTemplate // templateName -> methodName -> template

	genericFuncs   map[string]*funcTemplate
	genericMethods map[string]map[string]*funcTemplate // ownerType -> methodName -> template
	monoCache      map[string]*FuncDef

	concreteFuncDecls   []pendingFunc
	concreteMethodDecls []pendingFunc

	typeSubst    map[string]*Type
	curSelfType  *Type
	curFunc      *FuncDef
	scope        *scope
	loopDepth    int
	inDefer       bool
	inUnsafe      bool
	inThreadScope int
	valuePos      bool
	importedPkgs      map[string]string
	narrow            map[*varEntry]narrowEntry
	closureStack      []*closureCaptureFrame
	closureSeq        int
	closureParamMap   map[string]closureParamBinding
	funcDeclByMangled map[string]*ast.FnDecl
}

type pendingFunc struct {
	fn   *FuncDef
	decl *ast.FnDecl
}

// Check type-checks a single file and returns a typed HIR Program.
func Check(file *ast.File, diags *span.DiagBag) *Program {
	if file == nil {
		return CheckFiles(nil, diags)
	}
	return CheckFiles([]*ast.File{file}, diags)
}

// CheckFiles merges top-level declarations and split impl blocks across all files in a package,
// validates package consistency, bitstructs, views, interfaces, generics, and switches,
// monomorphizes reachable instantiations, and returns a typed HIR Program.
func CheckFiles(files []*ast.File, diags *span.DiagBag) *Program {
	if diags == nil {
		diags = &span.DiagBag{}
	}
	pkg := ""
	first := true
	for _, f := range files {
		if f == nil {
			continue
		}
		if first {
			pkg = f.Package
			first = false
		} else if f.Package != pkg {
			diags.Errorf("E0201", f.PackageSpan,
				fmt.Sprintf("package name mismatch: expected `%s`, got `%s`", pkg, f.Package))
		}
	}

	c := &checker{
		prog:                 newProgram(pkg),
		funcDeclByMangled:    make(map[string]*ast.FnDecl),
		diags:                diags,
		genericStructs:       make(map[string]*ast.StructDecl),
		structInstMeta:       make(map[string]*structInstInfo),
		genericStructMethods: make(map[string]map[string]*funcTemplate),
		genericFuncs:         make(map[string]*funcTemplate),
		genericMethods:       make(map[string]map[string]*funcTemplate),
		monoCache:            make(map[string]*FuncDef),
		importedPkgs:         make(map[string]string),
		astConstMap:          make(map[string]*ast.ConstDecl),
	}
	for _, f := range files {
		if f == nil {
			continue
		}
		for _, imp := range f.Imports {
			path := strings.Join(imp.Path, ".")
			if alias, prefix, src, ok := stdlib.Lookup(path); ok {
				if _, loaded := c.importedPkgs[alias]; !loaded {
					c.importedPkgs[alias] = prefix
					if path == "std.gpu" {
						c.prog.UsesGpu = true
					}
					if path == "std.thread" {
						c.prog.UsesThreads = true
					}
					stdAST := parser.ParseInternal(span.FileID(0), src, diags)
					c.collectDecls(stdAST)
				}
			}
		}
	}
	for _, f := range files {
		if f != nil {
			c.collectDecls(f)
		}
	}

	c.resolveStructs()
	c.resolveEnums()
	c.resolveBitStructs()
	c.checkGpuLayoutStructs()
	c.resolveViews()
	c.resolveInterfaces()
	c.resolveExterns()
	c.registerFuncsAndImpls()
	c.checkStateDecls()
	c.checkFieldMethodCollisions()
	c.resolveConsts()
	c.checkAllBodies()
	c.checkMessageTypes()

	return c.prog
}

func (c *checker) errorf(code string, sp span.Span, msg string) {
	c.diags.Errorf(code, sp, msg)
}

func convertParamMode(m ast.ParamMode) ParamMode {
	switch m {
	case ast.ModeRead:
		return ModeRead
	case ast.ModeMut:
		return ModeMut
	case ast.ModeMove:
		return ModeMove
	default:
		return ModeRead
	}
}

func convertAssignOp(op ast.AssignOp) AssignOp {
	switch op {
	case ast.AssignEq:
		return AssignEq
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
	case ast.AssignShlEq:
		return AssignShlEq
	case ast.AssignShrEq:
		return AssignShrEq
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
	case ast.BinAdd:
		return BinAdd
	case ast.BinSub:
		return BinSub
	case ast.BinShl:
		return BinShl
	case ast.BinShr:
		return BinShr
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

func parseCC(attrs []Attr) string {
	if hasAttr(attrs, "interp") {
		return "interp"
	}
	if v, ok := attrArg(attrs, "cc"); ok {
		return strings.ToLower(v)
	}
	return "c"
}

func parseInlineMode(attrs []Attr) string {
	for _, a := range attrs {
		if a.Name != "inline" {
			continue
		}
		if len(a.Args) == 0 {
			return "always"
		}
		switch strings.ToLower(a.Args[0]) {
		case "always":
			return "always"
		case "never":
			return "never"
		}
	}
	return ""
}

func (c *checker) validateAttrs(attrs []Attr, kind string) {
	for _, a := range attrs {
		switch kind {
		case "struct":
			switch a.Name {
			case "repr", "state", "noncopy", "linear", "gpu_layout", "gpu_pod", "drop", "unsafe_send", "nonsend":
			default:
				c.errorf("E0201", a.Span, fmt.Sprintf("unknown or unsupported attribute `@%s` on struct", a.Name))
			}
		case "fn":
			switch a.Name {
			case "interp", "cc", "export":
			case "inline":
				if len(a.Args) > 1 {
					c.errorf("E0201", a.Span, "`@inline` takes at most 1 argument (`always` or `never`)")
				} else if len(a.Args) == 1 {
					switch strings.ToLower(a.Args[0]) {
					case "always", "never":
					default:
						c.errorf("E0201", a.Span, fmt.Sprintf("invalid `@inline(%s)` argument (expected `always` or `never`)", a.Args[0]))
					}
				}
			default:
				c.errorf("E0201", a.Span, fmt.Sprintf("unknown or unsupported attribute `@%s` on function", a.Name))
			}
		case "enum":
			switch a.Name {
			case "repr", "state", "noncopy":
			default:
				c.errorf("E0201", a.Span, fmt.Sprintf("unknown or unsupported attribute `@%s` on enum", a.Name))
			}
		case "bitstruct":
			switch a.Name {
			case "state":
			default:
				c.errorf("E0201", a.Span, fmt.Sprintf("unknown or unsupported attribute `@%s` on bitstruct", a.Name))
			}
		default:
			c.errorf("E0201", a.Span, fmt.Sprintf("unknown or unsupported attribute `@%s` on %s", a.Name, kind))
		}
	}
}

func hasExport(attrs []Attr, target string) bool {
	want := strings.ToLower(target)
	for _, a := range attrs {
		if a.Name == "export" && len(a.Args) > 0 && strings.ToLower(a.Args[0]) == want {
			return true
		}
	}
	return false
}

func convertTypeParamNames(names []string, sp span.Span) []TypeParamDef {
	if len(names) == 0 {
		return nil
	}
	out := make([]TypeParamDef, len(names))
	for i, n := range names {
		out[i] = TypeParamDef{Name: n, Span: sp}
	}
	return out
}

// --- Pass 1: Collect Declarations ---

func (c *checker) collectDecls(file *ast.File) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.ConstDecl:
			c.astConsts = append(c.astConsts, d)
			if _, dup := c.astConstMap[d.Name]; !dup {
				c.astConstMap[d.Name] = d
			}

		case *ast.StructDecl:
			if len(d.TypeParams) > 0 {
				c.validateAttrs(convertAttrs(d.Attrs), "struct")
				if _, exists := c.genericStructs[d.Name]; exists || c.prog.Structs[d.Name] != nil {
					c.errorf("E0201", d.Span, fmt.Sprintf("duplicate struct declaration `%s`", d.Name))
					continue
				}
				c.genericStructs[d.Name] = d
				continue
			}
			c.astStructs = append(c.astStructs, d)
			if _, exists := c.prog.Structs[d.Name]; exists || c.genericStructs[d.Name] != nil {
				c.errorf("E0201", d.Span, fmt.Sprintf("duplicate struct declaration `%s`", d.Name))
				continue
			}
			attrs := convertAttrs(d.Attrs)
			c.validateAttrs(attrs, "struct")
			gpuLayout, _ := attrArg(attrs, "gpu_layout")
			gpuPodMode := ""
			if hasAttr(attrs, "gpu_pod") {
				gpuPodMode = "storage"
				if v, ok := attrArg(attrs, "gpu_pod"); ok && v != "" {
					gpuPodMode = strings.ToLower(v)
				}
			}
			dropFunc, _ := attrArg(attrs, "drop")
			c.prog.Structs[d.Name] = &StructDef{
				Name:        d.Name,
				Fields:      make(map[string]*FieldDef),
				Attrs:       attrs,
				IsReprC:     hasAttr(attrs, "repr"),
				IsState:     hasAttr(attrs, "state"),
				IsNonCopy:   hasAttr(attrs, "noncopy") || hasAttr(attrs, "linear"),
				IsLinear:    hasAttr(attrs, "linear"),
				GpuLayout:   strings.ToLower(gpuLayout),
				GpuPodMode:  gpuPodMode,
				DropFunc:    dropFunc,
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
			eAttrs := convertAttrs(d.Attrs)
			c.validateAttrs(eAttrs, "enum")
			c.prog.Enums[d.Name] = &EnumDef{
				Name:       d.Name,
				IsError:    d.IsError,
				IsState:    hasAttr(eAttrs, "state"),
				VariantMap: make(map[string]*EnumVariantDef),
				Attrs:      eAttrs,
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
			bsAttrs := convertAttrs(d.Attrs)
			c.validateAttrs(bsAttrs, "bitstruct")
			c.prog.BitStructs[d.Name] = &BitStructDef{
				Name:    d.Name,
				IsState: hasAttr(bsAttrs, "state"),
				Fields:  make(map[string]*BitFieldDef),
				Attrs:  bsAttrs,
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
			vAttrs := convertAttrs(d.Attrs)
			c.validateAttrs(vAttrs, "view")
			c.prog.Views[d.Name] = &ViewDef{
				Name:   d.Name,
				Target: d.Target,
				Fields: make(map[string]*ViewFieldDef),
				Attrs:  vAttrs,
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
			iAttrs := convertAttrs(d.Attrs)
			c.validateAttrs(iAttrs, "interface")
			c.prog.Interfaces[d.Name] = &InterfaceDef{
				Name:    d.Name,
				Methods: make(map[string]*FuncSig),
				Attrs:   iAttrs,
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

func (c *checker) resolvePkgSymbol(name string) string {
	dot := strings.IndexByte(name, '.')
	if dot <= 0 || dot >= len(name)-1 {
		return name
	}
	pkg := name[:dot]
	if prefix, ok := c.importedPkgs[pkg]; ok {
		return prefix + name[dot+1:]
	}
	return name
}

func (c *checker) resolveNominalType(name string, sp span.Span) *Type {
	name = c.resolvePkgSymbol(name)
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
			if len(t.TypeArgs) != 1 {
				c.errorf("E0201", t.Span, "`Own[T]` expects exactly one type argument")
				return ErrorType()
			}
			return OwnType(c.resolveType(t.TypeArgs[0].Type))

		case "List":
			if len(t.TypeArgs) != 1 {
				c.errorf("E0201", t.Span, "`List[T]` expects exactly one type argument")
				return ErrorType()
			}
			return ListType(c.resolveType(t.TypeArgs[0].Type))

		case "Map":
			if len(t.TypeArgs) != 2 {
				c.errorf("E0201", t.Span, "`Map[K, V]` expects exactly two type arguments")
				return ErrorType()
			}
			kt := c.resolveType(t.TypeArgs[0].Type)
			vt := c.resolveType(t.TypeArgs[1].Type)
			if kt.Kind != TypeError && kt.Kind != TypeTypeParam {
				if !isValidMapKey(kt) {
					c.errorf("E0201", t.TypeArgs[0].Span, fmt.Sprintf("invalid `Map` key type `%s`; expected integer (`u8`..`u64`/`i8`..`i64`/`usize`), `String`, or `Str`", kt.String()))
					return ErrorType()
				}
				if kt.Kind == TypeStr {
					kt = StringType()
				}
			}
			return MapType(kt, vt)

		default:
			if len(t.TypeArgs) > 0 {
				tname := c.resolvePkgSymbol(t.Name)
				if c.genericStructs[tname] != nil {
					decl := c.genericStructs[tname]
					args := c.resolveTypeArgs(t.TypeArgs, decl.TypeParams, decl.TypeParamTypes)
					if args == nil {
						return ErrorType()
					}
					return c.instantiateStruct(tname, args, t.Span)
				}
				c.errorf("E0201", t.Span, fmt.Sprintf("type `%s` does not take type arguments", t.Name))
				return ErrorType()
			}
			nt := c.resolveNominalType(t.Name, t.Span)
			if nt.Kind == TypeConst {
				c.errorf("E0201", t.Span, fmt.Sprintf("`%s` is a constant parameter, not a type", t.Name))
				return ErrorType()
			}
			return nt
		}

	case *ast.ArrayType:
		if t.InferredLen {
			c.errorf("E0201", t.Span, "inferred array length `[_]T` is only allowed in `const`, `let`, and `var` with an initializer")
			return ErrorType()
		}
		elem := c.resolveType(t.Elem)
		if t.LenExpr != nil {
			n, ok := c.evalConstInt(t.LenExpr)
			if !ok {
				if p := c.pendingConstParam(t.LenExpr); p != nil {
					return &Type{Kind: TypeArray, Elem: elem, LenParam: p}
				}
				c.errorf("E0201", t.Span, "array length must be a compile-time constant integer expression")
				return ErrorType()
			}
			if n < 0 {
				c.errorf("E0201", t.Span, fmt.Sprintf("array length cannot be negative (%d)", n))
				return ErrorType()
			}
			return ArrayType(elem, uint64(n))
		}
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

	case *ast.FnType:
		params := make([]*Type, len(t.Params))
		modes := make([]ParamMode, len(t.Params))
		for i, pt := range t.Params {
			params[i] = c.resolveType(pt)
			modes[i] = convertParamMode(t.Modes[i])
			if params[i].Kind == TypeError {
				return ErrorType()
			}
		}
		ret := c.resolveType(t.Return)
		if ret.Kind == TypeError {
			return ErrorType()
		}
		return FnType(params, modes, ret)

	case *ast.UnionType:
		var resolved []*Type
		for _, mt := range t.Members {
			rm := c.resolveType(mt)
			if rm.Kind == TypeError {
				return ErrorType()
			}
			if rm.Kind == TypeVoid {
				c.errorf("E0201", mt.NodeSpan(), "cannot use `void` in union type; use `None` instead")
				return ErrorType()
			}
			if rm.Kind == TypeUnion {
				for _, sub := range rm.Members {
					dup := false
					for _, prev := range resolved {
						if prev.Equal(sub) {
							dup = true
							break
						}
					}
					if dup {
						c.errorf("E0201", mt.NodeSpan(), fmt.Sprintf("duplicate type `%s` in union", sub.String()))
					} else {
						resolved = append(resolved, sub)
					}
				}
				continue
			}
			dup := false
			for _, prev := range resolved {
				if prev.Equal(rm) {
					dup = true
					break
				}
			}
			if dup {
				c.errorf("E0201", mt.NodeSpan(), fmt.Sprintf("duplicate type `%s` in union", rm.String()))
			} else {
				resolved = append(resolved, rm)
			}
		}
		return UnionType(resolved...)

	case *ast.TupleType:
		elems := make([]*Type, len(t.Elems))
		for i, el := range t.Elems {
			elems[i] = c.resolveType(el)
		}
		return TupleType(elems)

	case *ast.ConstArgType:
		c.errorf("E0201", t.Span, "expected a type, found a constant expression")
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
			// NOTE: Do NOT reject second-class types here; internal/borrowck enforces E0301.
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
		for i, v := range d.Variants {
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
			var payloads []*Type
			if len(v.Payloads) > 0 {
				ed.HasPayloads = true
				payloads = make([]*Type, len(v.Payloads))
				for pi, pt := range v.Payloads {
					payloads[pi] = c.resolveType(pt)
				}
			}
			nextVal = val + 1
			vd := &EnumVariantDef{
				Name:     v.Name,
				Tag:      i,
				Payloads: payloads,
				Value:    val,
				HasValue: v.HasValue,
				Span:     v.Span,
			}
			ed.Variants = append(ed.Variants, vd)
			ed.VariantMap[v.Name] = vd
		}
	}
}

func (c *checker) evalConstInt(e ast.Expr) (int64, bool) {
	return c.evalConstIntRec(e, map[string]bool{})
}

func (c *checker) evalConstIntRec(e ast.Expr, visiting map[string]bool) (int64, bool) {
	if e == nil {
		return 0, false
	}
	switch x := e.(type) {
	case *ast.IntLitExpr:
		mag, err := parseUintLit(x.Raw)
		if err != nil {
			return 0, false
		}
		return int64(mag), true
	case *ast.CharLitExpr:
		return int64(x.Value), true
	case *ast.IdentExpr:
		if c.scope != nil && c.scope.lookup(x.Name) != nil {
			return 0, false
		}
		if t := c.typeSubst[x.Name]; t != nil && t.Kind == TypeConst {
			return int64(t.Len), true
		}
		cd := c.astConstMap[x.Name]
		if cd == nil || visiting[x.Name] {
			return 0, false
		}
		visiting[x.Name] = true
		defer delete(visiting, x.Name)
		return c.evalConstIntRec(cd.Value, visiting)
	case *ast.UnaryExpr:
		v, ok := c.evalConstIntRec(x.Operand, visiting)
		if !ok {
			return 0, false
		}
		switch x.Op {
		case ast.UnaryNeg:
			return -v, true
		case ast.UnaryBitNot:
			return ^v, true
		}
	case *ast.BinaryExpr:
		lv, lok := c.evalConstIntRec(x.Left, visiting)
		rv, rok := c.evalConstIntRec(x.Right, visiting)
		if !lok || !rok {
			return 0, false
		}
		switch x.Op {
		case ast.BinAdd:
			return lv + rv, true
		case ast.BinSub:
			return lv - rv, true
		case ast.BinMul:
			return lv * rv, true
		case ast.BinDiv:
			if rv == 0 {
				return 0, false
			}
			return lv / rv, true
		case ast.BinMod:
			if rv == 0 {
				return 0, false
			}
			return lv % rv, true
		case ast.BinShl:
			if rv < 0 {
				return 0, false
			}
			return lv << uint(rv), true
		case ast.BinShr:
			if rv < 0 {
				return 0, false
			}
			return lv >> uint(rv), true
		case ast.BinBitAnd:
			return lv & rv, true
		case ast.BinBitOr:
			return lv | rv, true
		case ast.BinBitXor:
			return lv ^ rv, true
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
		cursor := int(w) - 1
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

			var msb, lsb uint64
			if f.MSB == "" {
				// Auto-pack MSB -> LSB.
				if cursor-int(fw)+1 < 0 {
					c.errorf("E0205", f.Span,
						fmt.Sprintf("bitstruct field `%s` (%d bits) overflows %d-bit `%s`", f.Name, fw, w, d.Name))
					continue
				}
				msb = uint64(cursor)
				lsb = uint64(cursor - int(fw) + 1)
				cursor -= int(fw)
			} else {
				var err error
				msb, err = parseUintLit(f.MSB)
				if err != nil {
					c.errorf("E0205", f.Span, fmt.Sprintf("invalid bit index `%s` in bitstruct `%s`", f.MSB, d.Name))
					continue
				}
				lsb = msb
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
				cursor = int(lsb) - 1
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
			if mode == ModeMove {
				mode = ModeRead
			}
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
				if mode == ModeRead {
					for _, sfName := range sub.Order {
						sf := sub.Fields[sfName]
						if sf.Mode == ModeMut {
							c.errorf("E0206", vf.Span,
								fmt.Sprintf("read-only view field `%s` in `%s` cannot expose sub-view `%s` with `mut` field `%s`",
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
			sig := c.resolveFuncSig(s, d.ABI)
			if prev, dup := c.prog.ExternFuncs[s.Name]; dup {
				// packages may declare the same C function
				if !fnRefType(prev.Params, prev.ReturnType, "extern").Equal(fnRefType(sig.Params, sig.ReturnType, "extern")) {
					c.errorf("E0201", s.Span, fmt.Sprintf("extern function `%s` is declared with another type before", s.Name))
				}
				continue
			}
			c.prog.ExternFuncs[s.Name] = sig
			c.prog.ExternOrder = append(c.prog.ExternOrder, s.Name)
		}
	}
}

func (c *checker) resolveFuncSig(s ast.FnSig, abi string) *FuncSig {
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
	return &FuncSig{
		Name:       s.Name,
		ABI:        abi,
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
	if name == "String" {
		return StringType()
	}
	if name == "Str" {
		return StrType()
	}
	if pt, ok := parsePrimitiveType(name); ok && pt.Kind != TypeVoid && pt.Kind != TypeNone {
		return pt
	}
	c.errorf("E0201", sp, fmt.Sprintf("unknown impl target type `%s`", name))
	return ErrorType()
}

func methodOwnerName(rt *Type) string {
	if rt == nil {
		return ""
	}
	switch rt.Kind {
	case TypeStruct, TypeEnum, TypeBitStruct, TypeView:
		return rt.Name
	case TypeBool, TypeInt, TypeFloat, TypeEndian, TypeStr, TypeString:
		return rt.String()
	default:
		return ""
	}
}

// synthesizeTemplate builds a funcTemplate if d has explicit TypeParams OR any
// non-self parameter whose declared type is an Interface (e.g. `bus Bus`, `mut bus Bus`).
func (c *checker) synthesizeTemplate(d *ast.FnDecl, owner, ownerTpl, iface string, isMethod bool, extraTPs []TypeParamDef, attrs []Attr) *funcTemplate {
	var tps []TypeParamDef
	tps = append(tps, extraTPs...)
	tps = append(tps, c.convertTypeParams(d.TypeParams, d.TypeParamTypes, d.Span)...)

	var paramTPs map[int]string
	synthIdx := 0
	for i, rp := range d.Params {
		if rp.IsSelf {
			continue
		}
		nt, ok := rp.Type.(*ast.NamedType)
		if !ok || len(nt.TypeArgs) != 0 {
			continue
		}
		if c.prog.Interfaces[nt.Name] != nil {
			tpName := fmt.Sprintf("__T%d", synthIdx)
			synthIdx++
			tps = append(tps, TypeParamDef{Name: tpName, Bound: nt.Name, Span: rp.Span})
			if paramTPs == nil {
				paramTPs = make(map[int]string)
			}
			paramTPs[i] = tpName
		}
	}
	if len(tps) == 0 {
		return nil
	}
	return &funcTemplate{
		ownerType:       owner,
		ownerTemplate:   ownerTpl,
		interfaceName:   iface,
		isMethod:        isMethod,
		decl:            d,
		typeParams:      tps,
		rawParams:       d.Params,
		rawRet:          d.ReturnType,
		attrs:           attrs,
		cc:              parseCC(attrs),
		paramTypeParams: paramTPs,
	}
}

func (c *checker) registerFuncsAndImpls() {
	// Free functions.
	for _, d := range c.astFuncs {
		attrs := convertAttrs(d.Attrs)
		c.validateAttrs(attrs, "fn")
		if tpl := c.synthesizeTemplate(d, "", "", "", false, nil, attrs); tpl != nil {
			if _, dup := c.genericFuncs[d.Name]; dup {
				c.errorf("E0201", d.Span, fmt.Sprintf("duplicate function `%s`", d.Name))
				continue
			}
			c.genericFuncs[d.Name] = tpl
			continue
		}
		fn := c.buildConcreteFunc(d, "", "", false, attrs)
		if _, dup := c.prog.FuncByMangled[fn.MangledName]; dup {
			c.errorf("E0201", d.Span, fmt.Sprintf("duplicate function `%s`", d.Name))
			continue
		}
		c.prog.FuncByMangled[fn.MangledName] = fn
		c.prog.Funcs = append(c.prog.Funcs, fn)
		c.funcDeclByMangled[fn.MangledName] = d
		c.concreteFuncDecls = append(c.concreteFuncDecls, pendingFunc{fn: fn, decl: d})
	}

	// Impl blocks (supports split impl blocks for the same target across multiple files).
	for _, imp := range c.astImpls {
		// Generic struct impl: `impl Arena[T]` or `impl[T] Arena[T]`.
		if gs := c.genericStructs[imp.TargetName]; gs != nil {
			tps := c.convertTypeParams(imp.TypeParams, imp.TypeParamTypes, imp.Span)
			if len(tps) == 0 && len(imp.TargetTypeArgs) > 0 {
				for _, ta := range imp.TargetTypeArgs {
					if nt, ok := ta.Type.(*ast.NamedType); ok && len(nt.TypeArgs) == 0 {
						tps = append(tps, TypeParamDef{Name: nt.Name, Span: ta.Span})
					} else {
						c.errorf("E0201", ta.Span, "expected type parameter name in generic impl header")
					}
				}
			}
			for i := range tps {
				if tps[i].ConstType == nil && i < len(gs.TypeParamTypes) && gs.TypeParamTypes[i] != nil {
					tps[i].ConstType = c.resolveConstParamType(gs.TypeParamTypes[i])
				}
			}
			if c.genericStructMethods[imp.TargetName] == nil {
				c.genericStructMethods[imp.TargetName] = make(map[string]*funcTemplate)
			}
			for _, md := range imp.Methods {
				attrs := convertAttrs(md.Attrs)
				c.validateAttrs(attrs, "fn")
				tpl := c.synthesizeTemplate(md, "", imp.TargetName, imp.InterfaceName, true, tps, attrs)
				if _, dup := c.genericStructMethods[imp.TargetName][md.Name]; dup {
					c.errorf("E0201", md.Span, fmt.Sprintf("duplicate method `%s` on `%s`", md.Name, imp.TargetName))
					continue
				}
				c.genericStructMethods[imp.TargetName][md.Name] = tpl
			}
			continue
		}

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
			c.validateAttrs(attrs, "fn")
			if tpl := c.synthesizeTemplate(md, imp.TargetName, "", imp.InterfaceName, true, nil, attrs); tpl != nil {
				if c.genericMethods[imp.TargetName] == nil {
					c.genericMethods[imp.TargetName] = make(map[string]*funcTemplate)
				}
				if _, dup := c.genericMethods[imp.TargetName][md.Name]; dup {
					c.errorf("E0201", md.Span, fmt.Sprintf("duplicate method `%s` on `%s`", md.Name, imp.TargetName))
					continue
				}
				c.genericMethods[imp.TargetName][md.Name] = tpl
				continue
			}

			fn := c.buildConcreteFunc(md, imp.TargetName, imp.InterfaceName, true, attrs)
			if _, dup := c.prog.FuncByMangled[fn.MangledName]; dup {
				c.errorf("E0201", md.Span, fmt.Sprintf("duplicate method `%s` on `%s`", md.Name, imp.TargetName))
				continue
			}
			c.prog.FuncByMangled[fn.MangledName] = fn
			c.prog.Funcs = append(c.prog.Funcs, fn)
			c.funcDeclByMangled[fn.MangledName] = md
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

func (c *checker) checkFieldMethodCollisions() {
	isZeroArgParams := func(params []*ParamDef) bool {
		return len(params) == 0 || (len(params) == 1 && params[0].IsSelf)
	}
	isZeroArgRaw := func(params []ast.Param) bool {
		return len(params) == 0 || (len(params) == 1 && params[0].IsSelf)
	}
	checkOwnerField := func(owner, mname string, sp span.Span) {
		if sd := c.prog.Structs[owner]; sd != nil && sd.Fields[mname] != nil {
			c.errorf("E0201", sp, fmt.Sprintf("type `%s` declares both field `%s` and 0-arg method `%s`", owner, mname, mname))
		}
		if bs := c.prog.BitStructs[owner]; bs != nil && (mname == "raw" || bs.Fields[mname] != nil) {
			c.errorf("E0201", sp, fmt.Sprintf("bitstruct `%s` declares both field `%s` and 0-arg method `%s`", owner, mname, mname))
		}
		if vd := c.prog.Views[owner]; vd != nil && vd.Fields[mname] != nil {
			c.errorf("E0201", sp, fmt.Sprintf("view `%s` declares both field `%s` and 0-arg method `%s`", owner, mname, mname))
		}
	}

	for owner, methods := range c.prog.Methods {
		for mname, fn := range methods {
			if isZeroArgParams(fn.Params) {
				checkOwnerField(owner, mname, fn.Span)
			}
		}
	}
	for owner, methods := range c.genericMethods {
		for mname, tpl := range methods {
			if isZeroArgRaw(tpl.rawParams) {
				checkOwnerField(owner, mname, tpl.decl.Span)
			}
		}
	}
	for tplName, methods := range c.genericStructMethods {
		sd := c.genericStructs[tplName]
		if sd == nil {
			continue
		}
		fields := make(map[string]bool, len(sd.Fields))
		for _, f := range sd.Fields {
			fields[f.Name] = true
		}
		for mname, tpl := range methods {
			if isZeroArgRaw(tpl.rawParams) && fields[mname] {
				c.errorf("E0201", tpl.decl.Span, fmt.Sprintf("struct `%s` declares both field `%s` and 0-arg method `%s`", tplName, mname, mname))
			}
		}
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
		rt := c.substType(rp.Type, subst)
		if !rt.Equal(gp.Type) && rt.Kind != TypeError && gp.Type.Kind != TypeError {
			c.errorf("E0201", gp.Span, fmt.Sprintf("method `%s.%s` param %d type `%s` does not match interface `%s` type `%s`",
				targetType.Name, got.Name, i+1, gp.Type.String(), ifaceName, rt.String()))
		}
	}
	reqRet := c.substType(req.ReturnType, subst)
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
	if !isMethod && d.Name == "main" {
		okRet := ret.Kind == TypeVoid || ret.Kind == TypeError || ret.Equal(IntType(32, true))
		if len(params) != 0 || !okRet {
			c.errorf("E0201", d.Span, "`main` takes no parameters and returns nothing or `i32`, the exit code")
		}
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
		IsExportWasm:    hasExport(attrs, "wasm"),
		CC:              parseCC(attrs),
		InlineMode:      parseInlineMode(attrs),
		Pub:             d.Pub,
		Attrs:           attrs,
		Params:          params,
		ReturnType:      ret,
		Span:            d.Span,
	}
}

func (c *checker) resolveConsts() {
	// Pass A: declare constant names and resolved types.
	var pending []*ast.ConstDecl
	for _, d := range c.astConsts {
		if _, dup := c.prog.Consts[d.Name]; dup {
			c.errorf("E0201", d.Span, fmt.Sprintf("duplicate const declaration `%s`", d.Name))
			continue
		}
		var ct *Type
		if hasInferredArrayLen(d.Type) {
			ct = c.resolveTypeWithInit(d.Type, d.Value)
		} else {
			ct = c.resolveType(d.Type)
		}
		c.prog.Consts[d.Name] = &ConstDef{
			Name: d.Name,
			Pub:  d.Pub,
			Type: ct,
			Span: d.Span,
		}
		c.prog.ConstOrder = append(c.prog.ConstOrder, d.Name)
		pending = append(pending, d)
	}
	// Pass B: type-check constant initializers.
	c.scope = newScope(nil)
	for _, d := range pending {
		cd := c.prog.Consts[d.Name]
		val := c.checkExprVal(d.Value, cd.Type, true)
		val = c.unifyAssign(cd.Type, val, d.Value.NodeSpan())
		cd.Value = val
	}
	c.scope = nil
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
	c.inDefer = false
	c.inUnsafe = fn.IsUnsafe
	c.valuePos = false
	for _, p := range fn.Params {
		c.scope.define(p.Name, p.Type, p.Mode == ModeMut, p.IsSelf)
	}
	for _, p := range fn.Params {
		if !p.IsSelf {
			c.warnSelfShadow(p.Name, "parameter", p.Span)
		}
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
	vp := false
	if retType != nil && retType.Kind != TypeVoid {
		exp = retType
		vp = true
	}
	blk := c.checkBlock(body, exp, vp)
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

func (c *checker) checkBlock(b *ast.BlockExpr, expected *Type, tailInValuePos bool) *Block {
	if b == nil {
		return &Block{Type: VoidType()}
	}
	saved := c.scope
	localScope := newScope(saved)
	c.scope = localScope
	defer func() {
		for _, ve := range localScope.vars {
			delete(c.narrow, ve)
		}
		c.scope = saved
	}()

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
		if tailInValuePos {
			tail = c.checkExprVal(b.TailExpr, expected, true)
		} else {
			tail = c.checkStmtExpr(b.TailExpr)
		}
		resType = tail.ExprType()
		if exprDiverges(tail) {
			diverges = true
		}
		if op, ok := tail.(*OsOpExpr); ok && op.Diverges {
			// `os.exit(code)` has no value: run it as the last statement.
			stmts = append(stmts, &ExprStmt{Expr: op, Span: op.Span})
			tail, resType = nil, VoidType()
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
	case *SwitchExpr:
		return x.Diverges
	case *BlockExpr:
		return x.Block != nil && x.Block.Diverges
	case *UnsafeExpr:
		return x.Diverges
	case *OsOpExpr:
		return x.Diverges
	case *DivergeExpr:
		return true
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

	case *ast.LetTupleStmt:
		init := c.checkExprVal(s.Init, nil, true)
		it := init.ExprType()
		var types []*Type
		if it.Kind == TypeTuple {
			if len(s.Names) != len(it.Elems) {
				c.errorf("E0201", s.Span, fmt.Sprintf("tuple destructuring binds %d variable(s), but expression has %d element(s)",
					len(s.Names), len(it.Elems)))
			}
			types = make([]*Type, len(s.Names))
			for i, name := range s.Names {
				et := ErrorType()
				if i < len(it.Elems) {
					et = materializeUntyped(it.Elems[i])
				}
				types[i] = et
				if name != "_" {
					c.scope.define(name, et, s.Mutable, false)
				}
			}
		} else {
			if it.Kind != TypeError {
				c.errorf("E0201", s.Init.NodeSpan(), fmt.Sprintf("cannot destructure non-tuple type `%s`", it.String()))
			}
			types = make([]*Type, len(s.Names))
			for i, name := range s.Names {
				types[i] = ErrorType()
				if name != "_" {
					c.scope.define(name, ErrorType(), s.Mutable, false)
				}
			}
		}
		return &LetTupleStmt{
			Names:   s.Names,
			Types:   types,
			Mutable: s.Mutable,
			Init:    init,
			Span:    s.Span,
		}, false

	case *ast.ReturnStmt:
		if c.inDefer {
			c.errorf("E0201", s.Span, "`return` is not allowed inside `defer`")
		}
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
		val := c.checkExprVal(s.Value, retType, retType.Kind != TypeVoid)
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
		calleeExpr := c.checkExprVal(s.Call, nil, true)
		call, ok := calleeExpr.(*CallExpr)
		if !ok || call.Callee != nil {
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
		if c.inDefer {
			c.errorf("E0201", s.Span, "`continue` is not allowed inside `defer`")
		} else if c.loopDepth == 0 {
			c.errorf("E0201", s.Span, "`continue` outside of loop")
		}
		return &ContinueStmt{Span: s.Span}, true

	case *ast.DeferStmt:
		prevDefer := c.inDefer
		prevLoop := c.loopDepth
		c.inDefer = true
		c.loopDepth = 0
		body := c.checkBlock(s.Body, nil, false)
		c.inDefer = prevDefer
		c.loopDepth = prevLoop
		return &DeferStmt{Body: body, Span: s.Span}, false

	case *ast.WhileStmt:
		mutated := make(map[string]bool)
		collectMutatedVarsAST(s.Body, mutated)
		invalidateNarrowByNames(c.narrow, mutated)
		preLoop := cloneNarrow(c.narrow)
		cond := c.checkExprVal(s.Cond, BoolType(), true)
		if cond.ExprType().Kind != TypeBool && cond.ExprType().Kind != TypeError {
			c.errorf("E0201", s.Cond.NodeSpan(), fmt.Sprintf("`for` condition must be `bool`, got `%s`", cond.ExprType().String()))
		}
		facts := c.extractConditionFacts(cond)
		c.narrow = applyNarrowFacts(cloneNarrow(preLoop), facts, true)
		c.loopDepth++
		body := c.checkBlock(s.Body, nil, false)
		c.loopDepth--
		c.narrow = preLoop
		return &WhileStmt{Cond: cond, Body: body, Span: s.Span}, false

	case *ast.ForInStmt:
		return c.checkForIn(s), false

	case *ast.ForClauseStmt:
		mutated := make(map[string]bool)
		collectMutatedVarsAST(s.Post, mutated)
		collectMutatedVarsAST(s.Body, mutated)
		invalidateNarrowByNames(c.narrow, mutated)
		saved := c.scope
		c.scope = newScope(saved)
		var initS, postS Stmt
		if s.Init != nil {
			initS, _ = c.checkStmt(s.Init)
		}
		var cond Expr
		if s.Cond != nil {
			cond = c.checkExprVal(s.Cond, BoolType(), true)
			if cond.ExprType().Kind != TypeBool && cond.ExprType().Kind != TypeError {
				c.errorf("E0201", s.Cond.NodeSpan(), fmt.Sprintf("`for` condition must be `bool`, got `%s`", cond.ExprType().String()))
			}
		}
		if s.Post != nil {
			postS, _ = c.checkStmt(s.Post)
		}
		c.loopDepth++
		body := c.checkBlock(s.Body, nil, false)
		c.loopDepth--
		c.scope = saved
		return &ForClauseStmt{Init: initS, Cond: cond, Post: postS, Body: body, Span: s.Span}, false

	case *ast.AssignStmt:
		op := convertAssignOp(s.Op)
		if op == AssignEq {
			if id, ok := s.LHS.(*ast.IdentExpr); ok {
				if v := c.scope.lookup(id.Name); v != nil {
					if _, narrowed := c.narrow[v]; narrowed {
						rhs := c.checkExprVal(s.RHS, v.typ, true)
						delete(c.narrow, v)
						lhs := c.checkExprVal(s.LHS, nil, true)
						c.checkAssignTargetMutability(lhs, s.Span)
						rhs = c.unifyAssign(lhs.ExprType(), rhs, s.RHS.NodeSpan())
						return &AssignStmt{LHS: lhs, Op: op, RHS: rhs, Span: s.Span}, false
					}
				}
			}
		}
		lhs := c.checkExprVal(s.LHS, nil, true)
		lhsType := lhs.ExprType()
		c.checkAssignTargetMutability(lhs, s.Span)
		exp := lhsType
		if op == AssignShlEq || op == AssignShrEq {
			exp = nil
		}
		rhs := c.checkExprVal(s.RHS, exp, true)
		if op == AssignEq {
			rhs = c.unifyAssign(lhsType, rhs, s.RHS.NodeSpan())
		} else {
			rhs = c.checkCompoundAssign(op, lhsType, rhs, s.Span)
		}
		return &AssignStmt{LHS: lhs, Op: op, RHS: rhs, Span: s.Span}, false

	case *ast.ExprStmt:
		e := c.checkStmtExpr(s.Expr)
		return &ExprStmt{Expr: e, Span: s.Span}, exprDiverges(e)

	default:
		return nil, false
	}
}

func (c *checker) checkForIn(s *ast.ForInStmt) *ForInStmt {
	mutated := make(map[string]bool)
	collectMutatedVarsAST(s.Body, mutated)
	invalidateNarrowByNames(c.narrow, mutated)
	if re, ok := s.Iter.(*ast.RangeExpr); ok {
		if s.KeyVar != "" {
			c.errorf("E0201", s.Span, "range `for` loop takes a single loop variable")
		}
		lo := c.checkExprVal(re.Lo, nil, true)
		hi := c.checkExprVal(re.Hi, nil, true)
		lt, rt := lo.ExprType(), hi.ExprType()
		valType := UsizeType()
		if lt.Kind != TypeError && rt.Kind != TypeError {
			if !lt.IsInt() || !rt.IsInt() {
				c.errorf("E0201", re.Span, fmt.Sprintf("range bounds must be integers, got `%s` and `%s`", lt.String(), rt.String()))
			} else {
				ut, _, uok := c.unifyPair(lt, rt, lo, hi)
				if !uok {
					c.errorf("E0201", re.Span, fmt.Sprintf("range bound type mismatch: `%s` vs `%s`", lt.String(), rt.String()))
				} else if ut.Untyped {
					valType = UsizeType()
					coerceUntyped(lo, valType)
					coerceUntyped(hi, valType)
				} else {
					valType = ut
				}
			}
		}
		saved := c.scope
		c.scope = newScope(saved)
		c.scope.define(s.ValVar, valType, false, false)
		c.loopDepth++
		body := c.checkBlock(s.Body, nil, false)
		c.loopDepth--
		c.scope = saved
		return &ForInStmt{
			IterKind:  ForIterRange,
			ValVar:    s.ValVar,
			ValType:   valType,
			Lo:        lo,
			Hi:        hi,
			Inclusive: re.Inclusive,
			Body:      body,
			Span:      s.Span,
		}
	}

	coll := c.checkExprVal(s.Iter, nil, true)
	ct := coll.ExprType()
	kind := ForIterArray
	elemType := ErrorType()
	switch ct.Kind {
	case TypeArray:
		kind = ForIterArray
		elemType = ct.Elem
	case TypeSlice:
		kind = ForIterSlice
		elemType = ct.Elem
	case TypeList:
		kind = ForIterList
		elemType = ct.Elem
	case TypeString, TypeStr:
		kind = ForIterString
		elemType = IntType(8, false)
	case TypeError:
	default:
		c.errorf("E0201", s.Iter.NodeSpan(), fmt.Sprintf("cannot iterate over value of type `%s`", ct.String()))
	}

	saved := c.scope
	c.scope = newScope(saved)
	if s.KeyVar != "" {
		c.scope.define(s.KeyVar, UsizeType(), false, false)
	}
	c.scope.define(s.ValVar, elemType, false, false)
	c.loopDepth++
	body := c.checkBlock(s.Body, nil, false)
	c.loopDepth--
	c.scope = saved
	return &ForInStmt{
		IterKind: kind,
		KeyVar:   s.KeyVar,
		ValVar:   s.ValVar,
		ValType:  elemType,
		Coll:     coll,
		Body:     body,
		Span:     s.Span,
	}
}

func hasInferredArrayLen(te ast.TypeExpr) bool {
	if at, ok := te.(*ast.ArrayType); ok {
		return at.InferredLen || hasInferredArrayLen(at.Elem)
	}
	return false
}

func (c *checker) resolveTypeWithInit(te ast.TypeExpr, init ast.Expr) *Type {
	at, ok := te.(*ast.ArrayType)
	if !ok || !hasInferredArrayLen(te) {
		return c.resolveType(te)
	}
	if init == nil {
		c.errorf("E0201", at.Span, "inferred array length `[_]T` requires an initializer")
		return ErrorType()
	}
	if al, isLit := init.(*ast.ArrayLitExpr); isLit {
		var n uint64
		if at.InferredLen {
			if len(al.Elems) == 0 {
				c.errorf("E0201", at.Span, "cannot infer array length from empty array literal `[]`")
				return ErrorType()
			}
			n = uint64(len(al.Elems))
		} else {
			resolved := c.resolveType(&ast.ArrayType{Len: at.Len, LenExpr: at.LenExpr, Elem: &ast.NamedType{Name: "u8", Span: at.Span}, Span: at.Span})
			if resolved.Kind != TypeArray {
				return ErrorType()
			}
			n = resolved.Len
		}
		elem := c.resolveTypeWithInit(at.Elem, al.Elems[0])
		if elem.Kind == TypeError {
			return ErrorType()
		}
		if hasInferredArrayLen(at.Elem) && elem.Kind == TypeArray {
			for i := 1; i < len(al.Elems); i++ {
				if sub, ok := al.Elems[i].(*ast.ArrayLitExpr); ok && uint64(len(sub.Elems)) != elem.Len {
					c.errorf("E0201", sub.Span, fmt.Sprintf("inconsistent inner array length: expected %d, got %d", elem.Len, len(sub.Elems)))
				}
			}
		}
		return ArrayType(elem, n)
	}
	// Non-literal initializer (e.g., `let b [_]u8 = a.clone` or `let b [_]u8 = a`).
	if c.scope == nil {
		c.scope = newScope(nil)
		defer func() { c.scope = nil }()
	}
	probe := c.checkExprVal(init, nil, true)
	pt := probe.ExprType()
	if pt.Kind == TypeError {
		return ErrorType()
	}
	return c.resolveArrayTypeFromType(at, pt)
}

func (c *checker) resolveArrayTypeFromType(te ast.TypeExpr, initType *Type) *Type {
	at, ok := te.(*ast.ArrayType)
	if !ok || !hasInferredArrayLen(te) {
		return c.resolveType(te)
	}
	if initType == nil || initType.Kind != TypeArray {
		c.errorf("E0201", at.Span, fmt.Sprintf("cannot infer array length `[_]T` from non-array type `%s`", initType.String()))
		return ErrorType()
	}
	n := initType.Len
	if !at.InferredLen {
		resolved := c.resolveType(&ast.ArrayType{Len: at.Len, LenExpr: at.LenExpr, Elem: &ast.NamedType{Name: "u8", Span: at.Span}, Span: at.Span})
		if resolved.Kind != TypeArray {
			return ErrorType()
		}
		n = resolved.Len
	}
	elem := c.resolveArrayTypeFromType(at.Elem, initType.Elem)
	if elem.Kind == TypeError {
		return ErrorType()
	}
	return ArrayType(elem, n)
}

func (c *checker) checkLetVar(name string, typeAnn ast.TypeExpr, init ast.Expr, mutable bool, sp span.Span) *LetStmt {
	var annType *Type
	if typeAnn != nil {
		if init != nil && hasInferredArrayLen(typeAnn) {
			annType = c.resolveTypeWithInit(typeAnn, init)
		} else {
			annType = c.resolveType(typeAnn)
		}
	}
	if init == nil {
		varType := annType
		if varType == nil {
			c.errorf("E0201", sp, fmt.Sprintf("uninitialized `var %s` requires a type annotation", name))
			varType = ErrorType()
		}
		c.warnSelfShadow(name, "local variable", sp)
		c.scope.define(name, varType, mutable, false)
		return &LetStmt{
			Name:    name,
			Type:    varType,
			Init:    nil,
			Mutable: mutable,
			Span:    sp,
		}
	}
	initExpr := c.checkExprVal(init, annType, true)
	varType := initExpr.ExprType()
	if annType != nil {
		initExpr = c.unifyAssign(annType, initExpr, init.NodeSpan())
		varType = annType
	} else {
		varType = materializeUntypedExpr(initExpr)
	}
	c.warnSelfShadow(name, "local variable", sp)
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
		c.errorf("E0201", sp, fmt.Sprintf("direct arithmetic on endian type `%s` is forbidden; call `.native` first", lhsType.String()))
		return rhs
	}
	if lhsType.Kind == TypeVec {
		if !lhsType.Equal(rhsType) {
			c.errorf("E0201", sp, fmt.Sprintf("operator `%s` type mismatch: `%s` vs `%s`", op.String(), lhsType.String(), rhsType.String()))
		}
		return rhs
	}
	switch op {
	case AssignShlEq, AssignShrEq:
		if !lhsType.IsInt() {
			c.errorf("E0201", sp, fmt.Sprintf("operator `%s` requires an integer operand, got `%s`", op.String(), lhsType.String()))
			return rhs
		}
		if !rhsType.IsInt() {
			c.errorf("E0201", rhs.ExprSpan(), fmt.Sprintf("operator `%s` requires an integer shift count, got `%s`", op.String(), rhsType.String()))
		} else if rhsType.Untyped {
			coerceUntyped(rhs, lhsType)
		}
		return rhs
	case AssignPipeEq, AssignAmpEq, AssignCaretEq:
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

func (c *checker) checkAssignTargetMutability(lhs Expr, sp span.Span) {
	switch e := lhs.(type) {
	case *IdentExpr:
		if e.IsConst {
			c.errorf("E0201", sp, fmt.Sprintf("cannot assign to constant `%s`", e.Name))
		} else if v := c.scope.lookup(e.Name); v != nil {
			c.recordClosureCapture(e.Name, v, true, sp)
		}
	case *NarrowMemberExpr:
		c.checkAssignTargetMutability(e.Base, sp)
	case *FieldExpr:
		if e.IsViewField && e.ViewField != nil && e.ViewField.Mode != ModeMut {
			c.errorf("E0201", sp, fmt.Sprintf("cannot mutate read-only view field `%s`", e.Field))
			return
		}
		c.checkAssignTargetMutability(e.Target, sp)
	case *PtrFieldExpr:
		if pt := e.Ptr.ExprType(); pt.Kind == TypePtr && !pt.Mutable {
			c.errorf("E0201", sp, fmt.Sprintf("cannot mutate field `%s` through `*const` pointer", e.Field))
		}
	case *IndexExpr:
		tt := e.Target.ExprType()
		if tt.Kind == TypePtr && !tt.Mutable {
			c.errorf("E0201", sp, "cannot assign through `*const` pointer")
			return
		}
		if tt.Kind == TypeSlice && !tt.Mutable {
			c.errorf("E0201", sp, "cannot assign through immutable slice `[]T`")
			return
		}
		if tt.Kind == TypeArray || tt.Kind == TypeList || tt.Kind == TypeVec {
			c.checkAssignTargetMutability(e.Target, sp)
		}
	case *UnaryExpr:
		if e.Op == UnaryDeref {
			pt := e.Operand.ExprType()
			if pt.Kind == TypePtr && !pt.Mutable {
				c.errorf("E0201", sp, "cannot assign through `*const` pointer")
			} else if pt.Kind == TypeOwn {
				c.checkAssignTargetMutability(e.Operand, sp)
			}
		}
	}
}

func (c *checker) isLValue(expr Expr) bool {
	switch e := expr.(type) {
	case *IdentExpr:
		return !e.IsConst
	case *FieldExpr:
		return c.isLValue(e.Target)
	case *PtrFieldExpr:
		return true
	case *IndexExpr:
		tt := e.Target.ExprType()
		return c.isLValue(e.Target) || tt.Kind == TypePtr || tt.Kind == TypeSlice
	case *TupleIndexExpr:
		return c.isLValue(e.Target)
	case *UnaryExpr:
		return e.Op == UnaryDeref
	default:
		return false
	}
}

func (c *checker) isMutableLValue(expr Expr) bool {
	switch e := expr.(type) {
	case *IdentExpr:
		if e.IsConst {
			return false
		}
		v := c.scope.lookup(e.Name)
		return v != nil && v.mutable
	case *FieldExpr:
		if e.IsViewField && e.ViewField != nil {
			return e.ViewField.Mode == ModeMut
		}
		return c.isMutableLValue(e.Target)
	case *PtrFieldExpr:
		pt := e.Ptr.ExprType()
		return pt.Kind == TypePtr && pt.Mutable
	case *IndexExpr:
		tt := e.Target.ExprType()
		if tt.Kind == TypePtr || tt.Kind == TypeSlice {
			return tt.Mutable
		}
		return c.isMutableLValue(e.Target)
	case *TupleIndexExpr:
		return c.isMutableLValue(e.Target)
	case *UnaryExpr:
		if e.Op == UnaryDeref {
			pt := e.Operand.ExprType()
			if pt.Kind == TypeOwn {
				return c.isMutableLValue(e.Operand)
			}
			return pt.Kind == TypePtr && pt.Mutable
		}
		return false
	default:
		return false
	}
}

// --- Expressions ---

func (c *checker) checkExprVal(expr ast.Expr, expected *Type, valPos bool) Expr {
	saved := c.valuePos
	c.valuePos = valPos
	res := c.checkExpr(expr, expected)
	c.valuePos = saved
	return res
}

func (c *checker) checkExpr(expr ast.Expr, expected *Type) Expr {
	if expr == nil {
		return &ErrorExpr{Type: ErrorType()}
	}
	res := c.checkExprKind(expr, expected)
	c.rejectTemporaryRead(res)
	return res
}

// PlaceParent returns the value that ex reads a part of, or nil.
func PlaceParent(ex Expr) Expr {
	switch x := ex.(type) {
	case *FieldExpr:
		return x.Target
	case *TupleIndexExpr:
		return x.Target
	case *IndexExpr:
		return x.Target
	}
	return nil
}

// IsTemporary reports whether ex, or the value that it is a part of, has no variable.
func IsTemporary(ex Expr) bool {
	switch x := ex.(type) {
	case *IdentExpr, *PtrFieldExpr, *NarrowMemberExpr, *ErrorExpr:
		return false
	case *UnaryExpr:
		return x.Op != UnaryDeref
	}
	parent := PlaceParent(ex)
	if parent == nil {
		return true
	}
	switch parent.ExprType().Kind {
	case TypeSlice, TypePtr, TypeOwn, TypeView, TypeStr:
		return false
	}
	return IsTemporary(parent)
}

// rejectTemporaryRead reports a read that a temporary value does not outlive: a part of a
// temporary that owns memory, which nothing would drop, and a slice of a temporary.
func (c *checker) rejectTemporaryRead(ex Expr) {
	base, isSlice := PlaceParent(ex), false
	switch x := ex.(type) {
	case *SliceRangeExpr:
		base, isSlice = x.Target, true
	case *CollOpExpr:
		if x.Op == ListAsSlice {
			base, isSlice = x.Receiver, true
		}
	}
	if base == nil || base.ExprType() == nil || !IsTemporary(base) {
		return
	}
	t := base.ExprType()
	msg := ""
	if isSlice && (t.Kind == TypeArray || t.Kind == TypeList) {
		msg = "cannot take a slice of a temporary value"
	} else if PlaceParent(base) == nil && c.prog.NeedsDrop(t) {
		msg = fmt.Sprintf("cannot read a part of a temporary `%s`, which owns memory", t.String())
	} else {
		return
	}
	c.diags.Add(span.Diagnostic{
		Severity: span.SeverityError,
		Code:     "E0305",
		Message:  msg,
		Labels:   []span.Label{{Span: base.ExprSpan(), Message: "temporary value", Primary: true}},
		Help:     "give the value a name first, as in `let v = ...`",
	})
}

func (c *checker) checkExprKind(expr ast.Expr, expected *Type) Expr {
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
		return &StringLitExpr{Value: e.Value, Raw: e.Raw, Type: StrType(), Span: e.Span}

	case *ast.FStringExpr:
		return c.checkFString(e)

	case *ast.CharLitExpr:
		t := UntypedIntType(false)
		if expected != nil && expected.Kind == TypeInt && !expected.Untyped && fitsIntLiteral(uint64(e.Value), false, expected) {
			t = expected
		}
		return &CharLitExpr{Value: e.Value, Raw: e.Raw, Type: t, Span: e.Span}

	case *ast.BoolLitExpr:
		return &BoolLitExpr{Value: e.Value, Type: BoolType(), Span: e.Span}

	case *ast.NoneExpr:
		return &NoneExpr{Type: NoneType(), Span: e.Span}

	case *ast.IdentExpr:
		return c.checkIdent(e)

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

	case *ast.SpawnExpr:
		return c.checkSpawn(e)

	case *ast.ScopeExpr:
		return c.checkScope(e, expected)

	case *ast.ClosureExpr:
		return c.checkClosure(e, expected)

	case *ast.CoalesceExpr:
		return c.checkCoalesce(e, expected)

	case *ast.TypeTestExpr:
		return c.checkTypeTest(e)

	case *ast.TryExpr:
		return c.checkTry(e)

	case *ast.DivergeExpr:
		return c.checkDiverge(e)

	case *ast.CallExpr:
		return c.checkCall(e, expected)

	case *ast.FieldExpr:
		return c.checkField(e, expected)

	case *ast.PtrFieldExpr:
		return c.checkPtrField(e)

	case *ast.MethodCallExpr:
		return c.checkMethodCall(e, expected)

	case *ast.TypeAssocExpr:
		return c.checkTypeAssoc(e)

	case *ast.EnumShorthandExpr:
		return c.checkEnumShorthand(e, expected)

	case *ast.GenericInstExpr:
		if name, _, ok := c.genericBase(e); ok && c.isGenericName(name) {
			c.errorGenericValue(name, e.Span)
		} else {
			c.errorf("E0201", e.Span, "expected a single index; only generic types and functions take a list in `[...]`")
		}
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}

	case *ast.IndexExpr:
		return c.checkIndex(e)

	case *ast.SliceExpr:
		return c.checkSlice(e, expected)

	case *ast.TupleLitExpr:
		return c.checkTupleLit(e, expected)

	case *ast.TupleIndexExpr:
		return c.checkTupleIndex(e)

	case *ast.CascadeExpr:
		return c.checkCascade(e)

	case *ast.StructLitExpr:
		return c.checkStructLit(e, expected)

	case *ast.ArrayLitExpr:
		return c.checkArrayLit(e, expected)

	case *ast.BlockExpr:
		blk := c.checkBlock(e, expected, c.valuePos)
		return &BlockExpr{Block: blk, Type: blk.Type, Span: e.Span}

	case *ast.IfExpr:
		return c.checkIf(e, expected)

	case *ast.SwitchExpr:
		return c.checkSwitch(e, expected)

	case *ast.UnsafeExpr:
		saved := c.inUnsafe
		c.inUnsafe = true
		blk := c.checkBlock(e.Body, expected, c.valuePos)
		c.inUnsafe = saved
		return &UnsafeExpr{Body: blk, Type: blk.Type, Diverges: blk.Diverges, Span: e.Span}

	case *ast.AsmExpr:
		return c.checkAsm(e)

	case *ast.SizeOfExpr:
		tt := c.resolveType(e.Type)
		return &SizeOfExpr{TargetType: tt, Type: UsizeType(), Span: e.Span}

	case *ast.OffsetOfExpr:
		tt := c.resolveType(e.Type)
		if tt.Kind == TypeError {
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if tt.Kind != TypeStruct {
			c.errorf("E0201", e.Type.NodeSpan(), fmt.Sprintf("`offset_of` expects a struct type, got `%s`", tt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		sd := c.prog.Structs[tt.Name]
		if sd == nil || sd.Fields[e.Field] == nil {
			c.errorf("E0201", e.Span, fmt.Sprintf("struct `%s` has no field `%s`", tt.Name, e.Field))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &OffsetOfExpr{TargetType: tt, Field: e.Field, Type: UsizeType(), Span: e.Span}

	default:
		c.errorf("E0201", expr.NodeSpan(), "unsupported expression")
		return &ErrorExpr{Type: ErrorType(), Span: expr.NodeSpan()}
	}
}

func (c *checker) selfMemberKind(name string) string {
	if name == "" || name == "_" || name == "self" {
		return ""
	}
	if c.curSelfType == nil || c.scope == nil || c.scope.lookup("self") == nil {
		return ""
	}
	st := c.curSelfType
	switch st.Kind {
	case TypeStruct:
		if sd := c.prog.Structs[st.Name]; sd != nil && sd.Fields[name] != nil {
			return "field"
		}
	case TypeBitStruct:
		if bs := c.prog.BitStructs[st.Name]; bs != nil && (name == "raw" || bs.Fields[name] != nil) {
			return "field"
		}
	case TypeView:
		if vd := c.prog.Views[st.Name]; vd != nil && vd.Fields[name] != nil {
			return "field"
		}
	}
	if st.Name != "" {
		if c.prog.LookupMethod(st.Name, name) != nil {
			return "method"
		}
		if c.genericMethods[st.Name] != nil && c.genericMethods[st.Name][name] != nil {
			return "method"
		}
	}
	return ""
}

func (c *checker) warnSelfShadow(name, what string, sp span.Span) {
	kind := c.selfMemberKind(name)
	if kind == "" {
		return
	}
	c.diags.Add(span.Diagnostic{
		Code:     "W0201",
		Severity: span.SeverityWarning,
		Message:  fmt.Sprintf("%s `%s` shadows %s `self.%s`", what, name, kind, name),
		Labels: []span.Label{
			{Span: sp, Message: fmt.Sprintf("shadows `self.%s`", name), Primary: true},
		},
		Help: fmt.Sprintf("rename `%s` (e.g. `_%s`) or use `self.%s` explicitly", name, name, name),
	})
}

func (c *checker) checkIdent(e *ast.IdentExpr) Expr {
	if v := c.scope.lookup(e.Name); v != nil {
		c.recordClosureCapture(e.Name, v, false, e.Span)
		base := &IdentExpr{Name: e.Name, IsSelf: v.isSelf, IsLocal: v.isLocal, Type: v.typ, Span: e.Span}
		if ne, ok := c.narrow[v]; ok && ne.narrowType != nil && !ne.narrowType.Equal(ne.origType) {
			if ne.narrowType.Kind != TypeUnion {
				return &NarrowMemberExpr{
					Base:      base,
					MemberIdx: ne.origType.UnionIndex(ne.narrowType),
					Type:      ne.narrowType,
					Span:      e.Span,
				}
			}
			return &UnionSubsetExpr{
				Base:     base,
				OrigType: ne.origType,
				Type:     ne.narrowType,
				Span:     e.Span,
			}
		}
		return base
	}
	if c.selfMemberKind(e.Name) != "" {
		return c.checkField(&ast.FieldExpr{
			Target: &ast.SelfExpr{Span: e.Span},
			Field:  e.Name,
			Span:   e.Span,
		}, nil)
	}
	if cd := c.prog.Consts[e.Name]; cd != nil {
		return &IdentExpr{Name: e.Name, IsConst: true, Type: cd.Type, Span: e.Span}
	}
	if t := c.typeSubst[e.Name]; t != nil && t.Kind == TypeConst {
		return constArgLit(t, e.Name, e.Span)
	}
	if c.isFreeFunc(e.Name) {
		c.errorf("E0201", e.Span, fmt.Sprintf("`%s` is a function; call it with `%s()` or take its address with `&%s`", e.Name, e.Name, e.Name))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	c.errorf("E0201", e.Span, fmt.Sprintf("undefined identifier `%s`", e.Name))
	return &ErrorExpr{Type: ErrorType(), Span: e.Span}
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
	if e.Op == ast.UnaryMove {
		inner := c.checkExpr(e.Operand, expected)
		if id, ok := inner.(*IdentExpr); ok && id.IsConst {
			c.errorf("E0201", e.Span, fmt.Sprintf("cannot move constant `%s`", id.Name))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &MoveExpr{Value: inner, Type: inner.ExprType(), Span: e.Span}
	}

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
		// Check `&f` function pointer reference without calling `f`.
		if id, ok := e.Operand.(*ast.IdentExpr); ok && c.scope.lookup(id.Name) == nil && c.prog.Consts[id.Name] == nil {
			if fn := c.prog.FuncByMangled[id.Name]; fn != nil && !fn.IsMethod {
				abi := ""
				if fn.IsUnsafe {
					abi = "unsafe"
				} else if fn.CC == "interp" {
					abi = "interp"
				}
				return &FnRefExpr{
					Name:        fn.Name,
					MangledName: fn.MangledName,
					Type:        fnRefType(fn.Params, fn.ReturnType, abi),
					Span:        e.Span,
				}
			}
			if ext := c.prog.ExternFuncs[id.Name]; ext != nil {
				return &FnRefExpr{
					Name:        ext.Name,
					MangledName: ext.Name,
					IsExtern:    true,
					Type:        fnRefType(ext.Params, ext.ReturnType, "extern"),
					Span:        e.Span,
				}
			}
			if _, isGen := c.genericFuncs[id.Name]; isGen {
				c.errorf("E0201", e.Span, fmt.Sprintf("cannot take the address of generic function `%s`", id.Name))
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
		}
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
		if ot.Kind != TypePtr && ot.Kind != TypeOwn {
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
		return e.IsLocal && !e.IsSelf && !e.IsConst
	case *FieldExpr:
		return isLocalAddress(e.Target)
	case *IndexExpr:
		tt := e.Target.ExprType()
		if tt.Kind == TypePtr || tt.Kind == TypeSlice || tt.Kind == TypeList {
			return false
		}
		return isLocalAddress(e.Target)
	case *TupleIndexExpr:
		return isLocalAddress(e.Target)
	default:
		return false
	}
}

func (c *checker) checkBinary(e *ast.BinaryExpr, expected *Type) Expr {
	op := convertBinaryOp(e.Op)

	// Logical ops with short-circuit narrowing.
	if op == BinLogAnd || op == BinLogOr {
		left := c.checkExprVal(e.Left, BoolType(), true)
		if left.ExprType().Kind != TypeBool && left.ExprType().Kind != TypeError {
			c.errorf("E0201", e.Left.NodeSpan(), fmt.Sprintf("operator `%s` requires `bool` operands, got `%s`", op.String(), left.ExprType().String()))
		}
		facts := c.extractConditionFacts(left)
		saved := c.narrow
		if len(facts) > 0 {
			c.narrow = applyNarrowFacts(cloneNarrow(c.narrow), facts, op == BinLogAnd)
		}
		right := c.checkExprVal(e.Right, BoolType(), true)
		c.narrow = saved
		if right.ExprType().Kind != TypeBool && right.ExprType().Kind != TypeError {
			c.errorf("E0201", e.Right.NodeSpan(), fmt.Sprintf("operator `%s` requires `bool` operands, got `%s`", op.String(), right.ExprType().String()))
		}
		return &BinaryExpr{Op: op, Left: left, Right: right, Type: BoolType(), Span: e.Span}
	}

	// Shift ops: right operand is shift count (independent integer width).
	if op == BinShl || op == BinShr {
		left := c.checkExprVal(e.Left, expected, true)
		right := c.checkExprVal(e.Right, nil, true)
		lt, rt := left.ExprType(), right.ExprType()
		if lt.Kind == TypeError || rt.Kind == TypeError {
			return &BinaryExpr{Op: op, Left: left, Right: right, Type: lt, Span: e.Span}
		}
		if lt.Kind == TypeEndian {
			c.errorf("E0201", e.Span, fmt.Sprintf("direct shift on endian type `%s` is forbidden; call `.native` first", lt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if lt.Kind == TypeVec {
			if !lt.Equal(rt) && !rt.IsInt() {
				c.errorf("E0201", e.Right.NodeSpan(), fmt.Sprintf("invalid vector shift count type `%s`", rt.String()))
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
		if op == BinEq || op == BinNe {
			if res := c.checkNoneComparison(op, e.Left, e.Right, e.Span); res != nil {
				return res
			}
		}
		var left, right Expr
		if _, short := e.Left.(*ast.EnumShorthandExpr); short {
			right = c.checkExprVal(e.Right, nil, true)
			left = c.checkExprVal(e.Left, right.ExprType(), true)
		} else {
			left = c.checkExprVal(e.Left, nil, true)
			var exp *Type
			if _, short := e.Right.(*ast.EnumShorthandExpr); short {
				exp = left.ExprType()
			}
			right = c.checkExprVal(e.Right, exp, true)
		}
		lt, rt := left.ExprType(), right.ExprType()
		if lt.Kind == TypeError || rt.Kind == TypeError {
			return &BinaryExpr{Op: op, Left: left, Right: right, Type: BoolType(), Span: e.Span}
		}
		// Allow == and != on any combination of String and Str.
		if (op == BinEq || op == BinNe) && lt.IsStringLike() && rt.IsStringLike() {
			return &BinaryExpr{Op: op, Left: left, Right: right, Type: BoolType(), Span: e.Span}
		}
		// Also handle union vs none returned from arbitrary non-local expressions.
		if (op == BinEq || op == BinNe) && (lt.Kind == TypeUnion && rt.Kind == TypeNone || rt.Kind == TypeUnion && lt.Kind == TypeNone) {
			uExpr := left
			uType := lt
			if rt.Kind == TypeUnion {
				uExpr = right
				uType = rt
			}
			noneIdx := uType.UnionIndex(NoneType())
			if noneIdx < 0 {
				c.errorf("E0201", e.Span, fmt.Sprintf("union `%s` does not contain `None`", uType.String()))
				return &BinaryExpr{Op: op, Left: left, Right: right, Type: BoolType(), Span: e.Span}
			}
			return &TypeTestExpr{
				Value:         uExpr,
				TargetType:    NoneType(),
				TargetIndices: []int{noneIdx},
				Negated:       op == BinNe,
				Type:          BoolType(),
				Span:          e.Span,
			}
		}
		if (op == BinEq || op == BinNe) && lt.Kind == TypeNone && rt.Kind == TypeNone {
			return &BoolLitExpr{Value: op == BinEq, Type: BoolType(), Span: e.Span}
		}
		lt, rt, ok := c.unifyPair(lt, rt, left, right)
		if !ok {
			c.errorf("E0201", e.Span, fmt.Sprintf("mismatched types in comparison `%s`: `%s` vs `%s`", op.String(), lt.String(), rt.String()))
			return &BinaryExpr{Op: op, Left: left, Right: right, Type: BoolType(), Span: e.Span}
		}
		if lt.Kind == TypeUnion {
			c.errorf("E0201", e.Span, fmt.Sprintf("values of union type `%s` compare only with `none`", lt.String()))
		}
		if op == BinLt || op == BinLe || op == BinGt || op == BinGe {
			if lt.Kind == TypeEndian {
				c.errorf("E0201", e.Span, fmt.Sprintf("direct comparison on endian type `%s` is forbidden; call `.native` first", lt.String()))
			} else if !lt.IsInt() && !lt.IsFloat() {
				c.errorf("E0201", e.Span, fmt.Sprintf("ordering operator `%s` requires numeric operands, got `%s`", op.String(), lt.String()))
			}
		}
		return &BinaryExpr{Op: op, Left: left, Right: right, Type: BoolType(), Span: e.Span}
	}

	// Arithmetic and bitwise ops (wrapping two's-complement by default).
	var exp *Type
	if expected != nil && (expected.IsInt() || expected.IsFloat() || expected.Kind == TypeVec) {
		exp = expected
	}
	left := c.checkExprVal(e.Left, exp, true)
	right := c.checkExprVal(e.Right, exp, true)
	lt, rt := left.ExprType(), right.ExprType()
	if lt.Kind == TypeError || rt.Kind == TypeError {
		return &BinaryExpr{Op: op, Left: left, Right: right, Type: ErrorType(), Span: e.Span}
	}
	if lt.Kind == TypeEndian || rt.Kind == TypeEndian {
		bad := lt
		if lt.Kind != TypeEndian {
			bad = rt
		}
		c.errorf("E0201", e.Span, fmt.Sprintf("direct arithmetic on endian type `%s` is forbidden; call `.native` first", bad.String()))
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
	default:
		if !lt.IsInt() && !lt.IsFloat() && lt.Kind != TypeVec {
			c.errorf("E0201", e.Span, fmt.Sprintf("operator `%s` requires numeric or vector operands, got `%s`", op.String(), lt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
	}
	return &BinaryExpr{Op: op, Left: left, Right: right, Type: lt, Span: e.Span}
}

func (c *checker) checkNoneComparison(op BinaryOp, leftAST, rightAST ast.Expr, sp span.Span) Expr {
	_, leftIsNone := leftAST.(*ast.NoneExpr)
	_, rightIsNone := rightAST.(*ast.NoneExpr)
	if !leftIsNone && !rightIsNone {
		return nil
	}
	if leftIsNone && rightIsNone {
		return &BoolLitExpr{Value: op == BinEq, Type: BoolType(), Span: sp}
	}
	otherAST := leftAST
	if leftIsNone {
		otherAST = rightAST
	}
	base, phys, active, _, ok := c.checkRawUnionPlace(otherAST)
	if !ok {
		return nil
	}
	if active.Kind == TypeNone {
		return &BoolLitExpr{Value: op == BinEq, Type: BoolType(), Span: sp}
	}
	if active.Kind != TypeUnion || !active.UnionHasNone() {
		c.errorf("E0201", sp, fmt.Sprintf("type `%s` does not contain `None`", active.String()))
		return &BoolLitExpr{Value: false, Type: BoolType(), Span: sp}
	}
	noneIdx := phys.UnionIndex(NoneType())
	if noneIdx < 0 {
		return &BoolLitExpr{Value: false, Type: BoolType(), Span: sp}
	}
	return &TypeTestExpr{
		Value:         base,
		TargetType:    NoneType(),
		TargetIndices: []int{noneIdx},
		Negated:       op == BinNe,
		Type:          BoolType(),
		Span:          sp,
	}
}

func (c *checker) isErrorType(t *Type) bool {
	if t == nil || t.Kind != TypeEnum {
		return false
	}
	ed := c.prog.Enums[t.Name]
	return ed != nil && ed.IsError
}

func isErrorCategoryAST(te ast.TypeExpr) bool {
	nt, ok := te.(*ast.NamedType)
	return ok && nt.Name == "Error" && len(nt.TypeArgs) == 0
}

func (c *checker) unionErrorMembers(u *Type) []*Type {
	if u == nil || u.Kind != TypeUnion {
		return nil
	}
	var out []*Type
	for _, m := range u.Members {
		if c.isErrorType(m) {
			out = append(out, m)
		}
	}
	return out
}

func (c *checker) checkTypeTest(e *ast.TypeTestExpr) Expr {
	var base Expr
	var physType, activeType *Type
	if b, pt, at, _, ok := c.checkRawUnionPlace(e.Value); ok {
		base, physType, activeType = b, pt, at
	} else {
		base = c.checkExprVal(e.Value, nil, true)
		physType = base.ExprType()
		activeType = physType
	}
	if activeType.Kind == TypeError {
		return &TypeTestExpr{Value: base, TargetType: ErrorType(), Type: BoolType(), Span: e.Span}
	}
	if activeType.Kind != TypeUnion {
		c.errorf("E0201", e.Span, fmt.Sprintf("`is` operator requires a union type on the left-hand side, got `%s`", activeType.String()))
		return &TypeTestExpr{Value: base, TargetType: ErrorType(), Type: BoolType(), Span: e.Span}
	}
	if isErrorCategoryAST(e.Target) {
		errMembers := c.unionErrorMembers(activeType)
		if len(errMembers) == 0 {
			c.errorf("E0201", e.Target.NodeSpan(), fmt.Sprintf("union `%s` contains no `error` types", activeType.String()))
			return &TypeTestExpr{Value: base, TargetType: ErrorType(), Type: BoolType(), Span: e.Span}
		}
		target := UnionType(errMembers...)
		indices := make([]int, 0, len(errMembers))
		for _, em := range errMembers {
			if idx := physType.UnionIndex(em); idx >= 0 {
				indices = append(indices, idx)
			}
		}
		return &TypeTestExpr{
			Value:         base,
			TargetType:    target,
			TargetIndices: indices,
			Negated:       false,
			Type:          BoolType(),
			Span:          e.Span,
		}
	}
	target := c.resolveType(e.Target)
	if target.Kind == TypeError {
		return &TypeTestExpr{Value: base, TargetType: target, Type: BoolType(), Span: e.Span}
	}
	targets := []*Type{target}
	if target.Kind == TypeUnion {
		targets = target.Members
	}
	indices := make([]int, 0, len(targets))
	for _, tm := range targets {
		if activeType.UnionIndex(tm) < 0 {
			c.errorf("E0201", e.Target.NodeSpan(), fmt.Sprintf("type `%s` is not a member of union `%s`", tm.String(), activeType.String()))
			continue
		}
		if idx := physType.UnionIndex(tm); idx >= 0 {
			indices = append(indices, idx)
		}
	}
	return &TypeTestExpr{
		Value:         base,
		TargetType:    target,
		TargetIndices: indices,
		Negated:       false,
		Type:          BoolType(),
		Span:          e.Span,
	}
}

func (c *checker) checkTry(e *ast.TryExpr) Expr {
	inner := c.checkExprVal(e.Expr, nil, true)
	et := inner.ExprType()
	if et.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	if c.curFunc == nil {
		c.errorf("E0201", e.Span, "`?` operator can only be used inside a function")
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	if et.Kind != TypeUnion {
		c.errorf("E0201", e.Span, fmt.Sprintf("`?` operator requires a union containing an `error` type or `None`, got `%s`", et.String()))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	var errMembers, okMembers []*Type
	var errIndices []int
	for i, m := range et.Members {
		if c.isErrorType(m) || m.Kind == TypeNone {
			errMembers = append(errMembers, m)
			errIndices = append(errIndices, i)
		} else {
			okMembers = append(okMembers, m)
		}
	}
	if len(errMembers) == 0 {
		c.errorf("E0201", e.Span, fmt.Sprintf("`?` operator requires a union containing an `error` type or `None`, got `%s`", et.String()))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	if len(okMembers) == 0 {
		c.errorf("E0201", e.Span, fmt.Sprintf("`?` operator requires at least one non-error member in `%s`", et.String()))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	retT := c.curFunc.ReturnType
	for _, em := range errMembers {
		ok := false
		if retT != nil && retT.Kind != TypeError {
			if retT.Equal(em) {
				ok = true
			} else if retT.Kind == TypeUnion && retT.UnionIndex(em) >= 0 {
				ok = true
			}
		}
		if !ok {
			c.errorf("E0201", e.Span, fmt.Sprintf("`?` cannot propagate `%s` in function returning `%s`", em.String(), retT.String()))
		}
	}
	okType := UnionType(okMembers...)
	return &TryExpr{
		Expr:       inner,
		OrigType:   et,
		ErrIndices: errIndices,
		ErrMembers: errMembers,
		ReturnType: retT,
		Type:       okType,
		Span:       e.Span,
	}
}

func (c *checker) checkFString(e *ast.FStringExpr) Expr {
	parts := make([]FStringPart, 0, len(e.Parts))
	for _, p := range e.Parts {
		if !p.IsExpr {
			parts = append(parts, FStringPart{IsExpr: false, Lit: p.Lit, Span: p.Span})
			continue
		}
		he := c.checkExprVal(p.Expr, nil, true)
		et := materializeUntypedExpr(he)
		if et.Kind != TypeError {
			switch et.Kind {
			case TypeInt:
				if p.Spec.HasPrec {
					c.errorf("E0201", p.Span, fmt.Sprintf("precision `.%d` in format specifier is only valid for floating-point values, got `%s`", p.Spec.Prec, et.String()))
				}
			case TypeFloat:
				if p.Spec.Base != 0 {
					c.errorf("E0201", p.Span, fmt.Sprintf("integer base `%c` in format specifier is not valid for floating-point type `%s`", p.Spec.Base, et.String()))
				}
			case TypeStr, TypeString, TypeBool:
				if p.Spec.Base != 0 || p.Spec.HasPrec || p.Spec.ZeroPad {
					c.errorf("E0201", p.Span, fmt.Sprintf("format specifier `:%s` is not valid for type `%s`", p.Spec.Raw, et.String()))
				}
			default:
				c.errorf("E0201", p.Span, fmt.Sprintf("cannot format value of type `%s` in f-string", et.String()))
			}
		}
		parts = append(parts, FStringPart{
			IsExpr: true,
			Expr:   he,
			Spec:   p.Spec,
			Span:   p.Span,
		})
	}
	return &FStringExpr{
		Parts: parts,
		Type:  StringType(),
		Span:  e.Span,
	}
}

func (c *checker) checkDiverge(e *ast.DivergeExpr) Expr {
	hs, _ := c.checkStmt(e.Stmt)
	return &DivergeExpr{
		Stmt: hs,
		Type: NeverType(),
		Span: e.Span,
	}
}

func (c *checker) checkCoalesce(e *ast.CoalesceExpr, expected *Type) Expr {
	var leftExp *Type
	if expected != nil && expected.Kind != TypeVoid && expected.Kind != TypeError && !expected.UnionHasNone() {
		leftExp = OptionType(expected)
	}
	left := c.checkExprVal(e.Left, leftExp, true)
	lt := left.ExprType()
	if lt.Kind == TypeError {
		right := c.checkExprVal(e.Right, expected, true)
		return &CoalesceExpr{Left: left, Right: right, Type: right.ExprType(), Span: e.Span}
	}
	if lt.Kind == TypeNone {
		right := c.checkExprVal(e.Right, expected, true)
		rt := materializeUntypedExpr(right)
		return &CoalesceExpr{Left: left, Right: right, Type: rt, Span: e.Span}
	}
	if !lt.UnionHasNone() {
		c.errorf("E0201", e.Left.NodeSpan(), fmt.Sprintf("`??` left operand must be a union containing `None`, got `%s`", lt.String()))
		right := c.checkExprVal(e.Right, expected, true)
		return &CoalesceExpr{Left: left, Right: right, Type: ErrorType(), Span: e.Span}
	}
	resType := lt.UnionWithout(NoneType())
	right := c.checkExprVal(e.Right, resType, true)
	if op, ok := right.(*OsOpExpr); ok && op.Diverges {
		right = &DivergeExpr{Stmt: &ExprStmt{Expr: op, Span: op.Span}, Type: NeverType(), Span: op.Span}
	}
	right = c.unifyAssign(resType, right, e.Right.NodeSpan())
	return &CoalesceExpr{Left: left, Right: right, Type: resType, Span: e.Span}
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

func (c *checker) tryWrapUnion(expected *Type, expr Expr, sp span.Span) (Expr, bool) {
	if expected == nil || expected.Kind != TypeUnion || expr == nil {
		return expr, false
	}
	actual := expr.ExprType()
	if actual == nil || actual.Kind == TypeError {
		return expr, true
	}
	if expected.Equal(actual) {
		return expr, true
	}
	if idx := expected.UnionIndex(actual); idx >= 0 {
		return &UnionWrapExpr{Value: expr, MemberIdx: idx, Type: expected, Span: sp}, true
	}
	// Safe pointer weakening `*mut T` -> `*const T` member if present.
	if actual.Kind == TypePtr && actual.Mutable {
		constPtr := PtrType(actual.Elem, false)
		if idx := expected.UnionIndex(constPtr); idx >= 0 {
			return &UnionWrapExpr{Value: expr, MemberIdx: idx, Type: expected, Span: sp}, true
		}
	}
	// Untyped integer / float literal matching a unique numeric member.
	if actual.Kind == TypeInt && actual.Untyped {
		var matches []int
		for i, m := range expected.Members {
			if m.Kind == TypeInt && !m.Untyped {
				matches = append(matches, i)
			}
		}
		if len(matches) == 1 {
			m := expected.Members[matches[0]]
			if !coerceUntyped(expr, m) {
				c.errorf("E0201", sp, fmt.Sprintf("integer literal does not fit in type `%s`", m.String()))
			}
			return &UnionWrapExpr{Value: expr, MemberIdx: matches[0], Type: expected, Span: sp}, true
		}
		if len(matches) > 1 {
			c.errorf("E0201", sp, fmt.Sprintf("ambiguous integer literal for union `%s`", expected.String()))
			return expr, true
		}
		return expr, false
	}
	if actual.Kind == TypeFloat && actual.Untyped {
		var matches []int
		for i, m := range expected.Members {
			if m.Kind == TypeFloat && !m.Untyped {
				matches = append(matches, i)
			}
		}
		if len(matches) == 1 {
			m := expected.Members[matches[0]]
			coerceUntyped(expr, m)
			return &UnionWrapExpr{Value: expr, MemberIdx: matches[0], Type: expected, Span: sp}, true
		}
		if len(matches) > 1 {
			c.errorf("E0201", sp, fmt.Sprintf("ambiguous float literal for union `%s`", expected.String()))
			return expr, true
		}
		return expr, false
	}
	return expr, false
}

func (c *checker) unifyAssign(expected *Type, expr Expr, sp span.Span) Expr {
	if expected == nil || expected.Kind == TypeError {
		return expr
	}
	actual := expr.ExprType()
	if actual == nil || actual.Kind == TypeError || actual.Kind == TypeNever {
		return expr
	}
	if expected.Equal(actual) {
		return expr
	}
	// Allow safe weakening coercion from *mut T to *const T.
	if expected.Kind == TypePtr && !expected.Mutable && actual.Kind == TypePtr && actual.Mutable && expected.Elem.Equal(actual.Elem) {
		return expr
	}
	// Allow projecting a struct into a `view` targeting that struct (e.g. returning
	// `self` from a method returning `CpuBus`, or `let bus CpuBus = gb`).
	if expected.Kind == TypeView && actual.Kind == TypeStruct {
		if vd := c.prog.LookupView(expected.Name); vd != nil && vd.Target == actual.Name {
			if c.viewHasMutField(vd) && !c.isMutableLValue(expr) {
				c.errorf("E0201", sp, fmt.Sprintf("cannot project mutable view `%s` from immutable `%s`", expected.Name, actual.Name))
			}
			return &ViewProjExpr{Target: expr, ViewName: expected.Name, Type: expected, Span: sp}
		}
	}
	if expected.Kind == TypeUnion {
		if wrapped, ok := c.tryWrapUnion(expected, expr, sp); ok {
			return wrapped
		}
		c.errorf("E0201", sp, fmt.Sprintf("type mismatch: expected `%s`, got `%s`", expected.String(), actual.String()))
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
	case *UnionWrapExpr:
		if elem, ok := target.OptionElem(); ok && e.Value != nil && e.Value.ExprType() != nil && e.Value.ExprType().Untyped {
			e.Type = target
			e.MemberIdx = target.UnionIndex(elem)
			return coerceUntyped(e.Value, elem)
		}
		return true
	case *MoveExpr:
		if e.Type.Untyped {
			e.Type = target
			return coerceUntyped(e.Value, target)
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
	case *BlockExpr:
		if e.Block != nil && e.Block.TailExpr != nil && e.Type.Untyped {
			e.Type = target
			e.Block.Type = target
			return coerceUntyped(e.Block.TailExpr, target)
		}
		return true
	case *IfExpr:
		if e.Type.Untyped {
			e.Type = target
			ok := true
			if e.Then != nil && !e.Then.Diverges && e.Then.TailExpr != nil {
				e.Then.Type = target
				ok = coerceUntyped(e.Then.TailExpr, target) && ok
			}
			if e.Else != nil {
				ok = coerceUntyped(e.Else, target) && ok
			}
			return ok
		}
		return true
	case *SwitchExpr:
		if e.Type.Untyped {
			e.Type = target
			ok := true
			for _, a := range e.Arms {
				if !a.Body.Diverges && a.Body.TailExpr != nil {
					a.Body.Type = target
					ok = coerceUntyped(a.Body.TailExpr, target) && ok
				}
			}
			return ok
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
	if t.Kind == TypeUnion {
		changed := false
		members := make([]*Type, len(t.Members))
		for i, m := range t.Members {
			if m.Untyped {
				members[i] = materializeUntyped(m)
				changed = true
			} else {
				members[i] = m
			}
		}
		if changed {
			return UnionType(members...)
		}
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

// --- Calls, Methods, View Auto-Projection, UFCS ---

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
	if paramType.Kind == TypeUnion && argMode != ModeMut {
		if wrapped, ok := c.tryWrapUnion(paramType, arg, sp); ok {
			return wrapped, false, ""
		}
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
		if am == ModeRead {
			if u, ok := arg.Value.(*ast.UnaryExpr); ok && u.Op == ast.UnaryMove {
				am = ModeMove
			}
		}
		argModes[i] = am
		if am != pd.Mode {
			c.errorf("E0201", arg.Span, fmt.Sprintf("argument %d mode mismatch in call to `%s`: expected `%s`, got `%s`",
				i+1, name, pd.Mode.String(), am.String()))
		}
		var rawUnnarrowed *varEntry
		if am == ModeMut && pd.Type != nil {
			if id, ok := arg.Value.(*ast.IdentExpr); ok {
				if v := c.scope.lookup(id.Name); v != nil {
					if _, narrowed := c.narrow[v]; narrowed && pd.Type.Equal(v.typ) {
						rawUnnarrowed = v
					}
				}
			}
		}
		if rawUnnarrowed != nil {
			delete(c.narrow, rawUnnarrowed)
		}
		var ae Expr
		if pd.Type != nil && pd.Type.Kind == TypeView {
			ae = c.checkExprVal(arg.Value, nil, true)
		} else {
			ae = c.checkExprVal(arg.Value, pd.Type, true)
		}
		ae, isViewProj[i], viewNames[i] = c.coerceCallArg(pd.Type, ae, am, arg.Span)
		hirArgs[i] = ae
	}

	call := &CallExpr{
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
	for i, a := range hirArgs {
		if i < len(argModes) && argModes[i] == ModeMut {
			c.recordClosureMutExpr(a, a.ExprSpan())
		}
	}
	if isMethod && receiver != nil && receiverMode == ModeMut {
		c.recordClosureMutExpr(receiver, receiver.ExprSpan())
	}
	c.specializeClosureCall(call)
	return call
}

// checkIndirectCall resolves a call through a function pointer.
func (c *checker) checkIndirectCall(callee ast.Expr, args []ast.CallArg, sp span.Span) Expr {
	target := c.checkExprVal(callee, nil, true)
	ft := target.ExprType()
	if ft.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if ft.Kind != TypeFn || ft.FnAbi != "" {
		c.errorf("E0201", callee.NodeSpan(), fmt.Sprintf("cannot call a value of type `%s`", ft.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	params := make([]*ParamDef, len(ft.FnParams))
	for i, pt := range ft.FnParams {
		params[i] = &ParamDef{Type: pt, Mode: ft.FnModes[i]}
	}
	call := c.checkConcreteCall(ft.String(), "", params, ft.FnReturn, nil, ModeRead, false, false, false, args, sp)
	call.Callee = target
	return call
}

func (c *checker) checkCall(e *ast.CallExpr, expected *Type) Expr {
	// Inside a closure-specialized callee, calling the closure parameter `f(args...)`
	// lowers directly to `__slc_cl_N(__cl_env, args...)`.
	if id, ok := e.Callee.(*ast.IdentExpr); ok {
		if bind, ok := c.closureParamMap[id.Name]; ok {
			if clFn := c.prog.FuncByMangled[bind.clFunc]; clFn != nil {
				envSym := c.scope.lookup(bind.envParam)
				envExpr := &IdentExpr{Name: bind.envParam, IsLocal: true, Type: envSym.typ, Span: e.Span}
				innerParams := clFn.Params[1:]
				call := c.checkConcreteCall(clFn.Name, clFn.MangledName, innerParams, clFn.ReturnType, nil, ModeRead, false, false, false, e.Args, e.Span)
				call.Args = append([]Expr{envExpr}, call.Args...)
				call.ArgModes = append([]ParamMode{ModeRead}, call.ArgModes...)
				call.IsViewProjection = append([]bool{false}, call.IsViewProjection...)
				call.ViewNames = append([]string{""}, call.ViewNames...)
				return call
			}
		}
		// Implicit `self.method(...)` inside non-static `impl` methods.
		if c.scope.lookup(id.Name) == nil && c.selfMemberKind(id.Name) != "" {
			return c.checkMethodCall(&ast.MethodCallExpr{
				Receiver: &ast.SelfExpr{Span: id.Span},
				Method:   id.Name,
				Args:     e.Args,
				Span:     e.Span,
			}, expected)
		}
	}

	// Handle `Enum.Variant(args...)` and `pkg.fn(args...)` / `pkg.Enum.Variant`.
	if fe, ok := e.Callee.(*ast.FieldExpr); ok {
		if id, ok := fe.Target.(*ast.IdentExpr); ok && c.scope.lookup(id.Name) == nil {
			if ed := c.prog.Enums[id.Name]; ed != nil {
				return c.checkEnumCtor(ed, fe.Field, e.Args, e.Span)
			}
			if id.Name == "os" || id.Name == "alu" || id.Name == "bits" || id.Name == "math" {
				if res := c.checkNamespaceCall(id.Name, fe.Field, e.Args, e.Span); res != nil {
					return res
				}
			}
			if id.Name == "gpu" && fe.Field == "slice_from_raw" && c.importedPkgs["gpu"] != "" {
				return c.checkSliceFromRaw(e.Args, e.Span)
			}
			qname := c.resolvePkgSymbol(id.Name + "." + fe.Field)
			if qname != id.Name+"."+fe.Field {
				if tpl, ok := c.genericFuncs[qname]; ok {
					return c.checkGenericCall(tpl, nil, ModeRead, "", nil, e.Args, e.Span)
				}
				if fn := c.prog.FuncByMangled[qname]; fn != nil && !fn.IsMethod {
					return c.checkConcreteCall(fn.Name, fn.MangledName, fn.Params, fn.ReturnType, nil, ModeRead, false, false, false, e.Args, e.Span)
				}
			}
		}
	}

	if name, targs, ok := c.genericBase(e.Callee); ok {
		if tpl := c.genericFuncs[c.resolvePkgSymbol(name)]; tpl != nil {
			return c.checkGenericCallWith(tpl, nil, ModeRead, "", nil, targs, e.Args, e.Span)
		}
		if c.isGenericName(name) || c.isFreeFunc(name) {
			c.errorf("E0201", e.Callee.NodeSpan(), fmt.Sprintf("`%s` is not a generic function", name))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
	}
	ident, ok := e.Callee.(*ast.IdentExpr)
	if !ok || c.isValueName(ident.Name) {
		return c.checkIndirectCall(e.Callee, e.Args, e.Span)
	}
	name := ident.Name

	if name == "bitcast" {
		return c.checkBitcastCall(e.Args, e.Span)
	}
	if name == "sat_add" || name == "sat_sub" {
		return c.checkSatArithCall(name, nil, e.Args, e.Span)
	}
	if name == "slice_from_raw" {
		return c.checkSliceFromRaw(e.Args, e.Span)
	}
	// Prefix numeric/endian conversion: `u8(x)`, `i16(x)`, `u16be(x)`, `f32(x)`, etc.
	// Or SIMD scalar construction: `f64x2(a, b)`, `i32x4(a, b, c, d)`, etc.
	if pt, isPrim := parsePrimitiveType(name); isPrim && (pt.IsInt() || pt.IsFloat() || pt.IsEndian()) {
		if c.scope.lookup(name) == nil {
			if len(e.Args) != 1 {
				c.errorf("E0201", e.Span, fmt.Sprintf("conversion `%s(x)` expects 1 argument, got %d", name, len(e.Args)))
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			src := c.checkExprVal(e.Args[0].Value, nil, true)
			return c.buildConvert(src, pt, e.Span)
		}
	}
	if pt, isPrim := parsePrimitiveType(name); isPrim && pt.Kind == TypeVec {
		if c.scope.lookup(name) == nil {
			if len(e.Args) != int(pt.Len) {
				c.errorf("E0201", e.Span, fmt.Sprintf("vector constructor `%s(...)` expects %d argument(s), got %d", name, pt.Len, len(e.Args)))
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			hirArgs := make([]Expr, len(e.Args))
			argModes := make([]ParamMode, len(e.Args))
			for i, a := range e.Args {
				v := c.checkExprVal(a.Value, pt.Elem, true)
				v = c.unifyAssign(pt.Elem, v, a.Span)
				hirArgs[i] = v
				argModes[i] = convertParamMode(a.Mode)
			}
			return &VecOpExpr{Op: VecNew, Args: hirArgs, ArgModes: argModes, Type: pt, Span: e.Span}
		}
	}

	if br, ok := builtinRuntimeFuncs[name]; ok {
		return c.checkConcreteCall(name, name, br.params, br.ret, nil, ModeRead, false, false, true, e.Args, e.Span)
	}
	if ext, ok := c.prog.ExternFuncs[name]; ok {
		return c.checkConcreteCall(name, name, ext.Params, ext.ReturnType, nil, ModeRead, false, true, false, e.Args, e.Span)
	}
	if tpl, ok := c.genericFuncs[name]; ok {
		return c.checkGenericCall(tpl, nil, ModeRead, "", nil, e.Args, e.Span)
	}
	if fn := c.prog.FuncByMangled[name]; fn != nil && !fn.IsMethod {
		return c.checkConcreteCall(fn.Name, fn.MangledName, fn.Params, fn.ReturnType, nil, ModeRead, false, false, false, e.Args, e.Span)
	}

	c.errorf("E0201", e.Callee.NodeSpan(), fmt.Sprintf("undefined function `%s`", name))
	return &ErrorExpr{Type: ErrorType(), Span: e.Span}
}

func (c *checker) checkEnumCtor(ed *EnumDef, variantName string, args []ast.CallArg, sp span.Span) Expr {
	vd := ed.VariantMap[variantName]
	if vd == nil {
		c.errorf("E0201", sp, fmt.Sprintf("enum `%s` has no variant `%s`", ed.Name, variantName))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if !ed.HasPayloads {
		if len(args) != 0 {
			c.errorf("E0201", sp, fmt.Sprintf("payload-free enum variant `%s.%s` takes no arguments", ed.Name, variantName))
		}
		return &EnumLitExpr{
			EnumName:    ed.Name,
			VariantName: vd.Name,
			Value:       vd.Value,
			Type:        EnumType(ed.Name),
			Span:        sp,
		}
	}
	if len(args) != len(vd.Payloads) {
		c.errorf("E0201", sp, fmt.Sprintf("enum variant `%s.%s` expects %d payload argument(s), got %d",
			ed.Name, variantName, len(vd.Payloads), len(args)))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	hArgs := make([]Expr, len(args))
	modes := make([]ParamMode, len(args))
	for i, a := range args {
		pt := vd.Payloads[i]
		am := convertParamMode(a.Mode)
		if am == ModeMut {
			c.errorf("E0201", a.Span, fmt.Sprintf("enum variant `%s.%s` payload cannot be passed with `mut`", ed.Name, variantName))
		}
		if !c.prog.IsCopy(pt) {
			am = ModeMove
		} else if am != ModeMove {
			am = ModeRead
		}
		modes[i] = am
		val := c.checkExprVal(a.Value, pt, true)
		val = c.unifyAssign(pt, val, a.Span)
		hArgs[i] = val
	}
	return &EnumCtorExpr{
		EnumName:    ed.Name,
		VariantName: vd.Name,
		Tag:         vd.Tag,
		Args:        hArgs,
		ArgModes:    modes,
		Type:        EnumType(ed.Name),
		Span:        sp,
	}
}

func (c *checker) checkBitcastCall(args []ast.CallArg, sp span.Span) Expr {
	if len(args) != 2 {
		c.errorf("E0201", sp, "`bitcast(DstType, src)` expects exactly 2 arguments")
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	ta, ok := args[0].Value.(*ast.TypeArgExpr)
	if !ok {
		c.errorf("E0201", args[0].Span, "`bitcast` first argument must be a type")
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	dst := c.resolveType(ta.Type)
	src := c.checkExprVal(args[1].Value, nil, true)
	st := src.ExprType()
	if dst.Kind == TypeError || st.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if st.Kind == TypeInt && st.Untyped && dst.IsInt() {
		coerceUntyped(src, dst)
		st = dst
	}
	dw := c.prog.TypeBitWidth(dst)
	sw := c.prog.TypeBitWidth(st)
	if dw == 0 || sw == 0 || dw != sw {
		c.errorf("E0201", sp, fmt.Sprintf("`bitcast` width mismatch: cannot cast `%s` (%d bits) to `%s` (%d bits)",
			st.String(), sw, dst.String(), dw))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	return &BuiltinExpr{
		Name:    "bitcast",
		TypeArg: dst,
		Args:    []Expr{src},
		Type:    dst,
		Span:    sp,
	}
}

func (c *checker) checkNamespaceCall(ns, member string, args []ast.CallArg, sp span.Span) Expr {
	switch ns {
	case "alu":
		switch member {
		case "add":
			return c.checkAluOp("alu_add", nil, args, sp)
		case "sub":
			return c.checkAluOp("alu_sub", nil, args, sp)
		}
	case "bits":
		switch member {
		case "concat":
			return c.checkBitsConcat(args, sp)
		case "rol", "ror":
			return c.checkBitsRotate(member, nil, args, sp)
		case "rcl", "rcr":
			return c.checkBitsRotateCarry(member, nil, args, sp)
		case "clz", "popcnt", "rev":
			return c.checkBitsUnary(member, nil, args, sp)
		case "carry_at":
			return c.checkBitsCarryAt(args, sp)
		case "extract":
			return c.checkBitsExtract(args, sp)
		}
	case "math":
		return c.checkMathCall(member, nil, args, sp)
	case "os":
		return c.checkOsCall(member, args, sp)
	}
	return nil
}

func (c *checker) checkAluOp(name string, recv Expr, args []ast.CallArg, sp span.Span) Expr {
	var a, b, cin Expr
	if recv != nil {
		if len(args) != 2 {
			c.errorf("E0201", sp, fmt.Sprintf("`.%s(b, c)` expects 2 arguments", name))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		a = recv
		b = c.checkExprVal(args[0].Value, a.ExprType(), true)
		cin = c.checkExprVal(args[1].Value, IntType(1, false), true)
	} else {
		if len(args) != 3 {
			c.errorf("E0201", sp, fmt.Sprintf("`%s(a, b, c)` expects 3 arguments", name))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		a = c.checkExprVal(args[0].Value, nil, true)
		b = c.checkExprVal(args[1].Value, nil, true)
		cin = c.checkExprVal(args[2].Value, IntType(1, false), true)
	}
	at, bt, ok := c.unifyPair(a.ExprType(), b.ExprType(), a, b)
	if !ok {
		c.errorf("E0201", sp, fmt.Sprintf("`%s` operand type mismatch: `%s` vs `%s`", name, at.String(), bt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if at.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if !at.IsInt() {
		c.errorf("E0201", sp, fmt.Sprintf("`%s` operands must be integers, got `%s`", name, at.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if at.Untyped {
		at = materializeUntyped(at)
		coerceUntyped(a, at)
		coerceUntyped(b, at)
	}
	cin = c.unifyAssign(IntType(1, false), cin, cin.ExprSpan())
	sd := c.ensureAluFlagsStruct(at)
	return &BuiltinExpr{
		Name: name,
		Args: []Expr{a, b, cin},
		Type: StructType(sd.Name),
		Span: sp,
	}
}

func (c *checker) checkSatArithCall(name string, recv Expr, args []ast.CallArg, sp span.Span) Expr {
	var a, b Expr
	if recv != nil {
		if len(args) != 1 {
			c.errorf("E0201", sp, fmt.Sprintf("`.%s(b)` expects 1 argument", name))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		a = recv
		b = c.checkExprVal(args[0].Value, a.ExprType(), true)
	} else {
		if len(args) != 2 {
			c.errorf("E0201", sp, fmt.Sprintf("`%s(a, b)` expects 2 arguments", name))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		a = c.checkExprVal(args[0].Value, nil, true)
		b = c.checkExprVal(args[1].Value, nil, true)
	}
	at, bt, ok := c.unifyPair(a.ExprType(), b.ExprType(), a, b)
	if !ok || (!at.IsInt() && at.Kind != TypeError) {
		c.errorf("E0201", sp, fmt.Sprintf("`%s` operands must be matching integers, got `%s` and `%s`", name, at.String(), bt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if at.Untyped {
		at = materializeUntyped(at)
		coerceUntyped(a, at)
		coerceUntyped(b, at)
	}
	return &BuiltinExpr{Name: name, Args: []Expr{a, b}, Type: at, Span: sp}
}

func (c *checker) checkBitsConcat(args []ast.CallArg, sp span.Span) Expr {
	if len(args) < 2 {
		c.errorf("E0201", sp, "`bits.concat` requires at least 2 arguments")
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	hArgs := make([]Expr, len(args))
	var totalWidth uint16
	for i, a := range args {
		he := c.checkExprVal(a.Value, nil, true)
		hArgs[i] = he
		at := he.ExprType()
		if at.Kind == TypeError {
			continue
		}
		if !at.IsInt() || at.Untyped {
			c.errorf("E0201", a.Span, fmt.Sprintf("`bits.concat` operand must be a typed integer, got `%s`", at.String()))
			continue
		}
		totalWidth += uint16(at.Width)
	}
	if totalWidth == 0 || totalWidth > 64 {
		c.errorf("E0201", sp, fmt.Sprintf("`bits.concat` result width %d must be in 1..64", totalWidth))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	return &BuiltinExpr{Name: "concat", Args: hArgs, Type: IntType(uint8(totalWidth), false), Span: sp}
}

func (c *checker) checkBitsRotate(name string, recv Expr, args []ast.CallArg, sp span.Span) Expr {
	var x, n Expr
	if recv != nil {
		if len(args) != 1 {
			c.errorf("E0201", sp, fmt.Sprintf("`.%s(n)` expects 1 argument", name))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		x = recv
		n = c.checkExprVal(args[0].Value, nil, true)
	} else {
		if len(args) != 2 {
			c.errorf("E0201", sp, fmt.Sprintf("`bits.%s(x, n)` expects 2 arguments", name))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		x = c.checkExprVal(args[0].Value, nil, true)
		n = c.checkExprVal(args[1].Value, nil, true)
	}
	xt := x.ExprType()
	if xt.Kind != TypeError && !xt.IsInt() {
		c.errorf("E0201", sp, fmt.Sprintf("`%s` requires integer operand, got `%s`", name, xt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if xt.Untyped {
		xt = materializeUntyped(xt)
		coerceUntyped(x, xt)
	}
	if nt := n.ExprType(); nt.Kind != TypeError && !nt.IsInt() {
		c.errorf("E0201", n.ExprSpan(), fmt.Sprintf("`%s` shift count must be an integer, got `%s`", name, nt.String()))
	} else if nt.Untyped {
		coerceUntyped(n, xt)
	}
	return &BuiltinExpr{Name: name, Args: []Expr{x, n}, Type: xt, Span: sp}
}

func (c *checker) checkBitsRotateCarry(name string, recv Expr, args []ast.CallArg, sp span.Span) Expr {
	var x, cin Expr
	if recv != nil {
		if len(args) != 1 {
			c.errorf("E0201", sp, fmt.Sprintf("`.%s(c)` expects 1 argument", name))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		x = recv
		cin = c.checkExprVal(args[0].Value, IntType(1, false), true)
	} else {
		if len(args) != 2 {
			c.errorf("E0201", sp, fmt.Sprintf("`bits.%s(x, c)` expects 2 arguments", name))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		x = c.checkExprVal(args[0].Value, nil, true)
		cin = c.checkExprVal(args[1].Value, IntType(1, false), true)
	}
	xt := x.ExprType()
	if xt.Kind != TypeError && !xt.IsInt() {
		c.errorf("E0201", sp, fmt.Sprintf("`%s` requires integer operand, got `%s`", name, xt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if xt.Untyped {
		xt = materializeUntyped(xt)
		coerceUntyped(x, xt)
	}
	cin = c.unifyAssign(IntType(1, false), cin, cin.ExprSpan())
	return &BuiltinExpr{Name: name, Args: []Expr{x, cin}, Type: xt, Span: sp}
}

func (c *checker) checkBitsUnary(name string, recv Expr, args []ast.CallArg, sp span.Span) Expr {
	var x Expr
	if recv != nil {
		if len(args) != 0 {
			c.errorf("E0201", sp, fmt.Sprintf("`.%s` takes no arguments", name))
		}
		x = recv
	} else {
		if len(args) != 1 {
			c.errorf("E0201", sp, fmt.Sprintf("`bits.%s(x)` expects 1 argument", name))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		x = c.checkExprVal(args[0].Value, nil, true)
	}
	xt := x.ExprType()
	if xt.Kind != TypeError && !xt.IsInt() {
		c.errorf("E0201", sp, fmt.Sprintf("`%s` requires integer operand, got `%s`", name, xt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if xt.Untyped {
		xt = materializeUntyped(xt)
		coerceUntyped(x, xt)
	}
	ret := xt
	if name == "clz" || name == "popcnt" {
		ret = IntType(32, false)
	}
	return &BuiltinExpr{Name: name, Args: []Expr{x}, Type: ret, Span: sp}
}

func (c *checker) checkBitsCarryAt(args []ast.CallArg, sp span.Span) Expr {
	if len(args) != 4 {
		c.errorf("E0201", sp, "`bits.carry_at(bit, a, b, cin)` expects 4 arguments")
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	bit, ok := c.evalConstInt(args[0].Value)
	if !ok || bit < 0 {
		c.errorf("E0201", args[0].Span, "`bits.carry_at` bit index must be a non-negative integer constant")
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	a := c.checkExprVal(args[1].Value, nil, true)
	b := c.checkExprVal(args[2].Value, nil, true)
	cin := c.checkExprVal(args[3].Value, IntType(1, false), true)
	at, bt, uok := c.unifyPair(a.ExprType(), b.ExprType(), a, b)
	if !uok || !at.IsInt() {
		c.errorf("E0201", sp, fmt.Sprintf("`bits.carry_at` operands must be matching integers, got `%s` and `%s`", at.String(), bt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if !at.Untyped && uint64(bit) >= uint64(at.Width) {
		c.errorf("E0201", args[0].Span, fmt.Sprintf("`bits.carry_at` bit %d out of range for `%s`", bit, at.String()))
	}
	cin = c.unifyAssign(IntType(1, false), cin, args[3].Span)
	return &BuiltinExpr{Name: "carry_at", ConstArg: uint64(bit), Args: []Expr{a, b, cin}, Type: IntType(1, false), Span: sp}
}

func (c *checker) checkBitsExtract(args []ast.CallArg, sp span.Span) Expr {
	if len(args) != 3 {
		c.errorf("E0201", sp, "`bits.extract(x, hi, lo)` expects 3 arguments")
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	x := c.checkExprVal(args[0].Value, nil, true)
	xt := x.ExprType()
	if xt.Kind != TypeError && !xt.IsInt() {
		c.errorf("E0201", args[0].Span, fmt.Sprintf("`bits.extract` value must be an integer, got `%s`", xt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	hi, okHi := c.evalConstInt(args[1].Value)
	lo, okLo := c.evalConstInt(args[2].Value)
	if !okHi || !okLo || hi < 0 || lo < 0 {
		c.errorf("E0201", sp, "`bits.extract` bounds `hi`, `lo` must be non-negative integer constants")
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if hi < lo {
		c.errorf("E0201", sp, fmt.Sprintf("`bits.extract` has hi (%d) < lo (%d)", hi, lo))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if xt.Kind == TypeInt && !xt.Untyped && uint64(hi) >= uint64(xt.Width) {
		c.errorf("E0201", sp, fmt.Sprintf("`bits.extract(%d, %d)` out of range for `%s`", hi, lo, xt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	w := uint8(hi - lo + 1)
	return &BuiltinExpr{
		Name:      "extract",
		ConstArg:  uint64(hi),
		ConstArg2: uint64(lo),
		Args:      []Expr{x},
		Type:      IntType(w, false),
		Span:      sp,
	}
}

func (c *checker) checkBitTest(recv Expr, args []ast.CallArg, sp span.Span) Expr {
	if len(args) != 1 {
		c.errorf("E0201", sp, "`.bit(n)` expects 1 argument")
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	rt := recv.ExprType()
	if rt.Kind != TypeError && !rt.IsInt() {
		c.errorf("E0201", sp, fmt.Sprintf("`.bit(n)` requires an integer receiver, got `%s`", rt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	n := c.checkExprVal(args[0].Value, nil, true)
	nt := n.ExprType()
	if nt.Kind != TypeError && !nt.IsInt() {
		c.errorf("E0201", args[0].Span, fmt.Sprintf("`.bit(n)` bit index must be an integer, got `%s`", nt.String()))
	} else if nt.Untyped {
		coerceUntyped(n, IntType(32, false))
	}
	return &BuiltinExpr{Name: "bit", Args: []Expr{recv, n}, Type: BoolType(), Span: sp}
}

func (c *checker) checkMathCall(name string, recv Expr, args []ast.CallArg, sp span.Span) Expr {
	var op MathOpKind
	isBool := false
	isClamp := false
	switch name {
	case "sqrt":
		op = MathSqrt
	case "abs":
		op = MathAbs
	case "floor":
		op = MathFloor
	case "ceil":
		op = MathCeil
	case "trunc":
		op = MathTrunc
	case "round":
		op = MathRound
	case "is_nan":
		op = MathIsNan
		isBool = true
	case "is_inf":
		op = MathIsInf
		isBool = true
	case "clamp":
		op = MathClamp
		isClamp = true
	default:
		return nil
	}

	if isClamp {
		var x, lo, hi Expr
		if recv != nil {
			if len(args) != 2 {
				c.errorf("E0201", sp, "`.clamp(lo, hi)` expects 2 arguments")
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			x = recv
			lo = c.checkExprVal(args[0].Value, x.ExprType(), true)
			hi = c.checkExprVal(args[1].Value, x.ExprType(), true)
		} else {
			if len(args) != 3 {
				c.errorf("E0201", sp, "`math.clamp(x, lo, hi)` expects 3 arguments")
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			x = c.checkExprVal(args[0].Value, nil, true)
			xt := materializeUntypedExpr(x)
			lo = c.checkExprVal(args[1].Value, xt, true)
			hi = c.checkExprVal(args[2].Value, xt, true)
		}
		xt := x.ExprType()
		if xt.Kind != TypeError && !xt.IsFloat() {
			c.errorf("E0201", sp, fmt.Sprintf("`clamp` requires floating-point operand, got `%s`", xt.String()))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		if xt.Untyped {
			xt = materializeUntyped(xt)
			coerceUntyped(x, xt)
		}
		lo = c.unifyAssign(xt, lo, lo.ExprSpan())
		hi = c.unifyAssign(xt, hi, hi.ExprSpan())
		return &MathOpExpr{Op: op, Args: []Expr{x, lo, hi}, Type: xt, Span: sp}
	}

	var x Expr
	if recv != nil {
		if len(args) != 0 {
			c.errorf("E0201", sp, fmt.Sprintf("`.%s` takes no arguments", name))
		}
		x = recv
	} else {
		if len(args) != 1 {
			c.errorf("E0201", sp, fmt.Sprintf("`math.%s(x)` expects 1 argument", name))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		x = c.checkExprVal(args[0].Value, nil, true)
	}
	xt := x.ExprType()
	if xt.Kind != TypeError && !xt.IsFloat() {
		c.errorf("E0201", sp, fmt.Sprintf("`math.%s` requires floating-point operand, got `%s`", name, xt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if xt.Untyped {
		xt = materializeUntyped(xt)
		coerceUntyped(x, xt)
	}
	ret := xt
	if isBool {
		ret = BoolType()
	}
	return &MathOpExpr{Op: op, Args: []Expr{x}, Type: ret, Span: sp}
}

func (c *checker) checkOsCall(member string, args []ast.CallArg, sp span.Span) Expr {
	requireStrLike := func(a ast.CallArg, idx int) (Expr, ParamMode) {
		am := convertParamMode(a.Mode)
		if am != ModeRead {
			c.errorf("E0201", a.Span, fmt.Sprintf("`os.%s` argument %d must be read-only", member, idx+1))
		}
		e := c.checkExprVal(a.Value, nil, true)
		if et := e.ExprType(); et.Kind != TypeError && !et.IsStringLike() {
			c.errorf("E0201", a.Span, fmt.Sprintf("`os.%s` expects `String` or `Str`, got `%s`", member, et.String()))
		}
		return e, ModeRead
	}
	switch member {
	case "argc":
		if len(args) != 0 {
			c.errorf("E0201", sp, "`os.argc` takes no arguments")
		}
		return &OsOpExpr{Op: OsArgc, Type: UsizeType(), Span: sp}
	case "argv":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`os.argv(i)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		idx := c.checkExprVal(args[0].Value, UsizeType(), true)
		if it := idx.ExprType(); it.Kind != TypeError && !it.IsUnsignedInt() {
			c.errorf("E0201", args[0].Span, fmt.Sprintf("`os.argv` index must be an unsigned integer, got `%s`", it.String()))
		}
		return &OsOpExpr{Op: OsArgv, Args: []Expr{idx}, ArgModes: []ParamMode{ModeRead}, Type: StringType(), Span: sp}
	case "read_file":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`os.read_file(path)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		p, pm := requireStrLike(args[0], 0)
		return &OsOpExpr{Op: OsReadFile, Args: []Expr{p}, ArgModes: []ParamMode{pm}, Type: OptionType(StringType()), Span: sp}
	case "write_file":
		if len(args) != 2 {
			c.errorf("E0201", sp, "`os.write_file(path, content)` expects 2 arguments")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		p, pm := requireStrLike(args[0], 0)
		content, cm := requireStrLike(args[1], 1)
		return &OsOpExpr{Op: OsWriteFile, Args: []Expr{p, content}, ArgModes: []ParamMode{pm, cm}, Type: BoolType(), Span: sp}
	case "exec":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`os.exec(cmd)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		cmd, cm := requireStrLike(args[0], 0)
		return &OsOpExpr{Op: OsExec, Args: []Expr{cmd}, ArgModes: []ParamMode{cm}, Type: IntType(32, true), Span: sp}
	case "exec_args":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`os.exec_args(args)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		list := c.checkExprVal(args[0].Value, nil, true)
		if lt := list.ExprType(); lt.Kind != TypeError && (lt.Kind != TypeList || lt.Elem.Kind != TypeString) {
			c.errorf("E0201", args[0].Span, fmt.Sprintf("`os.exec_args` expects `List[String]`, got `%s`", lt.String()))
		}
		return &OsOpExpr{Op: OsExecArgs, Args: []Expr{list}, ArgModes: []ParamMode{ModeRead}, Type: IntType(32, true), Span: sp}
	case "print", "println", "eprint", "eprintln":
		if len(args) != 1 {
			c.errorf("E0201", sp, fmt.Sprintf("`os.%s(s)` expects 1 argument", member))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		s, sm := requireStrLike(args[0], 0)
		op := OsPrint
		switch member {
		case "println":
			op = OsPrintln
		case "eprint":
			op = OsEprint
		case "eprintln":
			op = OsEprintln
		}
		return &OsOpExpr{Op: op, Args: []Expr{s}, ArgModes: []ParamMode{sm}, Type: VoidType(), Span: sp}
	case "exit":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`os.exit(code)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		code := c.checkExprVal(args[0].Value, IntType(32, true), true)
		code = c.unifyAssign(IntType(32, true), code, args[0].Span)
		return &OsOpExpr{Op: OsExit, Args: []Expr{code}, ArgModes: []ParamMode{ModeRead}, Diverges: true, Type: VoidType(), Span: sp}
	case "is_dir":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`os.is_dir(path)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		p, pm := requireStrLike(args[0], 0)
		return &OsOpExpr{Op: OsIsDir, Args: []Expr{p}, ArgModes: []ParamMode{pm}, Type: BoolType(), Span: sp}
	case "list_dir":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`os.list_dir(path)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		p, pm := requireStrLike(args[0], 0)
		return &OsOpExpr{Op: OsListDir, Args: []Expr{p}, ArgModes: []ParamMode{pm}, Type: OptionType(ListType(StringType())), Span: sp}
	case "remove_file":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`os.remove_file(path)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		p, pm := requireStrLike(args[0], 0)
		return &OsOpExpr{Op: OsRemoveFile, Args: []Expr{p}, ArgModes: []ParamMode{pm}, Type: BoolType(), Span: sp}
	case "mkdir_all":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`os.mkdir_all(path)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		p, pm := requireStrLike(args[0], 0)
		return &OsOpExpr{Op: OsMkdirAll, Args: []Expr{p}, ArgModes: []ParamMode{pm}, Type: BoolType(), Span: sp}
	case "pid":
		if len(args) != 0 {
			c.errorf("E0201", sp, "`os.pid` takes no arguments")
		}
		return &OsOpExpr{Op: OsPid, Type: IntType(64, false), Span: sp}
	}
	return nil
}

func (c *checker) buildConvert(src Expr, dst *Type, sp span.Span) Expr {
	st := src.ExprType()
	if st.Kind == TypeError || dst.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if st.Equal(dst) {
		return src
	}
	// Untyped literal conversion.
	if st.Untyped && st.Kind == TypeInt && dst.IsInt() {
		if lit, ok := src.(*IntLitExpr); ok && fitsIntLiteral(lit.Value, lit.Negative, dst) {
			coerceUntyped(src, dst)
			return src
		}
		mat := materializeUntyped(st)
		coerceUntyped(src, mat)
		st = mat
	}
	if st.Untyped && st.Kind == TypeFloat && dst.IsFloat() {
		coerceUntyped(src, dst)
		return src
	}
	if st.Untyped && st.Kind == TypeInt && dst.IsFloat() {
		mat := materializeUntyped(st)
		coerceUntyped(src, mat)
		st = mat
	}
	if st.Untyped && st.Kind == TypeInt && dst.IsEndian() {
		native := dst.NativeInt()
		if coerceUntyped(src, native) {
			return &ConvertExpr{Kind: ConvertEndianFrom, TargetType: dst, Src: src, Type: dst, Span: sp}
		}
	}
	// Endian -> native / int.
	if st.Kind == TypeEndian && dst.IsInt() {
		nat := st.NativeInt()
		unwrapped := &ConvertExpr{Kind: ConvertEndianNative, TargetType: nat, Src: src, Type: nat, Span: sp}
		if nat.Equal(dst) {
			return unwrapped
		}
		return c.buildConvert(unwrapped, dst, sp)
	}
	// Host int -> endian.
	if st.IsInt() && dst.Kind == TypeEndian {
		nat := dst.NativeInt()
		if !st.Equal(nat) {
			c.errorf("E0201", sp, fmt.Sprintf("cannot convert `%s` directly to `%s`; convert to `%s` first", st.String(), dst.String(), nat.String()))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		return &ConvertExpr{Kind: ConvertEndianFrom, TargetType: dst, Src: src, Type: dst, Span: sp}
	}
	// Float <-> Int or Float <-> Float.
	if (st.IsFloat() && (dst.IsFloat() || dst.IsInt())) || (st.IsInt() && dst.IsFloat()) {
		return &ConvertExpr{Kind: ConvertFloat, TargetType: dst, Src: src, Type: dst, Span: sp}
	}
	// Bool -> Int.
	if st.Kind == TypeBool && dst.IsInt() {
		return &ConvertExpr{Kind: ConvertZX, TargetType: dst, Src: src, Type: dst, Span: sp}
	}
	// Payload-free enum -> Int.
	if st.Kind == TypeEnum && dst.IsInt() {
		if ed := c.prog.Enums[st.Name]; ed != nil && !ed.HasPayloads {
			return &ConvertExpr{Kind: ConvertZX, TargetType: dst, Src: src, Type: dst, Span: sp}
		}
	}
	// Int -> Int.
	if st.IsInt() && dst.IsInt() {
		var kind ConvertKind
		switch {
		case dst.Width < st.Width:
			kind = ConvertTrunc
		case dst.Width == st.Width:
			kind = ConvertBitcast
		case st.Signed:
			kind = ConvertSX
		default:
			kind = ConvertZX
		}
		return &ConvertExpr{Kind: kind, TargetType: dst, Src: src, Type: dst, Span: sp}
	}
	c.errorf("E0201", sp, fmt.Sprintf("cannot convert value of type `%s` to `%s`", st.String(), dst.String()))
	return &ErrorExpr{Type: ErrorType(), Span: sp}
}

func (c *checker) checkSliceFromRaw(args []ast.CallArg, sp span.Span) Expr {
	if len(args) != 2 {
		c.errorf("E0201", sp, "`slice_from_raw(ptr, count)` expects 2 arguments")
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	ptr := c.checkExprVal(args[0].Value, nil, true)
	pt := ptr.ExprType()
	if pt.Kind != TypeError && pt.Kind != TypePtr {
		c.errorf("E0201", args[0].Span, fmt.Sprintf("`slice_from_raw` expects raw pointer `*const T` or `*mut T`, got `%s`", pt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	cnt := c.checkExprVal(args[1].Value, UsizeType(), true)
	if ct := cnt.ExprType(); ct.Kind != TypeError && !ct.IsUnsignedInt() {
		c.errorf("E0201", args[1].Span, fmt.Sprintf("`slice_from_raw` count must be unsigned integer, got `%s`", ct.String()))
	}
	if pt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	return &SliceFromRawExpr{
		Ptr:   ptr,
		Count: cnt,
		Type:  SliceType(pt.Elem, pt.Mutable),
		Span:  sp,
	}
}

func (c *checker) checkMethodCall(e *ast.MethodCallExpr, expected *Type) Expr {
	if name, targs, ok := c.genericBase(e.Receiver); ok && c.isGenericType(name) {
		return c.checkTypeAssoc(&ast.TypeAssocExpr{
			Type:      &ast.NamedType{Name: name, TypeArgs: targs, Span: e.Receiver.NodeSpan()},
			Member:    e.Method,
			HasParens: true,
			Args:      e.Args,
			Span:      e.Span,
		})
	}
	if fe, ok := e.Receiver.(*ast.FieldExpr); ok {
		if id, ok2 := fe.Target.(*ast.IdentExpr); ok2 && c.scope.lookup(id.Name) == nil {
			qname := c.resolvePkgSymbol(id.Name + "." + fe.Field)
			if qname != id.Name+"."+fe.Field {
				if ed := c.prog.Enums[qname]; ed != nil {
					return c.checkEnumCtor(ed, e.Method, e.Args, e.Span)
				}
				if fn := c.prog.LookupMethod(qname, e.Method); fn != nil {
					return c.checkConcreteCall(fn.Name, fn.MangledName, fn.Params, fn.ReturnType, nil, ModeRead, false, false, false, e.Args, e.Span)
				}
			}
		}
	}
	if id, ok := e.Receiver.(*ast.IdentExpr); ok && c.scope.lookup(id.Name) == nil {
		if id.Name == "gpu" && e.Method == "slice_from_raw" && c.importedPkgs["gpu"] != "" {
			return c.checkSliceFromRaw(e.Args, e.Span)
		}
		qname := c.resolvePkgSymbol(id.Name + "." + e.Method)
		if qname != id.Name+"."+e.Method {
			if tpl, ok := c.genericFuncs[qname]; ok {
				return c.checkGenericCall(tpl, nil, ModeRead, "", nil, e.Args, e.Span)
			}
			if fn := c.prog.FuncByMangled[qname]; fn != nil && !fn.IsMethod {
				return c.checkConcreteCall(fn.Name, fn.MangledName, fn.Params, fn.ReturnType, nil, ModeRead, false, false, false, e.Args, e.Span)
			}
		}
		if ed := c.prog.Enums[id.Name]; ed != nil {
			return c.checkEnumCtor(ed, e.Method, e.Args, e.Span)
		}
		if res := c.checkNamespaceCall(id.Name, e.Method, e.Args, e.Span); res != nil {
			return res
		}
		if fn := c.prog.LookupMethod(id.Name, e.Method); fn != nil && (len(fn.Params) == 0 || !fn.Params[0].IsSelf) {
			return c.checkConcreteCall(fn.Name, fn.MangledName, fn.Params, fn.ReturnType, nil, ModeRead, false, false, false, e.Args, e.Span)
		}
		if pt, isPrim := parsePrimitiveType(id.Name); isPrim && pt.Kind == TypeEndian && e.Method == "from" {
			return c.checkEndianFrom(pt, e.Args, e.Span)
		}
	}

	recv := c.checkExprVal(e.Receiver, nil, true)
	if rt := recv.ExprType(); rt.Kind == TypeStruct {
		// a field that holds a function pointer
		if sd := c.prog.Structs[rt.Name]; sd != nil && sd.Fields[e.Method] != nil && sd.Fields[e.Method].Type.Kind == TypeFn {
			return c.checkIndirectCall(&ast.FieldExpr{Target: e.Receiver, Field: e.Method, Span: e.Span}, e.Args, e.Span)
		}
	}
	return c.resolveUFCSCall(recv, e.Method, e.Free, e.Args, true, e.Span)
}

// resolveUFCSCall resolves `recv.method(args)` or, without parentheses, `recv.method`. The
// short form reads like a field, so it is limited to calls that only read the receiver.
func (c *checker) resolveUFCSCall(recv Expr, method, free string, args []ast.CallArg, hasParens bool, sp span.Span) Expr {
	res := c.lookupUFCSCall(recv, method, free, args, hasParens, sp)
	if !hasParens && callChangesReceiver(res) {
		c.errorf("E0201", sp, fmt.Sprintf("`%s` modifies or consumes its receiver; write `%s()`", method, method))
	}
	return res
}

func (c *checker) lookupUFCSCall(recv Expr, method, free string, args []ast.CallArg, hasParens bool, sp span.Span) Expr {
	rt := recv.ExprType()
	if rt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}

	// Step 2: 0-arg numeric/endian/native conversion.
	if len(args) == 0 {
		if method == "native" && rt.Kind == TypeEndian {
			nat := rt.NativeInt()
			return &ConvertExpr{Kind: ConvertEndianNative, TargetType: nat, Src: recv, Type: nat, Span: sp}
		}
		if pt, isPrim := parsePrimitiveType(method); isPrim && (pt.IsInt() || pt.IsFloat() || pt.IsEndian()) {
			if rt.IsInt() || rt.IsFloat() || rt.IsEndian() || rt.Kind == TypeBool ||
				(rt.Kind == TypeEnum && c.prog.Enums[rt.Name] != nil && !c.prog.Enums[rt.Name].HasPayloads) {
				return c.buildConvert(recv, pt, sp)
			}
		}
	}

	// Step 3: Inherent / interface / generic struct / primitive-or-builtin extension method on owner type.
	if ownerName := methodOwnerName(rt); ownerName != "" {
		if gm := c.genericMethods[ownerName]; gm != nil {
			if tpl := gm[method]; tpl != nil {
				rm := ModeRead
				if len(tpl.rawParams) > 0 && tpl.rawParams[0].IsSelf {
					rm = convertParamMode(tpl.rawParams[0].Mode)
				}
				return c.checkGenericCall(tpl, recv, rm, "", nil, args, sp)
			}
		}
		if meta := c.structInstMeta[ownerName]; meta != nil {
			if gm := c.genericStructMethods[meta.templateName]; gm != nil {
				if tpl := gm[method]; tpl != nil {
					rm := ModeRead
					if len(tpl.rawParams) > 0 && tpl.rawParams[0].IsSelf {
						rm = convertParamMode(tpl.rawParams[0].Mode)
					}
					return c.checkGenericCall(tpl, recv, rm, ownerName, meta.subst, args, sp)
				}
			}
		}
		if fn := c.prog.LookupMethod(ownerName, method); fn != nil {
			rm := ModeRead
			if len(fn.Params) > 0 && fn.Params[0].IsSelf {
				rm = fn.Params[0].Mode
			}
			return c.checkConcreteCall(fn.Name, fn.MangledName, fn.Params, fn.ReturnType, recv, rm, true, false, false, args, sp)
		}
	}

	// Step 4: Built-in UFCS helpers.
	if res := c.checkBuiltinUFCS(recv, method, args, sp); res != nil {
		return res
	}

	// Step 5: Free function `f(recv, args...)` in the same package.
	if br, ok := builtinRuntimeFuncs[method]; ok {
		return c.checkFreeUFCS(method, method, br.params, br.ret, false, true, recv, args, sp)
	}
	if free == "" {
		free = method
	}
	if ext, ok := c.prog.ExternFuncs[free]; ok {
		return c.checkFreeUFCS(free, free, ext.Params, ext.ReturnType, true, false, recv, args, sp)
	}
	if fn := c.prog.FuncByMangled[free]; fn != nil && !fn.IsMethod {
		return c.checkFreeUFCS(fn.Name, fn.MangledName, fn.Params, fn.ReturnType, false, false, recv, args, sp)
	}

	if hasParens {
		c.errorf("E0201", sp, fmt.Sprintf("no method `%s` found on type `%s`", method, rt.String()))
	} else {
		c.errorf("E0201", sp, fmt.Sprintf("type `%s` has no field or 0-arg method `%s`", rt.String(), method))
	}
	return &ErrorExpr{Type: ErrorType(), Span: sp}
}

func (c *checker) checkFreeUFCS(
	name, mangled string,
	params []*ParamDef,
	ret *Type,
	isExtern, isBuiltinRuntime bool,
	recv Expr,
	args []ast.CallArg,
	sp span.Span,
) Expr {
	if len(params) == 0 {
		c.errorf("E0201", sp, fmt.Sprintf("function `%s` takes 0 arguments and cannot be called via UFCS", name))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if len(args) != len(params)-1 {
		c.errorf("E0201", sp, fmt.Sprintf("function `%s` expects %d argument(s), got %d", name, len(params), len(args)+1))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	hirArgs := make([]Expr, len(params))
	argModes := make([]ParamMode, len(params))
	isViewProj := make([]bool, len(params))
	viewNames := make([]string, len(params))

	argModes[0] = params[0].Mode
	hirArgs[0], isViewProj[0], viewNames[0] = c.coerceCallArg(params[0].Type, recv, params[0].Mode, recv.ExprSpan())

	for i, a := range args {
		pd := params[i+1]
		am := convertParamMode(a.Mode)
		if am == ModeRead {
			if u, ok := a.Value.(*ast.UnaryExpr); ok && u.Op == ast.UnaryMove {
				am = ModeMove
			}
		}
		argModes[i+1] = am
		if am != pd.Mode {
			c.errorf("E0201", a.Span, fmt.Sprintf("argument %d mode mismatch in call to `%s`: expected `%s`, got `%s`",
				i+2, name, pd.Mode.String(), am.String()))
		}
		ae := c.checkExprVal(a.Value, pd.Type, true)
		hirArgs[i+1], isViewProj[i+1], viewNames[i+1] = c.coerceCallArg(pd.Type, ae, am, a.Span)
	}
	return &CallExpr{
		CalleeName:       name,
		CalleeMangled:    mangled,
		IsExtern:         isExtern,
		IsBuiltinRuntime: isBuiltinRuntime,
		Args:             hirArgs,
		ArgModes:         argModes,
		IsViewProjection: isViewProj,
		ViewNames:        viewNames,
		Type:             ret,
		Span:             sp,
	}
}

func (c *checker) checkBuiltinUFCS(recv Expr, method string, args []ast.CallArg, sp span.Span) Expr {
	rt := recv.ExprType()

	// Vector methods.
	if rt.Kind == TypeVec {
		switch method {
		case "store":
			if len(args) != 1 {
				c.errorf("E0201", sp, "`vec.store` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			am := convertParamMode(args[0].Mode)
			if am != ModeMut {
				c.errorf("E0201", args[0].Span, "`vec.store` argument must use `mut`")
			}
			dst := c.checkExprVal(args[0].Value, nil, true)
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
				c.errorf("E0201", args[0].Span, fmt.Sprintf("`%s.store` expects `[%d]%s` or `mut []%s`, got `%s`",
					rt.String(), rt.Len, rt.Elem.String(), rt.Elem.String(), dt.String()))
			}
			return &VecOpExpr{Op: VecStore, Receiver: recv, Args: []Expr{dst}, ArgModes: []ParamMode{am}, Type: VoidType(), Span: sp}

		case "swizzle_dyn":
			if len(args) != 1 {
				c.errorf("E0201", sp, "`vec.swizzle_dyn` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			idx := c.checkExprVal(args[0].Value, nil, true)
			it := idx.ExprType()
			if it.Kind != TypeError && (it.Kind != TypeVec || !it.Elem.IsInt() || it.Len != rt.Len) {
				c.errorf("E0201", args[0].Span, fmt.Sprintf("`%s.swizzle_dyn` expects integer index vector of length %d, got `%s`",
					rt.String(), rt.Len, it.String()))
			}
			return &VecOpExpr{Op: VecSwizzleDyn, Receiver: recv, Args: []Expr{idx}, ArgModes: []ParamMode{convertParamMode(args[0].Mode)}, Type: rt, Span: sp}

		case "eq", "ne", "lt", "le", "gt", "ge":
			if len(args) != 1 {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.%s` expects 1 argument", rt.String(), method))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			rhs := c.checkExprVal(args[0].Value, rt, true)
			rhs = c.unifyAssign(rt, rhs, args[0].Span)
			var op VecOpKind
			switch method {
			case "eq":
				op = VecEq
			case "ne":
				op = VecNe
			case "lt":
				op = VecLt
			case "le":
				op = VecLe
			case "gt":
				op = VecGt
			case "ge":
				op = VecGe
			}
			return &VecOpExpr{Op: op, Receiver: recv, Args: []Expr{rhs}, ArgModes: []ParamMode{convertParamMode(args[0].Mode)}, Type: VecMaskType(rt), Span: sp}

		case "min", "max":
			if len(args) != 1 {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.%s` expects 1 argument", rt.String(), method))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			rhs := c.checkExprVal(args[0].Value, rt, true)
			rhs = c.unifyAssign(rt, rhs, args[0].Span)
			op := VecMin
			if method == "max" {
				op = VecMax
			}
			return &VecOpExpr{Op: op, Receiver: recv, Args: []Expr{rhs}, ArgModes: []ParamMode{convertParamMode(args[0].Mode)}, Type: rt, Span: sp}

		case "clamp":
			if len(args) != 2 {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.clamp` expects 2 arguments (lo, hi)", rt.String()))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			lo := c.checkExprVal(args[0].Value, rt, true)
			lo = c.unifyAssign(rt, lo, args[0].Span)
			hi := c.checkExprVal(args[1].Value, rt, true)
			hi = c.unifyAssign(rt, hi, args[1].Span)
			return &VecOpExpr{Op: VecClamp, Receiver: recv, Args: []Expr{lo, hi}, ArgModes: []ParamMode{convertParamMode(args[0].Mode), convertParamMode(args[1].Mode)}, Type: rt, Span: sp}

		case "abs":
			if len(args) != 0 {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.abs` takes no arguments", rt.String()))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			if rt.Elem.Kind != TypeFloat && !(rt.Elem.Kind == TypeInt && rt.Elem.Signed) {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.abs` requires a signed integer or float vector", rt.String()))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			return &VecOpExpr{Op: VecAbs, Receiver: recv, Type: rt, Span: sp}

		case "select":
			if len(args) != 2 {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.select` expects 2 arguments (when_true, when_false)", rt.String()))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			if !rt.Elem.IsInt() {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.select` requires an integer mask vector receiver", rt.String()))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			a := c.checkExprVal(args[0].Value, nil, true)
			b := c.checkExprVal(args[1].Value, a.ExprType(), true)
			at := a.ExprType()
			b = c.unifyAssign(at, b, args[1].Span)
			if at.Kind != TypeError && (at.Kind != TypeVec || at.Len != rt.Len || at.Elem.BitWidth() != rt.Elem.BitWidth()) {
				c.errorf("E0201", args[0].Span, fmt.Sprintf("`%s.select` expects %d-lane vector of %d-bit elements, got `%s`",
					rt.String(), rt.Len, rt.Elem.BitWidth(), at.String()))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			return &VecOpExpr{Op: VecSelect, Receiver: recv, Args: []Expr{a, b}, ArgModes: []ParamMode{convertParamMode(args[0].Mode), convertParamMode(args[1].Mode)}, Type: at, Span: sp}

		case "any", "all":
			if len(args) != 0 {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.%s` takes no arguments", rt.String(), method))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			if !rt.Elem.IsInt() {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.%s` requires an integer vector", rt.String(), method))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			op := VecAny
			if method == "all" {
				op = VecAll
			}
			return &VecOpExpr{Op: op, Receiver: recv, Type: BoolType(), Span: sp}

		case "bitmask":
			if len(args) != 0 {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.bitmask` takes no arguments", rt.String()))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			if !rt.Elem.IsInt() {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.bitmask` requires an integer vector", rt.String()))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			return &VecOpExpr{Op: VecBitmask, Receiver: recv, Type: IntType(32, false), Span: sp}

		case "to_f32x4", "to_i32x4", "to_u32x4", "to_f64x2", "to_i64x2", "to_u64x2", "to_i16x8", "to_u16x8", "to_i8x16", "to_u8x16":
			if len(args) != 0 {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.%s` takes no arguments", rt.String(), method))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			dst, ok := parsePrimitiveType(method[3:])
			if !ok || dst.Kind != TypeVec || dst.Len != rt.Len {
				c.errorf("E0201", sp, fmt.Sprintf("cannot convert `%s` to `%s`: lane counts must match", rt.String(), method[3:]))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			if dst.Equal(rt) {
				return recv
			}
			return &VecOpExpr{Op: VecConvert, Receiver: recv, Type: dst, Span: sp}

		case "pack_u16_sat", "pack_i16_sat", "pack_u8_sat", "pack_i8_sat":
			if len(args) != 1 {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.%s` expects 1 argument (hi)", rt.String(), method))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			var op VecOpKind
			var dst *Type
			valid := false
			switch method {
			case "pack_u16_sat":
				op, dst = VecPackU16Sat, VecType(IntType(16, false), 8)
				valid = rt.Len == 4 && rt.Elem.IsInt() && rt.Elem.Width == 32
			case "pack_i16_sat":
				op, dst = VecPackI16Sat, VecType(IntType(16, true), 8)
				valid = rt.Len == 4 && rt.Elem.IsInt() && rt.Elem.Signed && rt.Elem.Width == 32
			case "pack_u8_sat":
				op, dst = VecPackU8Sat, VecType(IntType(8, false), 16)
				valid = rt.Len == 8 && rt.Elem.IsInt() && rt.Elem.Width == 16
			case "pack_i8_sat":
				op, dst = VecPackI8Sat, VecType(IntType(8, true), 16)
				valid = rt.Len == 8 && rt.Elem.IsInt() && rt.Elem.Signed && rt.Elem.Width == 16
			}
			if !valid {
				c.errorf("E0201", sp, fmt.Sprintf("invalid receiver `%s` for `%s`", rt.String(), method))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			hi := c.checkExprVal(args[0].Value, rt, true)
			hi = c.unifyAssign(rt, hi, args[0].Span)
			return &VecOpExpr{Op: op, Receiver: recv, Args: []Expr{hi}, ArgModes: []ParamMode{convertParamMode(args[0].Mode)}, Type: dst, Span: sp}

		case "widen_lo", "widen_hi":
			if len(args) != 0 {
				c.errorf("E0201", sp, fmt.Sprintf("`%s.%s` takes no arguments", rt.String(), method))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			var dst *Type
			switch rt.String() {
			case "u8x16":
				dst = VecType(IntType(16, false), 8)
			case "i8x16":
				dst = VecType(IntType(16, true), 8)
			case "u16x8":
				dst = VecType(IntType(32, false), 4)
			case "i16x8":
				dst = VecType(IntType(32, true), 4)
			case "u32x4":
				dst = VecType(IntType(64, false), 2)
			case "i32x4":
				dst = VecType(IntType(64, true), 2)
			case "f32x4":
				dst = VecType(FloatType(64), 2)
			default:
				c.errorf("E0201", sp, fmt.Sprintf("cannot widen `%s`", rt.String()))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			op := VecWidenLo
			if method == "widen_hi" {
				op = VecWidenHi
			}
			return &VecOpExpr{Op: op, Receiver: recv, Type: dst, Span: sp}
		}
	}

	if res := c.checkCopyMethod(recv, method, args, sp); res != nil {
		return res
	}
	if res := c.checkSliceBorrowMethod(recv, method, args, sp); res != nil {
		return res
	}

	// List[T] methods.
	if rt.Kind == TypeList {
		switch method {
		case "push":
			if len(args) != 1 {
				c.errorf("E0201", sp, "`List.push` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			am := convertParamMode(args[0].Mode)
			if am == ModeMut {
				c.errorf("E0201", args[0].Span, "`List.push` value cannot be passed with `mut`")
			}
			if !c.prog.IsCopy(rt.Elem) {
				am = ModeMove
			} else if am != ModeMove {
				am = ModeRead
			}
			val := c.checkExprVal(args[0].Value, rt.Elem, true)
			val = c.unifyAssign(rt.Elem, val, args[0].Span)
			return &CollOpExpr{Op: ListPush, TargetType: rt, Receiver: recv, Args: []Expr{val}, ArgModes: []ParamMode{am}, Type: VoidType(), Span: sp}
		case "pop":
			if len(args) != 0 {
				c.errorf("E0201", sp, "`List.pop` takes no arguments")
			}
			return &CollOpExpr{Op: ListPop, TargetType: rt, Receiver: recv, Type: OptionType(rt.Elem), Span: sp}
		case "len":
			if len(args) != 0 {
				c.errorf("E0201", sp, "`List.len` takes no arguments")
			}
			return &CollOpExpr{Op: ListLen, TargetType: rt, Receiver: recv, Type: UsizeType(), Span: sp}
		case "is_empty":
			if len(args) != 0 {
				c.errorf("E0201", sp, "`List.is_empty` takes no arguments")
			}
			return &CollOpExpr{Op: ListIsEmpty, TargetType: rt, Receiver: recv, Type: BoolType(), Span: sp}
		case "clear":
			if len(args) != 0 {
				c.errorf("E0201", sp, "`List.clear` takes no arguments")
			}
			return &CollOpExpr{Op: ListClear, TargetType: rt, Receiver: recv, Type: VoidType(), Span: sp}
		case "as_slice":
			if len(args) != 0 {
				c.errorf("E0201", sp, "`List.as_slice` takes no arguments")
			}
			return &CollOpExpr{Op: ListAsSlice, TargetType: rt, Receiver: recv, Type: SliceType(rt.Elem, false), Span: sp}
		}
	}

	// Map[K, V] methods.
	if rt.Kind == TypeMap {
		checkMapKey := func(a ast.CallArg, forSet bool) (Expr, ParamMode) {
			am := convertParamMode(a.Mode)
			if am == ModeMut {
				c.errorf("E0201", a.Span, "map key cannot be passed with `mut`")
			}
			e := c.checkExprVal(a.Value, rt.Key, true)
			et := e.ExprType()
			if rt.Key.Kind == TypeString && et.IsStringLike() {
				if forSet && et.Kind == TypeString {
					return e, ModeMove
				}
				return e, ModeRead
			}
			e = c.unifyAssign(rt.Key, e, a.Span)
			if forSet && !c.prog.IsCopy(rt.Key) {
				return e, ModeMove
			}
			return e, ModeRead
		}
		switch method {
		case "set":
			if len(args) != 2 {
				c.errorf("E0201", sp, "`Map.set(k, v)` expects 2 arguments")
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			k, km := checkMapKey(args[0], true)
			vm := convertParamMode(args[1].Mode)
			if vm == ModeMut {
				c.errorf("E0201", args[1].Span, "`Map.set` value cannot be passed with `mut`")
			}
			if !c.prog.IsCopy(rt.Val) {
				vm = ModeMove
			} else if vm != ModeMove {
				vm = ModeRead
			}
			v := c.checkExprVal(args[1].Value, rt.Val, true)
			v = c.unifyAssign(rt.Val, v, args[1].Span)
			return &CollOpExpr{Op: MapSet, TargetType: rt, Receiver: recv, Args: []Expr{k, v}, ArgModes: []ParamMode{km, vm}, Type: VoidType(), Span: sp}
		case "get":
			if len(args) != 1 {
				c.errorf("E0201", sp, "`Map.get(k)` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			k, km := checkMapKey(args[0], false)
			return &CollOpExpr{Op: MapGet, TargetType: rt, Receiver: recv, Args: []Expr{k}, ArgModes: []ParamMode{km}, Type: OptionType(rt.Val), Span: sp}
		case "has":
			if len(args) != 1 {
				c.errorf("E0201", sp, "`Map.has(k)` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			k, km := checkMapKey(args[0], false)
			return &CollOpExpr{Op: MapHas, TargetType: rt, Receiver: recv, Args: []Expr{k}, ArgModes: []ParamMode{km}, Type: BoolType(), Span: sp}
		case "remove":
			if len(args) != 1 {
				c.errorf("E0201", sp, "`Map.remove(k)` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			k, km := checkMapKey(args[0], false)
			return &CollOpExpr{Op: MapRemove, TargetType: rt, Receiver: recv, Args: []Expr{k}, ArgModes: []ParamMode{km}, Type: OptionType(rt.Val), Span: sp}
		case "len":
			if len(args) != 0 {
				c.errorf("E0201", sp, "`Map.len` takes no arguments")
			}
			return &CollOpExpr{Op: MapLen, TargetType: rt, Receiver: recv, Type: UsizeType(), Span: sp}
		case "clear":
			if len(args) != 0 {
				c.errorf("E0201", sp, "`Map.clear` takes no arguments")
			}
			return &CollOpExpr{Op: MapClear, TargetType: rt, Receiver: recv, Type: VoidType(), Span: sp}
		}
	}

	// String / Str methods.
	if rt.IsStringLike() {
		if res := c.checkStringMethod(recv, method, args, sp); res != nil {
			return res
		}
	}

	// Unaligned endian read/write on byte containers ([N]u8, []u8, mut []u8, List[u8]).
	if isByteContainer(rt) {
		if res := c.checkEndianMemMethod(recv, method, args, sp); res != nil {
			return res
		}
	}

	// Integer ALU / bit / sat helpers.
	if rt.IsInt() {
		switch method {
		case "alu_add", "alu_sub":
			return c.checkAluOp(method, recv, args, sp)
		case "rol", "ror":
			return c.checkBitsRotate(method, recv, args, sp)
		case "rcl", "rcr":
			return c.checkBitsRotateCarry(method, recv, args, sp)
		case "clz", "popcnt", "rev":
			return c.checkBitsUnary(method, recv, args, sp)
		case "sat_add", "sat_sub":
			return c.checkSatArithCall(method, recv, args, sp)
		case "bit":
			return c.checkBitTest(recv, args, sp)
		}
	}

	// Floating-point math UFCS helpers.
	if rt.IsFloat() {
		if res := c.checkMathCall(method, recv, args, sp); res != nil {
			return res
		}
	}

	return nil
}

func (c *checker) checkStringMethod(recv Expr, method string, args []ast.CallArg, sp span.Span) Expr {
	rt := recv.ExprType()
	requireMutString := func() {
		if rt.Kind != TypeString {
			c.errorf("E0201", sp, fmt.Sprintf("`.%s` requires mutable `String`, got `%s`", method, rt.String()))
		}
	}
	switch method {
	case "to_string":
		if len(args) != 0 {
			c.errorf("E0201", sp, "`.to_string` takes no arguments")
		}
		return &StringOpExpr{Op: StrToString, Receiver: recv, Type: StringType(), Span: sp}
	case "clone":
		if len(args) != 0 {
			c.errorf("E0201", sp, "`.clone` takes no arguments")
		}
		return &StringOpExpr{Op: StrClone, Receiver: recv, Type: StringType(), Span: sp}
	case "push_byte":
		requireMutString()
		if len(args) != 1 {
			c.errorf("E0201", sp, "`.push_byte(b)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		b := c.checkExprVal(args[0].Value, IntType(8, false), true)
		b = c.unifyAssign(IntType(8, false), b, args[0].Span)
		return &StringOpExpr{Op: StrPushByte, Receiver: recv, Args: []Expr{b}, ArgModes: []ParamMode{ModeRead}, Type: VoidType(), Span: sp}
	case "push_str":
		requireMutString()
		if len(args) != 1 {
			c.errorf("E0201", sp, "`.push_str(s)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		s := c.checkExprVal(args[0].Value, StrType(), true)
		if st := s.ExprType(); st.Kind != TypeError && !st.IsStringLike() {
			c.errorf("E0201", args[0].Span, fmt.Sprintf("`.push_str` expects `Str`, got `%s`", st.String()))
		}
		return &StringOpExpr{Op: StrPushStr, Receiver: recv, Args: []Expr{s}, ArgModes: []ParamMode{ModeRead}, Type: VoidType(), Span: sp}
	case "push_string":
		requireMutString()
		if len(args) != 1 {
			c.errorf("E0201", sp, "`.push_string(other)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		o := c.checkExprVal(args[0].Value, nil, true)
		if ot := o.ExprType(); ot.Kind != TypeError && !ot.IsStringLike() {
			c.errorf("E0201", args[0].Span, fmt.Sprintf("`.push_string` expects `String` or `Str`, got `%s`", ot.String()))
		}
		return &StringOpExpr{Op: StrPushString, Receiver: recv, Args: []Expr{o}, ArgModes: []ParamMode{ModeRead}, Type: VoidType(), Span: sp}
	case "push_u64":
		requireMutString()
		if len(args) != 1 {
			c.errorf("E0201", sp, "`.push_u64(n)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		n := c.checkExprVal(args[0].Value, IntType(64, false), true)
		n = c.unifyAssign(IntType(64, false), n, args[0].Span)
		return &StringOpExpr{Op: StrPushU64, Receiver: recv, Args: []Expr{n}, ArgModes: []ParamMode{ModeRead}, Type: VoidType(), Span: sp}
	case "push_i64":
		requireMutString()
		if len(args) != 1 {
			c.errorf("E0201", sp, "`.push_i64(n)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		n := c.checkExprVal(args[0].Value, IntType(64, true), true)
		n = c.unifyAssign(IntType(64, true), n, args[0].Span)
		return &StringOpExpr{Op: StrPushI64, Receiver: recv, Args: []Expr{n}, ArgModes: []ParamMode{ModeRead}, Type: VoidType(), Span: sp}
	case "push_hex":
		requireMutString()
		if len(args) != 1 {
			c.errorf("E0201", sp, "`.push_hex(n)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		n := c.checkExprVal(args[0].Value, IntType(64, false), true)
		n = c.unifyAssign(IntType(64, false), n, args[0].Span)
		return &StringOpExpr{Op: StrPushHex, Receiver: recv, Args: []Expr{n}, ArgModes: []ParamMode{ModeRead}, Type: VoidType(), Span: sp}
	case "len":
		if len(args) != 0 {
			c.errorf("E0201", sp, "`.len` takes no arguments")
		}
		return &StringOpExpr{Op: StrLen, Receiver: recv, Type: UsizeType(), Span: sp}
	case "is_empty":
		if len(args) != 0 {
			c.errorf("E0201", sp, "`.is_empty` takes no arguments")
		}
		return &StringOpExpr{Op: StrIsEmpty, Receiver: recv, Type: BoolType(), Span: sp}
	case "byte_at":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`.byte_at(i)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		idx := c.checkExprVal(args[0].Value, UsizeType(), true)
		if it := idx.ExprType(); it.Kind != TypeError && !it.IsUnsignedInt() {
			c.errorf("E0201", args[0].Span, fmt.Sprintf("`.byte_at` index must be an unsigned integer, got `%s`", it.String()))
		}
		return &StringOpExpr{Op: StrByteAt, Receiver: recv, Args: []Expr{idx}, ArgModes: []ParamMode{ModeRead}, Type: IntType(8, false), Span: sp}
	case "as_bytes":
		if len(args) != 0 {
			c.errorf("E0201", sp, "`.as_bytes` takes no arguments")
		}
		return &StringOpExpr{Op: StrAsBytes, Receiver: recv, Type: SliceType(IntType(8, false), false), Span: sp}
	case "cstr":
		if rt.Kind != TypeString {
			c.errorf("E0201", sp, fmt.Sprintf("`.cstr` requires `String`, got `%s`", rt.String()))
		}
		if len(args) != 0 {
			c.errorf("E0201", sp, "`.cstr` takes no arguments")
		}
		return &StringOpExpr{Op: StrCStr, Receiver: recv, Type: PtrType(IntType(8, false), false), Span: sp}
	case "eq":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`.eq(other)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		o := c.checkExprVal(args[0].Value, nil, true)
		if ot := o.ExprType(); ot.Kind != TypeError && !ot.IsStringLike() {
			c.errorf("E0201", args[0].Span, fmt.Sprintf("`.eq` expects `String` or `Str`, got `%s`", ot.String()))
		}
		return &StringOpExpr{Op: StrEq, Receiver: recv, Args: []Expr{o}, ArgModes: []ParamMode{ModeRead}, Type: BoolType(), Span: sp}
	case "eq_str":
		if len(args) != 1 {
			c.errorf("E0201", sp, "`.eq_str(lit)` expects 1 argument")
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		o := c.checkExprVal(args[0].Value, StrType(), true)
		if ot := o.ExprType(); ot.Kind != TypeError && !ot.IsStringLike() {
			c.errorf("E0201", args[0].Span, fmt.Sprintf("`.eq_str` expects `Str`, got `%s`", ot.String()))
		}
		return &StringOpExpr{Op: StrEqStr, Receiver: recv, Args: []Expr{o}, ArgModes: []ParamMode{ModeRead}, Type: BoolType(), Span: sp}
	case "clear":
		requireMutString()
		if len(args) != 0 {
			c.errorf("E0201", sp, "`.clear` takes no arguments")
		}
		return &StringOpExpr{Op: StrClear, Receiver: recv, Type: VoidType(), Span: sp}
	}
	return nil
}

func isByteContainer(t *Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case TypeArray, TypeSlice, TypeList:
		return t.Elem != nil && t.Elem.Kind == TypeInt && !t.Elem.Signed && t.Elem.Width == 8
	default:
		return false
	}
}

// checkCopyMethod checks the explicit copies of plain data: `value.clone`,
// `dst.copy_from(src)` and `s.copy_within(from, to, count)`.
func (c *checker) checkCopyMethod(recv Expr, method string, args []ast.CallArg, sp span.Span) Expr {
	rt := recv.ExprType()
	isSeq := rt.Kind == TypeArray || rt.Kind == TypeSlice
	want := 0
	switch {
	case method == "clone" && (rt.Kind == TypeArray || rt.Kind == TypeStruct):
	case method == "copy_from" && isSeq:
		want = 1
	case method == "copy_within" && isSeq:
		want = 3
	default:
		return nil
	}
	if len(args) != want {
		c.errorf("E0201", sp, fmt.Sprintf("`.%s` expects %d argument(s), got %d", method, want, len(args)))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	data := rt
	if method != "clone" {
		data = rt.Elem
	}
	if !data.IsPlainData(c.prog) {
		c.errorf("E0201", sp, fmt.Sprintf("`.%s` cannot copy `%s`, which owns memory or is `@noncopy`", method, data.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	if method == "clone" {
		return &CollOpExpr{Op: ValueClone, TargetType: rt, Receiver: recv, Type: rt, Span: sp}
	}
	if sr, ok := recv.(*SliceRangeExpr); ok && sr.Target.ExprType().Kind == TypeArray && c.isMutableLValue(sr.Target) {
		// `a[lo..<hi].copy_from(src)` borrows `a` mutably without a `mut []T` binding
		cp := *sr
		cp.Type = SliceType(rt.Elem, true)
		recv, rt = &cp, cp.Type
	}
	if (rt.Kind == TypeSlice && !rt.Mutable) || (rt.Kind == TypeArray && !c.isMutableLValue(recv)) {
		c.errorf("E0201", sp, fmt.Sprintf("cannot call `.%s` on immutable `%s`", method, rt.String()))
	}
	if method == "copy_within" {
		vals := make([]Expr, len(args))
		for i, a := range args {
			vals[i] = c.unifyAssign(UsizeType(), c.checkExprVal(a.Value, UsizeType(), true), a.Span)
		}
		return &CollOpExpr{Op: SliceCopyWithin, TargetType: rt, Receiver: recv, Args: vals, ArgModes: make([]ParamMode, len(vals)), Type: VoidType(), Span: sp}
	}
	srcType := rt
	if rt.Kind == TypeSlice {
		srcType = SliceType(rt.Elem, false)
	}
	src := c.checkExprVal(args[0].Value, srcType, true)
	st := src.ExprType()
	if st.Kind == TypeError {
		return src
	}
	if (st.Kind != TypeArray && st.Kind != TypeSlice) || !st.Elem.Equal(rt.Elem) || convertParamMode(args[0].Mode) != ModeRead {
		c.errorf("E0201", args[0].Span, fmt.Sprintf("`.copy_from` expects an array or a slice of `%s`, got `%s`", rt.Elem.String(), st.String()))
	} else if st.Kind == TypeArray && rt.Kind == TypeArray && st.Len != rt.Len {
		c.errorf("E0201", args[0].Span, fmt.Sprintf("`.copy_from` needs equal lengths: `%s` from `%s`", rt.String(), st.String()))
	}
	return &CollOpExpr{Op: SliceCopyFrom, TargetType: rt, Receiver: recv, Args: []Expr{src}, ArgModes: []ParamMode{ModeRead}, Type: VoidType(), Span: sp}
}

func (c *checker) viewHasMutField(vd *ViewDef) bool {
	if vd == nil {
		return false
	}
	for _, fname := range vd.Order {
		if vf := vd.Fields[fname]; vf != nil && vf.Mode == ModeMut {
			return true
		}
	}
	return false
}

// checkSliceBorrowMethod checks `split_at`, `split_at_mut`, `swap_at`, and
// endian reinterpret views (`.as_u16le`..`.as_u64be` and `_mut` variants).
func (c *checker) checkSliceBorrowMethod(recv Expr, method string, args []ast.CallArg, sp span.Span) Expr {
	rt := recv.ExprType()
	isSeq := rt.Kind == TypeArray || rt.Kind == TypeSlice
	if !isSeq {
		return nil
	}

	switch method {
	case "split_at", "split_at_mut":
		if len(args) != 1 {
			c.errorf("E0201", sp, fmt.Sprintf("`.%s(mid)` expects 1 argument, got %d", method, len(args)))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		isMut := method == "split_at_mut"
		if isMut {
			if sr, ok := recv.(*SliceRangeExpr); ok && sr.Target.ExprType().Kind == TypeArray && c.isMutableLValue(sr.Target) {
				cp := *sr
				cp.Type = SliceType(rt.Elem, true)
				recv, rt = &cp, cp.Type
			}
			if (rt.Kind == TypeSlice && !rt.Mutable) || (rt.Kind == TypeArray && !c.isMutableLValue(recv)) {
				c.errorf("E0201", sp, fmt.Sprintf("cannot call `.split_at_mut` on immutable `%s`", rt.String()))
			}
		}
		mid := c.unifyAssign(UsizeType(), c.checkExprVal(args[0].Value, UsizeType(), true), args[0].Span)
		st := SliceType(rt.Elem, isMut)
		op := SliceSplitAt
		if isMut {
			op = SliceSplitAtMut
		}
		return &CollOpExpr{
			Op:         op,
			TargetType: rt,
			Receiver:   recv,
			Args:       []Expr{mid},
			ArgModes:   []ParamMode{ModeRead},
			Type:       TupleType([]*Type{st, st}),
			Span:       sp,
		}

	case "swap_at":
		if len(args) != 2 {
			c.errorf("E0201", sp, fmt.Sprintf("`.swap_at(i, j)` expects 2 arguments, got %d", len(args)))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		if sr, ok := recv.(*SliceRangeExpr); ok && sr.Target.ExprType().Kind == TypeArray && c.isMutableLValue(sr.Target) {
			cp := *sr
			cp.Type = SliceType(rt.Elem, true)
			recv, rt = &cp, cp.Type
		}
		if (rt.Kind == TypeSlice && !rt.Mutable) || (rt.Kind == TypeArray && !c.isMutableLValue(recv)) {
			c.errorf("E0201", sp, fmt.Sprintf("cannot call `.swap_at` on immutable `%s`", rt.String()))
		}
		iArg := c.unifyAssign(UsizeType(), c.checkExprVal(args[0].Value, UsizeType(), true), args[0].Span)
		jArg := c.unifyAssign(UsizeType(), c.checkExprVal(args[1].Value, UsizeType(), true), args[1].Span)
		return &CollOpExpr{
			Op:         SliceSwapAt,
			TargetType: rt,
			Receiver:   recv,
			Args:       []Expr{iArg, jArg},
			ArgModes:   []ParamMode{ModeRead, ModeRead},
			Type:       VoidType(),
			Span:       sp,
		}
	}

	// Endian reinterpret views on byte slices/arrays: `.as_u16le`, `.as_u16le_mut`, etc.
	if rt.Elem != nil && rt.Elem.Kind == TypeInt && !rt.Elem.Signed && rt.Elem.Width == 8 && strings.HasPrefix(method, "as_") {
		spec := strings.TrimPrefix(method, "as_")
		isMut := false
		if strings.HasSuffix(spec, "_mut") {
			isMut = true
			spec = strings.TrimSuffix(spec, "_mut")
		}
		var elem *Type
		switch spec {
		case "u16le":
			elem = EndianType(16, false, false)
		case "u16be":
			elem = EndianType(16, false, true)
		case "u32le":
			elem = EndianType(32, false, false)
		case "u32be":
			elem = EndianType(32, false, true)
		case "u64le":
			elem = EndianType(64, false, false)
		case "u64be":
			elem = EndianType(64, false, true)
		case "i16le":
			elem = EndianType(16, true, false)
		case "i16be":
			elem = EndianType(16, true, true)
		case "i32le":
			elem = EndianType(32, true, false)
		case "i32be":
			elem = EndianType(32, true, true)
		case "i64le":
			elem = EndianType(64, true, false)
		case "i64be":
			elem = EndianType(64, true, true)
		}
		if elem != nil {
			if len(args) != 0 {
				c.errorf("E0201", sp, fmt.Sprintf("`.%s` takes no arguments, got %d", method, len(args)))
				return &ErrorExpr{Type: ErrorType(), Span: sp}
			}
			if isMut {
				if sr, ok := recv.(*SliceRangeExpr); ok && sr.Target.ExprType().Kind == TypeArray && c.isMutableLValue(sr.Target) {
					cp := *sr
					cp.Type = SliceType(rt.Elem, true)
					recv, rt = &cp, cp.Type
				}
				if (rt.Kind == TypeSlice && !rt.Mutable) || (rt.Kind == TypeArray && !c.isMutableLValue(recv)) {
					c.errorf("E0201", sp, fmt.Sprintf("cannot call `.%s` on immutable `%s`", method, rt.String()))
				}
			}
			return &CollOpExpr{
				Op:         SliceAsEndian,
				TargetType: rt,
				Receiver:   recv,
				Type:       SliceType(elem, isMut),
				Span:       sp,
			}
		}
	}
	return nil
}

func (c *checker) checkEndianMemMethod(recv Expr, method string, args []ast.CallArg, sp span.Span) Expr {
	var op EndianMemOpKind
	var valWidth uint8
	isWrite := false
	switch method {
	case "read_u16le":
		op, valWidth = MemReadU16LE, 16
	case "read_u32le":
		op, valWidth = MemReadU32LE, 32
	case "read_u16be":
		op, valWidth = MemReadU16BE, 16
	case "read_u32be":
		op, valWidth = MemReadU32BE, 32
	case "write_u16le":
		op, valWidth, isWrite = MemWriteU16LE, 16, true
	case "write_u32le":
		op, valWidth, isWrite = MemWriteU32LE, 32, true
	case "write_u16be":
		op, valWidth, isWrite = MemWriteU16BE, 16, true
	case "write_u32be":
		op, valWidth, isWrite = MemWriteU32BE, 32, true
	default:
		return nil
	}

	if !isWrite {
		if len(args) != 1 {
			c.errorf("E0201", sp, fmt.Sprintf("`.%s(off)` expects 1 argument", method))
			return &ErrorExpr{Type: ErrorType(), Span: sp}
		}
		off := c.checkExprVal(args[0].Value, UsizeType(), true)
		if ot := off.ExprType(); ot.Kind != TypeError && !ot.IsUnsignedInt() {
			c.errorf("E0201", args[0].Span, fmt.Sprintf("`.%s` offset must be an unsigned integer, got `%s`", method, ot.String()))
		}
		return &EndianMemOpExpr{Op: op, Receiver: recv, Args: []Expr{off}, Type: IntType(valWidth, false), Span: sp}
	}

	// Write requires mutable container.
	rt := recv.ExprType()
	if rt.Kind == TypeSlice && !rt.Mutable {
		c.errorf("E0201", sp, fmt.Sprintf("cannot call `.%s` on immutable slice `[]u8`", method))
	} else if (rt.Kind == TypeArray || rt.Kind == TypeList) && c.isLValue(recv) && !c.isMutableLValue(recv) {
		c.errorf("E0201", sp, fmt.Sprintf("cannot call `.%s` on immutable container", method))
	}
	if len(args) != 2 {
		c.errorf("E0201", sp, fmt.Sprintf("`.%s(off, v)` expects 2 arguments", method))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	off := c.checkExprVal(args[0].Value, UsizeType(), true)
	if ot := off.ExprType(); ot.Kind != TypeError && !ot.IsUnsignedInt() {
		c.errorf("E0201", args[0].Span, fmt.Sprintf("`.%s` offset must be an unsigned integer, got `%s`", method, ot.String()))
	}
	vt := IntType(valWidth, false)
	val := c.checkExprVal(args[1].Value, vt, true)
	val = c.unifyAssign(vt, val, args[1].Span)
	return &EndianMemOpExpr{Op: op, Receiver: recv, Args: []Expr{off, val}, Type: VoidType(), Span: sp}
}

func (c *checker) checkTypeAssoc(e *ast.TypeAssocExpr) Expr {
	// Generic struct associated call: e.g. `Arena[u32].new` or `gpu.Ring[GpuPrim].new`.
	if nt, ok := e.Type.(*ast.NamedType); ok && len(nt.TypeArgs) > 0 && c.genericStructs[c.resolvePkgSymbol(nt.Name)] != nil {
		ntCopy := *nt
		ntCopy.Name = c.resolvePkgSymbol(nt.Name)
		t := c.resolveType(&ntCopy)
		if t.Kind == TypeError {
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if meta := c.structInstMeta[t.Name]; meta != nil {
			if gm := c.genericStructMethods[meta.templateName]; gm != nil {
				if tpl := gm[e.Member]; tpl != nil {
					return c.checkGenericCall(tpl, nil, ModeRead, t.Name, meta.subst, e.Args, e.Span)
				}
			}
		}
		c.errorf("E0201", e.Span, fmt.Sprintf("type `%s` has no associated function `%s`", t.String(), e.Member))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}

	t := c.resolveType(e.Type)
	if t.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}

	switch t.Kind {
	case TypeEndian:
		if e.Member == "from" {
			return c.checkEndianFrom(t, e.Args, e.Span)
		}
	case TypeVec:
		switch e.Member {
		case "splat":
			if len(e.Args) != 1 {
				c.errorf("E0201", e.Span, "`vec.splat` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			val := c.checkExprVal(e.Args[0].Value, t.Elem, true)
			val = c.unifyAssign(t.Elem, val, e.Args[0].Span)
			return &VecOpExpr{Op: VecSplat, Args: []Expr{val}, ArgModes: []ParamMode{convertParamMode(e.Args[0].Mode)}, Type: t, Span: e.Span}
		case "load":
			if len(e.Args) != 1 {
				c.errorf("E0201", e.Span, "`vec.load` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			src := c.checkExprVal(e.Args[0].Value, nil, true)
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
				c.errorf("E0201", e.Args[0].Span, fmt.Sprintf("`%s.load` expects `[%d]%s` or `[]%s`, got `%s`",
					t.String(), t.Len, t.Elem.String(), t.Elem.String(), st.String()))
			}
			return &VecOpExpr{Op: VecLoad, Args: []Expr{src}, ArgModes: []ParamMode{convertParamMode(e.Args[0].Mode)}, Type: t, Span: e.Span}
		}
	case TypeOwn:
		if e.Member == "new" {
			if len(e.Args) != 1 {
				c.errorf("E0201", e.Span, "`Own[T].new(val)` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			val := c.checkExprVal(e.Args[0].Value, t.Elem, true)
			val = c.unifyAssign(t.Elem, val, e.Args[0].Span)
			return &BuiltinExpr{Name: "own_new", Args: []Expr{val}, Type: t, Span: e.Span}
		}
	case TypeList:
		switch e.Member {
		case "new":
			if len(e.Args) != 0 {
				c.errorf("E0201", e.Span, "`List[T].new` takes no arguments")
			}
			return &CollOpExpr{Op: ListNew, TargetType: t, Type: t, Span: e.Span}
		case "with_cap":
			if len(e.Args) != 1 {
				c.errorf("E0201", e.Span, "`List[T].with_cap(n)` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			capE := c.checkExprVal(e.Args[0].Value, UsizeType(), true)
			if ct := capE.ExprType(); ct.Kind != TypeError && !ct.IsUnsignedInt() {
				c.errorf("E0201", e.Args[0].Span, fmt.Sprintf("`List[T].with_cap` expects unsigned integer, got `%s`", ct.String()))
			}
			return &CollOpExpr{Op: ListWithCap, TargetType: t, Args: []Expr{capE}, ArgModes: []ParamMode{ModeRead}, Type: t, Span: e.Span}
		}
	case TypeMap:
		if e.Member == "new" {
			if len(e.Args) != 0 {
				c.errorf("E0201", e.Span, "`Map[K, V].new` takes no arguments")
			}
			return &CollOpExpr{Op: MapNew, TargetType: t, Type: t, Span: e.Span}
		}
	case TypeString:
		switch e.Member {
		case "new":
			if len(e.Args) != 0 {
				c.errorf("E0201", e.Span, "`String.new` takes no arguments")
			}
			return &StringOpExpr{Op: StrNew, Type: StringType(), Span: e.Span}
		case "from":
			if len(e.Args) != 1 {
				c.errorf("E0201", e.Span, "`String.from(lit)` expects 1 argument")
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			lit := c.checkExprVal(e.Args[0].Value, StrType(), true)
			if lt := lit.ExprType(); lt.Kind != TypeError && !lt.IsStringLike() {
				c.errorf("E0201", e.Args[0].Span, fmt.Sprintf("`String.from` expects `Str` or `String`, got `%s`", lt.String()))
			}
			return &StringOpExpr{Op: StrFrom, Args: []Expr{lit}, ArgModes: []ParamMode{ModeRead}, Type: StringType(), Span: e.Span}
		case "from_slice":
			if len(e.Args) != 3 {
				c.errorf("E0201", e.Span, "`String.from_slice(s, lo, hi)` expects 3 arguments")
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			s := c.checkExprVal(e.Args[0].Value, nil, true)
			if st := s.ExprType(); st.Kind != TypeError && !st.IsStringLike() {
				c.errorf("E0201", e.Args[0].Span, fmt.Sprintf("`String.from_slice` expects `String` or `Str`, got `%s`", st.String()))
			}
			lo := c.checkExprVal(e.Args[1].Value, UsizeType(), true)
			hi := c.checkExprVal(e.Args[2].Value, UsizeType(), true)
			if lt := lo.ExprType(); lt.Kind != TypeError && !lt.IsUnsignedInt() {
				c.errorf("E0201", e.Args[1].Span, fmt.Sprintf("`String.from_slice` start index must be unsigned integer, got `%s`", lt.String()))
			}
			if ht := hi.ExprType(); ht.Kind != TypeError && !ht.IsUnsignedInt() {
				c.errorf("E0201", e.Args[2].Span, fmt.Sprintf("`String.from_slice` end index must be unsigned integer, got `%s`", ht.String()))
			}
			return &StringOpExpr{Op: StrFromSlice, Args: []Expr{s, lo, hi}, ArgModes: []ParamMode{ModeRead, ModeRead, ModeRead}, Type: StringType(), Span: e.Span}
		}
	}

	if ownerName := methodOwnerName(t); ownerName != "" {
		if fn := c.prog.LookupMethod(ownerName, e.Member); fn != nil {
			return c.checkConcreteCall(fn.Name, fn.MangledName, fn.Params, fn.ReturnType, nil, ModeRead, false, false, false, e.Args, e.Span)
		}
	}

	c.errorf("E0201", e.Span, fmt.Sprintf("type `%s` has no associated function `%s`", t.String(), e.Member))
	return &ErrorExpr{Type: ErrorType(), Span: e.Span}
}

func (c *checker) checkEndianFrom(endianType *Type, args []ast.CallArg, sp span.Span) Expr {
	if len(args) != 1 {
		c.errorf("E0201", sp, fmt.Sprintf("`%s.from` expects 1 argument", endianType.String()))
		return &ErrorExpr{Type: ErrorType(), Span: sp}
	}
	native := endianType.NativeInt()
	val := c.checkExprVal(args[0].Value, native, true)
	val = c.unifyAssign(native, val, args[0].Span)
	return &ConvertExpr{Kind: ConvertEndianFrom, TargetType: endianType, Src: val, Type: endianType, Span: sp}
}

// --- Fields, Pointer Fields, Indexing, Slicing, Tuples, Cascade ---

func (c *checker) checkField(e *ast.FieldExpr, expected *Type) Expr {
	if name, targs, ok := c.genericBase(e.Target); ok && c.isGenericType(name) {
		return c.checkTypeAssoc(&ast.TypeAssocExpr{
			Type:   &ast.NamedType{Name: name, TypeArgs: targs, Span: e.Target.NodeSpan()},
			Member: e.Field,
			Span:   e.Span,
		})
	}
	if fe, ok := e.Target.(*ast.FieldExpr); ok {
		if id, ok2 := fe.Target.(*ast.IdentExpr); ok2 && c.scope.lookup(id.Name) == nil && c.prog.Consts[id.Name] == nil {
			qname := c.resolvePkgSymbol(id.Name + "." + fe.Field)
			if qname != id.Name+"."+fe.Field {
				if ed := c.prog.Enums[qname]; ed != nil {
					vd := ed.VariantMap[e.Field]
					if vd == nil {
						c.errorf("E0201", e.Span, fmt.Sprintf("enum `%s` has no variant `%s`", ed.Name, e.Field))
						return &ErrorExpr{Type: ErrorType(), Span: e.Span}
					}
					if ed.HasPayloads {
						return &EnumCtorExpr{EnumName: ed.Name, VariantName: vd.Name, Tag: vd.Tag, Type: EnumType(ed.Name), Span: e.Span}
					}
					return &EnumLitExpr{EnumName: ed.Name, VariantName: vd.Name, Value: vd.Value, Type: EnumType(ed.Name), Span: e.Span}
				}
				if fn := c.prog.LookupMethod(qname, e.Field); fn != nil {
					return c.checkConcreteCall(fn.Name, fn.MangledName, fn.Params, fn.ReturnType, nil, ModeRead, false, false, false, nil, e.Span)
				}
			}
		}
	}
	if id, ok := e.Target.(*ast.IdentExpr); ok && c.scope.lookup(id.Name) == nil && c.prog.Consts[id.Name] == nil {
		qname := c.resolvePkgSymbol(id.Name + "." + e.Field)
		if qname != id.Name+"."+e.Field {
			if c.isFreeFunc(qname) {
				c.errorf("E0201", e.Span, fmt.Sprintf("`%s.%s` is a function; call it with `%s.%s()`", id.Name, e.Field, id.Name, e.Field))
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
		}
		if ed := c.prog.Enums[id.Name]; ed != nil {
			vd := ed.VariantMap[e.Field]
			if vd == nil {
				c.errorf("E0201", e.Span, fmt.Sprintf("enum `%s` has no variant `%s`", ed.Name, e.Field))
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
			if ed.HasPayloads {
				if len(vd.Payloads) > 0 {
					c.errorf("E0201", e.Span, fmt.Sprintf("enum variant `%s.%s` requires %d payload argument(s)", ed.Name, e.Field, len(vd.Payloads)))
					return &ErrorExpr{Type: ErrorType(), Span: e.Span}
				}
				return &EnumCtorExpr{
					EnumName:    ed.Name,
					VariantName: vd.Name,
					Tag:         vd.Tag,
					Type:        EnumType(ed.Name),
					Span:        e.Span,
				}
			}
			return &EnumLitExpr{
				EnumName:    ed.Name,
				VariantName: vd.Name,
				Value:       vd.Value,
				Type:        EnumType(ed.Name),
				Span:        e.Span,
			}
		}
		if id.Name == "os" && e.Field == "argc" {
			return &OsOpExpr{Op: OsArgc, Type: UsizeType(), Span: e.Span}
		}
		if id.Name == "os" && e.Field == "pid" {
			return &OsOpExpr{Op: OsPid, Type: IntType(64, false), Span: e.Span}
		}
	}

	target := c.checkExprVal(e.Target, nil, true)
	tt := target.ExprType()
	if tt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}

	// Step 1: Direct struct/bitstruct/view field (`bitstruct.raw` included).
	if fe := c.lookupDirectField(target, e.Field, e.Span); fe != nil {
		return fe
	}
	if tt.Kind == TypeSlice && e.Field == "len" {
		return &BuiltinExpr{Name: "slice_len", Args: []Expr{target}, Type: UsizeType(), Span: e.Span}
	}
	if tt.Kind == TypeArray && e.Field == "len" {
		return &IntLitExpr{Value: tt.Len, Type: UsizeType(), Span: e.Span}
	}

	// Raw pointer field access via `.` is forbidden; suggest `->`.
	if tt.Kind == TypePtr {
		if tt.Elem != nil && (tt.Elem.Kind == TypeStruct || tt.Elem.Kind == TypeBitStruct) {
			if (tt.Elem.Kind == TypeStruct && c.prog.Structs[tt.Elem.Name] != nil && c.prog.Structs[tt.Elem.Name].Fields[e.Field] != nil) ||
				(tt.Elem.Kind == TypeBitStruct && (e.Field == "raw" || (c.prog.BitStructs[tt.Elem.Name] != nil && c.prog.BitStructs[tt.Elem.Name].Fields[e.Field] != nil))) {
				c.errorf("E0201", e.Span, fmt.Sprintf("use `->` instead of `.` for raw pointer field access (`ptr->%s`)", e.Field))
				return &ErrorExpr{Type: ErrorType(), Span: e.Span}
			}
		}
	}

	// Steps 2..5: 0-arg conversion, method, built-in UFCS helper, or free function.
	return c.resolveUFCSCall(target, e.Field, e.Free, nil, false, e.Span)
}

func (c *checker) lookupDirectField(target Expr, field string, sp span.Span) *FieldExpr {
	tt := target.ExprType()
	switch tt.Kind {
	case TypeStruct:
		sd := c.prog.Structs[tt.Name]
		if sd == nil {
			return nil
		}
		fd := sd.Fields[field]
		if fd == nil {
			return nil
		}
		return &FieldExpr{Target: target, Field: field, Type: fd.Type, Span: sp}
	case TypeBitStruct:
		bs := c.prog.BitStructs[tt.Name]
		if bs == nil {
			return nil
		}
		if field == "raw" {
			return &FieldExpr{Target: target, Field: "raw", IsRaw: true, Type: bs.UnderlyingType, Span: sp}
		}
		bf := bs.Fields[field]
		if bf == nil {
			return nil
		}
		return &FieldExpr{Target: target, Field: field, IsBitField: true, BitField: bf, Type: bf.Type, Span: sp}
	case TypeView:
		vd := c.prog.Views[tt.Name]
		if vd == nil {
			return nil
		}
		vf := vd.Fields[field]
		if vf == nil {
			return nil
		}
		return &FieldExpr{Target: target, Field: field, IsViewField: true, ViewField: vf, Type: vf.AccessType(), Span: sp}
	case TypeOwn:
		if tt.Elem != nil && (tt.Elem.Kind == TypeStruct || tt.Elem.Kind == TypeBitStruct) {
			deref := &UnaryExpr{Op: UnaryDeref, Operand: target, Type: tt.Elem, Span: sp}
			return c.lookupDirectField(deref, field, sp)
		}
		return nil
	default:
		return nil
	}
}

func (c *checker) checkPtrField(e *ast.PtrFieldExpr) Expr {
	ptr := c.checkExprVal(e.Ptr, nil, true)
	pt := ptr.ExprType()
	if pt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	if pt.Kind != TypePtr {
		c.errorf("E0201", e.Span, fmt.Sprintf("cannot use `->` on non-pointer type `%s`", pt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	elem := pt.Elem
	if elem == nil || elem.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	// NOTE: Do NOT emit E0308 here; internal/borrowck enforces unsafe boundaries.
	switch elem.Kind {
	case TypeStruct:
		sd := c.prog.Structs[elem.Name]
		if sd == nil {
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		fd := sd.Fields[e.Field]
		if fd == nil {
			c.errorf("E0201", e.Span, fmt.Sprintf("struct `%s` has no field `%s`", elem.Name, e.Field))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &PtrFieldExpr{Ptr: ptr, Field: e.Field, Type: fd.Type, Span: e.Span}
	case TypeBitStruct:
		bs := c.prog.BitStructs[elem.Name]
		if bs == nil {
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		if e.Field == "raw" {
			return &PtrFieldExpr{Ptr: ptr, Field: "raw", IsRaw: true, Type: bs.UnderlyingType, Span: e.Span}
		}
		bf := bs.Fields[e.Field]
		if bf == nil {
			c.errorf("E0201", e.Span, fmt.Sprintf("bitstruct `%s` has no field `%s`", elem.Name, e.Field))
			return &ErrorExpr{Type: ErrorType(), Span: e.Span}
		}
		return &PtrFieldExpr{Ptr: ptr, Field: e.Field, IsBitField: true, BitField: bf, Type: bf.Type, Span: e.Span}
	default:
		c.errorf("E0201", e.Span, fmt.Sprintf("type `%s` has no field `%s`", elem.String(), e.Field))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
}

func (c *checker) checkIndex(e *ast.IndexExpr) Expr {
	if name, _, ok := c.genericBase(e); ok && c.isGenericName(name) {
		c.errorGenericValue(name, e.Span)
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	target := c.checkExprVal(e.Target, nil, true)
	tt := target.ExprType()
	if tt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	switch tt.Kind {
	case TypeArray, TypeSlice, TypePtr, TypeList:
		idx := c.checkExprVal(e.Index, nil, true)
		it := idx.ExprType()
		if it.Kind != TypeError && !it.IsUnsignedInt() {
			c.errorf("E0201", e.Index.NodeSpan(), fmt.Sprintf("index must be an unsigned integer, got `%s`", it.String()))
		} else if tt.Kind == TypeArray {
			if v, ok := c.evalConstInt(e.Index); ok && (v < 0 || uint64(v) >= tt.Len) {
				c.errorf("E0201", e.Index.NodeSpan(), fmt.Sprintf("array index %d out of bounds for array of length %d", v, tt.Len))
			}
		}
		return &IndexExpr{Target: target, Index: idx, IsList: tt.Kind == TypeList, Type: tt.Elem, Span: e.Span}

	case TypeVec:
		idx := c.checkExprVal(e.Index, nil, true)
		it := idx.ExprType()
		if it.Kind != TypeError && !it.IsUnsignedInt() {
			c.errorf("E0201", e.Index.NodeSpan(), fmt.Sprintf("vector lane index must be an unsigned integer, got `%s`", it.String()))
		} else {
			v, ok := c.evalConstInt(e.Index)
			if !ok {
				c.errorf("E0201", e.Index.NodeSpan(), fmt.Sprintf("vector lane index must be a compile-time constant in 0..<%d", tt.Len))
			} else if v < 0 || uint64(v) >= tt.Len {
				c.errorf("E0201", e.Index.NodeSpan(), fmt.Sprintf("vector lane index %d out of bounds for `%s`", v, tt.String()))
			}
		}
		return &IndexExpr{Target: target, Index: idx, Type: tt.Elem, Span: e.Span}

	case TypeInt:
		c.errorf("E0201", e.Span, "integer bit-indexing `x[i]` has been removed; use `x.bit(i)` instead")
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}

	default:
		c.errorf("E0201", e.Span, fmt.Sprintf("cannot index value of type `%s`", tt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
}

func (c *checker) checkSlice(e *ast.SliceExpr, expected *Type) Expr {
	target := c.checkExprVal(e.Target, nil, true)
	tt := target.ExprType()
	if tt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	if tt.Kind == TypeInt {
		c.errorf("E0201", e.Span, "integers cannot be sliced; use `bits.extract(x, hi, lo)` instead")
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	if tt.Kind == TypeArray || tt.Kind == TypeSlice {
		var lo, hi Expr
		var loVal, hiVal int64
		var loOk, hiOk bool
		if e.Lo != nil {
			lo = c.checkExprVal(e.Lo, UsizeType(), true)
			if lt := lo.ExprType(); lt.Kind != TypeError && !lt.IsUnsignedInt() {
				c.errorf("E0201", e.Lo.NodeSpan(), fmt.Sprintf("slice start bound must be an unsigned integer, got `%s`", lt.String()))
			} else {
				loVal, loOk = c.evalConstInt(e.Lo)
			}
		}
		if e.Hi != nil {
			hi = c.checkExprVal(e.Hi, UsizeType(), true)
			if ht := hi.ExprType(); ht.Kind != TypeError && !ht.IsUnsignedInt() {
				c.errorf("E0201", e.Hi.NodeSpan(), fmt.Sprintf("slice end bound must be an unsigned integer, got `%s`", ht.String()))
			} else {
				hiVal, hiOk = c.evalConstInt(e.Hi)
			}
		}
		if tt.Kind == TypeArray {
			if loOk && (loVal < 0 || uint64(loVal) > tt.Len) {
				c.errorf("E0201", e.Lo.NodeSpan(), fmt.Sprintf("slice start bound %d out of range for array of length %d", loVal, tt.Len))
			}
			if hiOk && (hiVal < 0 || uint64(hiVal) > tt.Len) {
				c.errorf("E0201", e.Hi.NodeSpan(), fmt.Sprintf("slice end bound %d out of range for array of length %d", hiVal, tt.Len))
			}
		}
		if loOk && hiOk && loVal > hiVal {
			c.errorf("E0201", e.Span, fmt.Sprintf("slice start bound %d exceeds end bound %d", loVal, hiVal))
		}
		isMut := (tt.Kind == TypeSlice && tt.Mutable) || (tt.Kind == TypeArray && expected != nil && expected.Kind == TypeSlice && expected.Mutable && c.isMutableLValue(target))
		return &SliceRangeExpr{
			Target: target,
			Lo:     lo,
			Hi:     hi,
			Type:   SliceType(tt.Elem, isMut),
			Span:   e.Span,
		}
	}
	c.errorf("E0201", e.Span, fmt.Sprintf("cannot slice value of type `%s`", tt.String()))
	return &ErrorExpr{Type: ErrorType(), Span: e.Span}
}

func (c *checker) checkTupleLit(e *ast.TupleLitExpr, expected *Type) Expr {
	elems := make([]Expr, len(e.Elems))
	elemTypes := make([]*Type, len(e.Elems))
	var expElems []*Type
	if expected != nil && expected.Kind == TypeTuple && len(expected.Elems) == len(e.Elems) {
		expElems = expected.Elems
	}
	for i, ae := range e.Elems {
		var ee *Type
		if expElems != nil {
			ee = expElems[i]
		}
		he := c.checkExprVal(ae, ee, true)
		if ee != nil {
			he = c.unifyAssign(ee, he, ae.NodeSpan())
			elemTypes[i] = ee
		} else {
			elemTypes[i] = materializeUntypedExpr(he)
		}
		elems[i] = he
	}
	return &TupleLitExpr{Elems: elems, Type: TupleType(elemTypes), Span: e.Span}
}

func (c *checker) checkTupleIndex(e *ast.TupleIndexExpr) Expr {
	target := c.checkExprVal(e.Target, nil, true)
	tt := target.ExprType()
	if tt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	if tt.Kind != TypeTuple {
		c.errorf("E0201", e.Span, fmt.Sprintf("cannot tuple-index non-tuple type `%s`", tt.String()))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	if e.Index < 0 || e.Index >= len(tt.Elems) {
		c.errorf("E0201", e.Span, fmt.Sprintf("tuple index %d out of range for tuple of length %d", e.Index, len(tt.Elems)))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	return &TupleIndexExpr{Target: target, Index: e.Index, Type: tt.Elems[e.Index], Span: e.Span}
}

func (c *checker) checkCascade(e *ast.CascadeExpr) Expr {
	target := c.checkExprVal(e.Target, nil, true)
	tt := target.ExprType()
	if tt.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	inPlace := c.isLValue(target)
	if inPlace && c.stmtExpr != ast.Expr(e) {
		c.errorf("E0201", e.Span, "a cascade on a variable modifies it in place and must be a statement of its own")
	}
	mutable := !inPlace || c.isMutableLValue(target)

	steps := make([]CascadeStep, 0, len(e.Steps))
	for _, st := range e.Steps {
		switch st.Kind {
		case ast.CascadeFieldAssign:
			if inPlace && !mutable {
				c.errorf("E0201", st.Span, "cannot mutate immutable value in cascade")
			}
			fe := c.lookupDirectField(target, st.Name, st.Span)
			if fe == nil {
				c.errorf("E0201", st.Span, fmt.Sprintf("type `%s` has no field `%s`", tt.String(), st.Name))
				continue
			}
			if fe.IsViewField && fe.ViewField != nil && fe.ViewField.Mode != ModeMut {
				c.errorf("E0201", st.Span, fmt.Sprintf("cannot mutate read-only view field `%s` in cascade", st.Name))
			}
			op := convertAssignOp(st.Op)
			exp := fe.Type
			if op == AssignShlEq || op == AssignShrEq {
				exp = nil
			}
			val := c.checkExprVal(st.Value, exp, true)
			if op == AssignEq {
				val = c.unifyAssign(fe.Type, val, st.Value.NodeSpan())
			} else {
				val = c.checkCompoundAssign(op, fe.Type, val, st.Span)
			}
			steps = append(steps, CascadeStep{
				Kind:  CascadeFieldAssign,
				Name:  st.Name,
				Field: fe,
				Op:    op,
				Value: val,
				Span:  st.Span,
			})

		case ast.CascadeIndexAssign:
			if tt.Kind == TypePtr && !tt.Mutable {
				c.errorf("E0201", st.Span, "cannot mutate through `*const` pointer in cascade")
			} else if tt.Kind == TypeSlice && !tt.Mutable {
				c.errorf("E0201", st.Span, "cannot mutate through immutable slice `[]T` in cascade")
			} else if (tt.Kind == TypeArray || tt.Kind == TypeList) && inPlace && !mutable {
				c.errorf("E0201", st.Span, "cannot mutate immutable value in cascade")
			}
			if tt.Kind != TypeArray && tt.Kind != TypeSlice && tt.Kind != TypePtr && tt.Kind != TypeList {
				c.errorf("E0201", st.Span, fmt.Sprintf("cannot index value of type `%s` in cascade", tt.String()))
				continue
			}
			idx := c.checkExprVal(st.Index, nil, true)
			if it := idx.ExprType(); it.Kind != TypeError && !it.IsUnsignedInt() {
				c.errorf("E0201", st.Index.NodeSpan(), fmt.Sprintf("index must be an unsigned integer, got `%s`", it.String()))
			} else if tt.Kind == TypeArray {
				if v, ok := c.evalConstInt(st.Index); ok && (v < 0 || uint64(v) >= tt.Len) {
					c.errorf("E0201", st.Index.NodeSpan(), fmt.Sprintf("array index %d out of bounds for array of length %d", v, tt.Len))
				}
			}
			ie := &IndexExpr{Target: target, Index: idx, IsList: tt.Kind == TypeList, Type: tt.Elem, Span: st.Span}
			op := convertAssignOp(st.Op)
			exp := tt.Elem
			if op == AssignShlEq || op == AssignShrEq {
				exp = nil
			}
			val := c.checkExprVal(st.Value, exp, true)
			if op == AssignEq {
				val = c.unifyAssign(tt.Elem, val, st.Value.NodeSpan())
			} else {
				val = c.checkCompoundAssign(op, tt.Elem, val, st.Span)
			}
			steps = append(steps, CascadeStep{
				Kind:  CascadeIndexAssign,
				Index: ie,
				Op:    op,
				Value: val,
				Span:  st.Span,
			})

		case ast.CascadeCall:
			call := c.resolveUFCSCall(target, st.Name, st.Free, st.Args, st.HasParens, st.Span)
			if inPlace && !mutable && cascadeCallMutates(call) {
				c.errorf("E0201", st.Span, fmt.Sprintf("cannot call mutating method `%s` on immutable value in cascade", st.Name))
			}
			steps = append(steps, CascadeStep{
				Kind: CascadeCall,
				Name: st.Name,
				Call: call,
				Span: st.Span,
			})
		}
	}
	return &CascadeExpr{
		Target:  target,
		InPlace: inPlace,
		Steps:   steps,
		Type:    tt,
		Span:    e.Span,
	}
}

func cascadeCallMutates(call Expr) bool {
	switch x := call.(type) {
	case *CallExpr:
		if x.IsMethod {
			return x.ReceiverMode == ModeMut
		}
		return len(x.ArgModes) > 0 && x.ArgModes[0] == ModeMut
	case *CollOpExpr:
		switch x.Op {
		case ListPush, ListPop, ListClear, MapSet, MapRemove, MapClear, SliceCopyFrom, SliceCopyWithin:
			return true
		}
	case *StringOpExpr:
		switch x.Op {
		case StrPushByte, StrPushStr, StrPushString, StrPushU64, StrPushI64, StrPushHex, StrClear:
			return true
		}
	case *EndianMemOpExpr:
		switch x.Op {
		case MemWriteU16LE, MemWriteU32LE, MemWriteU16BE, MemWriteU32BE:
			return true
		}
	}
	return false
}

// --- Literals, Control Flow, Switch, Inline Asm ---

func (c *checker) checkStructLit(e *ast.StructLitExpr, expected *Type) Expr {
	name := c.resolvePkgSymbol(e.Name)
	// Resolve generic struct literals from the expected type (e.g. `let r Ring[u32, 2] = Ring{...}`)
	// or from the enclosing generic struct impl (`impl Arena[T]`).
	resolved := false
	if expected != nil && expected.Kind == TypeStruct {
		if meta := c.structInstMeta[expected.Name]; meta != nil && meta.templateName == name {
			name = expected.Name
			resolved = true
		}
	}
	if !resolved && c.curSelfType != nil && c.curSelfType.Kind == TypeStruct {
		if meta := c.structInstMeta[c.curSelfType.Name]; meta != nil && meta.templateName == name {
			name = c.curSelfType.Name
		}
	}

	if sd := c.prog.Structs[name]; sd != nil {
		seen := make(map[string]bool, len(e.Fields))
		var fields []StructLitField
		for _, sf := range e.Fields {
			if seen[sf.Name] {
				c.errorf("E0201", sf.Span, fmt.Sprintf("duplicate field `%s` in `%s` literal", sf.Name, name))
				continue
			}
			seen[sf.Name] = true
			fd := sd.Fields[sf.Name]
			if fd == nil {
				c.errorf("E0201", sf.Span, fmt.Sprintf("struct `%s` has no field `%s`", name, sf.Name))
				continue
			}
			val := c.checkExprVal(sf.Value, fd.Type, true)
			val = c.unifyAssign(fd.Type, val, sf.Value.NodeSpan())
			fields = append(fields, StructLitField{Name: sf.Name, Value: val, Span: sf.Span})
		}
		for _, fname := range sd.Order {
			if !seen[fname] {
				c.errorf("E0201", e.Span, fmt.Sprintf("missing field `%s` in `%s` literal", fname, name))
			}
		}
		return &StructLitExpr{
			Name:   name,
			Fields: fields,
			Type:   StructType(name),
			Span:   e.Span,
		}
	}

	if bs := c.prog.BitStructs[name]; bs != nil {
		seen := make(map[string]bool, len(e.Fields))
		var fields []StructLitField
		for _, sf := range e.Fields {
			if seen[sf.Name] {
				c.errorf("E0205", sf.Span, fmt.Sprintf("duplicate field `%s` in bitstruct `%s` literal", sf.Name, name))
				continue
			}
			seen[sf.Name] = true
			bf := bs.Fields[sf.Name]
			if bf == nil {
				c.errorf("E0205", sf.Span, fmt.Sprintf("bitstruct `%s` has no field `%s`", name, sf.Name))
				continue
			}
			val := c.checkExprVal(sf.Value, bf.Type, true)
			val = c.unifyAssign(bf.Type, val, sf.Value.NodeSpan())
			fields = append(fields, StructLitField{Name: sf.Name, Value: val, BitField: bf, Span: sf.Span})
		}
		// Empty literal `Flags{}` is allowed (zero-initialized with FixedVal).
		if len(e.Fields) > 0 {
			for _, fname := range bs.Order {
				bf := bs.Fields[fname]
				if !seen[fname] && !bf.HasFixedVal {
					c.errorf("E0205", e.Span, fmt.Sprintf("missing field `%s` in bitstruct `%s` literal", fname, name))
				}
			}
		}
		return &StructLitExpr{
			Name:        name,
			IsBitStruct: true,
			Fields:      fields,
			FixedVal:    bs.FixedVal,
			Type:        BitStructType(name),
			Span:        e.Span,
		}
	}

	c.errorf("E0201", e.Span, fmt.Sprintf("unknown struct or bitstruct `%s`", name))
	return &ErrorExpr{Type: ErrorType(), Span: e.Span}
}

func (c *checker) checkArrayLit(e *ast.ArrayLitExpr, expected *Type) Expr {
	var elemExp *Type
	if expected != nil && expected.Kind == TypeArray {
		elemExp = expected.Elem
		if expected.LenParam == nil && uint64(len(e.Elems)) != expected.Len {
			c.errorf("E0201", e.Span, fmt.Sprintf("array literal has %d element(s), expected %d", len(e.Elems), expected.Len))
		}
	}
	elems := make([]Expr, len(e.Elems))
	inferred := elemExp
	for i, ae := range e.Elems {
		he := c.checkExprVal(ae, inferred, true)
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

func (c *checker) checkElseBranch(el ast.Expr, expected *Type) (Expr, *Type, bool) {
	switch x := el.(type) {
	case *ast.BlockExpr:
		eb := c.checkBlock(x, expected, c.valuePos)
		return &BlockExpr{Block: eb, Type: eb.Type, Span: x.Span}, eb.Type, eb.Diverges
	case *ast.IfExpr:
		ei := c.checkIf(x, expected).(*IfExpr)
		return ei, ei.Type, ei.Diverges
	default:
		ex := c.checkExprVal(el, expected, c.valuePos)
		return ex, ex.ExprType(), exprDiverges(ex)
	}
}

func wrapBranchExpr(ex Expr, target *Type, c *checker, sp span.Span) Expr {
	if ex == nil || target == nil || ex.ExprType().Equal(target) {
		return ex
	}
	if be, ok := ex.(*BlockExpr); ok && be.Block != nil && !be.Block.Diverges && be.Block.TailExpr != nil {
		be.Block.TailExpr = c.unifyAssign(target, be.Block.TailExpr, be.Block.TailExpr.ExprSpan())
		be.Block.Type = target
		be.Type = target
		return be
	}
	return c.unifyAssign(target, ex, sp)
}

func (c *checker) unifyIfBranches(thenBlk *Block, elseExpr Expr, elseType *Type, elseDiv bool, expected *Type, sp span.Span) (*Type, Expr, bool) {
	diverges := thenBlk.Diverges && elseDiv
	switch {
	case thenBlk.Diverges && !elseDiv:
		return elseType, elseExpr, false
	case !thenBlk.Diverges && elseDiv:
		return thenBlk.Type, elseExpr, false
	case thenBlk.Diverges && elseDiv:
		return VoidType(), elseExpr, true
	}
	tt := thenBlk.Type
	if tt.Equal(elseType) || tt.Kind == TypeError || elseType.Kind == TypeError {
		if tt.Kind == TypeError {
			return elseType, elseExpr, false
		}
		return tt, elseExpr, false
	}
	if expected != nil && expected.Kind == TypeUnion && c.valuePos {
		if thenBlk.TailExpr != nil && !tt.Equal(expected) {
			thenBlk.TailExpr = c.unifyAssign(expected, thenBlk.TailExpr, thenBlk.TailExpr.ExprSpan())
			thenBlk.Type = expected
		}
		elseExpr = wrapBranchExpr(elseExpr, expected, c, sp)
		return expected, elseExpr, false
	}
	if tt.Untyped && tt.Kind == TypeInt && elseType.Kind == TypeInt {
		coerceUntyped(thenBlk.TailExpr, elseType)
		thenBlk.Type = elseType
		return elseType, elseExpr, false
	}
	if elseType.Untyped && elseType.Kind == TypeInt && tt.Kind == TypeInt {
		coerceUntyped(elseExpr, tt)
		return tt, elseExpr, false
	}
	if tt.Untyped && tt.Kind == TypeFloat && elseType.Kind == TypeFloat {
		coerceUntyped(thenBlk.TailExpr, elseType)
		thenBlk.Type = elseType
		return elseType, elseExpr, false
	}
	if elseType.Untyped && elseType.Kind == TypeFloat && tt.Kind == TypeFloat {
		coerceUntyped(elseExpr, tt)
		return tt, elseExpr, false
	}
	if tt.Kind == TypeUnion && tt.UnionIndex(elseType) >= 0 {
		elseExpr = wrapBranchExpr(elseExpr, tt, c, sp)
		return tt, elseExpr, false
	}
	if elseType.Kind == TypeUnion && elseType.UnionIndex(tt) >= 0 {
		if thenBlk.TailExpr != nil {
			thenBlk.TailExpr = c.unifyAssign(elseType, thenBlk.TailExpr, thenBlk.TailExpr.ExprSpan())
			thenBlk.Type = elseType
		}
		return elseType, elseExpr, false
	}
	if c.valuePos && tt.Kind == TypeNone && elseType.Kind != TypeNone && elseType.Kind != TypeVoid {
		mat := materializeUntypedExpr(elseExpr)
		ut := OptionType(mat)
		if thenBlk.TailExpr != nil {
			thenBlk.TailExpr = c.unifyAssign(ut, thenBlk.TailExpr, thenBlk.TailExpr.ExprSpan())
			thenBlk.Type = ut
		}
		elseExpr = wrapBranchExpr(elseExpr, ut, c, sp)
		return ut, elseExpr, false
	}
	if c.valuePos && elseType.Kind == TypeNone && tt.Kind != TypeNone && tt.Kind != TypeVoid {
		mat := materializeUntypedExpr(thenBlk.TailExpr)
		ut := OptionType(mat)
		if thenBlk.TailExpr != nil {
			thenBlk.TailExpr = c.unifyAssign(ut, thenBlk.TailExpr, thenBlk.TailExpr.ExprSpan())
			thenBlk.Type = ut
		}
		elseExpr = wrapBranchExpr(elseExpr, ut, c, sp)
		return ut, elseExpr, false
	}
	if c.valuePos {
		c.errorf("E0201", sp, fmt.Sprintf("`if`/`else` branches have incompatible types: `%s` vs `%s`", tt.String(), elseType.String()))
		return tt, elseExpr, diverges
	}
	return VoidType(), elseExpr, diverges
}

func (c *checker) checkIf(e *ast.IfExpr, expected *Type) Expr {
	cond := c.checkExprVal(e.Cond, BoolType(), true)
	if cond.ExprType().Kind != TypeBool && cond.ExprType().Kind != TypeError {
		c.errorf("E0201", e.Cond.NodeSpan(), fmt.Sprintf("`if` condition must be `bool`, got `%s`", cond.ExprType().String()))
	}
	facts := c.extractConditionFacts(cond)
	base := cloneNarrow(c.narrow)

	c.narrow = applyNarrowFacts(cloneNarrow(base), facts, true)
	thenBlk := c.checkBlock(e.Then, expected, c.valuePos && e.Else != nil)
	thenAfter := c.narrow

	if e.Else == nil {
		if thenBlk.Diverges {
			c.narrow = applyNarrowFacts(cloneNarrow(base), facts, false)
		} else {
			c.narrow = intersectNarrow(base, thenAfter)
		}
		return &IfExpr{Cond: cond, Then: thenBlk, Type: VoidType(), Diverges: false, Span: e.Span}
	}

	c.narrow = applyNarrowFacts(cloneNarrow(base), facts, false)
	elseExpr, elseType, elseDiv := c.checkElseBranch(e.Else, expected)
	elseAfter := c.narrow

	switch {
	case thenBlk.Diverges && !elseDiv:
		c.narrow = elseAfter
	case !thenBlk.Diverges && elseDiv:
		c.narrow = thenAfter
	case !thenBlk.Diverges && !elseDiv:
		c.narrow = intersectNarrow(thenAfter, elseAfter)
	default:
		c.narrow = base
	}

	resType, updatedElse, diverges := c.unifyIfBranches(thenBlk, elseExpr, elseType, elseDiv, expected, e.Span)
	return &IfExpr{Cond: cond, Then: thenBlk, Else: updatedElse, Type: resType, Diverges: diverges, Span: e.Span}
}

func (c *checker) checkSwitch(e *ast.SwitchExpr, expected *Type) Expr {
	if e.Scrutinee == nil {
		return c.checkTaglessSwitch(e, expected)
	}
	if base, phys, active, ve, ok := c.checkRawUnionPlace(e.Scrutinee); ok && active.Kind == TypeUnion {
		return c.checkUnionSwitch(e, base, phys, active, ve, expected)
	}
	scrut := c.checkExprVal(e.Scrutinee, nil, true)
	st := scrut.ExprType()
	if st.Kind == TypeError {
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}
	if st.Kind == TypeUnion {
		return c.checkUnionSwitch(e, scrut, st, st, nil, expected)
	}
	if st.Kind == TypeEnum {
		return c.checkEnumSwitch(e, scrut, st, expected)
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
		c.errorf("E0201", e.Scrutinee.NodeSpan(), fmt.Sprintf("cannot branch on type `%s`", st.String()))
		return &ErrorExpr{Type: ErrorType(), Span: e.Span}
	}

	hasWildcard := false
	var patterns []pat.Pattern
	rangeArmCount := make(map[int]int)
	arms := make([]*SwitchArm, len(e.Arms))

	for i, arm := range e.Arms {
		sa := &SwitchArm{Index: i, IsDefault: arm.IsDefault, Span: arm.Span}
		afterWild := hasWildcard

		if arm.IsDefault {
			if afterWild {
				c.errorf("E0409", arm.Span, "unreachable `else:` arm: shadowed by preceding wildcard/default")
			}
			hasWildcard = true
			sa.Items = []SwitchItem{{Kind: ArmWildcard, Span: arm.Span}}
		} else {
			var armBindings []SwitchBinding
			for pi, p := range arm.Patterns {
				item, segs, subPats, isWild := c.checkIntSwitchPattern(p, width, st, i, afterWild)
				if isWild {
					hasWildcard = true
				}
				if len(subPats) > 0 {
					rangeArmCount[i] += len(subPats)
					patterns = append(patterns, subPats...)
				} else if len(segs) > 0 && !afterWild {
					patterns = append(patterns, pat.Pattern{
						ArmIndex: i,
						Segments: segs,
						Span:     p.NodeSpan(),
					})
				}
				if pi == 0 {
					armBindings = item.Bindings
				} else if len(item.Bindings) > 0 || len(armBindings) > 0 {
					c.errorf("E0201", p.NodeSpan(), "multi-pattern `case` cannot introduce pattern bindings")
				}
				sa.Items = append(sa.Items, item)
			}
			saved := c.scope
			c.scope = newScope(saved)
			for _, b := range armBindings {
				c.scope.define(b.Name, b.Type, false, false)
			}
			sa.Body = c.checkBlock(arm.Body, expected, c.valuePos)
			c.scope = saved
			arms[i] = sa
			continue
		}

		sa.Body = c.checkBlock(arm.Body, expected, c.valuePos)
		arms[i] = sa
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

	resType, diverges := c.unifySwitchArms(arms, expected, e.Span)
	return &SwitchExpr{
		Scrutinee: scrut,
		PatPlan:   res.Plan,
		Arms:      arms,
		Type:      resType,
		Diverges:  diverges,
		Span:      e.Span,
	}
}

func (c *checker) checkIntSwitchPattern(p ast.Pattern, width uint8, st *Type, armIdx int, afterWild bool) (SwitchItem, []pat.Segment, []pat.Pattern, bool) {
	if tp, ok := p.(*ast.TypePattern); ok && tp.Binding == "" {
		// A bare name in an integer `if` is a constant.
		if nt, ok := tp.Type.(*ast.NamedType); ok && len(nt.TypeArgs) == 0 {
			p = &ast.IntPattern{Val: nt.Name, Lo: &ast.IdentExpr{Name: nt.Name, Span: nt.Span}, Span: tp.Span}
		}
	}
	switch x := p.(type) {
	case *ast.WildcardPattern:
		if afterWild {
			c.errorf("E0409", x.Span, "unreachable wildcard arm: shadowed by preceding wildcard")
		}
		return SwitchItem{Kind: ArmWildcard, Span: x.Span}, nil, nil, true

	case *ast.BitPattern:
		if afterWild {
			c.errorf("E0409", x.Span, "unreachable bit-pattern arm: shadowed by preceding wildcard")
		}
		segs, bindings, ok := c.convertBitPattern(x, width)
		item := SwitchItem{Kind: ArmBitPat, Bindings: bindings, Span: x.Span}
		if ok {
			pw, mask, val, errMsg := pat.CompileSegments(segs)
			if errMsg == "" && pw == width {
				item.Mask = mask
				item.Value = val
			}
			return item, segs, nil, false
		}
		return item, nil, nil, false

	case *ast.IntPattern:
		if afterWild {
			c.errorf("E0409", x.Span, "unreachable arm: shadowed by preceding wildcard")
		}
		loVal, ok := c.evalPatternBound(x.Lo, x.Val, st)
		if !ok {
			return SwitchItem{Kind: ArmInt, Span: x.Span}, nil, nil, false
		}
		fm := pat.FullMask(width)
		if !x.HasRange {
			uval := uint64(loVal) & fm
			seg := []pat.Segment{{Width: width, Mask: fm, Value: uval, Span: x.Span}}
			return SwitchItem{Kind: ArmInt, Lo: loVal, Hi: loVal, Mask: fm, Value: uval, Span: x.Span}, seg, nil, false
		}
		hiVal, ok := c.evalPatternBound(x.Hi, x.EndVal, st)
		if !ok {
			return SwitchItem{Kind: ArmInt, Span: x.Span}, nil, nil, false
		}
		if x.HalfOpen {
			if hiVal == math.MinInt64 {
				hiVal, loVal = 0, 1
			} else {
				hiVal--
			}
		}
		if hiVal < loVal {
			c.errorf("E0201", x.Span, fmt.Sprintf("empty range pattern `%s`", patternRangeText(x)))
			return SwitchItem{Kind: ArmInt, Span: x.Span}, nil, nil, false
		}
		item := SwitchItem{Kind: ArmInt, IsRange: true, Lo: loVal, Hi: hiVal, Span: x.Span}
		if afterWild {
			return item, nil, nil, false
		}
		var sub []pat.Pattern
		if loVal < 0 && hiVal >= 0 {
			sub = append(sub, decomposeRangeToPatterns(uint64(loVal)&fm, fm, width, armIdx, x.Span)...)
			sub = append(sub, decomposeRangeToPatterns(0, uint64(hiVal)&fm, width, armIdx, x.Span)...)
		} else {
			sub = decomposeRangeToPatterns(uint64(loVal)&fm, uint64(hiVal)&fm, width, armIdx, x.Span)
		}
		return item, nil, sub, false

	case *ast.EnumPattern:
		c.errorf("E0201", x.Span, fmt.Sprintf("enum pattern `%s.%s` cannot match a value of type `%s`", x.EnumName, x.VariantName, st.String()))
		return SwitchItem{Kind: ArmInt, Span: x.Span}, nil, nil, false

	case *ast.NonePattern, *ast.TypePattern:
		c.errorf("E0201", p.NodeSpan(), fmt.Sprintf("type/optional pattern cannot match a value of type `%s`", st.String()))
		return SwitchItem{Kind: ArmInt, Span: p.NodeSpan()}, nil, nil, false

	default:
		c.errorf("E0201", p.NodeSpan(), "unsupported pattern")
		return SwitchItem{Kind: ArmInt, Span: p.NodeSpan()}, nil, nil, false
	}
}

func (c *checker) checkTaglessSwitch(e *ast.SwitchExpr, expected *Type) Expr {
	hasDefault := false
	arms := make([]*SwitchArm, len(e.Arms))
	for i, arm := range e.Arms {
		sa := &SwitchArm{Index: i, IsDefault: arm.IsDefault, Span: arm.Span}
		if arm.IsDefault {
			if hasDefault {
				c.errorf("E0409", arm.Span, "unreachable `else:` arm")
			}
			hasDefault = true
			sa.Items = []SwitchItem{{Kind: ArmWildcard, Span: arm.Span}}
		} else {
			for _, condExpr := range arm.Conds {
				ce := c.checkExprVal(condExpr, BoolType(), true)
				if ce.ExprType().Kind != TypeBool && ce.ExprType().Kind != TypeError {
					c.errorf("E0201", condExpr.NodeSpan(), fmt.Sprintf("`case` condition must be `bool`, got `%s`", ce.ExprType().String()))
				}
				sa.Items = append(sa.Items, SwitchItem{Kind: ArmCond, Cond: ce, Span: condExpr.NodeSpan()})
			}
		}
		sa.Body = c.checkBlock(arm.Body, expected, c.valuePos)
		arms[i] = sa
	}
	resType, diverges := c.unifySwitchArms(arms, expected, e.Span)
	if !hasDefault && c.valuePos {
		c.errorf("E0410", e.Span, "`if { case ... }` in value position requires an `else:` arm")
	}
	return &SwitchExpr{
		Tagless:  true,
		Arms:     arms,
		Type:     resType,
		Diverges: diverges,
		Span:     e.Span,
	}
}

func (c *checker) checkUnionSwitch(e *ast.SwitchExpr, scrut Expr, physType, activeType *Type, scrutVar *varEntry, expected *Type) Expr {
	hasWild := false
	covered := make([]bool, len(activeType.Members))
	baseNarrow := cloneNarrow(c.narrow)
	var liveNarrows []map[*varEntry]narrowEntry
	arms := make([]*SwitchArm, len(e.Arms))

	for i, arm := range e.Arms {
		sa := &SwitchArm{Index: i, IsDefault: arm.IsDefault, Span: arm.Span}
		var armBindings []SwitchBinding
		var armMatched []*Type

		if arm.IsDefault {
			if hasWild {
				c.errorf("E0409", arm.Span, "unreachable `else:` arm")
			}
			hasWild = true
			sa.Items = []SwitchItem{{Kind: ArmWildcard, Span: arm.Span}}
			for mi, mem := range activeType.Members {
				if !covered[mi] {
					armMatched = append(armMatched, mem)
				}
			}
		} else {
			for _, p := range arm.Patterns {
				switch x := p.(type) {
				case *ast.WildcardPattern:
					if hasWild {
						c.errorf("E0409", x.Span, "unreachable wildcard arm")
					}
					hasWild = true
					sa.Items = append(sa.Items, SwitchItem{Kind: ArmWildcard, Span: x.Span})
					for mi, mem := range activeType.Members {
						if !covered[mi] {
							armMatched = append(armMatched, mem)
						}
					}

				case *ast.NonePattern:
					activeIdx := activeType.UnionIndex(NoneType())
					if activeIdx < 0 {
						c.errorf("E0201", x.Span, fmt.Sprintf("union `%s` does not contain `None`", activeType.String()))
						continue
					}
					if hasWild || covered[activeIdx] {
						c.errorf("E0409", x.Span, "unreachable `none` arm")
					}
					covered[activeIdx] = true
					physIdx := physType.UnionIndex(NoneType())
					armMatched = append(armMatched, NoneType())
					sa.Items = append(sa.Items, SwitchItem{
						Kind:      ArmType,
						MatchType: NoneType(),
						MemberIdx: physIdx,
						Span:      x.Span,
					})

				case *ast.TypePattern:
					if isErrorCategoryAST(x.Type) {
						errMembers := c.unionErrorMembers(activeType)
						if len(errMembers) == 0 {
							c.errorf("E0201", x.Span, fmt.Sprintf("union `%s` contains no `error` types", activeType.String()))
							continue
						}
						var unmatched []*Type
						for _, em := range errMembers {
							ai := activeType.UnionIndex(em)
							if ai >= 0 && !covered[ai] && !hasWild {
								covered[ai] = true
								unmatched = append(unmatched, em)
							}
						}
						if len(unmatched) == 0 {
							c.errorf("E0409", x.Span, "unreachable `Error` arm")
							continue
						}
						bindT := UnionType(unmatched...)
						var binds []SwitchBinding
						if x.Binding != "" && x.Binding != "_" {
							bindIdx := -1
							if len(unmatched) == 1 {
								bindIdx = physType.UnionIndex(unmatched[0])
							}
							binds = append(binds, SwitchBinding{Name: x.Binding, Type: bindT, Index: bindIdx, Span: x.Span})
						}
						armBindings = append(armBindings, binds...)
						if len(arm.Patterns) > 1 && len(binds) > 0 {
							c.errorf("E0201", x.Span, "multi-pattern `case` cannot introduce pattern bindings")
						}
						for ui, em := range unmatched {
							physIdx := physType.UnionIndex(em)
							armMatched = append(armMatched, em)
							var itemBinds []SwitchBinding
							if ui == 0 {
								itemBinds = binds
							}
							sa.Items = append(sa.Items, SwitchItem{
								Kind:      ArmType,
								MatchType: em,
								MemberIdx: physIdx,
								Bindings:  itemBinds,
								Span:      x.Span,
							})
						}
						continue
					}
					mt := c.resolveType(x.Type)
					if mt.Kind == TypeError {
						continue
					}
					activeIdx := activeType.UnionIndex(mt)
					if activeIdx < 0 {
						c.errorf("E0201", x.Span, fmt.Sprintf("type `%s` is not a member of union `%s`", mt.String(), activeType.String()))
						continue
					}
					if hasWild || covered[activeIdx] {
						c.errorf("E0409", x.Span, fmt.Sprintf("unreachable `%s` arm", mt.String()))
					}
					covered[activeIdx] = true
					physIdx := physType.UnionIndex(mt)
					armMatched = append(armMatched, mt)
					var binds []SwitchBinding
					if x.Binding != "" && x.Binding != "_" {
						binds = append(binds, SwitchBinding{Name: x.Binding, Type: mt, Index: physIdx, Span: x.Span})
					}
					armBindings = append(armBindings, binds...)
					if len(arm.Patterns) > 1 && len(binds) > 0 {
						c.errorf("E0201", x.Span, "multi-pattern `case` cannot introduce pattern bindings")
					}
					sa.Items = append(sa.Items, SwitchItem{
						Kind:      ArmType,
						MatchType: mt,
						MemberIdx: physIdx,
						Bindings:  binds,
						Span:      x.Span,
					})

				case *ast.EnumPattern:
					if len(x.Bindings) == 0 && x.EnumName != "" {
						qname := c.resolvePkgSymbol(x.EnumName + "." + x.VariantName)
						if mt := c.resolveNominalType(qname, x.Span); mt.Kind != TypeError {
							activeIdx := activeType.UnionIndex(mt)
							if activeIdx < 0 {
								c.errorf("E0201", x.Span, fmt.Sprintf("type `%s` is not a member of union `%s`", mt.String(), activeType.String()))
								continue
							}
							if hasWild || covered[activeIdx] {
								c.errorf("E0409", x.Span, fmt.Sprintf("unreachable `%s` arm", mt.String()))
							}
							covered[activeIdx] = true
							physIdx := physType.UnionIndex(mt)
							armMatched = append(armMatched, mt)
							sa.Items = append(sa.Items, SwitchItem{
								Kind:      ArmType,
								MatchType: mt,
								MemberIdx: physIdx,
								Span:      x.Span,
							})
							continue
						}
					}
					c.errorf("E0201", p.NodeSpan(), fmt.Sprintf("expected type pattern, `none`, or `_` for union `%s`", activeType.String()))

				default:
					c.errorf("E0201", p.NodeSpan(), fmt.Sprintf("expected type pattern, `none`, or `_` for union `%s`", activeType.String()))
				}
			}
		}

		armNarrow := cloneNarrow(baseNarrow)
		if scrutVar != nil && len(armMatched) > 0 {
			narrowT := UnionType(armMatched...)
			if narrowT.Kind != TypeError {
				if narrowT.Equal(physType) {
					delete(armNarrow, scrutVar)
				} else {
					if armNarrow == nil {
						armNarrow = make(map[*varEntry]narrowEntry)
					}
					armNarrow[scrutVar] = narrowEntry{origType: physType, narrowType: narrowT}
				}
			}
		}
		c.narrow = armNarrow

		saved := c.scope
		localScope := newScope(saved)
		c.scope = localScope
		for _, b := range armBindings {
			c.scope.define(b.Name, b.Type, false, false)
		}
		sa.Body = c.checkBlock(arm.Body, expected, c.valuePos)
		for _, ve := range localScope.vars {
			delete(c.narrow, ve)
		}
		c.scope = saved
		if !sa.Body.Diverges {
			liveNarrows = append(liveNarrows, c.narrow)
		}
		arms[i] = sa
	}

	if len(liveNarrows) == 0 {
		c.narrow = baseNarrow
	} else {
		merged := liveNarrows[0]
		for _, m := range liveNarrows[1:] {
			merged = intersectNarrow(merged, m)
		}
		c.narrow = merged
	}

	allCovered := true
	var missing []string
	for mi, mem := range activeType.Members {
		if !covered[mi] {
			allCovered = false
			missing = append(missing, mem.String())
		}
	}
	exhaustive := hasWild || allCovered
	if !exhaustive {
		c.errorf("E0410", e.Span, fmt.Sprintf("non-exhaustive `if` on `%s`: %s not covered", activeType.String(), strings.Join(missing, ", ")))
	}

	resType, diverges := c.unifySwitchArms(arms, expected, e.Span)
	return &SwitchExpr{
		Scrutinee:          scrut,
		UnionScrutOrigType: physType,
		Exhaustive:         exhaustive,
		Arms:               arms,
		Type:               resType,
		Diverges:           diverges,
		Span:               e.Span,
	}
}

func (c *checker) checkEnumSwitch(e *ast.SwitchExpr, scrut Expr, st *Type, expected *Type) Expr {
	ed := c.prog.Enums[st.Name]
	hasWildcard := false
	covered := make(map[string]bool)
	arms := make([]*SwitchArm, len(e.Arms))

	for i, arm := range e.Arms {
		sa := &SwitchArm{Index: i, IsDefault: arm.IsDefault, Span: arm.Span}
		var armBindings []SwitchBinding
		if arm.IsDefault {
			if hasWildcard {
				c.errorf("E0409", arm.Span, "unreachable `else:` arm")
			}
			hasWildcard = true
			sa.Items = []SwitchItem{{Kind: ArmWildcard, Span: arm.Span}}
		} else {
			for _, p := range arm.Patterns {
				switch x := p.(type) {
				case *ast.WildcardPattern:
					if hasWildcard {
						c.errorf("E0409", x.Span, "unreachable wildcard arm")
					}
					hasWildcard = true
					sa.Items = append(sa.Items, SwitchItem{Kind: ArmWildcard, Span: x.Span})

				case *ast.EnumPattern:
					if x.EnumName != "" && c.resolvePkgSymbol(x.EnumName) != ed.Name {
						c.errorf("E0201", x.Span, fmt.Sprintf("enum pattern `%s.%s` does not match scrutinee enum `%s`", x.EnumName, x.VariantName, ed.Name))
						continue
					}
					vd := ed.VariantMap[x.VariantName]
					if vd == nil {
						c.errorf("E0201", x.Span, fmt.Sprintf("enum `%s` has no variant `%s`", ed.Name, x.VariantName))
						continue
					}
					if hasWildcard || covered[vd.Name] {
						c.errorf("E0409", x.Span, fmt.Sprintf("unreachable enum pattern `%s.%s`", ed.Name, vd.Name))
					}
					covered[vd.Name] = true
					if len(x.Bindings) != len(vd.Payloads) {
						c.errorf("E0201", x.Span, fmt.Sprintf("enum pattern `%s.%s` binds %d value(s), but variant has %d payload(s)",
							ed.Name, vd.Name, len(x.Bindings), len(vd.Payloads)))
					}
					var binds []SwitchBinding
					for bi, bname := range x.Bindings {
						if bname == "_" || bi >= len(vd.Payloads) {
							continue
						}
						binds = append(binds, SwitchBinding{
							Name:  bname,
							Type:  vd.Payloads[bi],
							Index: bi,
							Span:  x.Span,
						})
					}
					armBindings = append(armBindings, binds...)
					if len(arm.Patterns) > 1 && len(binds) > 0 {
						c.errorf("E0201", x.Span, "multi-pattern `case` cannot introduce pattern bindings")
					}
					sa.Items = append(sa.Items, SwitchItem{
						Kind:        ArmEnum,
						EnumName:    ed.Name,
						EnumVariant: vd.Name,
						EnumTag:     vd.Tag,
						EnumValue:   vd.Value,
						Bindings:    binds,
						Span:        x.Span,
					})

				default:
					c.errorf("E0201", p.NodeSpan(), fmt.Sprintf("expected enum variant pattern for `%s`", ed.Name))
				}
			}
		}

		saved := c.scope
		c.scope = newScope(saved)
		for _, b := range armBindings {
			c.scope.define(b.Name, b.Type, false, false)
		}
		sa.Body = c.checkBlock(arm.Body, expected, c.valuePos)
		c.scope = saved
		arms[i] = sa
	}

	if !hasWildcard && ed != nil {
		for _, v := range ed.Variants {
			if !covered[v.Name] {
				c.errorf("E0410", e.Span, fmt.Sprintf("non-exhaustive `if` on enum `%s`: variant `%s.%s` is not covered", ed.Name, ed.Name, v.Name))
				break
			}
		}
	}

	resType, diverges := c.unifySwitchArms(arms, expected, e.Span)
	return &SwitchExpr{
		Scrutinee: scrut,
		Arms:      arms,
		Type:      resType,
		Diverges:  diverges,
		Span:      e.Span,
	}
}

func (c *checker) unifySwitchArms(arms []*SwitchArm, expected *Type, sp span.Span) (*Type, bool) {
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
		if expected != nil && expected.Kind == TypeUnion && c.valuePos {
			if a.Body.TailExpr != nil && !bt.Equal(expected) {
				a.Body.TailExpr = c.unifyAssign(expected, a.Body.TailExpr, a.Body.TailExpr.ExprSpan())
				a.Body.Type = expected
			}
			resType = expected
			continue
		}
		if resType == nil {
			resType = bt
			continue
		}
		if !resType.Equal(bt) {
			switch {
			case resType.Untyped && resType.Kind == TypeInt && bt.Kind == TypeInt:
				resType = bt
			case bt.Untyped && bt.Kind == TypeInt && resType.Kind == TypeInt:
				coerceUntyped(a.Body.TailExpr, resType)
				a.Body.Type = resType
			case resType.Untyped && resType.Kind == TypeFloat && bt.Kind == TypeFloat:
				resType = bt
			case bt.Untyped && bt.Kind == TypeFloat && resType.Kind == TypeFloat:
				coerceUntyped(a.Body.TailExpr, resType)
				a.Body.Type = resType
			case resType.Kind == TypeUnion && resType.UnionIndex(bt) >= 0:
				if a.Body.TailExpr != nil {
					a.Body.TailExpr = c.unifyAssign(resType, a.Body.TailExpr, a.Body.TailExpr.ExprSpan())
					a.Body.Type = resType
				}
			case bt.Kind == TypeUnion && bt.UnionIndex(resType) >= 0:
				resType = bt
				for _, prev := range arms {
					if prev == a {
						break
					}
					if !prev.Body.Diverges && prev.Body.TailExpr != nil && !prev.Body.Type.Equal(resType) {
						prev.Body.TailExpr = c.unifyAssign(resType, prev.Body.TailExpr, prev.Body.TailExpr.ExprSpan())
						prev.Body.Type = resType
					}
				}
			case c.valuePos && resType.Kind == TypeNone && bt.Kind != TypeNone && bt.Kind != TypeVoid:
				mat := materializeUntypedExpr(a.Body.TailExpr)
				resType = OptionType(mat)
				for _, prev := range arms {
					if !prev.Body.Diverges && prev.Body.TailExpr != nil && !prev.Body.Type.Equal(resType) {
						prev.Body.TailExpr = c.unifyAssign(resType, prev.Body.TailExpr, prev.Body.TailExpr.ExprSpan())
						prev.Body.Type = resType
					}
					if prev == a {
						break
					}
				}
			case c.valuePos && bt.Kind == TypeNone && resType.Kind != TypeNone && resType.Kind != TypeVoid:
				ut := OptionType(materializeUntyped(resType))
				resType = ut
				for _, prev := range arms {
					if !prev.Body.Diverges && prev.Body.TailExpr != nil && !prev.Body.Type.Equal(resType) {
						prev.Body.TailExpr = c.unifyAssign(resType, prev.Body.TailExpr, prev.Body.TailExpr.ExprSpan())
						prev.Body.Type = resType
					}
					if prev == a {
						break
					}
				}
			case expected != nil && expected.Kind != TypeVoid:
				c.errorf("E0201", a.Span, fmt.Sprintf("`case` arm type `%s` does not match `%s`", bt.String(), resType.String()))
			case c.valuePos:
				c.errorf("E0201", a.Span, fmt.Sprintf("`case` arm type `%s` does not match `%s`", bt.String(), resType.String()))
			default:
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
	if resType.Untyped {
		if expected != nil && expected.Kind != TypeVoid && expected.Kind != TypeError {
			resType = expected
		}
		for _, a := range arms {
			if !a.Body.Diverges && a.Body.TailExpr != nil && a.Body.Type.Untyped {
				coerceUntyped(a.Body.TailExpr, resType)
				a.Body.Type = resType
			}
		}
	}
	return resType, false
}

func (c *checker) convertBitPattern(p *ast.BitPattern, scrutWidth uint8) ([]pat.Segment, []SwitchBinding, bool) {
	segs := make([]pat.Segment, 0, len(p.Segments))
	var bindings []SwitchBinding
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
				default:
					c.errorf("E0401", seg.Span, fmt.Sprintf("invalid character `%c` in bit pattern", clean[i]))
					return nil, nil, false
				}
			}
			segs = append(segs, pat.Segment{Width: uint8(len(clean)), Mask: mask, Value: val, IsWild: allWild, Span: seg.Span})

		case ast.BitSegWild:
			t := c.resolveType(seg.Type)
			if t.Kind != TypeInt || t.Untyped || t.Width == 0 {
				c.errorf("E0401", seg.Span, "wildcard segment width must be an explicit integer type (`uN`/`iN`)")
				return nil, nil, false
			}
			segs = append(segs, pat.Segment{Width: t.Width, IsWild: true, Span: seg.Span})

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
			segs = append(segs, pat.Segment{Width: t.Width, Binding: seg.Name, Signed: t.Signed, Span: seg.Span})
		}
	}

	totalW, _, _, errMsg := pat.CompileSegments(segs)
	if errMsg == "" && totalW == scrutWidth {
		pos := int(totalW)
		for _, seg := range segs {
			pos -= int(seg.Width)
			if seg.Binding != "" {
				bindings = append(bindings, SwitchBinding{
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

func decomposeRangeToPatterns(lo, hi uint64, width uint8, armIdx int, sp span.Span) []pat.Pattern {
	var out []pat.Pattern
	fm := pat.FullMask(width)
	cur := lo & fm
	end := hi & fm
	if cur > end {
		return nil
	}
	for {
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

func (c *checker) checkAsm(e *ast.AsmExpr) Expr {
	ops := make([]AsmOperand, 0, len(e.Operands))
	for _, o := range e.Operands {
		he := c.checkExprVal(o.Expr, nil, true)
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
