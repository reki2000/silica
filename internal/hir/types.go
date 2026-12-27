// Package hir defines the typed High-level Intermediate Representation (HIR),
// type checker, bit-pattern validator bridge, and monomorphizer for Silica v0.2 and v0.3.
package hir

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// TypeKind identifies the category of a Silica type.
type TypeKind uint8

const (
	TypeVoid TypeKind = iota
	TypeBool
	TypeInt
	TypeFloat
	TypeEndian
	TypeArray
	TypeSlice
	TypePtr
	TypeOwn
	TypeVec
	TypeTuple
	TypeNone
	TypeUnion
	TypeList
	TypeMap
	TypeString
	TypeStr
	TypeFn
	TypeStruct
	TypeEnum
	TypeBitStruct
	TypeView
	TypeTypeParam
	TypeNever
	TypeConst // value of a constant generic parameter: Len holds the value, Elem its integer type
	TypeError
)

// Type represents a resolved Silica type in HIR.
type Type struct {
	Kind      TypeKind
	Width     uint8   // bit width: 1..64 for Int, 32|64 for Float, 16|32|64 for Endian
	Signed    bool    // for Int and Endian
	IsUsize   bool    // true for `usize` (64-bit on this target, distinct from u64)
	IsIsize   bool    // true for `isize` (64-bit on this target, distinct from i64)
	Untyped   bool    // true for untyped integer/float/none literals prior to unification
	BigEndian bool    // true for `u*be`/`i*be`, false for `u*le`/`i*le`
	Elem      *Type   // element/pointee type for Array, Slice, Ptr, Own, Vec, List
	Elems     []*Type // element types for Tuple
	Members   []*Type // canonicalized member types for Union (flattened, deduped, sorted, None last)
	Key       *Type   // key type for Map
	Val       *Type   // value type for Map
	FnParams  []*Type // parameter types for Fn
	FnReturn  *Type   // return type for Fn
	Len       uint64  // length/lane count for Array, Vec
	LenParam  *Type   // array length that is still an unbound constant parameter
	Mutable   bool    // true for `mut []T` and `*mut T`
	Name      string  // name for Struct, Enum, BitStruct, View, TypeParam
	Bound     string  // interface bound for TypeParam (may be empty)
	TypeArgs  []*Type // pending unresolved generic args for Struct template inside generic bodies

	// How each parameter of Fn is passed.
	FnModes []ParamMode
	// "extern", "unsafe" or "interp" for a function that `fn(...)` cannot call, or "".
	FnAbi string
}

var (
	voidType   = &Type{Kind: TypeVoid}
	boolType   = &Type{Kind: TypeBool, Width: 1}
	errorType  = &Type{Kind: TypeError}
	usizeType  = &Type{Kind: TypeInt, Width: 64, Signed: false, IsUsize: true}
	isizeType  = &Type{Kind: TypeInt, Width: 64, Signed: true, IsIsize: true}
	f32Type    = &Type{Kind: TypeFloat, Width: 32}
	f64Type    = &Type{Kind: TypeFloat, Width: 64}
	stringType = &Type{Kind: TypeString}
	strType    = &Type{Kind: TypeStr}
	noneType   = &Type{Kind: TypeNone}
	neverType  = &Type{Kind: TypeNever}
)

// VoidType returns the `void` type.
func VoidType() *Type { return voidType }

// BoolType returns the `bool` type.
func BoolType() *Type { return boolType }

// ErrorType returns the sentinel error type used for error recovery.
func ErrorType() *Type { return errorType }

// UsizeType returns the `usize` type (64-bit unsigned pointer-sized integer).
func UsizeType() *Type { return usizeType }

// IsizeType returns the `isize` type (64-bit signed pointer-sized integer).
func IsizeType() *Type { return isizeType }

// StringType returns the owned `String` type (Move, auto-dropped).
func StringType() *Type { return stringType }

// StrType returns the immutable string literal view `Str` type (Copy).
func StrType() *Type { return strType }

// NoneType returns the built-in `None` unit type.
func NoneType() *Type { return noneType }

// NeverType returns the diverging bottom type (`return`, `break`, `continue`).
func NeverType() *Type { return neverType }

// IntType returns an arbitrary-width integer type (`u1`..`u64` or `i2`..`i64`).
func IntType(width uint8, signed bool) *Type {
	return &Type{Kind: TypeInt, Width: width, Signed: signed}
}

// UntypedIntType returns an untyped integer literal type.
func UntypedIntType(signed bool) *Type {
	return &Type{Kind: TypeInt, Width: 64, Signed: signed, Untyped: true}
}

// FloatType returns `f32` or `f64`.
func FloatType(width uint8) *Type {
	if width == 32 {
		return f32Type
	}
	return f64Type
}

// UntypedFloatType returns an untyped float literal type.
func UntypedFloatType() *Type {
	return &Type{Kind: TypeFloat, Width: 64, Untyped: true}
}

