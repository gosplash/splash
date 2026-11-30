package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/vm"
)

const (
	closedVMCaseID = "closed-vm.literal-total"
	closedVMEntry  = "main.splash"
	closedVMModule = "verification_probe"
	closedVMOracle = "42\n"
)

type closedVMLimits struct {
	Instructions   uint64 `json:"instructions"`
	Frames         int    `json:"frames"`
	AggregateSlots uint64 `json:"aggregateSlots"`
	OutputBytes    int    `json:"outputBytes"`
}

var closedVMProfileLimits = closedVMLimits{Instructions: 100, Frames: 4, AggregateSlots: 16, OutputBytes: 32}

type closedVMInput struct {
	Path   string `json:"path"`
	Role   string `json:"role"`
	Status string `json:"status"`
	Digest string `json:"digest,omitempty"`
}

type closedVMInputs struct {
	Source       closedVMInput `json:"source"`
	Oracle       closedVMInput `json:"oracle"`
	Limits       closedVMInput `json:"limits"`
	OutsideScope closedVMInput `json:"outsideScope"`
}

type closedVMMeasurement struct {
	HarnessDigest     string `json:"harnessDigest,omitempty"`
	CompilerDigest    string `json:"compilerDigest,omitempty"`
	RuntimeDigest     string `json:"runtimeDigest,omitempty"`
	EnvironmentDigest string `json:"environmentDigest"`
	GoVersion         string `json:"goVersion"`
	GOOS              string `json:"goos"`
	GOARCH            string `json:"goarch"`
}

type closedVMSnapshot struct {
	SnapshotDigest     string                        `json:"snapshotDigest"`
	Inputs             closedVMInputs                `json:"inputs"`
	Limits             *closedVMLimits               `json:"limits"`
	Identity           *compiler.AnalysisIdentity    `json:"identity"`
	Root               *compiler.AuthorityFunctionID `json:"root"`
	SourceVerification string                        `json:"sourceVerification"`
	EffectComplete     bool                          `json:"effectComplete"`
	Diagnostics        []checkDiagnostic             `json:"diagnostics"`
	Admission          string                        `json:"admission"`
	Reason             string                        `json:"reason,omitempty"`
	HostImports        int                           `json:"hostImports"`
	ToolExports        int                           `json:"toolExports"`
	ApprovalGates      int                           `json:"approvalGates"`
	ApprovalCapture    bool                          `json:"approvalCapture"`
	BytecodeDigest     string                        `json:"bytecodeDigest,omitempty"`
}

type closedVMPrepared struct {
	evidence closedVMSnapshot
	runtime  *vm.Runtime
	output   *closedVMOutput
}

type closedVMOutput struct {
	data     bytes.Buffer
	limit    int
	exceeded bool
}

func (o *closedVMOutput) Write(data []byte) (int, error) {
	if len(data) > o.limit-o.data.Len() {
		o.exceeded = true
		return 0, errors.New("closed VM output limit exceeded")
	}
	return o.data.Write(data)
}

type closedVMProposal struct {
	SchemaVersion            int                 `json:"schemaVersion"`
	CaseID                   string              `json:"caseId"`
	Mode                     string              `json:"mode"`
	Decision                 string              `json:"decision"`
	Reasons                  []string            `json:"reasons"`
	RequiresReplay           bool                `json:"requiresReplay"`
	Mandatory                bool                `json:"mandatory"`
	OracleDigest             string              `json:"oracleDigest"`
	Measurement              closedVMMeasurement `json:"measurement"`
	ExpectedExecutableDigest string              `json:"expectedExecutableDigest,omitempty"`
	Base                     closedVMSnapshot    `json:"base"`
	Candidate                closedVMSnapshot    `json:"candidate"`
}

type closedVMPreparation struct {
	SchemaVersion            int                 `json:"schemaVersion"`
	CaseID                   string              `json:"caseId"`
	Mode                     string              `json:"mode"`
	Status                   string              `json:"status"`
	Reasons                  []string            `json:"reasons"`
	RequiresReplay           bool                `json:"requiresReplay"`
	Mandatory                bool                `json:"mandatory"`
	OracleDigest             string              `json:"oracleDigest"`
	Measurement              closedVMMeasurement `json:"measurement"`
	ExpectedExecutableDigest string              `json:"expectedExecutableDigest"`
	Base                     closedVMSnapshot    `json:"base"`
	Candidate                closedVMSnapshot    `json:"candidate"`
}

