package compiler

import (
	"fmt"

	"gosplash.dev/splash/internal/effects"
	"gosplash.dev/splash/internal/safety"
)

// SandboxPolicyComparison compares checked constraints on sandboxed declarations.
type SandboxPolicyComparison struct {
	Status  ComparisonStatus      `json:"status"`
	Changes []SandboxPolicyChange `json:"changes"`
}

type SandboxPolicyChange struct {
	Function AuthorityFunctionID `json:"function"`
	Before   *SandboxConstraints `json:"before,omitempty"`
	After    *SandboxConstraints `json:"after,omitempty"`
}

type SandboxConstraints struct {
	Allow *[]string `json:"allow,omitempty"`
	Deny  []string  `json:"deny"`
}

func (c *SandboxPolicyComparison) add(id AuthorityFunctionID, base, head authorityFunctionFacts) error {
	before, err := sandboxPolicy(base)
	if err != nil {
		return fmt.Errorf("base: %w", err)
	}
	after, err := sandboxPolicy(head)
	if err != nil {
		return fmt.Errorf("head: %w", err)
	}
	if before == nil && after == nil || before != nil && after != nil && *before == *after {
		return nil
	}
	c.Status = ComparisonChanged
	c.Changes = append(c.Changes, SandboxPolicyChange{
		Function: id, Before: sandboxConstraints(before), After: sandboxConstraints(after),
	})
	return nil
}

func sandboxPolicy(fact authorityFunctionFacts) (*safety.SandboxPolicy, error) {
	if fact.effects == nil {
		return nil, nil
	}
	policy, diags := safety.FunctionSandbox(fact.effects.Function)
	if len(diags) != 0 {
		return nil, fmt.Errorf("%s: %s", diags[0].Pos, diags[0].Message)
	}
	if policy != nil {
		policy.Allow &^= effects.Agent
		policy.Deny &^= effects.Agent
	}
	return policy, nil
}

func sandboxConstraints(policy *safety.SandboxPolicy) *SandboxConstraints {
	if policy == nil {
		return nil
	}
	result := &SandboxConstraints{Deny: policy.Deny.Labels()}
	if policy.HasAllow {
		allow := policy.Allow.Labels()
		result.Allow = &allow
	}
	return result
}
