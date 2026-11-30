package embedding_test

import (
	"errors"
	"testing"

	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/vm"
)

func verifiedFixture(t *testing.T, path string) *compiler.VerifiedProgram {
	t.Helper()
	analyzed, diagnostics, err := compiler.Analyze(path)
	if err != nil {
		t.Fatalf("analyze fixture: %v (%v)", err, diagnostics)
	}
	verified, report, err := compiler.Verify(analyzed)
	if err != nil {
		t.Fatalf("verify fixture: %v (%+v)", err, report)
	}
	return verified
}

func requireVMError(t *testing.T, err error, code vm.ErrorCode) *vm.Error {
	t.Helper()
	var fault *vm.Error
	if !errors.As(err, &fault) || fault.Code != code || fault.Detail == "" {
		t.Fatalf("error = %v, want VM fault %s with detail", err, code)
	}
	return fault
}
