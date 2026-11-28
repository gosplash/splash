package compiler_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gosplash.dev/splash/internal/compiler"
)

func BenchmarkAuthorityDiff(b *testing.B) {
	for _, size := range []int{1000, 4000, 16000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			capture := func(reversed bool) *compiler.VerifiedProgram {
				b.Helper()
				var source strings.Builder
				source.WriteString("module scaling\n")
				for i := range size {
					index := i
					if reversed {
						index = size - i - 1
					}
					grant := ""
					if reversed && index == 0 {
						grant = " needs DB.write"
					}
					fmt.Fprintf(&source, "fn f%d(value: Int)%s -> Int { return value }\n", index, grant)
				}
				entry := filepath.Join(b.TempDir(), "main.splash")
				if err := os.WriteFile(entry, []byte(source.String()), 0600); err != nil {
					b.Fatal(err)
				}
				analyzed, diagnostics, err := compiler.Analyze(entry)
				if err != nil {
					b.Fatalf("analyze: %v: %v", err, diagnostics)
				}
				verified, result, err := compiler.Verify(analyzed)
				if err != nil {
					b.Fatalf("verify: %v: %v", err, result)
				}
				return verified
			}
			base, head := capture(false), capture(true)
			b.ReportAllocs()
			for b.Loop() {
				result, err := compiler.CompareAuthority(base, head)
				changes := result.DeclaredAuthority.Changes
				if err != nil || result.PublicSignatures.Status != compiler.ComparisonUnchanged ||
					len(changes) != 1 || changes[0].Function.Name != "f0" ||
					len(changes[0].Added) != 1 || changes[0].Added[0] != "DB.write" {
					b.Fatalf("unexpected comparison: %+v (%v)", result, err)
				}
			}
		})
	}
}
