// Package hir defines the typed High-level Intermediate Representation (HIR),
// type checker, bit-pattern validator bridge, and monomorphizer for Silica v0.1.
package hir

import (
	"fmt"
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
	TypeStruct
	TypeEnum
	TypeBitStruct
	TypeView
	TypeTypeParam
	TypeError
)

// Type represents a resolved Silica type in HIR.
type Type struct {
	Kind      TypeKind
	Width     uint8  // bit width: 1..64 for Int, 32|64 for Float, 16|32|64 for Endian
	Signed    bool   // for Int and Endian
	IsUsize   bool   // true for `usize` (64-bit on this target, distinct from u64)
	IsIsize   bool   // true for `isize` (64-bit on this target, distinct from i64)
	Untyped   bool   // true for untyped integer/float literals prior to unification
	BigEndian bool   // true for `u*be`/`i*be`, false for `u*le`/`i*le`
	Elem      *Type  // element/pointee type for Array, Slice, Ptr, Own, Vec
	Len       uint64 // length/lane count for Array, Vec
	Mutable   bool   // true for `mut []T` and `*mut T`
	Name      string // name for Struct, Enum, BitStruct, View, TypeParam
	Bound     string // interface bound for TypeParam (may be empty)
}

var (
	voidType  = &Type{Kind: TypeVoid}
	boolType  = &Type{Kind: TypeBool, Width: 1}
	errorType = &Type{Kind: TypeError}
	usizeType = &Type{Kind: TypeInt, Width: 64, Signed: false, IsUsize: true}
	isizeType = &Type{Kind: TypeInt, Width: 64, Signed: true, IsIsize: true}
	f32Type   = &Type{Kind: TypeFloat, Width: 32}
	f64Type   = &Type{Kind: TypeFloat, Width: 64}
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

// ArrayType returns `[elem; length]`.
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

// OwnType returns `Own<elem>`.
func OwnType(elem *Type) *Type {
	return &Type{Kind: TypeOwn, Elem: elem}
}

// VecType returns `vec<elem, length>`.
func VecType(elem *Type, length uint64) *Type {
	return &Type{Kind: TypeVec, Elem: elem, Len: length}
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
	case TypeBool:
		return "bool"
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
	case TypeArray:
		return fmt.Sprintf("[%s; %d]", t.Elem.String(), t.Len)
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
		return fmt.Sprintf("Own<%s>", t.Elem.String())
	case TypeVec:
		return fmt.Sprintf("vec<%s, %d>", t.Elem.String(), t.Len)
	case TypeStruct, TypeEnum, TypeBitStruct, TypeView, TypeTypeParam:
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
	case TypeVoid, TypeBool, TypeError:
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
	case TypeArray, TypeVec:
		return t.Len == other.Len && t.Elem.Equal(other.Elem)
	case TypeSlice, TypePtr:
		return t.Mutable == other.Mutable && t.Elem.Equal(other.Elem)
	case TypeOwn:
		return t.Elem.Equal(other.Elem)
	case TypeStruct, TypeEnum, TypeBitStruct, TypeView, TypeTypeParam:
		return t.Name == other.Name
	default:
		return false
	}
}

// IsSecondClass reports whether t is a second-class borrow type (`Slice` or `View`)
// that cannot be stored inside structs/enums or returned by value.
func (t *Type) IsSecondClass() bool {
	return t != nil && (t.Kind == TypeSlice || t.Kind == TypeView)
}

// IsInt reports whether t is an integer type (including `usize`, `isize`, and untyped ints).
func (t *Type) IsInt() bool {
	return t != nil && t.Kind == TypeInt
}

// IsFloat reports whether t is a floating-point type.
func (t *Type) IsFloat() bool {
	return t != nil && t.Kind == TypeFloat
}

// IsEndian reports whether t is an explicit-endian integer type.
func (t *Type) IsEndian() bool {
	return t != nil && t.Kind == TypeEndian
}

// BitWidth returns the bit width for scalar/pointer/ownership types.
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
	case TypePtr, TypeOwn:
		return 64
	default:
		return 0
	}
}

// IsCopy reports whether values of type t may be implicitly copied rather than moved.
// Own<T>, @noncopy structs, structs with non-Copy fields, and aggregates > 64 bytes are non-Copy.
func (t *Type) IsCopy(prog *Program) bool {
	return isCopyRec(t, prog, map[string]bool{})
}

func isCopyRec(t *Type, prog *Program, visiting map[string]bool) bool {
	if t == nil {
		return true
	}
	switch t.Kind {
	case TypeOwn:
		return false
	case TypeVoid, TypeBool, TypeInt, TypeFloat, TypeEndian, TypePtr, TypeEnum, TypeBitStruct, TypeVec, TypeSlice, TypeView, TypeError:
		return true
	case TypeArray:
		if !isCopyRec(t.Elem, prog, visiting) {
			return false
		}
		if prog != nil && prog.SizeOf(t) > 64 {
			return false
		}
		return true
	case TypeStruct:
		if prog == nil {
			return false
		}
		sd := prog.Structs[t.Name]
		if sd == nil || sd.IsNonCopy {
			return false
		}
		if visiting[t.Name] {
			return false
		}
		visiting[t.Name] = true
		defer delete(visiting, t.Name)
		for _, fname := range sd.Order {
			if !isCopyRec(sd.Fields[fname].Type, prog, visiting) {
				return false
			}
		}
		return prog.SizeOf(t) <= 64
	case TypeTypeParam:
		return false
	default:
		return false
	}
}

// IsCopy reports whether values of type t are Copy within this program.
func (p *Program) IsCopy(t *Type) bool {
	return t.IsCopy(p)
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

func alignOfRec(t *Type, prog *Program, visiting map[string]bool) uint64 {
	if t == nil {
		return 1
	}
	switch t.Kind {
	case TypeVoid, TypeError:
		return 1
	case TypeBool:
		return 1
	case TypeInt, TypeEndian:
		return storageBytesForBits(t.Width)
	case TypeFloat:
		return uint64(t.Width / 8)
	case TypePtr, TypeOwn, TypeSlice, TypeView:
		return 8
	case TypeEnum:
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
		// Match ext_vector_type alignment: next power of 2 up to 16/sz.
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
		if sd == nil || visiting[t.Name] {
			return 1
		}
		visiting[t.Name] = true
		defer delete(visiting, t.Name)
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
	case TypeVoid, TypeError:
		return 0
	case TypeBool:
		return 1
	case TypeInt, TypeEndian:
		return storageBytesForBits(t.Width)
	case TypeFloat:
		return uint64(t.Width / 8)
	case TypePtr, TypeOwn, TypeView:
		return 8
	case TypeSlice:
		return 16
	case TypeEnum:
		return 4
	case TypeBitStruct:
		if prog != nil {
			if bs := prog.BitStructs[t.Name]; bs != nil && bs.UnderlyingType != nil {
				return sizeOfRec(bs.UnderlyingType, prog, visiting)
			}
		}
		return 0
	case TypeArray:
		return sizeOfRec(t.Elem, prog, visiting) * t.Len
	case TypeVec:
		return sizeOfRec(t.Elem, prog, visiting) * t.Len
	case TypeStruct:
		if prog == nil {
			return 0
		}
		sd := prog.Structs[t.Name]
		if sd == nil || visiting[t.Name] {
			return 0
		}
		visiting[t.Name] = true
		defer delete(visiting, t.Name)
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

// parsePrimitiveType parses built-in scalar and endian type names.
func parsePrimitiveType(name string) (*Type, bool) {
	switch name {
	case "void":
		return VoidType(), true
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
