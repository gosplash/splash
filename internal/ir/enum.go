package ir

import "slices"

const EnumBase Kind = 1 << 29

// Enum describes a nominal enum with declaration-order ordinals. A nil
// Payloads slice denotes an enum with only unit variants. In a nonnil slice,
// zero in a variant slot denotes a unit variant.
type Enum struct {
	VariantCount uint32
	Payloads     []Kind
}

func EnumKind(index int) Kind {
	if index < 0 || uint64(index) >= uint64(optionalRecordTag-EnumBase) {
		return 0
	}
	return EnumBase + Kind(index)
}

func EnumFor(enums []Enum, kind Kind) (Enum, bool) {
	if !IsEnumKind(kind) || uint64(kind-EnumBase) >= uint64(len(enums)) {
		return Enum{}, false
	}
	return enums[kind-EnumBase], true
}

func IsEnumKind(kind Kind) bool {
	return kind >= EnumBase && kind < optionalRecordTag
}

func (enum Enum) HasVariant(index int) bool {
	return index >= 0 && uint64(index) < uint64(enum.VariantCount)
}

// VariantPayload returns zero for a unit variant. Its index must be valid.
func (enum Enum) VariantPayload(index int) Kind {
	if enum.Payloads == nil {
		return 0
	}
	return enum.Payloads[index]
}

// CloneEnums copies enum schemas and their variant payload tables.
func CloneEnums(enums []Enum) []Enum {
	cloned := slices.Clone(enums)
	for index := range cloned {
		cloned[index].Payloads = slices.Clone(enums[index].Payloads)
	}
	return cloned
}
