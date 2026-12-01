package compiler_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gosplash.dev/splash/internal/compiler"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

func durableSourceFixture(t *testing.T) (*compiler.VerifiedProgram, vm.DurableSourceApprovalIssuance) {
	t.Helper()
	verified, authorization := sourceApprovalFixture(t, sourceApprovalProgram, ir.SourceDeclaration{
		Path: "main.splash", Module: "approval_fixture", Name: "adjust",
	})
	return verified, vm.DurableSourceApprovalIssuance{
		Issuer: "fixture-reviewer", IssuanceID: "fixture-decision", Authorization: authorization,
	}
}

func durableSourceAccess(t *testing.T, issued vm.DurableSourceApprovalIssuance, consume vm.ConsumeSourceApproval) vm.HostAccess {
	t.Helper()
	handle, err := vm.NewDurableSourceApproval(issued, consume)
	if err != nil {
		t.Fatal(err)
	}
	return vm.HostAccess{SourceApproval: vm.SourceApprovalAccess{
		Identity: issued.Authorization.Identity,
		Approval: handle,
		Clock:    func() time.Time { return sourceApprovalNow },
	}}
}

func TestDurableSourceApprovalChecksBindingAndBudget(t *testing.T) {
	verified, issued := durableSourceFixture(t)
	want, err := issued.Binding()
	if err != nil {
		t.Fatal(err)
	}
	typed := issued
	typed.Authorization.Request.Argument = 0
	typed.Authorization.Request.TypedArgument = vm.Value{Kind: ir.Int, Int: -7}
	if equivalent, err := typed.Binding(); err != nil || equivalent != want {
		t.Fatalf("typed integer binding = %v, %v", equivalent, err)
	}
	for _, edit := range []func(*vm.DurableSourceApprovalIssuance){
		func(i *vm.DurableSourceApprovalIssuance) { i.Issuer += "-other" },
		func(i *vm.DurableSourceApprovalIssuance) { i.IssuanceID += "-other" },
		func(i *vm.DurableSourceApprovalIssuance) { i.Authorization.Request.CaptureID += "-other" },
		func(i *vm.DurableSourceApprovalIssuance) { i.Authorization.Request.Declaration.Name += "_other" },
		func(i *vm.DurableSourceApprovalIssuance) {
			i.Authorization.Request.TypedArgument = vm.Value{Kind: ir.Bool}
		},
		func(i *vm.DurableSourceApprovalIssuance) { i.Authorization.Request.TypedArgument.Int++ },
		func(i *vm.DurableSourceApprovalIssuance) { i.Authorization.Identity.Principal += "-other" },
		func(i *vm.DurableSourceApprovalIssuance) { i.Authorization.Identity.Invocation += "-other" },
		func(i *vm.DurableSourceApprovalIssuance) {
			i.Authorization.ExpiresAt = i.Authorization.ExpiresAt.Add(time.Nanosecond)
		},
	} {
		changed := typed
		edit(&changed)
		if actual, err := changed.Binding(); err != nil || actual.Digest == want.Digest {
			t.Fatalf("changed binding = %v, %v, want a distinct digest", actual, err)
		}
	}
	for _, test := range []struct {
		name string
		edit func(*vm.DurableSourceApprovalIssuance, *vm.HostAccess, *vm.Limits)
		code vm.ErrorCode
	}{
		{"wrong value", func(i *vm.DurableSourceApprovalIssuance, _ *vm.HostAccess, _ *vm.Limits) {
			i.Authorization.Request.Argument++
		}, vm.SourceApprovalDenied},
		{"wrong identity", func(_ *vm.DurableSourceApprovalIssuance, a *vm.HostAccess, _ *vm.Limits) {
			a.SourceApproval.Identity.Invocation += "-other"
		}, vm.SourceApprovalDenied},
		{"expired", func(_ *vm.DurableSourceApprovalIssuance, a *vm.HostAccess, _ *vm.Limits) {
			a.SourceApproval.Clock = func() time.Time { return issued.Authorization.ExpiresAt }
		}, vm.SourceApprovalDenied},
		{"frame budget", func(_ *vm.DurableSourceApprovalIssuance, _ *vm.HostAccess, l *vm.Limits) {
			l.Frames = 1
		}, vm.FrameLimit},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed := issued
			access := vm.HostAccess{SourceApproval: vm.SourceApprovalAccess{
				Identity: issued.Authorization.Identity, Clock: func() time.Time { return sourceApprovalNow },
			}}
			limits := sourceApprovalLimits
			test.edit(&changed, &access, &limits)
			handle, err := vm.NewDurableSourceApproval(changed, func(vm.DurableSourceApprovalBinding) (vm.DurableSourceApprovalReply, error) {
				t.Fatal("unexpected store dispatch")
				return vm.DurableSourceApprovalReply{}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			access.SourceApproval.Approval = handle
			requireSourceApprovalRun(t, verified, access, limits, "", test.code)
		})
	}
}

