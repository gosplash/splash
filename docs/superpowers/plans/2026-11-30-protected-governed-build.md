# Protected governed artifact derivation

**Goal** Build a deterministic governed artifact from a pinned integration commit and protected source policy, verifier, and tool selection. Publish a local build bundle only after the independently checked capture and compiler derivation agree.

- [x] Define the protected governed profile with the exact wire version and profile and an explicit main or tool selection. Keep the entry path in the existing source policy.
- [x] Reuse ordinary Git object capture and verified capture checks. Measure and copy the verifier before invoking it. Independently check complete coverage, selection, frame, size, digest, verification identity and derivation identity.
- [x] Publish the exact checked bytes and a canonical typed build receipt in one atomic directory. Bind the candidate and baseline revisions, policy and profile digests, verification facts and artifact.
- [ ] Verify real Warehouse tool and batch fixtures and existing native build tests. Exercise mismatched evidence and no output for an ordinary failed build. This is a build record for later protected linkage and admission.