// EndianType returns an explicit-endian integer type (`u16le`, `u16be`, etc.).
func EndianType(width uint8, signed, bigEndian bool) *Type {
	return &Type{Kind: TypeEndian, Width: width, Signed: signed, BigEndian: bigEndian}
}

// ArrayType returns `[length]elem`.
func ArrayType(elem *Type, length uint64) *Type {
	return &Type{Kind: TypeArray, Elem: elem, Len: length}
}

// SliceType returns `[]elem` or `mut []elem`.
func SliceType(elem *Type, mutable bool) *Type {
	return &Type{Kind: TypeSlice, Elem: elem, Mutable: mutable}
}

// PtrType returns `*const elem` or `*mut elem`.
func PtrType(elem *Type, mutable bool) *Type {
	return &Type{Kind: TypePtr, Elem: elem, Mutable: mutable}
}

// OwnType returns `Own[elem]`.
func OwnType(elem *Type) *Type {
	return &Type{Kind: TypeOwn, Elem: elem}
}

// VecType returns a SIMD vector type with lane type elem and lane count length.
func VecType(elem *Type, length uint64) *Type {
	return &Type{Kind: TypeVec, Elem: elem, Len: length}
}

// VecMaskType returns the signed integer SIMD vector type with matching lane
// bit width and lane count (e.g., f32x4 -> i32x4, u8x16 -> i8x16).
func VecMaskType(vt *Type) *Type {
	if vt == nil || vt.Kind != TypeVec || vt.Elem == nil {
		return nil
	}
	return VecType(IntType(vt.Elem.BitWidth(), true), vt.Len)
}

// VecBitsType returns the unsigned integer SIMD vector type with matching lane
// bit width and lane count (e.g., f32x4 -> u32x4, i16x8 -> u16x8).
func VecBitsType(vt *Type) *Type {
	if vt == nil || vt.Kind != TypeVec || vt.Elem == nil {
		return nil
	}
	return VecType(IntType(vt.Elem.BitWidth(), false), vt.Len)
}

// TupleType returns `(elems...)`.
func TupleType(elems []*Type) *Type {
	cp := make([]*Type, len(elems))
	copy(cp, elems)
	return &Type{Kind: TypeTuple, Elems: cp}
}

// UnionType constructs a canonical tagged union type from members:
// nested unions are flattened, duplicates removed, and members sorted
// deterministically with `None` always placed last.
func UnionType(members ...*Type) *Type {
	var flat []*Type
	for _, m := range members {
		if m == nil {
			continue
		}
		if m.Kind == TypeError {
			return ErrorType()
		}
		if m.Kind == TypeUnion {
			flat = append(flat, m.Members...)
			continue
		}
		flat = append(flat, m)
	}
	var uniq []*Type
	for _, m := range flat {
		dup := false
		for _, u := range uniq {
			if u.Equal(m) {
				dup = true
				break
			}
		}
		if !dup {
			uniq = append(uniq, m)
		}
	}
	if len(uniq) == 0 {
		return ErrorType()
	}
	if len(uniq) == 1 {
		return uniq[0]
	}
	sort.Slice(uniq, func(i, j int) bool {
		ni := uniq[i].Kind == TypeNone
		nj := uniq[j].Kind == TypeNone
		if ni != nj {
			return !ni
		}
		return uniq[i].String() < uniq[j].String()
	})
	return &Type{Kind: TypeUnion, Members: uniq}
}

// OptionType returns `elem | None`.
func OptionType(elem *Type) *Type {
	return UnionType(elem, NoneType())
}

// IsNone reports whether t is the `None` unit type.
func (t *Type) IsNone() bool {
	return t != nil && t.Kind == TypeNone
}

// IsUnion reports whether t is a tagged union type.
func (t *Type) IsUnion() bool {
	return t != nil && t.Kind == TypeUnion
}

// UnionIndex returns the canonical index of m in union t, or -1 if absent.
func (t *Type) UnionIndex(m *Type) int {
	if t == nil || t.Kind != TypeUnion || m == nil {
		return -1
	}
	for i, mem := range t.Members {
		if mem.Equal(m) {
			return i
		}
	}
	return -1
}

// UnionHasNone reports whether t is a union containing `None`.
func (t *Type) UnionHasNone() bool {
	return t != nil && t.Kind == TypeUnion && t.UnionIndex(NoneType()) >= 0
}

// OptionElem returns the non-None member if t is a two-member union `T | None`.
func (t *Type) OptionElem() (*Type, bool) {
	if t != nil && t.Kind == TypeUnion && len(t.Members) == 2 && t.Members[1].Kind == TypeNone {
		return t.Members[0], true
	}
	return nil, false
}

// IsNicheOwnNone reports whether t is `Own[T] | None`, which is represented in C
// as a single nullable pointer (`T*`, NULL == None) with 0 tag bytes (8 bytes total).
func (t *Type) IsNicheOwnNone() (*Type, bool) {
	if elem, ok := t.OptionElem(); ok && elem.Kind == TypeOwn {
		return elem, true
	}
	return nil, false
}