// These V1 and V2 digests were computed independently using big-endian framing.
func TestDurableSourceApprovalBindingFormat(t *testing.T) {
	for _, test := range []struct {
		values []vm.Value
		digest string
	}{
		{[]vm.Value{{Kind: ir.Int, Int: -7}}, "b0a3c6478fc5cac221f1939872e9cafb90b1d0e134756297aaa22b128e853d61"},
		{[]vm.Value{{Kind: ir.Bool, Bool: true}}, "d68e7a51cfa6cdc333ff357bd7c0d7000a2946bf4e362cb6377ad469623bcb9a"},
		{[]vm.Value{{Kind: ir.String, Text: "café"}}, "28c101a2dc894d6c910c530f71d43395c474bb3bc098bf591777823a84d3d3e1"},
		{[]vm.Value{}, "65f7dd463d774223cbf9eaa987755e32e5db661553cca03770c25634d0009f67"},
		{multipleSourceApprovalArguments(), "b34e495c9f52a3593738e9e164c798df02b8648ef577f81934dd503f778dc018"},
	} {
		issued := vm.DurableSourceApprovalIssuance{
			Issuer: "review", IssuanceID: "decision",
			Authorization: vm.SourceAuthorization{
				Request: vm.SourceApprovalRequest{
					CaptureID:   "splash-analysis-v1:sha256:" + strings.Repeat("a", 64),
					Declaration: ir.SourceDeclaration{Path: "main.splash", Module: "demo", Name: "decide"},
					Arguments:   test.values,
				},
				Identity:  vm.InvocationIdentity{Principal: "reviewer", Invocation: "invoke"},
				ExpiresAt: time.Unix(100, 5),
			},
		}
		check := func(form string) {
			t.Helper()
			binding, err := issued.Binding()
			if err != nil || hex.EncodeToString(binding.Digest[:]) != test.digest {
				t.Fatalf("%s binding = %x, %v, want %s", form, binding.Digest, err, test.digest)
			}
		}
		check("ordered")
		if len(test.values) == 1 {
			request := &issued.Authorization.Request
			request.Arguments = nil
			request.TypedArgument = test.values[0]
			check("typed unary")
			if request.TypedArgument.Kind == ir.Int {
				request.Argument = request.TypedArgument.Int
				request.TypedArgument = vm.Value{}
				check("legacy integer")
			}
		}
	}
}

func TestDurableSourceApprovalRejectsInvalidArgumentLists(t *testing.T) {
	_, issued := durableSourceFixture(t)
	for _, test := range []struct {
		name   string
		args   []vm.Value
		legacy int64
		typed  vm.Value
	}{
		{name: "mixed legacy", args: []vm.Value{}, legacy: 7},
		{name: "mixed typed", args: []vm.Value{}, typed: vm.Value{Kind: ir.Bool}},
		{name: "non-scalar", args: []vm.Value{{Kind: ir.Int}, {Kind: ir.Void}}},
		{name: "invalid UTF-8", args: []vm.Value{{Kind: ir.String, Text: string([]byte{0xff})}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := issued
			invalid.Authorization.Request.Argument = test.legacy
			invalid.Authorization.Request.TypedArgument = test.typed
			invalid.Authorization.Request.Arguments = test.args
			if _, err := invalid.Binding(); err == nil {
				t.Fatal("invalid issuance has a durable binding")
			}
		})
	}
}

