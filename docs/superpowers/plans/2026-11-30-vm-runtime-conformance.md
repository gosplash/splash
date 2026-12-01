# VM runtime conformance matrix

The VM-013 release decision needs independent expected outcomes and explicit evidence for unsupported and unrun cases. This implements the runtime conformance suite already specified in the milestone scratchpad.

- Define stable cases for the public invoice variants, the measured Warehouse sequence, and the governed reservation controls. Reuse the existing expectations and host assertions.
- Grade each declared execution path independently. Report all case and lane combinations, with explicit applicability and selection.
- Add regression coverage for failed or omitted work. A Go test command with zero matching tests supplies no governed case evidence.
- Run the complete matrix in CI alongside the existing lifecycle and exact-budget controls. Record the checkout and executable identity. Keep release decisions tied to the exact evidence.
