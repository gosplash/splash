package compiler

// ImpactRootEvidence is independent of the general row projection. The
// declaration is the requested exact function identity, never a replacement.
type ImpactRootEvidence struct {
	Declaration ImpactDeclarationID       `json:"declaration"`
	Base        ImpactRootCaptureEvidence `json:"base"`
	Candidate   ImpactRootCaptureEvidence `json:"candidate"`
}

type ImpactRootCaptureEvidence struct {
	Status          string                        `json:"status"`
	Membership      string                        `json:"membership"`
	Complete        bool                          `json:"complete"`
	Location        *AuthorityDeclarationLocation `json:"location,omitempty"`
	Alternative     *ImpactDeclarationID          `json:"alternative,omitempty"`
	KnownReasons    []ImpactReason                `json:"knownReasons"`
	WideningReasons []ImpactReason                `json:"wideningReasons"`
}

func (c *impactCapture) rootEvidence(id ImpactDeclarationID, capture string, complete bool, reasons []ImpactReason) ImpactRootCaptureEvidence {
	evidence := ImpactRootCaptureEvidence{
		Status: "missing", Membership: "unavailable", KnownReasons: []ImpactReason{}, WideningReasons: []ImpactReason{},
	}
	declaration := c.declarations[id]
	if declaration == nil {
		// Similar declarations explain an owner mismatch but cannot supply
		// membership for a different declaration.
		for alternate := range c.declarations {
			if alternate.Kind != id.Kind || alternate.Name != id.Name ||
				(alternate.Path != id.Path && alternate.Module != id.Module) {
				continue
			}
			if evidence.Alternative != nil {
				evidence.Status, evidence.Alternative = "ambiguous", nil
				return evidence
			}
			evidence.Status, evidence.Alternative = "owner_mismatch", &alternate
		}
		return evidence
	}
	evidence.Status, evidence.Complete, evidence.Location = "matched", complete, &declaration.location
	for _, reason := range reasons {
		if reason.Capture != capture {
			continue
		}
		switch reason.Kind {
		case "declaration_changed", "call_dependency", "type_dependency", "function_reference":
			evidence.KnownReasons = append(evidence.KnownReasons, reason)
		default:
			evidence.WideningReasons = append(evidence.WideningReasons, reason)
		}
	}
	switch {
	case len(evidence.KnownReasons) != 0:
		evidence.Membership = "affected"
	case len(evidence.WideningReasons) != 0:
		evidence.Membership = "widened"
	case !complete:
		evidence.Membership = "indeterminate"
	default:
		evidence.Membership = "not_affected"
	}
	return evidence
}