// UnionWithout returns the union (or single member) obtained by removing removed from t.
func (t *Type) UnionWithout(removed ...*Type) *Type {
	if t == nil || t.Kind != TypeUnion {
		return t
	}
	var rem []*Type
	for _, mem := range t.Members {
		drop := false
		for _, r := range removed {
			if r != nil && mem.Equal(r) {
				drop = true
				break
			}
		}
		if !drop {
			rem = append(rem, mem)
		}
	}
	return UnionType(rem...)
}

// UnionMemberTag returns the C runtime tag value for memberIdx in union u.
// None always receives tag 0 (matching zero-initialization and moved/empty state);
// all non-None members receive tags 1..k.
func UnionMemberTag(u *Type, memberIdx int) uint8 {
	if u == nil || u.Kind != TypeUnion || memberIdx < 0 || memberIdx >= len(u.Members) {
		return 0
	}
	if u.Members[memberIdx].Kind == TypeNone {
		return 0
	}
	return uint8(memberIdx + 1)
}

// ListType returns `List[elem]`.
func ListType(elem *Type) *Type {
	return &Type{Kind: TypeList, Elem: elem}
}

// MapType returns `Map[key, val]`.
func MapType(key, val *Type) *Type {
	return &Type{Kind: TypeMap, Key: key, Val: val}
}

// FnType returns a function pointer type `fn(params...) ret`.
func FnType(params []*Type, modes []ParamMode, ret *Type) *Type {
	cp := make([]*Type, len(params))
	copy(cp, params)
	if ret == nil {
		ret = VoidType()
	}
	return &Type{Kind: TypeFn, FnParams: cp, FnModes: append([]ParamMode(nil), modes...), FnReturn: ret}
}

// fnRefType returns the type of `&f`.
func fnRefType(params []*ParamDef, ret *Type, abi string) *Type {
	types := make([]*Type, len(params))
	modes := make([]ParamMode, len(params))
	for i, p := range params {
		types[i], modes[i] = p.Type, p.Mode
	}
	t := FnType(types, modes, ret)
	t.FnAbi = abi
	return t
}

// StructType returns a nominal struct type.
func StructType(name string) *Type {
	return &Type{Kind: TypeStruct, Name: name}
}

// EnumType returns a nominal enum type.
func EnumType(name string) *Type {
	return &Type{Kind: TypeEnum, Name: name}
}

// BitStructType returns a nominal bitstruct type.
func BitStructType(name string) *Type {
	return &Type{Kind: TypeBitStruct, Name: name}
}

// ViewType returns a nominal view type.
func ViewType(name string) *Type {
	return &Type{Kind: TypeView, Name: name}
}

// TypeParamType returns a generic type parameter type.
func TypeParamType(name, bound string) *Type {
	return &Type{Kind: TypeTypeParam, Name: name, Bound: bound}
}

// NativeInt returns the host-endian integer type matching an endian type.
func (t *Type) NativeInt() *Type {
	if t == nil || t.Kind != TypeEndian {
		return ErrorType()
	}
	return IntType(t.Width, t.Signed)
}