func TestDurableSourceApprovalRequiresAnExactReply(t *testing.T) {
	verified, issued := durableSourceFixture(t)
	for _, test := range []struct {
		name       string
		edit       func(*vm.DurableSourceApprovalReply) error
		code       vm.ErrorCode
		audit      []vm.SourceApprovalOutcome
		wantOutput string
	}{
		{"consumed", func(*vm.DurableSourceApprovalReply) error { return nil }, "",
			[]vm.SourceApprovalOutcome{vm.SourceAdmitted, vm.SourceReturned}, "body\n-6\n"},
		{"refused", func(reply *vm.DurableSourceApprovalReply) error {
			reply.Consumed = false
			return nil
		}, vm.SourceApprovalDenied, []vm.SourceApprovalOutcome{vm.SourceDenied}, ""},
		{"different reply", func(reply *vm.DurableSourceApprovalReply) error {
			reply.Digest[0] ^= 1
			return nil
		}, vm.SourceApprovalIndeterminate, []vm.SourceApprovalOutcome{vm.SourceConsumptionUnknown}, ""},
		{"unavailable", func(*vm.DurableSourceApprovalReply) error {
			return errors.New("private store diagnostic")
		}, vm.SourceApprovalIndeterminate, []vm.SourceApprovalOutcome{vm.SourceConsumptionUnknown}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			count := 0
			access := durableSourceAccess(t, issued, func(binding vm.DurableSourceApprovalBinding) (vm.DurableSourceApprovalReply, error) {
				count++
				reply := vm.DurableSourceApprovalReply{Digest: binding.Digest, Consumed: true}
				err := test.edit(&reply)
				return reply, err
			})
			var audit []vm.SourceApprovalOutcome
			access.SourceApproval.Audit = func(event vm.SourceApprovalAudit) { audit = append(audit, event.Outcome) }
			var output bytes.Buffer
			err := verified.RunVMWithHost(&output, sourceApprovalLimits, access)
			if output.String() != test.wantOutput || !slices.Equal(audit, test.audit) {
				t.Fatalf("output=%q audit=%v err=%v", output.String(), audit, err)
			}
			var fault *vm.Error
			if test.code == "" && err != nil || test.code != "" && (!errors.As(err, &fault) || fault.Code != test.code) {
				t.Fatalf("failure=%v want %s", err, test.code)
			}
			if test.code == vm.SourceApprovalIndeterminate && (!fault.HostOutcomeUnknown || strings.Contains(err.Error(), "private store")) {
				t.Fatalf("invalid unknown-outcome report: %+v", fault)
			}
			requireSourceApprovalRun(t, verified, access, sourceApprovalLimits, "", vm.SourceApprovalDenied)
			if count != 1 {
				t.Fatalf("store ran %d times", count)
			}
		})
	}
}

