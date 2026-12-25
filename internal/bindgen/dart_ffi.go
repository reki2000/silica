package bindgen

import (
	"fmt"
	"strings"
)

type dartTypeMapping struct {
	Native      string
	Dart        string
	StructAnnot string // empty for pointers and nested structs
}

var primitiveDartTypes = map[string]dartTypeMapping{
	"void":                   {Native: "ffi.Void", Dart: "void"},
	"bool":                   {Native: "ffi.Bool", Dart: "bool", StructAnnot: "@ffi.Bool()"},
	"uint8_t":                {Native: "ffi.Uint8", Dart: "int", StructAnnot: "@ffi.Uint8()"},
	"uint16_t":               {Native: "ffi.Uint16", Dart: "int", StructAnnot: "@ffi.Uint16()"},
	"uint32_t":               {Native: "ffi.Uint32", Dart: "int", StructAnnot: "@ffi.Uint32()"},
	"uint64_t":               {Native: "ffi.Uint64", Dart: "int", StructAnnot: "@ffi.Uint64()"},
	"int8_t":                 {Native: "ffi.Int8", Dart: "int", StructAnnot: "@ffi.Int8()"},
	"int16_t":                {Native: "ffi.Int16", Dart: "int", StructAnnot: "@ffi.Int16()"},
	"int32_t":                {Native: "ffi.Int32", Dart: "int", StructAnnot: "@ffi.Int32()"},
	"int64_t":                {Native: "ffi.Int64", Dart: "int", StructAnnot: "@ffi.Int64()"},
	"size_t":                 {Native: "ffi.Size", Dart: "int", StructAnnot: "@ffi.Size()"},
	"intptr_t":               {Native: "ffi.IntPtr", Dart: "int", StructAnnot: "@ffi.IntPtr()"},
	"ptrdiff_t":              {Native: "ffi.IntPtr", Dart: "int", StructAnnot: "@ffi.IntPtr()"},
	"uintptr_t":              {Native: "ffi.UintPtr", Dart: "int", StructAnnot: "@ffi.UintPtr()"},
	"float":                  {Native: "ffi.Float", Dart: "double", StructAnnot: "@ffi.Float()"},
	"double":                 {Native: "ffi.Double", Dart: "double", StructAnnot: "@ffi.Double()"},
	"char":                   {Native: "ffi.Char", Dart: "int", StructAnnot: "@ffi.Char()"},
	"signed char":            {Native: "ffi.SignedChar", Dart: "int", StructAnnot: "@ffi.SignedChar()"},
	"unsigned char":          {Native: "ffi.UnsignedChar", Dart: "int", StructAnnot: "@ffi.UnsignedChar()"},
	"short":                  {Native: "ffi.Short", Dart: "int", StructAnnot: "@ffi.Short()"},
	"short int":              {Native: "ffi.Short", Dart: "int", StructAnnot: "@ffi.Short()"},
	"signed short":           {Native: "ffi.Short", Dart: "int", StructAnnot: "@ffi.Short()"},
	"unsigned short":         {Native: "ffi.UnsignedShort", Dart: "int", StructAnnot: "@ffi.UnsignedShort()"},
	"unsigned short int":     {Native: "ffi.UnsignedShort", Dart: "int", StructAnnot: "@ffi.UnsignedShort()"},
	"int":                    {Native: "ffi.Int", Dart: "int", StructAnnot: "@ffi.Int()"},
	"signed":                 {Native: "ffi.Int", Dart: "int", StructAnnot: "@ffi.Int()"},
	"signed int":             {Native: "ffi.Int", Dart: "int", StructAnnot: "@ffi.Int()"},
	"unsigned":               {Native: "ffi.UnsignedInt", Dart: "int", StructAnnot: "@ffi.UnsignedInt()"},
	"unsigned int":           {Native: "ffi.UnsignedInt", Dart: "int", StructAnnot: "@ffi.UnsignedInt()"},
	"long":                   {Native: "ffi.Long", Dart: "int", StructAnnot: "@ffi.Long()"},
	"long int":               {Native: "ffi.Long", Dart: "int", StructAnnot: "@ffi.Long()"},
	"signed long":            {Native: "ffi.Long", Dart: "int", StructAnnot: "@ffi.Long()"},
	"unsigned long":          {Native: "ffi.UnsignedLong", Dart: "int", StructAnnot: "@ffi.UnsignedLong()"},
	"unsigned long int":      {Native: "ffi.UnsignedLong", Dart: "int", StructAnnot: "@ffi.UnsignedLong()"},
	"long long":              {Native: "ffi.LongLong", Dart: "int", StructAnnot: "@ffi.LongLong()"},
	"long long int":          {Native: "ffi.LongLong", Dart: "int", StructAnnot: "@ffi.LongLong()"},
	"signed long long":       {Native: "ffi.LongLong", Dart: "int", StructAnnot: "@ffi.LongLong()"},
	"unsigned long long":     {Native: "ffi.UnsignedLongLong", Dart: "int", StructAnnot: "@ffi.UnsignedLongLong()"},
	"unsigned long long int": {Native: "ffi.UnsignedLongLong", Dart: "int", StructAnnot: "@ffi.UnsignedLongLong()"},
}

