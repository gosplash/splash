package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"gosplash.dev/splash/internal/compiler"
)

func runAuthorityPreserve(args []string, output io.Writer) (bool, error) {
	if len(args) != 5 || args[0] == "" || args[1] == "" || args[2] != "--contract" ||
		args[3] == "" || args[4] != "--json" {
		return false, errors.New("usage: splash authority preserve <base.splash> <head.splash> --contract <file.json> --json")
	}
	report := struct {
		SchemaVersion int               `json:"schemaVersion"`
		Base          *checkReport      `json:"base"`
		Head          *checkReport      `json:"head"`
		Diagnostics   []checkDiagnostic `json:"diagnostics"`
		compiler.AuthorityPreservationResult
	}{
		SchemaVersion: 1,
		Diagnostics:   []checkDiagnostic{},
	}
	data, err := os.ReadFile(args[3])
	var contract *compiler.AuthorityPreservationContract
	if err == nil {
		contract, err = compiler.ParseAuthorityPreservationContract(data)
	}
	if err != nil {
		report.AuthorityPreservationResult, _ = compiler.EvaluateAuthorityPreservation(nil, nil, nil)
		report.Diagnostics = append(report.Diagnostics, inspectionFailure(err))
	} else {
		base, baseReport := makeCheckReport(args[0])
		head, headReport := makeCheckReport(args[1])
		report.Base, report.Head = &baseReport, &headReport
		report.AuthorityPreservationResult, err = compiler.EvaluateAuthorityPreservation(base, head, contract)
		if err != nil {
			report.Diagnostics = append(report.Diagnostics, inspectionFailure(err))
		}
	}
	if err := json.NewEncoder(output).Encode(report); err != nil {
		return false, fmt.Errorf("write authority preservation report: %w", err)
	}
	return report.Verdict == compiler.AuthorityPreserved, nil
}
