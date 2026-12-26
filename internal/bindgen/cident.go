package bindgen

var cKeywords = map[string]bool{
	"auto": true, "break": true, "case": true, "char": true, "const": true,
	"continue": true, "default": true, "do": true, "double": true, "else": true,
	"enum": true, "extern": true, "float": true, "for": true, "goto": true,
	"if": true, "inline": true, "int": true, "long": true, "register": true,
	"restrict": true, "return": true, "short": true, "signed": true, "sizeof": true,
	"static": true, "struct": true, "switch": true, "typedef": true, "union": true,
	"unsigned": true, "void": true, "volatile": true, "while": true,
	"bool": true, "true": true, "false": true, "alignas": true, "alignof": true,
	"constexpr": true, "nullptr": true, "static_assert": true, "thread_local": true,
	"typeof": true, "typeof_unqual": true,
}

// CIdent returns the C name of a Silica identifier; C keywords are renamed.
func CIdent(name string) string {
	if cKeywords[name] {
		return "slc_v_" + name
	}
	return name
}