var dartKeywords = map[string]bool{
	"abstract": true, "as": true, "assert": true, "async": true, "await": true,
	"base": true, "break": true, "case": true, "catch": true, "class": true,
	"const": true, "continue": true, "covariant": true, "default": true,
	"deferred": true, "do": true, "dynamic": true, "else": true, "enum": true,
	"export": true, "extends": true, "extension": true, "external": true,
	"factory": true, "false": true, "final": true, "finally": true, "for": true,
	"Function": true, "get": true, "hide": true, "if": true, "implements": true,
	"import": true, "in": true, "interface": true, "is": true, "late": true,
	"library": true, "mixin": true, "new": true, "null": true, "of": true,
	"on": true, "operator": true, "part": true, "required": true, "rethrow": true,
	"return": true, "sealed": true, "set": true, "show": true, "static": true,
	"super": true, "switch": true, "sync": true, "this": true, "throw": true,
	"true": true, "try": true, "typedef": true, "var": true, "void": true,
	"when": true, "while": true, "with": true, "yield": true,
}

func sanitizeDartIdent(name string) string {
	if name == "" {
		return "arg"
	}
	if dartKeywords[name] {
		return name + "_"
	}
	return name
}

func mapCTypeToDart(raw string) dartTypeMapping {
	p := parseCType(raw)
	baseMapping, ok := primitiveDartTypes[p.Base]
	if !ok {
		baseMapping = dartTypeMapping{Native: p.Base, Dart: p.Base}
	}
	if p.PtrDepth == 0 {
		return baseMapping
	}
	ptrType := baseMapping.Native
	for i := 0; i < p.PtrDepth; i++ {
		ptrType = "ffi.Pointer<" + ptrType + ">"
	}
	return dartTypeMapping{
		Native: ptrType,
		Dart:   ptrType,
	}
}

type managedOpaqueSpec struct {
	OpaqueName string
	Destructor ExportFunc
	Creators   []ExportFunc
}

func collectManagedOpaques(mod ExportModule) []managedOpaqueSpec {
	var order []string
	destructors := make(map[string]ExportFunc)
	creators := make(map[string][]ExportFunc)

	for _, fn := range mod.Funcs {
		if fn.IsDestructor && len(fn.Params) > 0 {
			p := parseCType(fn.Params[0].CType)
			if p.PtrDepth > 0 && !isPrimitiveCBase(p.Base) {
				if _, exists := destructors[p.Base]; !exists {
					order = append(order, p.Base)
					destructors[p.Base] = fn
				}
			}
		}
		if fn.IsCreator {
			p := parseCType(fn.ReturnType)
			if p.PtrDepth > 0 && !isPrimitiveCBase(p.Base) {
				creators[p.Base] = append(creators[p.Base], fn)
			}
		}
	}

	specs := make([]managedOpaqueSpec, 0, len(order))
	for _, name := range order {
		specs = append(specs, managedOpaqueSpec{
			OpaqueName: name,
			Destructor: destructors[name],
			Creators:   creators[name],
		})
	}
	return specs
}

