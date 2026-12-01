package compiler

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"gosplash.dev/splash/internal/ast"
	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler/internal/codegen"
	"gosplash.dev/splash/internal/compiler/internal/lowering"
	"gosplash.dev/splash/internal/compiler/internal/toolschema"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/types"
	"gosplash.dev/splash/internal/vm"
)

// ToolFormat selects the wire format for a tool manifest.
type ToolFormat = toolschema.Format

const (
	FormatOpenAI    = toolschema.FormatOpenAI
	FormatAnthropic = toolschema.FormatAnthropic
)

// VMAdmissionError describes a verified source form outside the VM subset.
type VMAdmissionError = lowering.AdmissionError

// EmitGo emits Go for the captured program with its original package name.
func (v *VerifiedProgram) EmitGo() (string, error) {
	return v.emitGo(false)
}

// EmitExecutableGo emits Go in package main for native executable builds.
func (v *VerifiedProgram) EmitExecutableGo() (string, error) {
	return v.emitGo(true)
}

func (v *VerifiedProgram) emitGo(executable bool) (string, error) {
	if v == nil || v.verified == nil {
		return "", ErrUnverifiedProgram
	}
	p := v.verified
	var unsupportedForms map[ast.Expr]string
	for _, module := range p.modules {
		if unsupportedForms == nil && (len(module.EnumVariants) != 0 || len(module.EnumConstructors) != 0 ||
			len(module.ResultConstructors) != 0 || len(module.ResultPropagations) != 0 || len(module.ExhaustiveMatches) != 0 ||
			len(module.HostCalls) != 0) {
			unsupportedForms = make(map[ast.Expr]string)
		}
		for expr, variant := range module.EnumVariants {
			if variant.Payload == nil {
				unsupportedForms[expr] = "unit enum constructors"
			}
		}
		for expr := range module.EnumConstructors {
			unsupportedForms[expr] = "payload enum constructors"
		}
		for expr := range module.ResultConstructors {
			unsupportedForms[expr] = "Result constructors"
		}
		for expr := range module.ResultPropagations {
			unsupportedForms[expr] = "Result propagation"
		}
		for expr, descriptor := range module.HostCalls {
			unsupportedForms[expr] = descriptor.Name
		}
		for expr := range module.ExhaustiveMatches {
			// Preserve dormant payload-enum and Result match stubs.
			if enum, ok := module.Types[expr.Subject].(*types.EnumType); ok &&
				!slices.ContainsFunc(enum.Declaration.Variants, func(variant ast.EnumVariant) bool { return variant.Payload != nil }) {
				unsupportedForms[expr] = "match expressions"
			}
		}
	}
	source, err := codegen.NewGoBackend().Emit(p.merged, codegen.Options{
		ApprovalCallers:    p.graph.Callers(p.graph.ApprovalFunctions()),
		FunctionKey:        p.graph.FunctionKey,
		FunctionReferences: p.functionReferences,
		UnsupportedForms:   unsupportedForms,
		PrintlnCalls:       p.printlnCalls,
		LocalNames:         p.localNames,
		Entry:              p.modules[len(p.modules)-1].File,
	})
	if err != nil {
		return "", err
	}
	if module := p.merged.Module; executable && module != nil && module.Name != "main" {
		source = strings.Replace(source, "package "+module.Name+"\n", "package main\n", 1)
	}
	return source, nil
}

// LowerVM admits the captured program to the VM subset and produces fresh IR.
func (v *VerifiedProgram) LowerVM() (ir.Program, error) {
	if v == nil || v.verified == nil {
		return ir.Program{}, ErrUnverifiedProgram
	}
	p := v.verified
	source := lowering.VMSourceApprovalCapture{
		Identity:   func() string { return (&AnalyzedProgram{snapshot: p}).Identity().AnalysisID },
		SourcePath: p.sourcePath,
	}
	return lowering.LowerVM(p.modules, p.effects, nil, &source)
}

func (v *VerifiedProgram) lowerBytecode() (bytecode.Program, error) {
	program, err := v.LowerVM()
	if err != nil {
		return bytecode.Program{}, err
	}
	return bytecode.Lower(program)
}

// EmitClosedVM produces portable application bytecode from verified source.
// The artifact contains executable instructions without governed authority.
func (v *VerifiedProgram) EmitClosedVM() ([]byte, error) {
	executable, err := v.lowerBytecode()
	if err != nil {
		return nil, err
	}
	return bytecode.EncodeClosedApplication(executable)
}

// RunVM validates and executes the captured program through the VM.
func (v *VerifiedProgram) RunVM(output io.Writer, limits vm.Limits) error {
	return v.RunVMWithHost(output, limits, vm.HostAccess{})
}

// RunVMWithInventory executes verified source with a trusted, invocation-local inventory grant.
func (v *VerifiedProgram) RunVMWithInventory(output io.Writer, limits vm.Limits, inventory vm.InventoryAccess) error {
	return v.RunVMWithHost(output, limits, vm.HostAccess{Inventory: inventory})
}

// RunVMWithHost executes verified source with invocation-local trusted host access.
func (v *VerifiedProgram) RunVMWithHost(output io.Writer, limits vm.Limits, access vm.HostAccess) error {
	runtime, err := v.newRuntime(output, limits)
	if err != nil {
		return err
	}
	return runtime.RunMainWithHost(access)
}

// RunVMWithSourceApprovalContext runs verified source with a trusted source
// approval and cooperative cancellation.
func (v *VerifiedProgram) RunVMWithSourceApprovalContext(ctx context.Context, output io.Writer, limits vm.Limits, access vm.SourceApprovalAccess) error {
	runtime, err := v.newRuntime(output, limits)
	if err != nil {
		return err
	}
	return runtime.RunMainWithSourceApprovalContext(ctx, access)
}

func (v *VerifiedProgram) newRuntime(output io.Writer, limits vm.Limits) (*vm.Runtime, error) {
	executable, err := v.lowerBytecode()
	if err != nil {
		return nil, err
	}
	return vm.New(executable, output, limits)
}

// ExportTools serializes the tool declarations in the captured program.
func (v *VerifiedProgram) ExportTools(format ToolFormat) ([]byte, error) {
	if v == nil || v.verified == nil {
		return nil, ErrUnverifiedProgram
	}
	schemas, err := toolschema.Extract(v.verified.modules)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool)
	for _, schema := range schemas {
		if names[schema.Name] {
			return nil, fmt.Errorf("duplicate exported tool name %q", schema.Name)
		}
		names[schema.Name] = true
	}
	return toolschema.Serialize(schemas, format)
}