// String formats the type in Silica syntax.
func (t *Type) String() string {
	if t == nil {
		return "<nil>"
	}
	switch t.Kind {
	case TypeVoid:
		return "void"
	case TypeNever:
		return "never"
	case TypeBool:
		return "bool"
	case TypeString:
		return "String"
	case TypeStr:
		return "Str"
	case TypeInt:
		if t.Untyped {
			if t.Signed {
				return "{signed int}"
			}
			return "{int}"
		}
		if t.IsUsize {
			return "usize"
		}
		if t.IsIsize {
			return "isize"
		}
		if t.Signed {
			return fmt.Sprintf("i%d", t.Width)
		}
		return fmt.Sprintf("u%d", t.Width)
	case TypeFloat:
		if t.Untyped {
			return "{float}"
		}
		return fmt.Sprintf("f%d", t.Width)
	case TypeEndian:
		prefix := "u"
		if t.Signed {
			prefix = "i"
		}
		order := "le"
		if t.BigEndian {
			order = "be"
		}
		return fmt.Sprintf("%s%d%s", prefix, t.Width, order)
	case TypeConst:
		return constArgText(t)
	case TypeArray:
		if t.LenParam != nil {
			return fmt.Sprintf("[%s]%s", t.LenParam.String(), t.Elem.String())
		}
		return fmt.Sprintf("[%d]%s", t.Len, t.Elem.String())
	case TypeSlice:
		if t.Mutable {
			return fmt.Sprintf("mut []%s", t.Elem.String())
		}
		return fmt.Sprintf("[]%s", t.Elem.String())
	case TypePtr:
		if t.Mutable {
			return fmt.Sprintf("*mut %s", t.Elem.String())
		}
		return fmt.Sprintf("*const %s", t.Elem.String())
	case TypeOwn:
		return fmt.Sprintf("Own[%s]", t.Elem.String())
	case TypeVec:
		return fmt.Sprintf("%sx%d", t.Elem.String(), t.Len)
	case TypeTuple:
		parts := make([]string, len(t.Elems))
		for i, el := range t.Elems {
			parts[i] = el.String()
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case TypeNone:
		return "None"
	case TypeUnion:
		parts := make([]string, len(t.Members))
		for i, m := range t.Members {
			parts[i] = m.String()
		}
		return strings.Join(parts, " | ")
	case TypeList:
		return fmt.Sprintf("List[%s]", t.Elem.String())
	case TypeMap:
		return fmt.Sprintf("Map[%s, %s]", t.Key.String(), t.Val.String())
	case TypeFn:
		parts := make([]string, len(t.FnParams))
		for i, p := range t.FnParams {
			parts[i] = p.String()
			if i < len(t.FnModes) && t.FnModes[i] != ModeRead {
				parts[i] = t.FnModes[i].String() + " " + parts[i]
			}
		}
		prefix := "fn("
		switch t.FnAbi {
		case "extern":
			prefix = "extern \"C\" fn("
		case "unsafe":
			prefix = "unsafe fn("
		case "interp":
			prefix = "@cc(interp) fn("
		}
		if t.FnReturn == nil || t.FnReturn.Kind == TypeVoid {
			return prefix + strings.Join(parts, ", ") + ")"
		}
		return prefix + strings.Join(parts, ", ") + ") " + t.FnReturn.String()
	case TypeStruct:
		if len(t.TypeArgs) > 0 {
			parts := make([]string, len(t.TypeArgs))
			for i, a := range t.TypeArgs {
				parts[i] = a.String()
			}
			return t.Name + "[" + strings.Join(parts, ", ") + "]"
		}
		return t.Name
	case TypeEnum, TypeBitStruct, TypeView, TypeTypeParam:
		return t.Name
	case TypeError:
		return "<error>"
	default:
		return "<unknown>"
	}
}

// Equal reports whether t and other represent the exact same Silica type.
func (t *Type) Equal(other *Type) bool {
	if t == other {
		return true
	}
	if t == nil || other == nil {
		return false
	}
	if t.Kind != other.Kind {
		return false
	}
	switch t.Kind {
	case TypeVoid, TypeBool, TypeString, TypeStr, TypeNone, TypeError:
		return true
	case TypeInt:
		return t.Width == other.Width &&
			t.Signed == other.Signed &&
			t.IsUsize == other.IsUsize &&
			t.IsIsize == other.IsIsize &&
			t.Untyped == other.Untyped
	case TypeFloat:
		return t.Width == other.Width && t.Untyped == other.Untyped
	case TypeEndian:
		return t.Width == other.Width && t.Signed == other.Signed && t.BigEndian == other.BigEndian
	case TypeConst:
		return t.Len == other.Len
	case TypeArray, TypeVec:
		return t.LenParam == nil && other.LenParam == nil && t.Len == other.Len && t.Elem.Equal(other.Elem)
	case TypeSlice, TypePtr:
		return t.Mutable == other.Mutable && t.Elem.Equal(other.Elem)
	case TypeOwn, TypeList:
		return t.Elem.Equal(other.Elem)
	case TypeUnion:
		if len(t.Members) != len(other.Members) {
			return false
		}
		for i := range t.Members {
			if !t.Members[i].Equal(other.Members[i]) {
				return false
			}
		}
		return true
	case TypeTuple:
		if len(t.Elems) != len(other.Elems) {
			return false
		}
		for i := range t.Elems {
			if !t.Elems[i].Equal(other.Elems[i]) {
				return false
			}
		}
		return true
	case TypeMap:
		return t.Key.Equal(other.Key) && t.Val.Equal(other.Val)
	case TypeFn:
		if t.FnAbi != other.FnAbi || len(t.FnParams) != len(other.FnParams) {
			return false
		}
		for i := range t.FnParams {
			if t.FnModes[i] != other.FnModes[i] || !t.FnParams[i].Equal(other.FnParams[i]) {
				return false
			}
		}
		return t.FnReturn.Equal(other.FnReturn)
	case TypeStruct:
		if t.Name != other.Name || len(t.TypeArgs) != len(other.TypeArgs) {
			return false
		}
		for i := range t.TypeArgs {
			if !t.TypeArgs[i].Equal(other.TypeArgs[i]) {
				return false
			}
		}
		return true
	case TypeEnum, TypeBitStruct, TypeView, TypeTypeParam:
		return t.Name == other.Name
	default:
		return false
	}
}

// IsSecondClass reports whether t is a second-class borrow type (`Slice`, `View`, or
// a `Tuple`/`Option` transitively containing one) that cannot be stored in structs/enums
// or returned by value.
func (t *Type) IsSecondClass() bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case TypeSlice, TypeView:
		return true
	case TypeUnion:
		for _, m := range t.Members {
			if m.IsSecondClass() {
				return true
			}
		}
		return false
	case TypeTuple:
		for _, el := range t.Elems {
			if el.IsSecondClass() {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// IsInt reports whether t is an integer type (including `usize`, `isize`, and untyped ints).
func (t *Type) IsInt() bool {
	return t != nil && t.Kind == TypeInt
}

// IsUnsignedInt reports whether t is an unsigned integer type (`u1`..`u64`, `usize`,
// or an untyped non-negative integer literal).
func (t *Type) IsUnsignedInt() bool {
	return t != nil && t.Kind == TypeInt && !t.Signed
}

// IsFloat reports whether t is a floating-point type.
func (t *Type) IsFloat() bool {
	return t != nil && t.Kind == TypeFloat
}

// IsEndian reports whether t is an explicit-endian integer type.
func (t *Type) IsEndian() bool {
	return t != nil && t.Kind == TypeEndian
}

// IsStringLike reports whether t is `String` or `Str`.
func (t *Type) IsStringLike() bool {
	return t != nil && (t.Kind == TypeString || t.Kind == TypeStr)
}

// BitWidth returns the bit width for scalar/pointer/ownership/function-pointer types.
// For bitstructs, use Program.TypeBitWidth to resolve the backing width.
func (t *Type) BitWidth() uint8 {
	if t == nil {
		return 0
	}
	switch t.Kind {
	case TypeBool:
		return 1
	case TypeInt, TypeFloat, TypeEndian:
		return t.Width
	case TypePtr, TypeOwn, TypeFn:
		return 64
	default:
		return 0
	}
}

// NeedsDrop reports whether values of type t own heap resources that must be recursively dropped.
func (p *Program) NeedsDrop(t *Type) bool {
	return needsDropRec(t, p, map[string]bool{})
}

func needsDropRec(t *Type, prog *Program, visiting map[string]bool) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case TypeOwn, TypeList, TypeMap, TypeString:
		return true
	case TypeUnion:
		for _, m := range t.Members {
			if needsDropRec(m, prog, visiting) {
				return true
			}
		}
		return false
	case TypeArray:
		return needsDropRec(t.Elem, prog, visiting)
	case TypeTuple:
		for _, el := range t.Elems {
			if needsDropRec(el, prog, visiting) {
				return true
			}
		}
		return false
	case TypeStruct:
		if prog == nil {
			return false
		}
		sd := prog.Structs[t.Name]
		if sd == nil {
			return false
		}
		if sd.DropFunc != "" {
			return true
		}
		key := "s:" + t.Name
		if visiting[key] {
			return false
		}
		visiting[key] = true
		defer delete(visiting, key)
		for _, fname := range sd.Order {
			if needsDropRec(sd.Fields[fname].Type, prog, visiting) {
				return true
			}
		}
		return false
	case TypeEnum:
		if prog == nil {
			return false
		}
		ed := prog.Enums[t.Name]
		if ed == nil || !ed.HasPayloads {
			return false
		}
		key := "e:" + t.Name
		if visiting[key] {
			return false
		}
		visiting[key] = true
		defer delete(visiting, key)
		for _, v := range ed.Variants {
			for _, pt := range v.Payloads {
				if needsDropRec(pt, prog, visiting) {
					return true
				}
			}
		}
		return false
	default:
		return false
	}
}

// IsCopy reports whether values of type t may be implicitly copied rather than moved.
// Types needing drop, @noncopy structs, structs > 64 bytes, or aggregates containing a
// non-Copy type are non-Copy. `Str` is Copy.
func (t *Type) IsCopy(prog *Program) bool {
	return isCopyRec(t, prog, map[string]bool{}, false)
}

// IsPlainData reports whether a value of type t may be copied byte by byte: it is Copy,
// or it would be if arrays and structs had no size limit.
func (t *Type) IsPlainData(prog *Program) bool {
	return isCopyRec(t, prog, map[string]bool{}, true)
}

func isCopyRec(t *Type, prog *Program, visiting map[string]bool, anySize bool) bool {
	if t == nil {
		return true
	}
	switch t.Kind {
	case TypeOwn, TypeList, TypeMap, TypeString, TypeTypeParam:
		return false
	case TypeVoid, TypeBool, TypeInt, TypeFloat, TypeEndian, TypePtr, TypeStr, TypeFn, TypeBitStruct, TypeVec, TypeSlice, TypeView, TypeNone, TypeError:
		return true
	case TypeUnion:
		for _, m := range t.Members {
			if !isCopyRec(m, prog, visiting, anySize) {
				return false
			}
		}
		return true
	case TypeTuple:
		for _, el := range t.Elems {
			if !isCopyRec(el, prog, visiting, anySize) {
				return false
			}
		}
		return true
	case TypeArray:
		if !isCopyRec(t.Elem, prog, visiting, anySize) {
			return false
		}
		if !anySize && prog != nil && prog.SizeOf(t) > 64 {
			return false
		}
		return true
	case TypeEnum:
		if prog == nil {
			return true
		}
		ed := prog.Enums[t.Name]
		if ed == nil || !ed.HasPayloads {
			return true
		}
		key := "e:" + t.Name
		if visiting[key] {
			return false
		}
		visiting[key] = true
		defer delete(visiting, key)
		for _, v := range ed.Variants {
			for _, pt := range v.Payloads {
				if !isCopyRec(pt, prog, visiting, anySize) {
					return false
				}
			}
		}
		return true
	case TypeStruct:
		if prog == nil {
			return false
		}
		sd := prog.Structs[t.Name]
		if sd == nil || sd.IsNonCopy || sd.DropFunc != "" {
			return false
		}
		key := "s:" + t.Name
		if visiting[key] {
			return false
		}
		visiting[key] = true
		defer delete(visiting, key)
		for _, fname := range sd.Order {
			if !isCopyRec(sd.Fields[fname].Type, prog, visiting, anySize) {
				return false
			}
		}
		return anySize || prog.SizeOf(t) <= 64
	default:
		return false
	}
}

// IsCopy reports whether values of type t are Copy within this program.
func (p *Program) IsCopy(t *Type) bool {
	return t.IsCopy(p)
}

// IsLinear reports whether values of type t are `@linear` (or transitively
// contain a `@linear` struct) and must be explicitly consumed before leaving scope.
func (p *Program) IsLinear(t *Type) bool {
	if p == nil || t == nil {
		return false
	}
	return isLinearRec(t, p, make(map[string]bool))
}

func isLinearRec(t *Type, prog *Program, visiting map[string]bool) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case TypeStruct:
		sd := prog.Structs[t.Name]
		if sd == nil {
			return false
		}
		if sd.IsLinear {
			return true
		}
		key := "s:" + t.Name
		if visiting[key] {
			return false
		}
		visiting[key] = true
		defer delete(visiting, key)
		for _, fname := range sd.Order {
			if isLinearRec(sd.Fields[fname].Type, prog, visiting) {
				return true
			}
		}
		return false
	case TypeEnum:
		ed := prog.Enums[t.Name]
		if ed == nil || !ed.HasPayloads {
			return false
		}
		key := "e:" + t.Name
		if visiting[key] {
			return false
		}
		visiting[key] = true
		defer delete(visiting, key)
		for _, v := range ed.Variants {
			for _, pt := range v.Payloads {
				if isLinearRec(pt, prog, visiting) {
					return true
				}
			}
		}
		return false
	case TypeTuple:
		for _, el := range t.Elems {
			if isLinearRec(el, prog, visiting) {
				return true
			}
		}
		return false
	case TypeUnion:
		for _, m := range t.Members {
			if isLinearRec(m, prog, visiting) {
				return true
			}
		}
		return false
	case TypeArray, TypeOwn, TypeList:
		return isLinearRec(t.Elem, prog, visiting)
	case TypeMap:
		return isLinearRec(t.Key, prog, visiting) || isLinearRec(t.Val, prog, visiting)
	default:
		return false
	}
}

