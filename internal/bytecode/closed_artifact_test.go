package bytecode

import (
	"errors"
	"testing"

	"gosplash.dev/splash/internal/ir"
)

func TestClosedApplicationSpendsValidationWork(t *testing.T) {
	program := Program{Entry: 0, Functions: []Function{
		{Result: ir.Void, Code: []Instruction{{Op: Const, Kind: ir.Int}, {Op: Print}, {Op: Return}}},
	}}
	budget := flowBudget{remaining: 2}
	err := validate(program, &budget)
	var invalid *ValidationError
	if !errors.As(err, &invalid) || invalid.Detail != "bytecode validation work limit exceeded" {
		t.Fatalf("bounded validation = %v", err)
	}
	if err := Validate(program); err != nil {
		t.Fatalf("ordinary bytecode validation: %v", err)
	}
}
