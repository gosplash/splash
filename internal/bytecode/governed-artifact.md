# Governed inventory artifact V1

The governed inventory profile represents one verified inventory lookup tool or an application with the single atomic batch reservation import. The public `.spb` runner accepts the closed application profile. Governed profile decoding is internal and returns validated bytecode. A future trusted loader must authenticate the exact bytes and intended entry against protected build evidence before binding a runtime.

## Frame

The frame has the same `SPBC` magic, version 1, little-endian header, byte limit, type tables, function rows, and base opcode IDs as the [closed profile](closed-artifact.md). The profile ID is 2. The entry index is a zero-based function index for the batch application or `0xffff` for the tool-only form. Opcode 36 is `HostCall`, with a `u16` import index. The single import is index 0. Profile 1 has no `HostCall` opcode.

A `u8` operation ID follows the last function. The ID determines the full import ABI, including its contract version, capability, argument types, and result type.

| ID | Contract | Capability | Signature | Entry |
| --- | --- | --- | --- | --- |
| 1 | `inventory.lookup@1` | `DB.read` | `(Int) -> Int?` | Tool-only |
| 2 | `inventory.reserve_batch@1` | `DB.write` | `(List<Int>, List<Int>) -> Int?` | Main |

For ID 1, the operation byte is followed by the export's `u16` function index, `u16` parameter type ID, `u16` result type ID, and the declaration path, module, and name in that order. Each declaration field has a `u16` byte count and UTF-8 contents. The path is capture-relative, slash-separated, and at most 1,024 bytes. The module and name are each at most 128 bytes and use ASCII letters and underscores, with digits allowed after the first character. The export also supplies the declaration of its function-table owner, so the wire carries one copy of the declaration. The validator checks the function's signature, the typed export and the actual host call operands. For ID 2, the operation byte ends the payload.

Both variants enforce the existing limits on frame length, table counts, type shape, string constants and typed validation work. As with the closed profile, source locations are omitted. The inventory profiles exclude the single-item reservation import, additional imports, source-approval metadata, and extended composite types.

## Compiler and runtime boundary

`VerifiedProgram.EmitGovernedVM` lowers a verified main program. `VerifiedProgram.EmitGovernedVMTool` selects a single exact declaration through the same source-closure lookup as `BindVMTool`. The codec validates either form independently. Decoding checks the framing, typed representation, and supported inventory profile. These checks establish that the bytes fit the format and VM invariants. The exact source, verification report, selected declaration, and artifact digest need separate protected provenance for deployment.

Role bindings, per-invocation scopes, adapter state, and request-bound approvals remain with the host. They are absent from the frame. The [pinned Warehouse parity experiment](https://github.com/gosplash/splash/blob/6b52ad3f1ce94bd88009347d1d8a3801730963a1/examples/warehouse-governed/portable_test.go) ran separately prepared source and decoded artifacts with fresh fixture-owned host inputs.

## Derivation report

`splash emit-governed-vm <file.splash>` emits a main program report. To select the lookup tool, use `--tool read.splash:governed_read:stock`. The selector is the exact capture-relative path, owning module and declaration name. The command requires successful source verification, complete effect coverage, and an entry locator that can be represented exactly as UTF-8.

The JSON report has schema version 1. Its `verification` object has the same fields and identity calculation as Go emission. Its `artifact` object contains the kind `splash-vm-governed-bytecode`, numeric `formatVersion` and `profile`, `selection`, byte `size`, prefixed SHA-256 `digest`, `artifactId`, and standard base64 `bytes`. The selection identifies the capture's relative `entry` and includes the checked `tool` object for a tool report.

The artifact identity uses the prefix `splash-governed-vm-artifact-v1:sha256:`. Hash the prefix and the following fields in order. Each is UTF-8 preceded by its unsigned varint byte length.

1. Verification identity and artifact kind.
2. Format version and profile as decimal strings.
3. Capture entry and either `main` or `tool`.
4. For `tool`, declaration path, module and name in order.
5. Artifact byte length as a decimal string and the prefixed byte digest.

The protected builder must establish the compiler digest, integration commit and selected capture using its own trusted inputs. The report provides the bytes those checks bind. Admission to governed execution still requires protected evidence and invocation-time host authority.

## Batch order tool profile

Version 1 profile ID 3 adds one owned write export. It uses the same frame,
limits, type tables, function rows, and governed opcodes as profile ID 2.
The entry index must be `0xffff`. The sole operation ID is 2, denoting the
exact `inventory.reserve_batch@1` import. Its operation byte is followed
by the export metadata described for the lookup tool. Profile ID 3 applies
the recorded parameter type to all four argument slots. Each slot must be
`Int` and the result must be `Int?`. The function-table owner and checked
signature must match the export. Profile IDs 1 and 2 retain their existing
entry contracts and wire encodings.

Use `splash emit-governed-vm <file.splash> --batch-tool path:module:name` to
derive this profile from verified source with complete effect coverage.
The report uses the existing tool selection and derivation identity
calculation, including the distinct profile number. The internal invocation
uses the independently pinned artifact bytes and declaration and takes an
ordered two-line input, a trusted grant and an independent durable issuance.
The application optional receipt and durable adapter disposition are distinct
results. Release promotion and public write embedding require their own
admission paths.