// GenerateDartFFI emits Dart 3.14 dart:ffi bindings, opaque/value structs, and NativeFinalizer handles.
func GenerateDartFFI(mod ExportModule) string {
	var b strings.Builder

	b.WriteString("// Code generated by Silica bindgen. DO NOT EDIT.\n")
	b.WriteString("// ignore_for_file: camel_case_types, unused_field\n\n")
	b.WriteString("import 'dart:ffi' as ffi;\n")

	opaques := collectOpaques(mod)
	for _, op := range opaques {
		fmt.Fprintf(&b, "\nfinal class %s extends ffi.Opaque {}\n", op)
	}

	for _, st := range mod.Structs {
		b.WriteByte('\n')
		if len(st.Fields) == 0 {
			fmt.Fprintf(&b, "final class %s extends ffi.Opaque {}\n", st.Name)
			continue
		}
		fmt.Fprintf(&b, "final class %s extends ffi.Struct {\n", st.Name)
		for _, f := range st.Fields {
			dt := mapCTypeToDart(f.CType)
			if dt.StructAnnot != "" {
				fmt.Fprintf(&b, "  %s\n", dt.StructAnnot)
			}
			fmt.Fprintf(&b, "  external %s %s;\n", dt.Dart, sanitizeDartIdent(f.Name))
		}
		b.WriteString("}\n")
	}

	bindingsClass := modulePascalName(mod) + "Bindings"
	managed := collectManagedOpaques(mod)

	fmt.Fprintf(&b, "\nclass %s {\n", bindingsClass)
	b.WriteString("  final ffi.DynamicLibrary _lib;\n\n")
	fmt.Fprintf(&b, "  %s(this._lib);\n\n", bindingsClass)
	fmt.Fprintf(&b, "  factory %s.open(String path) =>\n", bindingsClass)
	fmt.Fprintf(&b, "      %s(ffi.DynamicLibrary.open(path));\n", bindingsClass)

	// Track Dart method names for destructor/creator references.
	methodNames := make(map[string]string, len(mod.Funcs))
	usedMethodNames := make(map[string]bool, len(mod.Funcs))

	for _, fn := range mod.Funcs {
		methodName := uniqueDartMethodName(toCamelCase(fn.Name), usedMethodNames)
		methodNames[fn.Name] = methodName

		retType := mapCTypeToDart(fn.ReturnType)
		nativeParams := make([]string, len(fn.Params))
		dartParams := make([]string, len(fn.Params))
		paramDecls := make([]string, len(fn.Params))
		argNames := make([]string, len(fn.Params))

		usedParamNames := make(map[string]bool, len(fn.Params))
		for i, p := range fn.Params {
			pt := mapCTypeToDart(p.CType)
			nativeParams[i] = pt.Native
			dartParams[i] = pt.Dart
			pName := p.Name
			if strings.TrimSpace(pName) == "" {
				pName = fmt.Sprintf("arg%d", i)
			} else {
				pName = sanitizeDartIdent(toCamelCase(pName))
			}
			pName = uniqueDartParamName(pName, usedParamNames)
			paramDecls[i] = pt.Dart + " " + pName
			argNames[i] = pName
		}

		nativeSig := fmt.Sprintf("%s Function(%s)", retType.Native, strings.Join(nativeParams, ", "))
		dartSig := fmt.Sprintf("%s Function(%s)", retType.Dart, strings.Join(dartParams, ", "))

		fmt.Fprintf(&b, "\n  late final %s _%s = _lib.lookupFunction<\n", dartSig, methodName)
		fmt.Fprintf(&b, "      %s,\n", nativeSig)
		fmt.Fprintf(&b, "      %s>('%s');\n\n", dartSig, fn.Name)

		writeDartDoc(&b, "  ", fn.Doc)
		fmt.Fprintf(&b, "  %s %s(%s) => _%s(%s);\n",
			retType.Dart,
			methodName,
			strings.Join(paramDecls, ", "),
			methodName,
			strings.Join(argNames, ", "),
		)
	}

	for _, spec := range managed {
		camelOp := toCamelCase(spec.OpaqueName)
		ptrField := fmt.Sprintf("_%sDestroyPtr", camelOp)
		finField := fmt.Sprintf("_%sFinalizer", camelOp)
		fmt.Fprintf(&b, "\n  late final ffi.Pointer<ffi.NativeFunction<ffi.Void Function(ffi.Pointer<%s>)>>\n", spec.OpaqueName)
		fmt.Fprintf(&b, "      %s =\n", ptrField)
		fmt.Fprintf(&b, "      _lib.lookup<ffi.NativeFunction<ffi.Void Function(ffi.Pointer<%s>)>>(\n", spec.OpaqueName)
		fmt.Fprintf(&b, "          '%s');\n", spec.Destructor.Name)
		fmt.Fprintf(&b, "\n  late final ffi.NativeFinalizer %s =\n", finField)
		fmt.Fprintf(&b, "      ffi.NativeFinalizer(%s.cast());\n", ptrField)
	}

	b.WriteString("}\n")

	for _, spec := range managed {
		writeManagedHandle(&b, bindingsClass, spec, methodNames)
	}

	return b.String()
}

