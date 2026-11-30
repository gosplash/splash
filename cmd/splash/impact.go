package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"gosplash.dev/splash/internal/compiler"
)

type impactDiagnosticProjection struct {
	Limit     int  `json:"limit"`
	Total     int  `json:"total"`
	Truncated bool `json:"truncated"`
}

type impactCaptureReport struct {
	checkReport
	DiagnosticProjection impactDiagnosticProjection `json:"diagnosticProjection"`
}

func projectImpactCapture(report checkReport, limit int) impactCaptureReport {
	total := len(report.Diagnostics)
	report.Diagnostics = report.Diagnostics[:min(limit, total)]
	return impactCaptureReport{
		checkReport: report,
		DiagnosticProjection: impactDiagnosticProjection{
			Limit: limit, Total: total, Truncated: total > limit,
		},
	}
}

func runImpactCommand(args []string, output io.Writer) (bool, error) {
	if len(args) < 3 || args[0] == "" || args[1] == "" || args[2] != "--json" {
		return false, errors.New("usage: splash impact <base.splash> <candidate.splash> --json [--limit N] [--authority] [--root PATH MODULE NAME]")
	}
	limit := compiler.DefaultContextLimit
	authorityRequested, hasLimit := false, false
	var root *compiler.AuthorityFunctionID
	for i := 3; i < len(args); i++ {
		switch {
		case args[i] == "--authority" && !authorityRequested:
			authorityRequested = true
		case args[i] == "--limit" && !hasLimit && i+1 < len(args):
			i++
			parsed, err := strconv.Atoi(args[i])
			if err != nil || parsed < 1 || parsed > compiler.MaxContextLimit {
				return false, fmt.Errorf("--limit requires an integer from 1 to %d", compiler.MaxContextLimit)
			}
			limit, hasLimit = parsed, true
		case args[i] == "--root" && root == nil:
			if i+3 >= len(args) || args[i+1] == "" || args[i+3] == "" ||
				strings.HasPrefix(args[i+1], "-") || strings.HasPrefix(args[i+2], "-") || strings.HasPrefix(args[i+3], "-") {
				return false, errors.New("--root requires a canonical path, module, and function name")
			}
			root = &compiler.AuthorityFunctionID{Path: args[i+1], Module: args[i+2], Name: args[i+3]}
			i += 3
		default:
			return false, fmt.Errorf("unexpected impact argument %q", args[i])
		}
	}
	base, baseVerified, baseReport := captureCheckReport(args[0], compiler.AnalyzeForImpact)
	candidate, candidateVerified, candidateReport := captureCheckReport(args[1], compiler.AnalyzeForImpact)
	report := struct {
		SchemaVersion      int                    `json:"schemaVersion"`
		AuthorityRequested bool                   `json:"authorityRequested"`
		Base               impactCaptureReport    `json:"base"`
		Candidate          impactCaptureReport    `json:"candidate"`
		Result             *compiler.ImpactReport `json:"result"`
		Diagnostics        []checkDiagnostic      `json:"diagnostics"`
	}{
		SchemaVersion:      1,
		AuthorityRequested: authorityRequested,
		Base:               projectImpactCapture(baseReport, limit), Candidate: projectImpactCapture(candidateReport, limit),
		Diagnostics: []checkDiagnostic{},
	}
	if !authorityRequested {
		baseVerified, candidateVerified = nil, nil
	}
	if base != nil && candidate != nil {
		var result compiler.ImpactReport
		var err error
		if root == nil {
			result, err = compiler.CompareImpact(base, candidate, baseVerified, candidateVerified, limit)
		} else {
			result, err = compiler.CompareImpactWithRoot(base, candidate, baseVerified, candidateVerified, limit, *root)
		}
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