type closedVMExecution struct {
	Status         string `json:"status"`
	Reason         string `json:"reason,omitempty"`
	Error          string `json:"error,omitempty"`
	Output         string `json:"output"`
	OutputBytes    []byte `json:"outputBase64"`
	OutputDigest   string `json:"outputDigest,omitempty"`
	BytecodeDigest string `json:"bytecodeDigest,omitempty"`
}

type closedVMReplay struct {
	SchemaVersion       int               `json:"schemaVersion"`
	CaseID              string            `json:"caseId"`
	ProposalDigest      string            `json:"proposalDigest"`
	ProposalMatched     bool              `json:"proposalMatched"`
	MeasurementMatched  bool              `json:"measurementMatched"`
	ConfirmedUnaffected bool              `json:"confirmedUnaffected"`
	Base                closedVMExecution `json:"base"`
	Candidate           closedVMExecution `json:"candidate"`
}

func closedVMDigest(data []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}

func measureClosedVM() closedVMMeasurement {
	measurement := closedVMMeasurement{GoVersion: runtime.Version(), GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	measurement.EnvironmentDigest = closedVMDigest([]byte("closed-vm-platform-v1\n" + measurement.GoVersion + "\n" + measurement.GOOS + "\n" + measurement.GOARCH))
	if digest, err := executableDigest(); err == nil {
		value := fmt.Sprintf("sha256:%x", digest)
		measurement.HarnessDigest, measurement.CompilerDigest, measurement.RuntimeDigest = value, value, value
	}
	return measurement
}

func captureClosedVMInput(root *os.Root, path, role string, limit int64) (closedVMInput, []byte) {
	input := closedVMInput{Path: path, Role: role, Status: "unavailable"}
	if root == nil {
		return input, nil
	}
	info, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		input.Status = "missing"
		return input, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return input, nil
	}
	file, err := root.Open(path)
	if err != nil {
		return input, nil
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(info, actual) {
		return input, nil
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return input, nil
	}
	input.Status, input.Digest = "captured", closedVMDigest(data)
	return input, data
}

func parseClosedVMLimits(raw []byte) *closedVMLimits {
	var instructions, slots *uint64
	var frames, output *int
	fields := map[string]any{
		"instructions": &instructions, "frames": &frames, "aggregateSlots": &slots, "outputBytes": &output,
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if opening, err := decoder.Token(); err != nil || opening != json.Delim('{') {
		return nil
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		field := fields[key]
		if err != nil || !ok || field == nil || decoder.Decode(field) != nil {
			return nil
		}
		delete(fields, key)
	}
	if closing, err := decoder.Token(); err != nil || closing != json.Delim('}') ||
		len(fields) != 0 || decoder.Decode(new(json.RawMessage)) != io.EOF ||
		instructions == nil || frames == nil || slots == nil || output == nil {
		return nil
	}
	limits := closedVMLimits{*instructions, *frames, *slots, *output}
	if limits.Instructions > closedVMProfileLimits.Instructions || limits.Frames < 0 || limits.Frames > closedVMProfileLimits.Frames ||
		limits.AggregateSlots > closedVMProfileLimits.AggregateSlots || limits.OutputBytes < 0 || limits.OutputBytes > closedVMProfileLimits.OutputBytes {
		return nil
	}
	return &limits
}

func prepareClosedVM(dir string) closedVMPrepared {
	prepared := closedVMPrepared{evidence: closedVMSnapshot{
		Admission: "unavailable", SourceVerification: "unavailable", Diagnostics: []checkDiagnostic{},
	}}
	evidence := &prepared.evidence
	var root *os.Root
	dir = trimClosedVMSeparators(dir)
	if info, err := os.Lstat(dir); err == nil && info.IsDir() {
		if opened, err := os.OpenRoot(dir); err == nil {
			defer opened.Close()
			if actual, err := opened.Stat("."); err == nil && os.SameFile(info, actual) {
				root = opened
			}
		}
	}
	source, contents := captureClosedVMInput(root, closedVMEntry, "compiler_source", 64<<10)
	oracle, _ := captureClosedVMInput(root, "oracle.txt", "declared_oracle", 4096)
	config, rawLimits := captureClosedVMInput(root, "limits.json", "execution_limits", 4096)
	context, _ := captureClosedVMInput(root, "unrelated.splash", "outside_scope_context", 64<<10)
	evidence.Inputs = closedVMInputs{Source: source, Oracle: oracle, Limits: config, OutsideScope: context}
	snapshot := sha256.New()
	for _, input := range []closedVMInput{source, oracle, config, context} {
		fmt.Fprintf(snapshot, "%s\n%s\n%s\n", input.Path, input.Status, input.Digest)
	}
	evidence.SnapshotDigest = fmt.Sprintf("sha256:%x", snapshot.Sum(nil))
	evidence.Limits = parseClosedVMLimits(rawLimits)
	if source.Status != "captured" {
		evidence.Reason = "source_unavailable"
		return prepared
	}
	if evidence.Limits == nil {
		evidence.Reason = "limits_unavailable_or_unsupported"
		return prepared
	}
	analyzed, diagnostics, err := compiler.AnalyzeCapturedSources(closedVMEntry, map[string][]byte{closedVMEntry: contents})
	evidence.Diagnostics = appendCheckDiagnostics(evidence.Diagnostics, diagnostics)
	if err != nil {
		evidence.Reason = "source_analysis_failed"
		return prepared
	}
	identity := analyzed.Identity()
	evidence.Identity = &identity
	if analyzed.HasSourceImports() {
		evidence.Reason = "source_imports_outside_closed_scope"
		return prepared
	}
	verified, policy, err := compiler.Verify(analyzed)
	evidence.Diagnostics = appendCheckDiagnostics(evidence.Diagnostics, append(policy.Violations, policy.Incomplete...))
	evidence.EffectComplete = policy.EffectsComplete
	if err != nil {
		evidence.SourceVerification, evidence.Reason = "indeterminate", "source_not_verified"
		if len(policy.Violations) != 0 {
			evidence.SourceVerification = "rejected"
		}
		return prepared
	}
	evidence.SourceVerification = "verified"
	contract, err := analyzed.InspectFunction(closedVMModule + ".main")
	if err != nil || contract.Symbol != closedVMModule+".main" || contract.Declaration.File != closedVMEntry {
		evidence.Reason = "checked_entry_mismatch"
		return prepared
	}
	evidence.Root = &compiler.AuthorityFunctionID{Path: closedVMEntry, Module: closedVMModule, Name: "main"}
	program, err := verified.LowerVM()
	if err != nil {
		evidence.Reason = "outside_vm_subset"
		return prepared
	}
	if program.Entry < 0 || program.Entry >= len(program.Functions) || program.Functions[program.Entry].Source != contract.Declaration {
		evidence.Reason = "lowered_entry_mismatch"
		return prepared
	}
	executable, err := bytecode.Lower(program)
	if err != nil {
		evidence.Reason = "bytecode_lowering_failed"
		return prepared
	}
	evidence.HostImports, evidence.ToolExports = len(executable.HostImports), len(executable.ToolExports)
	evidence.ApprovalGates, evidence.ApprovalCapture = len(executable.SourceApprovalGates), executable.SourceApprovalCapture != ""
	if evidence.HostImports != 0 || evidence.ToolExports != 0 || evidence.ApprovalGates != 0 || evidence.ApprovalCapture {
		evidence.Reason = "external_vm_metadata_present"
		return prepared
	}
	if !evidence.EffectComplete || contract.Gap != nil || contract.Declared != 0 || contract.Inferred != 0 {
		evidence.Reason = "effect_evidence_not_closed"
		return prepared
	}
	encoding, err := json.Marshal(executable)
	if err != nil {
		evidence.Reason = "bytecode_identity_unavailable"
		return prepared
	}
	limits := evidence.Limits
	output := &closedVMOutput{limit: limits.OutputBytes}
	machine, err := vm.New(executable, output, vm.Limits{
		Instructions: limits.Instructions, Frames: limits.Frames, AggregateSlots: &limits.AggregateSlots,
	})
	if err != nil {
		evidence.Reason = "bytecode_validation_failed"
		return prepared
	}
	evidence.Admission, evidence.BytecodeDigest = "admitted", closedVMDigest(encoding)
	prepared.runtime, prepared.output = machine, output
	return prepared
}

func (prepared closedVMPrepared) replay() closedVMExecution {
	result := closedVMExecution{Status: "not_run", Reason: prepared.evidence.Reason}
	if prepared.runtime == nil {
		return result
	}
	err := prepared.runtime.RunMain()
	result.BytecodeDigest = prepared.evidence.BytecodeDigest
	result.OutputBytes = bytes.Clone(prepared.output.data.Bytes())
	if result.OutputBytes == nil {
		result.OutputBytes = []byte{}
	}
	result.Output, result.OutputDigest = string(result.OutputBytes), closedVMDigest(result.OutputBytes)
	switch {
	case prepared.output.exceeded:
		result.Status, result.Reason = "failed", "output_limit"
	case err != nil:
		result.Status, result.Reason, result.Error = "failed", "execution_failed", err.Error()
	case result.Output != closedVMOracle:
		result.Status, result.Reason = "failed", "literal_oracle_mismatch"
	default:
		result.Status = "passed"
	}
	return result
}

func closedVMPreparationReasons(base, candidate closedVMSnapshot, measurement closedVMMeasurement, oracleDigest, expectedExecutable string) []string {
	reasons := []string{}
	for _, item := range []struct {
		side     string
		snapshot closedVMSnapshot
	}{{"base", base}, {"candidate", candidate}} {
		snapshot := item.snapshot
		if snapshot.Admission != "admitted" {
			reasons = append(reasons, item.side+":"+snapshot.Reason)
		}
		if snapshot.Inputs.Oracle.Digest != oracleDigest {
			reasons = append(reasons, item.side+":oracle_outside_closed_profile")
		}
		if snapshot.Limits == nil || *snapshot.Limits != closedVMProfileLimits {
			reasons = append(reasons, item.side+":limits_outside_closed_profile")
		}
	}
	if base.Inputs.Limits.Digest != candidate.Inputs.Limits.Digest {
		reasons = append(reasons, "limits_bytes_changed")
	}
	if measurement.HarnessDigest == "" {
		reasons = append(reasons, "executable_measurement_unavailable")
	} else if expectedExecutable != "" && measurement.HarnessDigest != expectedExecutable {
		reasons = append(reasons, "expected_executable_mismatch")
	}
	if len(reasons) == 0 && base.Inputs.Source.Digest == candidate.Inputs.Source.Digest &&
		(*base.Identity != *candidate.Identity || base.BytecodeDigest != candidate.BytecodeDigest) {
		reasons = append(reasons, "capture_or_bytecode_identity_mismatch")
	}
	return reasons
}

func proposeClosedVM(base, candidate closedVMSnapshot, measurement closedVMMeasurement, mandatory bool, expectedExecutable string) closedVMProposal {
	proposal := closedVMProposal{
		SchemaVersion: 1, CaseID: closedVMCaseID, Mode: "shadow", RequiresReplay: true, Mandatory: mandatory,
		OracleDigest: closedVMDigest([]byte(closedVMOracle)), Measurement: measurement, ExpectedExecutableDigest: expectedExecutable,
		Base: base, Candidate: candidate, Decision: "fallback",
	}
	proposal.Reasons = closedVMPreparationReasons(base, candidate, measurement, proposal.OracleDigest, expectedExecutable)
	if len(proposal.Reasons) != 0 {
		return proposal
	}
	if base.Inputs.Source.Digest != candidate.Inputs.Source.Digest {
		proposal.Decision, proposal.Reasons = "required", []string{"source_bytes_changed"}
	} else if mandatory {
		proposal.Decision, proposal.Reasons = "required", []string{"mandatory_obligation"}
	} else {
		proposal.Decision, proposal.Reasons = "unaffected", []string{"identical_closed_inputs"}
	}
	return proposal
}

func writeClosedVMEvidence(root *os.Root, path string, record any) ([]byte, error) {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_, writeErr := file.Write(data)
	return data, errors.Join(writeErr, file.Close())
}

func closedVMProposalMatches(root *os.Root, frozen []byte) bool {
	input, current := captureClosedVMInput(root, "proposal.json", "frozen_proposal", int64(len(frozen)))
	return input.Status == "captured" && bytes.Equal(current, frozen)
}

func trimClosedVMSeparators(path string) string {
	minimum := len(filepath.VolumeName(path)) + 1
	for len(path) > minimum && os.IsPathSeparator(path[len(path)-1]) {
		path = path[:len(path)-1]
	}
	return path
}

func closedVMNamedPath(path string) (string, error) {
	directory, leaf := filepath.Split(trimClosedVMSeparators(path))
	if leaf == "" || leaf == "." || leaf == ".." {
		return "", errors.New("evidence directory must have a new name")
	}
	if directory == "" {
		directory = "."
	}
	// Resolve the parent before joining the new leaf. Cleaning the raw
	// spelling can move a '..' across a symlink and change its meaning.
	selected, err := os.Stat(directory)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return "", err
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return "", err
	}
	physical, err := os.Stat(parent)
	if err != nil || !physical.IsDir() || !os.SameFile(selected, physical) {
		return "", errors.New("evidence directory parent could not be identified")
	}
	return filepath.Join(parent, leaf), nil
}

var errClosedVMOutputOverlap = errors.New("evidence directory must be outside both fixture directories")

func closedVMOutputPath(base, candidate, output string) (string, error) {
	output, err := closedVMNamedPath(output)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(output)
	var fixtures []os.FileInfo
	for _, input := range []string{base, candidate} {
		if info, err := os.Stat(trimClosedVMSeparators(input)); err == nil && info.IsDir() {
			fixtures = append(fixtures, info)
			continue
		}
		// The absent root has no directory identity. Guard its selected path
		// as well so publishing evidence cannot create the fixture itself.
		path, err := closedVMNamedPath(input)
		if err != nil {
			path, err = filepath.Abs(input)
			if err != nil {
				return "", err
			}
		}
		relative, err := filepath.Rel(path, output)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return "", errClosedVMOutputOverlap
		}
	}
	// Path spelling can differ for the same directory on case-insensitive
	// filesystems. Compare the actual ancestors before creating any files.
	for ancestor := parent; ; ancestor = filepath.Dir(ancestor) {
		info, err := os.Stat(ancestor)
		if err != nil {
			return "", fmt.Errorf("inspect evidence directory ancestor: %w", err)
		}
		for _, fixture := range fixtures {
			if os.SameFile(info, fixture) {
				return "", errClosedVMOutputOverlap
			}
		}
		if filepath.Dir(ancestor) == ancestor {
			break
		}
	}
	return output, nil
}

