package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWarehouseGovernedOracle(t *testing.T) {
	var first, second bytes.Buffer
	for _, output := range []*bytes.Buffer{&first, &second} {
		if err := grade(".", output); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("independent runs produced different evidence")
	}
	for _, line := range []string{
		"opening west 2307 = 9; east 1412 = 10",
		"commit: stock [6 6 11]; receipt 1; dispatches 1; audit [approved committed]",
		"shortage: stock [6 6 11]; receipt 1; dispatches 1; audit [approved insufficient_stock]",
		"final west 2307 = 6; east 1412 = 6",
	} {
		if !strings.Contains(first.String(), line+"\n") {
			t.Fatalf("evidence lacks %q:\n%s", line, first.String())
		}
	}
}

func TestWarehouseGovernedOracleRejectsChangedCandidate(t *testing.T) {
	for _, test := range []struct {
		name, file, before, after, want string
	}{
		{"changed quote", "catalog.splash", "unit_cents: 875", "unit_cents: 876", "output"},
		{"disallowed write effect", "commit.splash", "allow: [DB.write]", "allow: [DB.read]", "verification"},
		{"reordered host request", "fulfillment.splash",
			"[plan.first.sku, plan.second.sku], [plan.first.quantity, plan.second.quantity]",
			"[plan.second.sku, plan.first.sku], [plan.second.quantity, plan.first.quantity]",
			"commit: error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			paths, err := filepath.Glob("*.splash")
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range paths {
				file, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if path == test.file {
					if strings.Count(string(file), test.before) != 1 {
						t.Fatalf("could not apply the control to %s", path)
					}
					file = []byte(strings.Replace(string(file), test.before, test.after, 1))
				}
				if err := os.WriteFile(filepath.Join(dir, path), file, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var evidence bytes.Buffer
			err = grade(dir, &evidence)
			if err == nil || !strings.Contains(err.Error(), test.want) || evidence.Len() != 0 {
				t.Fatalf("control evidence = %q, error = %v", evidence.String(), err)
			}
		})
	}
}
