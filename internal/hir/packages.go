package hir

import (
	"fmt"
	"reflect"
	"strings"

	"silica/internal/ast"
	"silica/internal/span"
)

// Package is a directory of source files. Alias is the last part of its import path, and is
// empty for the package that is compiled. Imports maps the aliases that the package imports.
type Package struct {
	Alias   string
	Prefix  string
	Files   []*ast.File
	Imports map[string]*Package

	names map[string]*topName
}

// topName is a top-level name of a package. Global is its name in the linked program.
type topName struct {
	global string
	pub    bool
	isFunc bool
}

// LinkPackages turns packages into the files of one package. It gives each top-level name of an
// imported package a unique prefix (`__pkg_<alias>__`, extended if needed to avoid colliding with
// any declared name), and resolves the names in all files to those. Externs and exported functions
// keep their names, as C code uses them. The last package is the one that is compiled.
func LinkPackages(pkgs []*Package, diags *span.DiagBag) []*ast.File {
	rawNames := make(map[string]bool)
	for _, p := range pkgs {
		p.collectRawNames(rawNames)
	}
	global := make(map[string]bool)
	for _, p := range pkgs {
		if p.Alias != "" {
			prefix := "__pkg_" + p.Alias + "__"
			for hasPrefixCollision(rawNames, prefix) {
				prefix = "_" + prefix + "_"
			}
			p.Prefix = prefix
		}
		p.collectNames()
		for name, t := range p.names {
			if t.global == name {
				global[name] = true
			}
		}
	}
	main := pkgs[len(pkgs)-1]
	var files []*ast.File
	for _, p := range pkgs {
		for _, f := range p.Files {
			l := &linker{pkg: p, global: global, diags: diags, aliases: map[string]*Package{}, scopes: []map[string]bool{{}}}
			for _, imp := range f.Imports {
				if len(imp.Path) == 0 {
					continue
				}
				alias := imp.Path[len(imp.Path)-1]
				if q := p.Imports[alias]; q != nil {
					l.aliases[alias] = q
				}
				if p.names[alias] != nil {
					diags.Errorf("E0201", imp.Span, fmt.Sprintf("the imported package `%s` has the name of a declaration of this package", alias))
				}
			}
			for _, d := range f.Decls {
				l.decl(d)
			}
			if p != main && len(main.Files) > 0 {
				f.Package = main.Files[0].Package
			}
			files = append(files, f)
		}
	}
	return files
}

func hasPrefixCollision(names map[string]bool, prefix string) bool {
	for n := range names {
		if strings.Contains(n, prefix) {
			return true
		}
	}
	return false
}

func (p *Package) collectRawNames(dst map[string]bool) {
	for _, f := range p.Files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.ConstDecl:
				dst[d.Name] = true
			case *ast.StructDecl:
				dst[d.Name] = true
			case *ast.EnumDecl:
				dst[d.Name] = true
			case *ast.BitStructDecl:
				dst[d.Name] = true
			case *ast.ViewDecl:
				dst[d.Name] = true
			case *ast.InterfaceDecl:
				dst[d.Name] = true
			case *ast.FnDecl:
				dst[d.Name] = true
			case *ast.ExternBlock:
				for _, s := range d.Sigs {
					dst[s.Name] = true
				}
			}
		}
	}
}

func (p *Package) collectNames() {
	p.names = make(map[string]*topName)
	add := func(name string, pub, isFunc, keep bool) {
		global := name
		if p.Prefix != "" && !keep {
			global = p.Prefix + name
		}
		p.names[name] = &topName{global: global, pub: pub, isFunc: isFunc}
	}
	for _, f := range p.Files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.ConstDecl:
				add(d.Name, d.Pub, false, false)
			case *ast.StructDecl:
				add(d.Name, d.Pub, false, false)
			case *ast.EnumDecl:
				add(d.Name, d.Pub, false, false)
			case *ast.BitStructDecl:
				add(d.Name, d.Pub, false, false)
			case *ast.ViewDecl:
				add(d.Name, d.Pub, false, false)
			case *ast.InterfaceDecl:
				add(d.Name, d.Pub, false, false)
			case *ast.FnDecl:
				add(d.Name, d.Pub, true, hasAttr(convertAttrs(d.Attrs), "export"))
			case *ast.ExternBlock:
				for _, s := range d.Sigs {
					add(s.Name, d.Pub, true, true)
				}
			}
		}
	}
}