func TestDurableSourceApprovalAcrossProcesses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture store requires directory sync on a POSIX filesystem")
	}
	const (
		dirEnv    = "SPLASH_DURABLE_APPROVAL_TEST_DIR"
		workerEnv = "SPLASH_DURABLE_APPROVAL_TEST_WORKER"
	)

	// This fixture's one issued record is provisioned before starting any
	// workers. The test store confirms an atomic claim only after syncing it.
	type issuanceRecord struct {
		Binding   vm.DurableSourceApprovalBinding
		ExpiresAt time.Time
	}
	consume := func(dir, worker string, binding vm.DurableSourceApprovalBinding) (vm.DurableSourceApprovalReply, error) {
		reply := vm.DurableSourceApprovalReply{Digest: binding.Digest}
		data, err := os.ReadFile(filepath.Join(dir, "issued"))
		if err != nil {
			return reply, err
		}
		var expected issuanceRecord
		if err := json.Unmarshal(data, &expected); err != nil {
			return reply, err
		}
		if expected.Binding != binding || !sourceApprovalNow.Before(expected.ExpiresAt) {
			return reply, nil
		}
		if worker == "1" || worker == "2" {
			if err := os.WriteFile(filepath.Join(dir, "ready-"+worker), nil, 0600); err != nil {
				return reply, err
			}
			other := "1"
			if worker == "1" {
				other = "2"
			}
			deadline := time.Now().Add(8 * time.Second)
			for {
				_, err := os.Stat(filepath.Join(dir, "ready-"+other))
				if err == nil {
					break
				}
				if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
					return reply, err
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		file, err := os.OpenFile(filepath.Join(dir, "spent"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			return reply, nil
		}
		if err != nil {
			return reply, err
		}
		if err := errors.Join(file.Sync(), file.Close()); err != nil {
			return reply, err
		}
		directory, err := os.Open(dir)
		if err != nil {
			return reply, err
		}
		if err := errors.Join(directory.Sync(), directory.Close()); err != nil {
			return reply, err
		}
		reply.Consumed = true
		return reply, nil
	}

	owner := ir.SourceDeclaration{Path: "main.splash", Module: "approval_fixture", Name: "adjust"}
	verified, authorization := sourceApprovalFixture(t, multipleSourceApprovalProgram, owner)
	authorization.Request.Argument = 0
	authorization.Request.Arguments = multipleSourceApprovalArguments()
	issued := vm.DurableSourceApprovalIssuance{
		Issuer: "fixture-reviewer", IssuanceID: "fixture-decision", Authorization: authorization,
	}
	if dir := os.Getenv(dirEnv); dir != "" {
		access := durableSourceAccess(t, issued, func(binding vm.DurableSourceApprovalBinding) (vm.DurableSourceApprovalReply, error) {
			return consume(dir, os.Getenv(workerEnv), binding)
		})
		var output bytes.Buffer
		err := verified.RunVMWithHost(&output, sourceApprovalLimits, access)
		if err != nil {
			var fault *vm.Error
			if !errors.As(err, &fault) || fault.Code != vm.SourceApprovalDenied || output.Len() != 0 {
				t.Fatalf("worker failed with output %q: %v", output.String(), err)
			}
		} else if output.String() != "body\n-6\n" {
			t.Fatalf("worker output = %q", output.String())
		}
		if err := os.WriteFile(filepath.Join(dir, "result-"+os.Getenv(workerEnv)), output.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		return
	}

	dir := t.TempDir()
	binding, err := issued.Binding()
	if err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(issuanceRecord{Binding: binding, ExpiresAt: issued.Authorization.ExpiresAt})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "issued"), record, 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	start := func(worker int) func() string {
		t.Helper()
		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestDurableSourceApprovalAcrossProcesses$")
		id := strconv.Itoa(worker)
		cmd.Env = append(os.Environ(), dirEnv+"="+dir, workerEnv+"="+id)
		var log bytes.Buffer
		cmd.Stdout, cmd.Stderr = &log, &log
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return func() string {
			t.Helper()
			if err := cmd.Wait(); err != nil {
				t.Fatalf("worker %s: %v\n%s", id, err, log.String())
			}
			output, err := os.ReadFile(filepath.Join(dir, "result-"+id))
			if err != nil {
				t.Fatal(err)
			}
			return string(output)
		}
	}
	first, second := start(1), start(2)
	out1, out2 := first(), second()
	if out1+out2 != "body\n-6\n" {
		t.Fatalf("two workers ran with outputs %q and %q", out1, out2)
	}
	if restarted := start(3)(); restarted != "" {
		t.Fatalf("restarted worker ran with output %q", restarted)
	}
}