// TypeBitWidth returns the bit width of t, resolving bitstructs to their underlying width.
func (p *Program) TypeBitWidth(t *Type) uint8 {
	if t == nil {
		return 0
	}
	if t.Kind == TypeBitStruct && p != nil {
		if bs := p.BitStructs[t.Name]; bs != nil {
			return bs.Width
		}
		return 0
	}
	return t.BitWidth()
}

// SizeOf returns the conservative C ABI byte size of t on a 64-bit LP64 target.
func (p *Program) SizeOf(t *Type) uint64 {
	return sizeOfRec(t, p, map[string]bool{})
}

// AlignOf returns the conservative C ABI alignment of t on a 64-bit LP64 target.
func (p *Program) AlignOf(t *Type) uint64 {
	return alignOfRec(t, p, map[string]bool{})
}

func alignUp(offset, align uint64) uint64 {
	if align <= 1 {
		return offset
	}
	rem := offset % align
	if rem == 0 {
		return offset
	}
	return offset + (align - rem)
}

func storageBytesForBits(bits uint8) uint64 {
	switch {
	case bits == 0:
		return 0
	case bits <= 8:
		return 1
	case bits <= 16:
		return 2
	case bits <= 32:
		return 4
	default:
		return 8
	}
}

func seqLayout(types []*Type, prog *Program, visiting map[string]bool) (size uint64, maxAlign uint64) {
	maxAlign = 1
	var offset uint64
	for _, ft := range types {
		fa := alignOfRec(ft, prog, visiting)
		fs := sizeOfRec(ft, prog, visiting)
		if fa > maxAlign {
			maxAlign = fa
		}
		offset = alignUp(offset, fa)
		offset += fs
	}
	return alignUp(offset, maxAlign), maxAlign
}