// linker resolves the names of one file.
type linker struct {
	pkg     *Package
	aliases map[string]*Package
	global  map[string]bool // names without a prefix, of any package
	diags   *span.DiagBag
	scopes  []map[string]bool // local names; the value is true for a type parameter
}

func (l *linker) push() { l.scopes = append(l.scopes, map[string]bool{}) }
func (l *linker) pop()  { l.scopes = l.scopes[:len(l.scopes)-1] }

func (l *linker) bind(isType bool, names ...string) {
	for _, n := range names {
		l.scopes[len(l.scopes)-1][n] = isType
	}
}

func (l *linker) local(name string) (isType, ok bool) {
	for i := len(l.scopes) - 1; i >= 0; i-- {
		if t, ok := l.scopes[i][name]; ok {
			return t, true
		}
	}
	return false, false
}

// own resolves a name without a package.
func (l *linker) own(name string, sp span.Span) string {
	if t := l.pkg.names[name]; t != nil {
		return t.global
	}
	if _, builtin := builtinRuntimeFuncs[name]; l.global[name] && !builtin {
		l.diags.Errorf("E0201", sp, fmt.Sprintf("undefined name `%s`; another package declares it", name))
	}
	return name
}

// imported resolves `alias.name`. It reports false when alias is not an imported package.
func (l *linker) imported(alias, name string, sp span.Span) (string, bool) {
	q := l.aliases[alias]
	if _, isLocal := l.local(alias); q == nil || isLocal {
		return "", false
	}
	t := q.names[name]
	if t == nil {
		l.diags.Errorf("E0201", sp, fmt.Sprintf("package `%s` has no `%s`", alias, name))
		return name, true
	}
	if !t.pub {
		l.diags.Errorf("E0201", sp, fmt.Sprintf("`%s` of package `%s` is not `pub`", name, alias))
	}
	return t.global, true
}

// typeName resolves the name of a type, which may have a package.
func (l *linker) typeName(name string, sp span.Span) string {
	if alias, rest, dotted := strings.Cut(name, "."); dotted {
		if g, ok := l.imported(alias, rest, sp); ok {
			return g
		}
		return name
	}
	if isType, ok := l.local(name); name == "" || (ok && isType) {
		return name
	}
	return l.own(name, sp)
}

// free returns the function that `x.name(...)` may call when x has no such method.
func (l *linker) free(name string) string {
	if t := l.pkg.names[name]; t != nil && t.isFunc {
		return t.global
	}
	return "-"
}

func (l *linker) decl(d ast.Decl) {
	name := func(s *string) {
		if t := l.pkg.names[*s]; t != nil {
			*s = t.global
		}
	}
	l.push()
	defer l.pop()
	switch d := d.(type) {
	case *ast.ConstDecl:
		name(&d.Name)
	case *ast.StructDecl:
		name(&d.Name)
		l.bind(true, d.TypeParams...)
		for i := range d.Attrs {
			if d.Attrs[i].Name == "drop" {
				l.walk(reflect.ValueOf(d.Attrs[i].Args))
			}
		}
	case *ast.EnumDecl:
		name(&d.Name)
	case *ast.BitStructDecl:
		name(&d.Name)
	case *ast.ViewDecl:
		name(&d.Name)
		d.Target = l.typeName(d.Target, d.Span)
		for i := range d.Fields {
			d.Fields[i].SubView = l.typeName(d.Fields[i].SubView, d.Fields[i].Span)
		}
	case *ast.InterfaceDecl:
		name(&d.Name)
	case *ast.ImplDecl:
		d.InterfaceName = l.typeName(d.InterfaceName, d.Span)
		d.TargetName = l.typeName(d.TargetName, d.Span)
		l.bind(true, d.TypeParams...)
		l.walk(reflect.ValueOf(d.TypeParamTypes))
		if len(d.TypeParams) == 0 {
			for _, a := range d.TargetTypeArgs {
				if nt, ok := a.Type.(*ast.NamedType); ok {
					l.bind(true, nt.Name)
				}
			}
		}
		l.walk(reflect.ValueOf(d.TargetTypeArgs))
		for _, m := range d.Methods {
			l.fn(m)
		}
		return
	case *ast.FnDecl:
		name(&d.Name)
		l.fn(d)
		return
	}
	l.fields(reflect.ValueOf(d).Elem())
}