func runClosedVMEvidenceCommand(args []string) error {
	if len(args) < 3 || args[0] == "" || args[1] == "" || args[2] == "" {
		return errors.New("usage: splash closed-vm-evidence BASE_DIR CANDIDATE_DIR OUTPUT_DIR [--mandatory] [--expected-executable-digest SHA256] [--prepare-only]")
	}
	options := flag.NewFlagSet("closed-vm-evidence", flag.ContinueOnError)
	options.SetOutput(io.Discard)
	mandatory := options.Bool("mandatory", false, "require replay as an explicit obligation")
	prepareOnly := options.Bool("prepare-only", false, "publish preparation evidence without replay")
	expected := options.String("expected-executable-digest", "", "independently measured executable digest")
	if err := options.Parse(args[3:]); err != nil {
		return err
	}
	if options.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", options.Arg(0))
	}
	var digestErr error
	options.Visit(func(option *flag.Flag) {
		if option.Name == "expected-executable-digest" {
			hexDigest, prefixed := strings.CutPrefix(*expected, "sha256:")
			decoded, err := hex.DecodeString(hexDigest)
			if !prefixed || err != nil || len(decoded) != sha256.Size || hexDigest != strings.ToLower(hexDigest) {
				digestErr = errors.New("--expected-executable-digest requires sha256 followed by 64 lowercase hex digits")
			}
		}
	})
	if digestErr != nil {
		return digestErr
	}
	if *prepareOnly && *expected == "" {
		return errors.New("--prepare-only requires --expected-executable-digest")
	}
	output, err := closedVMOutputPath(args[0], args[1], args[2])
	if err != nil {
		return err
	}
	if err := os.Mkdir(output, 0o700); err != nil {
		return fmt.Errorf("create evidence directory: %w", err)
	}
	root, err := os.OpenRoot(output)
	if err != nil {
		return fmt.Errorf("open evidence directory: %w", err)
	}
	created, err := root.Stat(".")
	if err != nil {
		return errors.Join(fmt.Errorf("inspect created evidence directory: %w", err), root.Close())
	}
	// A previously absent fixture can alias the new output directory under
	// filesystem naming rules. Check both input paths before writing evidence.
	for _, input := range args[:2] {
		if actual, err := os.Stat(trimClosedVMSeparators(input)); err == nil && os.SameFile(actual, created) {
			closeErr := root.Close()
			if current, err := os.Lstat(output); err == nil && os.SameFile(current, created) {
				// Remove only our empty directory. Never remove fixture contents.
				return errors.Join(errClosedVMOutputOverlap, closeErr, os.Remove(output))
			}
			return errors.Join(errClosedVMOutputOverlap, closeErr)
		}
	}
	defer root.Close()
	measurement := measureClosedVM()
	base, candidate := prepareClosedVM(args[0]), prepareClosedVM(args[1])
	if *prepareOnly {
		preparation := closedVMPreparation{
			SchemaVersion: 1, CaseID: closedVMCaseID, Mode: "prepare_only", Status: "prepared",
			RequiresReplay: true, Mandatory: *mandatory, OracleDigest: closedVMDigest([]byte(closedVMOracle)),
			Measurement: measurement, ExpectedExecutableDigest: *expected, Base: base.evidence, Candidate: candidate.evidence,
		}
		preparation.Reasons = closedVMPreparationReasons(base.evidence, candidate.evidence, measurement, preparation.OracleDigest, *expected)
		if observed := measureClosedVM(); observed != measurement {
			preparation.Reasons = append(preparation.Reasons, "executable_measurement_changed")
		}
		if len(preparation.Reasons) != 0 {
			preparation.Status = "fallback"
		}
		if _, err := writeClosedVMEvidence(root, "preparation.json", preparation); err != nil {
			return fmt.Errorf("write preparation: %w", err)
		}
		return nil
	}

	proposal := proposeClosedVM(base.evidence, candidate.evidence, measurement, *mandatory, *expected)
	frozen, err := writeClosedVMEvidence(root, "proposal.json", proposal)
	if err != nil {
		return fmt.Errorf("freeze proposal: %w", err)
	}
	if !closedVMProposalMatches(root, frozen) {
		return errors.New("published proposal changed before replay")
	}
	replay := closedVMReplay{
		SchemaVersion: 1, CaseID: closedVMCaseID, ProposalDigest: closedVMDigest(frozen),
		Base: base.replay(), Candidate: candidate.replay(),
	}
	replay.MeasurementMatched = measurement.HarnessDigest != "" && measureClosedVM() == measurement
	replay.ProposalMatched = closedVMProposalMatches(root, frozen)
	replay.ConfirmedUnaffected = proposal.Decision == "unaffected" && replay.ProposalMatched && replay.MeasurementMatched &&
		replay.Base.Status == "passed" && replay.Candidate.Status == "passed" && replay.Base.OutputDigest == replay.Candidate.OutputDigest
	if _, err := writeClosedVMEvidence(root, "replay.json", replay); err != nil {
		return fmt.Errorf("write replay: %w", err)
	}
	if !replay.ProposalMatched {
		return errors.New("published proposal changed during replay")
	}
	return nil
}
