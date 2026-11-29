package ir

const EnumBase Kind = 1 << 29

// Enum describes a nominal unit enum with declaration-order ordinals.
type Enum struct {
	VariantCount uint32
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
