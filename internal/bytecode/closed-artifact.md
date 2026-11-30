# Closed application artifact V1

`EncodeClosedApplication` and `DecodeClosedApplication` exchange a single frame. It describes a closed application that starts at one zero-argument, `Void` entry. The frame carries no host imports, tool exports, approval metadata, verification claims, or invocation budgets. Decoding returns bytecode only after the existing semantic validator accepts it under a separate validation budget.

## Frame

All integers are little-endian. The fixed 12-byte header contains four ASCII bytes `SPBC`, a `u16` version (1), a `u16` profile (1 for closed application), and a `u32` payload length. Readers reject unknown versions and profiles, truncation, unused payload bytes, and bytes after the frame.

| Payload field in order | Encoding |
| --- | --- |
| Record schemas | `u16` count, then each row's `u16` field count and that many `u16` type IDs. Field and row order carry meaning. |
| Enum schemas | `u16` count, then each row's `u16` variant count and that many `u16` payload type IDs. ID 0 denotes a unit variant. |
| Functions and entry | `u16` function count, then `u16` entry index, then the functions in order. |
| Each function | `u16` result type ID, `u16` parameter count, `u16` local count, local type IDs, `u16` instruction count, and instructions. Parameter slots are the first locals. |
| Each instruction | A `u8` opcode ID followed by its operands. |

Types 1–4 are `Void`, `Int`, `Bool`, `String`. Types 5–7 are `Int?`, `Bool?`, and `String?`. Types 8–10 are `List<Int>`, `List<Bool>`, and `List<String>`. Ranges `0x1000`–`0x107f`, `0x2000`–`0x207f`, `0x3000`–`0x307f`, and `0x4000`–`0x407f` use a zero-based index into the applicable schema table. They represent records, enums, optional records, and lists of records, respectively. V1 omits extended composites such as nested lists and optional lists.

| IDs | Opcodes in ID order | Operands |
| --- | --- | --- |
| 1 | `Const` | `u16` primitive type ID, then `Int` as 64-bit two's complement, `Bool` as a byte (0 or 1), or `String` as a `u16` length and UTF-8 bytes. |
| 2–3 | `Load`, `Store` | `u16` local index |
| 4–16 | `Add`, `Sub`, `Mul`, `Div`, `Mod`, `Eq`, `Ne`, `Lt`, `Le`, `Gt`, `Ge`, `Neg`, `Not` | None |
| 17 | `Call` | `u16` function index |
| 18 | `Print` | None |
| 19 | `MakeRecord` | `u16` type ID |
| 20 | `GetField` | `u16` type ID, `u16` field index |
| 21–22 | `Jump`, `JumpIfFalse` | `u16` instruction index in the current function |
| 23 | `Return` | None |
| 24–27 | `None`, `Some`, `IsPresent`, `Unwrap` | `u16` type ID |
| 28 | `MakeList` | `u16` type ID, `u16` element count |
| 29–30 | `ListAt`, `ListLength` | `u16` type ID |
| 31 | `EnumConst` | `u16` type ID, `u16` variant index |
| 32 | `EnumEqual` | `u16` type ID |
| 33–35 | `MakeEnum`, `EnumIs`, `EnumPayload` | `u16` type ID, `u16` variant index |

The encoding excludes source positions and inactive operand fields. Equivalent checked captures produce the same bytes after relocation. Loaded VM faults retain their code and detail. Location text is available on the source path and can be added to a future bounded capture-relative debug format.

## Resource admission

A frame occupies at most 256 KiB including the header. It admits at most 128 records, 128 enums, and 128 functions. Record fields and enum variants are capped at 128 per schema. Each function admits up to 512 locals and 1,024 instructions. Across all functions, each count is capped at 8,192. String constants are capped at 4,096 bytes each. Decoding checks each count against the profile and remaining frame bytes before allocating the table.

The existing typed control-flow checker has a separate one-million-unit budget for this profile. It charges one plus typed-stack length per simulated instruction, and one plus stack and local facts for each copied block input and outgoing edge. These are logical work units. VM invocation limits apply separately to instructions, frames and aggregate slots when the decoded program runs.

Warehouse VM2 supplies the initial compatibility fixture, including nominal records and enums, checked arithmetic, loops, calls, and multi-module source. Governed packaging requires separate trusted evidence for the exact artifact bytes.