func alignOfRec(t *Type, prog *Program, visiting map[string]bool) uint64 {
	if t == nil {
		return 1
	}
	switch t.Kind {
	case TypeVoid, TypeError, TypeBool, TypeNone:
		return 1
	case TypeInt, TypeEndian:
		return storageBytesForBits(t.Width)
	case TypeFloat:
		return uint64(t.Width / 8)
	case TypePtr, TypeOwn, TypeSlice, TypeView, TypeStr, TypeString, TypeList, TypeMap, TypeFn:
		return 8
	case TypeTuple:
		_, a := seqLayout(t.Elems, prog, visiting)
		return a
	case TypeUnion:
		maxA := uint64(1)
		for _, m := range t.Members {
			if m.Kind == TypeNone {
				continue
			}
			if ma := alignOfRec(m, prog, visiting); ma > maxA {
				maxA = ma
			}
		}
		return maxA
	case TypeEnum:
		if prog != nil {
			if ed := prog.Enums[t.Name]; ed != nil && ed.HasPayloads {
				key := "e:" + t.Name
				if visiting[key] {
					return 4
				}
				visiting[key] = true
				defer delete(visiting, key)
				maxA := uint64(4)
				for _, v := range ed.Variants {
					if len(v.Payloads) > 0 {
						_, va := seqLayout(v.Payloads, prog, visiting)
						if va > maxA {
							maxA = va
						}
					}
				}
				return maxA
			}
		}
		return 4
	case TypeBitStruct:
		if prog != nil {
			if bs := prog.BitStructs[t.Name]; bs != nil && bs.UnderlyingType != nil {
				return alignOfRec(bs.UnderlyingType, prog, visiting)
			}
		}
		return 1
	case TypeArray:
		return alignOfRec(t.Elem, prog, visiting)
	case TypeVec:
		sz := sizeOfRec(t.Elem, prog, visiting) * t.Len
		if sz == 0 {
			return 1
		}
		if sz > 16 {
			return 16
		}
		a := uint64(1)
		for a < sz {
			a *= 2
		}
		return a
	case TypeStruct:
		if prog == nil {
			return 1
		}
		sd := prog.Structs[t.Name]
		if sd == nil {
			return 1
		}
		key := "s:" + t.Name
		if visiting[key] {
			return 1
		}
		visiting[key] = true
		defer delete(visiting, key)
		maxAlign := uint64(1)
		for _, fname := range sd.Order {
			fa := alignOfRec(sd.Fields[fname].Type, prog, visiting)
			if fa > maxAlign {
				maxAlign = fa
			}
		}
		return maxAlign
	default:
		return 1
	}
}