func writeManagedHandle(
	b *strings.Builder,
	bindingsClass string,
	spec managedOpaqueSpec,
	methodNames map[string]string,
) {
	handleClass := spec.OpaqueName + "Handle"
	camelOp := toCamelCase(spec.OpaqueName)
	finField := fmt.Sprintf("_%sFinalizer", camelOp)
	destroyMethod := methodNames[spec.Destructor.Name]

	fmt.Fprintf(b, "\nfinal class %s implements ffi.Finalizable {\n", handleClass)
	fmt.Fprintf(b, "  final %s _bindings;\n", bindingsClass)
	fmt.Fprintf(b, "  final ffi.Pointer<%s> _ptr;\n", spec.OpaqueName)
	b.WriteString("  bool _disposed = false;\n\n")

	fmt.Fprintf(b, "  %s(this._bindings, this._ptr) {\n", handleClass)
	fmt.Fprintf(b, "    _bindings.%s.attach(\n", finField)
	b.WriteString("      this,\n")
	b.WriteString("      _ptr.cast<ffi.Void>(),\n")
	b.WriteString("      detach: this,\n")
	b.WriteString("    );\n")
	b.WriteString("  }\n")

	for idx, cr := range spec.Creators {
		creatorMethod := methodNames[cr.Name]
		factoryName := "create"
		if idx > 0 {
			factoryName = creatorMethod
		}

		bindingsParam := "bindings"
		usedParamNames := map[string]bool{bindingsParam: true}
		paramDecls := make([]string, 0, len(cr.Params)+1)
		paramDecls = append(paramDecls, fmt.Sprintf("%s %s", bindingsClass, bindingsParam))
		argNames := make([]string, 0, len(cr.Params))

		for i, p := range cr.Params {
			pt := mapCTypeToDart(p.CType)
			pName := p.Name
			if strings.TrimSpace(pName) == "" {
				pName = fmt.Sprintf("arg%d", i)
			} else {
				pName = sanitizeDartIdent(toCamelCase(pName))
			}
			pName = uniqueDartParamName(pName, usedParamNames)
			paramDecls = append(paramDecls, pt.Dart+" "+pName)
			argNames = append(argNames, pName)
		}

		fmt.Fprintf(b, "\n  factory %s.%s(%s) =>\n",
			handleClass, factoryName, strings.Join(paramDecls, ", "))
		fmt.Fprintf(b, "      %s(%s, %s.%s(%s));\n",
			handleClass, bindingsParam, bindingsParam, creatorMethod, strings.Join(argNames, ", "))
	}

	fmt.Fprintf(b, "\n  ffi.Pointer<%s> get pointer {\n", spec.OpaqueName)
	b.WriteString("    if (_disposed) {\n")
	fmt.Fprintf(b, "      throw StateError('%s has been disposed');\n", handleClass)
	b.WriteString("    }\n")
	b.WriteString("    return _ptr;\n")
	b.WriteString("  }\n\n")
	b.WriteString("  bool get isDisposed => _disposed;\n\n")
	b.WriteString("  void dispose() {\n")
	b.WriteString("    if (_disposed) return;\n")
	b.WriteString("    _disposed = true;\n")
	fmt.Fprintf(b, "    _bindings.%s.detach(this);\n", finField)
	fmt.Fprintf(b, "    _bindings.%s(_ptr);\n", destroyMethod)
	b.WriteString("  }\n")
	b.WriteString("}\n")
}

func uniqueDartMethodName(base string, used map[string]bool) string {
	name := sanitizeDartIdent(base)
	for used[name] {
		name += "_"
	}
	used[name] = true
	return name
}

func uniqueDartParamName(base string, used map[string]bool) string {
	name := base
	for used[name] {
		name += "_"
	}
	used[name] = true
	return name
}

func writeDartDoc(b *strings.Builder, indent, doc string) {
	doc = strings.TrimSpace(doc)
	if doc == "" {
		return
	}
	for _, line := range strings.Split(doc, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			fmt.Fprintf(b, "%s///\n", indent)
		} else {
			fmt.Fprintf(b, "%s/// %s\n", indent, line)
		}
	}
}
