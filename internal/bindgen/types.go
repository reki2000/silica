package bindgen

import (
	"strings"
	"unicode"
)

// ExportField describes a single field of a C-compatible exported struct.
type ExportField struct {
	Name  string
	CType string // e.g. "uint8_t", "uint16_t", "uint32_t", "int32_t", "bool", "float", "double"
}

// ExportStruct describes a non-opaque value struct exported to C and Dart FFI.
type ExportStruct struct {
	Name   string
	Fields []ExportField
}

// ExportParam describes a single parameter of an exported C ABI function.
type ExportParam struct {
	Name     string
	CType    string // e.g. "uint8_t", "uint32_t", "const uint8_t*", "uint8_t*", "GameBoy*", "void*"
	IsOpaque bool   // true for pointer to opaque struct/Own<T> handle
}

// ExportFunc describes an exported C ABI function.
type ExportFunc struct {
	Name         string
	Params       []ExportParam
	ReturnType   string // e.g. "void", "uint8_t", "uint32_t", "GameBoy*"
	IsCreator    bool   // returns newly allocated opaque handle
	IsDestructor bool   // destroys opaque handle passed as param 0
	Doc          string
}

// ExportModule describes a Silica module's exported FFI surface.
type ExportModule struct {
	Name    string // e.g. "sm83"
	LibName string // e.g. "sm83" -> libsm83.so / sm83.dll
	Structs []ExportStruct
	Opaques []string // opaque struct names (e.g. "GameBoy")
	Funcs   []ExportFunc
}

type parsedCType struct {
	Base      string // canonical base type without const or pointer stars
	IsConst   bool
	PtrDepth  int
	Raw       string
}

func parseCType(raw string) parsedCType {
	s := strings.TrimSpace(raw)
	if s == "" {
		return parsedCType{Base: "void", Raw: "void"}
	}

	ptrDepth := 0
	for {
		s = strings.TrimSpace(s)
		if strings.HasSuffix(s, "*") {
			ptrDepth++
			s = strings.TrimSuffix(s, "*")
			continue
		}
		if strings.HasSuffix(s, "const") && (len(s) == len("const") || unicode.IsSpace(rune(s[len(s)-len("const")-1]))) {
			s = strings.TrimSpace(strings.TrimSuffix(s, "const"))
			continue
		}
		break
	}

	isConst := false
	if strings.HasPrefix(s, "const") && len(s) > len("const") && unicode.IsSpace(rune(s[len("const")])) {
		isConst = true
		s = strings.TrimSpace(s[len("const"):])
	}

	return parsedCType{
		Base:     canonicalBaseCType(s),
		IsConst:  isConst,
		PtrDepth: ptrDepth,
		Raw:      strings.TrimSpace(raw),
	}
}

func canonicalBaseCType(base string) string {
	// Collapse internal whitespace (e.g. "unsigned   long" -> "unsigned long")
	fields := strings.Fields(base)
	norm := strings.Join(fields, " ")
	switch norm {
	case "":
		return "void"
	case "u8":
		return "uint8_t"
	case "u16":
		return "uint16_t"
	case "u32":
		return "uint32_t"
	case "u64":
		return "uint64_t"
	case "i8":
		return "int8_t"
	case "i16":
		return "int16_t"
	case "i32":
		return "int32_t"
	case "i64":
		return "int64_t"
	case "usize":
		return "size_t"
	case "isize":
		return "intptr_t"
	case "f32":
		return "float"
	case "f64":
		return "double"
	case "_Bool":
		return "bool"
	default:
		return norm
	}
}

func formatCType(raw string) string {
	p := parseCType(raw)
	var b strings.Builder
	if p.IsConst {
		b.WriteString("const ")
	}
	b.WriteString(p.Base)
	for i := 0; i < p.PtrDepth; i++ {
		b.WriteByte('*')
	}
	return b.String()
}

func isPrimitiveCBase(base string) bool {
	switch base {
	case "void", "bool",
		"uint8_t", "uint16_t", "uint32_t", "uint64_t",
		"int8_t", "int16_t", "int32_t", "int64_t",
		"size_t", "intptr_t", "uintptr_t", "ptrdiff_t",
		"float", "double",
		"char", "signed char", "unsigned char",
		"short", "short int", "signed short", "unsigned short", "unsigned short int",
		"int", "signed", "signed int", "unsigned", "unsigned int",
		"long", "long int", "signed long", "unsigned long", "unsigned long int",
		"long long", "long long int", "signed long long", "unsigned long long", "unsigned long long int":
		return true
	default:
		return false
	}
}

func collectOpaques(mod ExportModule) []string {
	seen := make(map[string]bool)
	structSet := make(map[string]bool, len(mod.Structs))
	for _, s := range mod.Structs {
		if s.Name != "" {
			structSet[s.Name] = true
		}
	}

	var out []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] || structSet[name] || isPrimitiveCBase(name) {
			return
		}
		seen[name] = true
		out = append(out, name)
	}

	for _, name := range mod.Opaques {
		add(name)
	}
	for _, fn := range mod.Funcs {
		if fn.IsCreator {
			p := parseCType(fn.ReturnType)
			if p.PtrDepth > 0 {
				add(p.Base)
			}
		}
		if fn.IsDestructor && len(fn.Params) > 0 {
			p := parseCType(fn.Params[0].CType)
			if p.PtrDepth > 0 {
				add(p.Base)
			}
		}
		for _, param := range fn.Params {
			if param.IsOpaque {
				p := parseCType(param.CType)
				if p.PtrDepth > 0 {
					add(p.Base)
				}
			}
		}
	}
	return out
}

func splitIdentWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == '_' || r == '-' || r == '.' || unicode.IsSpace(r)
	})
}

func toPascalCase(s string) string {
	words := splitIdentWords(s)
	if len(words) == 0 {
		return ""
	}
	var b strings.Builder
	for _, w := range words {
		runes := []rune(w)
		if len(runes) == 0 {
			continue
		}
		runes[0] = unicode.ToUpper(runes[0])
		b.WriteString(string(runes))
	}
	return b.String()
}

func toCamelCase(s string) string {
	words := splitIdentWords(s)
	if len(words) == 0 {
		return ""
	}
	var b strings.Builder
	for i, w := range words {
		runes := []rune(w)
		if len(runes) == 0 {
			continue
		}
		if i == 0 {
			allUpper := true
			hasLetter := false
			for _, r := range runes {
				if unicode.IsLetter(r) {
					hasLetter = true
					if !unicode.IsUpper(r) {
						allUpper = false
						break
					}
				}
			}
			if hasLetter && allUpper {
				b.WriteString(strings.ToLower(w))
			} else {
				runes[0] = unicode.ToLower(runes[0])
				b.WriteString(string(runes))
			}
		} else {
			runes[0] = unicode.ToUpper(runes[0])
			b.WriteString(string(runes))
		}
	}
	return b.String()
}

func modulePascalName(mod ExportModule) string {
	base := strings.TrimSpace(mod.Name)
	if base == "" {
		base = strings.TrimSpace(mod.LibName)
	}
	if base == "" {
		return "Native"
	}
	p := toPascalCase(base)
	if p == "" {
		return "Native"
	}
	return p
}

func moduleLibName(mod ExportModule) string {
	lib := strings.TrimSpace(mod.LibName)
	if lib != "" {
		return lib
	}
	name := strings.TrimSpace(mod.Name)
	if name != "" {
		return name
	}
	return "module"
}