func sizeOfRec(t *Type, prog *Program, visiting map[string]bool) uint64 {
	if t == nil {
		return 0
	}
	switch t.Kind {
	case TypeVoid, TypeError, TypeNone:
		return 0
	case TypeBool:
		return 1
	case TypeInt, TypeEndian:
		return storageBytesForBits(t.Width)
	case TypeFloat:
		return uint64(t.Width / 8)
	case TypePtr, TypeOwn, TypeView, TypeFn:
		return 8
	case TypeSlice, TypeStr:
		return 16
	case TypeString, TypeList:
		return 24
	case TypeMap:
		return 32
	case TypeTuple:
		sz, _ := seqLayout(t.Elems, prog, visiting)
		return sz
	case TypeUnion:
		if _, ok := t.IsNicheOwnNone(); ok {
			return 8
		}
		maxPayload := uint64(0)
		maxA := alignOfRec(t, prog, visiting)
		for _, m := range t.Members {
			if m.Kind == TypeNone {
				continue
			}
			if ms := sizeOfRec(m, prog, visiting); ms > maxPayload {
				maxPayload = ms
			}
		}
		if maxPayload == 0 {
			return 1
		}
		unionSize := alignUp(maxPayload, maxA)
		return alignUp(unionSize+1, maxA)
	case TypeEnum:
		if prog != nil {
			if ed := prog.Enums[t.Name]; ed != nil && ed.HasPayloads {
				key := "e:" + t.Name
				if visiting[key] {
					return 4
				}
				visiting[key] = true
				defer delete(visiting, key)
				maxPayload := uint64(0)
				maxA := uint64(4)
				for _, v := range ed.Variants {
					if len(v.Payloads) > 0 {
						vs, va := seqLayout(v.Payloads, prog, visiting)
						if vs > maxPayload {
							maxPayload = vs
						}
						if va > maxA {
							maxA = va
						}
					}
				}
				off := alignUp(4, maxA)
				return alignUp(off+maxPayload, maxA)
			}
		}
		return 4
	case TypeBitStruct:
		if prog != nil {
			if bs := prog.BitStructs[t.Name]; bs != nil && bs.UnderlyingType != nil {
				return sizeOfRec(bs.UnderlyingType, prog, visiting)
			}
		}
		return 0
	case TypeArray, TypeVec:
		return sizeOfRec(t.Elem, prog, visiting) * t.Len
	case TypeStruct:
		if prog == nil {
			return 0
		}
		sd := prog.Structs[t.Name]
		if sd == nil {
			return 0
		}
		key := "s:" + t.Name
		if visiting[key] {
			return 0
		}
		visiting[key] = true
		defer delete(visiting, key)
		var offset uint64
		maxAlign := uint64(1)
		for _, fname := range sd.Order {
			ft := sd.Fields[fname].Type
			fa := alignOfRec(ft, prog, visiting)
			fs := sizeOfRec(ft, prog, visiting)
			if fa > maxAlign {
				maxAlign = fa
			}
			offset = alignUp(offset, fa)
			offset += fs
		}
		return alignUp(offset, maxAlign)
	default:
		return 0
	}
}

