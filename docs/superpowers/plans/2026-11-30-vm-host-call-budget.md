# VM-010 host operation budget

The existing governed runtime plan requires host-operation metering. Add an optional per-invocation limit to the trusted internal Go VM limits. Nil leaves the existing instruction bound. Snapshot the limit at VM construction. Check and charge at the one HostCall opcode dispatch site across frames. A budget fault prevents adapter work or consumption of an operation's approval and emits the existing reservation budget audit outcome for write operations.

- Prove two reads in separate frames are cumulative and repeated invocations start with fresh budget.
- Prove a prior read can exhaust the shared budget before a checked reservation. Reuse positive reservation and batch retry controls to prove approval preservation. Check the durable handoff separately.
- Preserve the instruction limit's precedence and propagate location, instruction count and frame depth through the normal fault path.
- Run focused tests red then green, full Go tests, race tests and vet. Compare the existing pure VM benchmarks. Review and merge against the exact tested tree.

No source syntax, bytecode format, compiler analysis rules, closed embedding ABI or Warehouse application change is needed.
