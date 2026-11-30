package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"gosplash.dev/splash/internal/compiler"
)

func runImpactCommand(args []string, output io.Writer) (bool, error) {
	if (len(args) != 3 && len(args) != 5) || args[0] == "" || args[1] == "" || args[2] != "--json" {
		return false, errors.New("usage: splash impact <base.splash> <candidate.splash> --json [--limit N]")
	}
	limit := compiler.DefaultContextLimit
	if len(args) == 5 {
		parsed, err := strconv.Atoi(args[4])
		if args[3] != "--limit" || err != nil || parsed < 1 || parsed > compiler.MaxContextLimit {
			return false, fmt.Errorf("--limit requires an integer from 1 to %d", compiler.MaxContextLimit)
		}
		limit = parsed
	}
	base, baseVerified, baseReport := captureCheckReport(args[0], compiler.AnalyzeForImpact)
	candidate, candidateVerified, candidateReport := captureCheckReport(args[1], compiler.AnalyzeForImpact)
	report := struct {
		SchemaVersion int                    `json:"schemaVersion"`
		Base          checkReport            `json:"base"`
		Candidate     checkReport            `json:"candidate"`
		Result        *compiler.ImpactReport `json:"result"`
		Diagnostics   []checkDiagnostic      `json:"diagnostics"`
	}{SchemaVersion: 1, Base: baseReport, Candidate: candidateReport, Diagnostics: []checkDiagnostic{}}
	if base != nil && candidate != nil {
		result, err := compiler.CompareImpact(base, candidate, baseVerified, candidateVerified, limit)
		if err == nil {
			report.Result = &result
		} else {
			report.Diagnostics = append(report.Diagnostics, inspectionFailure(err))
		}
	}
	if err := json.NewEncoder(output).Encode(report); err != nil {
		return false, fmt.Errorf("write impact report: %w", err)
	}
	return report.Result != nil, nil
}
