package compiler

import (
	"reflect"
	"slices"

	"gosplash.dev/splash/internal/compiler/internal/toolschema"
)

// ToolInputSchemaComparison compares constraints modeled by the tool exporter.
type ToolInputSchemaComparison struct {
	Status        ComparisonStatus             `json:"status"`
	Complete      bool                         `json:"complete"`
	Changes       []ToolInputSchemaChange      `json:"changes"`
	Uncertainties []ToolInputSchemaUncertainty `json:"uncertainties"`
}

type ToolInputSchemaChange struct {
	Function AuthorityFunctionID     `json:"function"`
	Kind     string                  `json:"kind"`
	Before   *toolschema.InputSchema `json:"before,omitempty"`
	After    *toolschema.InputSchema `json:"after,omitempty"`
}

type ToolInputSchemaUncertainty struct {
	Function        AuthorityFunctionID `json:"function"`
	BaseUnavailable bool                `json:"baseUnavailable,omitempty"`
	HeadUnavailable bool                `json:"headUnavailable,omitempty"`
}

func (c *ToolInputSchemaComparison) add(id AuthorityFunctionID, base authorityFunctionFacts, baseTool bool, head authorityFunctionFacts, headTool bool) {
	before, baseUnavailable := projectToolInputConstraints(base, baseTool)
	after, headUnavailable := projectToolInputConstraints(head, headTool)
	if baseUnavailable || headUnavailable {
		c.Complete = false
		if c.Status == ComparisonUnchanged {
			c.Status = ComparisonIndeterminate
		}
		c.Uncertainties = append(c.Uncertainties, ToolInputSchemaUncertainty{
			Function: id, BaseUnavailable: baseUnavailable, HeadUnavailable: headUnavailable,
		})
		return
	}
	if reflect.DeepEqual(before, after) {
		return
	}
	kind := "modified"
	if before == nil {
		kind = "added"
	} else if after == nil {
		kind = "removed"
	}
	c.Status = ComparisonChanged
	c.Changes = append(c.Changes, ToolInputSchemaChange{
		Function: id, Kind: kind, Before: before, After: after,
	})
}

// A nil projection with no uncertainty means the declaration is not a tool.
func projectToolInputConstraints(fact authorityFunctionFacts, isTool bool) (*toolschema.InputSchema, bool) {
	if !isTool {
		return nil, false
	}
	schema, err := toolschema.ExtractFunction(fact.owner, fact.effects.Function)
	if err != nil {
		return nil, true
	}
	input := schema.InputSchema
	slices.Sort(input.Required)
	input.Required = slices.Compact(input.Required)
	for _, property := range input.Properties {
		normalizeToolProperty(property)
	}
	return &input, false
}

// Each projection owns its property tree. Canonicalizing it leaves export intact.
func normalizeToolProperty(property *toolschema.SchemaProperty) {
	property.Description = ""
	slices.Sort(property.Enum)
	property.Enum = slices.Compact(property.Enum)
	if property.Items != nil {
		normalizeToolProperty(property.Items)
	}
	for _, nested := range property.Properties {
		normalizeToolProperty(nested)
	}
}
