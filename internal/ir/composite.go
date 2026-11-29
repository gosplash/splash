package ir

import "fmt"

const compositeTag Kind = optionalRecordTag | listTag

type CompositeForm uint8

const (
	CompositeList CompositeForm = iota + 1
	CompositeOptional
)

// CompositeType is a list or optional of an already representable kind.
type CompositeType struct {
	Form    CompositeForm
	Payload Kind
}

// CompositeTypes holds program-local kinds that don't have a compact encoding.
type CompositeTypes []CompositeType

func CompositeKind(index int) Kind {
	if index < 0 || uint64(index) >= uint64(optionalRecordTag) {
		return 0
	}
	return compositeTag | Kind(index)
}

func (types CompositeTypes) lookup(kind Kind) (CompositeType, bool) {
	index := kind &^ compositeTag
	if kind&compositeTag != compositeTag || uint64(index) >= uint64(len(types)) {
		return CompositeType{}, false
	}
	return types[index], true
}

func (types CompositeTypes) ListElement(kind Kind) Kind {
	if composite, ok := types.lookup(kind); ok && composite.Form == CompositeList {
		return composite.Payload
	}
	return ListElement(kind)
}

func (types CompositeTypes) OptionalPayload(kind Kind) Kind {
	if composite, ok := types.lookup(kind); ok && composite.Form == CompositeOptional {
		return composite.Payload
	}
	return OptionalPayload(kind)
}

// IsValue checks kind references against a validated composite type table.
func (types CompositeTypes) IsValue(records []Record, enums []Enum, kind Kind) bool {
	if _, ok := types.lookup(kind); ok {
		return true
	}
	return isCompactValue(records, enums, kind)
}

func (types CompositeTypes) validate(records []Record, enums []Enum) error {
	if uint64(len(types)) > uint64(optionalRecordTag) {
		return fmt.Errorf("too many composite types")
	}
	seen := make(map[CompositeType]struct{}, len(types))
	for index, composite := range types {
		// Both extended forms wrap a list. Restrict lookup to the validated
		// prefix so a descriptor cannot depend on itself or a later entry.
		prefix := types[:index]
		if (composite.Form != CompositeList && composite.Form != CompositeOptional) ||
			prefix.ListElement(composite.Payload) == 0 || !prefix.IsValue(records, enums, composite.Payload) {
			return fmt.Errorf("invalid composite type %d", index)
		}
		if _, duplicate := seen[composite]; duplicate {
			return fmt.Errorf("duplicate composite type %d", index)
		}
		seen[composite] = struct{}{}
	}
	return nil
}