func (l *linker) fn(d *ast.FnDecl) {
	l.push()
	defer l.pop()
	l.bind(true, d.TypeParams...)
	l.walk(reflect.ValueOf(d.TypeParamTypes))
	l.walk(reflect.ValueOf(d.Params))
	l.walk(reflect.ValueOf(&d.ReturnType).Elem())
	for _, p := range d.Params {
		l.bind(false, p.Name)
	}
	l.walk(reflect.ValueOf(d.Body))
}

// fields walks the fields of a node, which stand in the order of the source.
func (l *linker) fields(v reflect.Value) {
	for i := 0; i < v.NumField(); i++ {
		l.walk(v.Field(i))
	}
}

func (l *linker) walk(v reflect.Value) {
	switch v.Kind() {
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			l.walk(v.Index(i))
		}
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		if ex, ok := v.Interface().(ast.Expr); ok {
			if r := l.packageName(ex); r != nil {
				v.Set(reflect.ValueOf(r))
				return
			}
		}
		if p, ok := v.Interface().(*ast.EnumPattern); ok && !strings.Contains(p.EnumName, ".") {
			// `case pkg.Name:` is a type or a constant
			if g, ok := l.imported(p.EnumName, p.VariantName, p.Span); ok {
				v.Set(reflect.ValueOf(&ast.TypePattern{Type: &ast.NamedType{Name: g, Span: p.Span}, Span: p.Span}))
				return
			}
		}
		l.walk(v.Elem())
	case reflect.Pointer:
		if !v.IsNil() {
			l.node(v)
		}
	case reflect.Struct:
		switch n := v.Addr().Interface().(type) {
		case *ast.Attr, *span.Span:
			return
		case *ast.SwitchArm:
			l.push()
			defer l.pop()
		case *ast.CascadeStep:
			if n.Kind == ast.CascadeCall {
				n.Free = l.free(n.Name)
			}
		case *ast.BitSeg:
			l.bind(false, n.Name)
		}
		l.fields(v)
	}
}

// packageName returns the expression that stands for `pkg.name` or `pkg.name(...)`, or nil.
func (l *linker) packageName(ex ast.Expr) ast.Expr {
	switch x := ex.(type) {
	case *ast.FieldExpr:
		if id, ok := x.Target.(*ast.IdentExpr); ok {
			if g, ok := l.imported(id.Name, x.Field, x.Span); ok {
				return &ast.IdentExpr{Name: g, Span: x.Span}
			}
		}
	case *ast.MethodCallExpr:
		if id, ok := x.Receiver.(*ast.IdentExpr); ok {
			if g, ok := l.imported(id.Name, x.Method, x.Span); ok {
				l.walk(reflect.ValueOf(x.Args))
				return &ast.CallExpr{Callee: &ast.IdentExpr{Name: g, Span: x.Span}, Args: x.Args, Span: x.Span}
			}
		}
	}
	return nil
}

// node walks what a pointer refers to, and binds the names that it declares.
func (l *linker) node(v reflect.Value) {
	switch n := v.Interface().(type) {
	case *ast.IdentExpr:
		if _, ok := l.local(n.Name); !ok {
			n.Name = l.own(n.Name, n.Span)
		}
	case *ast.NamedType:
		n.Name = l.typeName(n.Name, n.Span)
	case *ast.StructLitExpr:
		n.Name = l.typeName(n.Name, n.Span)
	case *ast.EnumPattern:
		n.EnumName = l.typeName(n.EnumName, n.Span)
		l.bind(false, n.Bindings...)
	case *ast.TypePattern:
		if n.Binding != "" {
			defer l.bind(false, n.Binding)
		}
	case *ast.MethodCallExpr:
		n.Free = l.free(n.Method)
	case *ast.FieldExpr:
		n.Free = l.free(n.Field)
	case *ast.LetStmt:
		defer l.bind(false, n.Name)
	case *ast.VarStmt:
		defer l.bind(false, n.Name)
	case *ast.LetTupleStmt:
		defer l.bind(false, n.Names...)
	case *ast.ForInStmt:
		l.walk(reflect.ValueOf(&n.Iter).Elem())
		l.push()
		defer l.pop()
		l.bind(false, n.KeyVar, n.ValVar)
		l.walk(reflect.ValueOf(n.Body))
		return
	case *ast.BlockExpr, *ast.ForClauseStmt:
		l.push()
		defer l.pop()
	}
	l.fields(v.Elem())
}
