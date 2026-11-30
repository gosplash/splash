# Governed VM artifact derivation

**Goal** Produce an exact artifact derivation record for a verified Warehouse batch entry or lookup tool. A protected builder can later obtain the report by invoking a pinned Splash executable.

**Inputs** Use the verified source capture, its complete effect evidence, the caller-measured verifier digest, and either the captured main entry or an exact checked tool declaration. The report binds the existing verification identity to the governed format version, profile, selection, byte length and SHA-256 digest using the same length-prefixed manifest encoding as Go emission.

- [x] Check that the main and tool reports describe the actual emitted bytes and command selection. Independently recompute the verification and derivation identities.
- [x] Cover capture relocation, source changes after capture, different verifier digests, missing tool declarations, and unverified input. Require complete effect coverage for this report.
- [x] Add the verified producer and an explicit JSON emission command. Keep the existing Go provenance output and ordinary closed loader stable.
- [ ] Verify the pinned candidate with the established Warehouse oracle, Go suite, and three pre-PR reviewers.

The compiler report is an input to protected linkage. The protected build must measure the executable, capture the exact integration commit and check the emitted report against policy. Runtime loading and deployment will consume independently authenticated linkage in subsequent slices.