// isValidMapKey reports whether t is a valid `Map[K, V]` key type.
// Allowed: integers `u8..u64`/`i8..i64`/`usize`, or `String`/`Str`.
func isValidMapKey(t *Type) bool {
	if t == nil {
		return false
	}
	if t.Kind == TypeString || t.Kind == TypeStr {
		return true
	}
	if t.Kind == TypeInt && !t.Untyped {
		if t.IsUsize {
			return true
		}
		if t.IsIsize {
			return false
		}
		return t.Width == 8 || t.Width == 16 || t.Width == 32 || t.Width == 64
	}
	return false
}

// parsePrimitiveType parses built-in scalar, endian, SIMD, `String`, and `Str` type names.
func parsePrimitiveType(name string) (*Type, bool) {
	switch name {
	case "void":
		return VoidType(), true
	case "None":
		return NoneType(), true
	case "bool":
		return BoolType(), true
	case "usize":
		return UsizeType(), true
	case "isize":
		return IsizeType(), true
	case "f32":
		return FloatType(32), true
	case "f64":
		return FloatType(64), true
	case "String":
		return StringType(), true
	case "Str":
		return StrType(), true
	case "u16le":
		return EndianType(16, false, false), true
	case "u16be":
		return EndianType(16, false, true), true
	case "u32le":
		return EndianType(32, false, false), true
	case "u32be":
		return EndianType(32, false, true), true
	case "u64le":
		return EndianType(64, false, false), true
	case "u64be":
		return EndianType(64, false, true), true
	case "i16le":
		return EndianType(16, true, false), true
	case "i16be":
		return EndianType(16, true, true), true
	case "i32le":
		return EndianType(32, true, false), true
	case "i32be":
		return EndianType(32, true, true), true
	case "i64le":
		return EndianType(64, true, false), true
	case "i64be":
		return EndianType(64, true, true), true
	case "u8x16":
		return VecType(IntType(8, false), 16), true
	case "u16x8":
		return VecType(IntType(16, false), 8), true
	case "u32x4":
		return VecType(IntType(32, false), 4), true
	case "u64x2":
		return VecType(IntType(64, false), 2), true
	case "i8x16":
		return VecType(IntType(8, true), 16), true
	case "i16x8":
		return VecType(IntType(16, true), 8), true
	case "i32x4":
		return VecType(IntType(32, true), 4), true
	case "i64x2":
		return VecType(IntType(64, true), 2), true
	case "f32x4":
		return VecType(FloatType(32), 4), true
	case "f64x2":
		return VecType(FloatType(64), 2), true
	}

	if len(name) >= 2 && (name[0] == 'u' || name[0] == 'i') {
		rest := name[1:]
		if strings.HasPrefix(rest, "0") {
			return nil, false
		}
		n, err := strconv.Atoi(rest)
		if err != nil {
			return nil, false
		}
		if name[0] == 'u' && n >= 1 && n <= 64 {
			return IntType(uint8(n), false), true
		}
		if name[0] == 'i' && n >= 2 && n <= 64 {
			return IntType(uint8(n), true), true
		}
	}
	return nil, false
}

// fitsIntLiteral reports whether an integer literal (mag, neg) fits in target integer type t.
func fitsIntLiteral(mag uint64, neg bool, t *Type) bool {
	if t == nil || t.Kind != TypeInt {
		return false
	}
	if t.Untyped {
		return true
	}
	w := t.Width
	if !t.Signed {
		if neg && mag != 0 {
			return false
		}
		if w >= 64 {
			return true
		}
		maxVal := (uint64(1) << w) - 1
		return mag <= maxVal
	}
	// Signed integer of width w in [2..64].
	if w >= 64 {
		if neg {
			return mag <= (uint64(1) << 63)
		}
		return mag <= (uint64(1)<<63)-1
	}
	maxPos := (uint64(1) << (w - 1)) - 1
	maxNeg := uint64(1) << (w - 1)
	if neg {
		return mag <= maxNeg
	}
	return mag <= maxPos
}
