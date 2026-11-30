package compiler_test

import (
	"bytes"
	"errors"
	"testing"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

func TestEmitGovernedVMRequiresVerifiedSelection(t *testing.T) {
	var unverified compiler.VerifiedProgram
	decl := compiler.AuthorityFunctionID{Path: "warehouse.splash", Module: "warehouse", Name: "stock"}
	if raw, err := unverified.EmitGovernedVM(); raw != nil || !errors.Is(err, compiler.ErrUnverifiedProgram) {
		t.Fatalf("unverified main emission = %x, %v", raw, err)
	}
	if raw, err := unverified.EmitGovernedVMTool(decl); raw != nil || !errors.Is(err, compiler.ErrUnverifiedProgram) {
		t.Fatalf("unverified tool emission = %x, %v", raw, err)
	}
	verified := verify(t, analyze(t, writeSource(t, t.TempDir(), "warehouse.splash", warehouseToolSource)))
	for _, wrong := range []compiler.AuthorityFunctionID{
		{Path: "other.splash", Module: "warehouse", Name: "stock"},
		{Path: "warehouse.splash", Module: "warehouse", Name: "hidden_stock"},
	} {
		raw, err := verified.EmitGovernedVMTool(wrong)
		var fault *vm.Error
		if raw != nil || !errors.As(err, &fault) || fault.Code != vm.ToolInvocationDenied {
			t.Fatalf("emission for unavailable declaration %+v = %x, %v", wrong, raw, err)
		}
	}
	raw, err := verified.EmitGovernedVMTool(decl)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := bytecode.DecodeGovernedApplication(bytes.NewReader(raw))
	if err != nil || loaded.Entry != -1 || len(loaded.ToolExports) != 1 || loaded.ToolExports[0].Declaration != ir.ToolDeclaration(decl) {
		t.Fatalf("decoded exact tool %+v, %v", loaded.ToolExports, err)
	}
}
