# Runtime conformance matrix

Run from a clean checkout with Python 3.9 or newer and the Go version pinned in `go.mod`.

```sh
scratch=$(mktemp -d)
go build -o "$scratch/splash" ./cmd/splash
python3 -B benchmarks/compiler/runtime_conformance.py "$scratch/splash"
```

The JSON records the full case-by-lane inventory and status counts. It identifies the checked-out harness, the supplied compiler by executable SHA-256, and the compiler’s embedded source revision when available. Each lane names its evidence source. CLI and embedding cases execute with an empty PATH. Go builds and the governed tests require the local Go toolchain. The governed lane builds the checked-out Go runtime and tests. To compare a historical compiler, use a clean matching checkout and pin the binary and toolchain.

For each ordinary execution case, the report records staged source file SHA-256 values, the verified source and analysis identities, and the independent oracle digest. The execution observation records the executable that ran, the portable artifact digest where applicable, the exit code and the stdout digest. The CLI and embedding observations measure the closed artifact independently in each lane. The governed test lane records the exact Go package, test and required subtests and hashes the observed event stream. Go test event hashes describe individual runs, including timing. These rows do not enumerate inputs to the Go build or test toolchain.

The matrix rechecks the supplied compiler and checkout status at the end, and each ordinary execution checks its executable and artifact digests before and after dispatch. It retains observations when execution or grading fails after measurement. Timeouts record a partial output or event-stream digest and have no exit code. Unsupported and unrun combinations have no execution observations. The report is local evidence for reproducing and comparing cases. Authenticated provenance, applicability assessment and fresh replay are separate requirements.

| Case ID | Independent expectation |
| --- | --- |
| `invoice.reference` | All nine public cases match the checked-in expected cents. |
| `invoice.edited` | The quotient-and-remainder implementation matches the same cases. |
| `invoice.rounding-control` | Every output field matches the floor-rounding control and the half-cent case differs from the correct oracle. |
| `arithmetic.float` | Native execution prints `1.5` for `3.0 / 2.0`. |
| `closed.aggregates` | A two-module aggregate program prints the literal expected output for successful and propagated failed Results. |
| `governed.single-commit` | One approved write changes stock and yields its exact receipt. Replay leaves stock and dispatch count at the committed values. |
| `governed.batch-commit` | One adapter call commits both lines with the expected stock, receipt and redacted events. |
| `governed.budget-denial` | The read uses the budget. The reservation emits a budget audit event before dispatch. A fresh invocation can use the original approval. |
| `governed.durable-outcome` | A subsequent denied or budget-limited call preserves the exact first durable commit and reports the expected audit outcome. |

The lanes represent execution entry points. `go-build` compiles Splash to a native Go executable. `vm-source` executes verified source, `vm-artifact` loads a closed artifact through the CLI, and `vm-go-embedding` loads a closed artifact through a separately built public Go consumer. `vm-governed-host` exercises repository-owned trusted reservation bindings using checked Go test assertions. Native Go lowering rejects the Result constructors used in the aggregate probe. VM lowering declines the Float-returning arithmetic probe. Closed entry points lack a host grant interface.

- `passed` means execution matched the independent oracle or the exact checked governed assertion ran and passed.
- `failed` means a declared case failed to execute or match its oracle. The command exits 1 if any case fails.
- `unsupported` identifies a case outside the lane's declared capability.
- `not_run` identifies a supported case whose lane was omitted with repeatable `--lane` flags.

CI runs all lanes and retains the existing exact-limit and lifecycle oracles. This matrix supports the VM-013 transition decision. The current v0.2 candidate keeps explicit VM selection for `splash run` and native output as the default for `splash build`. [Roadmap](../../ROADMAP.md#3-portable-artifacts-and-embedding)

## Closed aggregate shadow cohort

Run with a prebuilt Splash CLI that supports `impact --root` and `--max-output-bytes`.

```sh
scratch=$(mktemp -d)
go build -o "$scratch/splash" ./cmd/splash
python3 -B benchmarks/compiler/closed_aggregate_shadow.py --splash "$scratch/splash" --output "$scratch/shadow"
```

The runner stages the public two-module aggregate fixture and freezes the compiler's source-only proposals before executing any candidate. It uses exact entry membership in both captures. The output budget is a separately measured test input. Changing it requires fallback even when source impact is empty. A dormant helper addition exercises the compiler's conservative scope widening.

The cohort runs all six controls in source, portable, and Go embedding lanes with an empty runtime working directory and PATH. The report counts raw selection and recall before applying fallback. A tighter output budget produces three observed raw misses. The complete replay records all observations and checks the expected literal output or runtime diagnostic. The proposal and report carry source, artifact, executable, and output digests. The cohort provides local shadow evidence. CI, full replay, and protected eligibility checks remain required.

Before freezing the proposal, the runner prepares each closed artifact and the shared Go receiver. It records a separate eligibility decision for each lane. Source impact requires fresh execution when either checked root is affected. Unavailable impact, a changed output budget, or a changed or unavailable executable requires fallback. An unaffected pair is eligible for local comparison only when the checked capture and staged closure bytes agree and both lanes have matching execution inputs, including portable bytes where applicable. Replay checks these inputs before dispatch and uses the already prepared artifacts. The report records the eligibility decision separately from its confirmation by fresh replay. These observations do not authorize production reuse.

## Archived CI shadow evidence

The CI test job checks the complete six-control report and packages it with its frozen proposal, six impact reports and a revision-bound manifest. Default-branch pushes upload the checked archive. A separate job verifies the exact archive digest and attests it. The manifest binds the clean source revision and tree, measured compiler, archive members, Go version and Python version. The receiver checks the full lane inventory, the frozen inputs, and all literal or fault observations without extracting files.

Use a clean checkout of an independently approved commit. Select the successful CI run for that exact push and its run attempt.

```sh
download_dir=$(mktemp -d)
archive="$download_dir/splash-aggregate-shadow-evidence.zip"

gh run download "$run_id" --repo gosplash/splash \
  --name "splash-aggregate-shadow-evidence-$attempt" --dir "$download_dir" &&
digest=$(shasum -a 256 "$archive" | cut -d ' ' -f1) &&
gh attestation verify "$archive" \
  --repo gosplash/splash \
  --cert-identity https://github.com/gosplash/splash/.github/workflows/ci.yml@refs/heads/master \
  --signer-digest "$approved_sha" \
  --source-ref refs/heads/master \
  --source-digest "$approved_sha" \
  --predicate-type https://slsa.dev/provenance/v1 \
  --deny-self-hosted-runners &&
python3 -B benchmarks/compiler/aggregate_shadow_bundle.py verify \
  --archive "$archive" --revision "$approved_sha" --archive-sha256 "$digest"
```

The attestation identifies the producing workflow and exact revision. Archive validation checks the recorded observations. Protected reuse eligibility, required CI and fresh replay remain separate gates.

### Assess applicability under reviewer-pinned inputs

Run the assessor from a trusted checkout with both exact producer revisions available as Git objects. Keep the policy, the assessor, and its Git and GitHub CLI environment under reviewer control. The policy pins each successful default-branch push by revision, tree, run ID, attempt, and SHA-256 of the inner archive. The prior run must finish before the current run is dispatched.

```json
{
  "schemaVersion": 1,
  "prior": {
    "revision": "<prior commit>",
    "tree": "<prior commit tree>",
    "archiveSha256": "<prior inner archive SHA-256>",
    "runId": 10001,
    "attempt": 1
  },
  "current": {
    "revision": "<current commit>",
    "tree": "<current commit tree>",
    "archiveSha256": "<current inner archive SHA-256>",
    "runId": 10002,
    "attempt": 1
  }
}
```

```sh
python3 -B benchmarks/compiler/aggregate_shadow_applicability.py \
  --policy /trusted/aggregate-shadow-policy.json \
  --prior-archive "$prior_archive" --current-archive "$current_archive"
```

An `applicable` row requires a current eligible lane, a passing prior literal observation, matching replay protocol and toolchain evidence, and matching checked captures, staged files, output budget, and measured execution inputs. The artifact and embedding lanes also require identical portable bytecode. A rebuilt CLI can change the source or portable lane executable digest even when its application inputs are unchanged. The assessment reports both independently graded shadow observations. The current run still performs full replay, and ordinary CI and release verification continue to apply.

### Assess prior evidence against preparation

Run the aggregate runner with `--prepare-only` to freeze checked captures, lane inputs, and eligibility without launching any runtime lane. A preparation directory contains `preparation.json`, `proposal.json`, and the six impact reports. The receipt records `replayStatus: "not_run"` and keeps full replay required. Use `--prepare-only` on the bundle's `package` and `verify` commands for this inventory.

Dispatch **Aggregate shadow preparation** from the exact Splash branch and commit approved by the reviewer. The workflow checks out that revision, builds the compiler, and freezes the cohort in a separate run without replaying it. The preparation artifact is named `splash-aggregate-shadow-preparation-<attempt>` and contains the independently attested `splash-aggregate-shadow-preparation.zip`. Start this run after the prior completed CI run finishes. You can dispatch against a branch awaiting ordinary CI. Full CI remains a separate gate.

Use the preparation archive and its exact run and digest as the `current` policy pin. Add `sourceRef` to that pin with its full branch ref, such as `refs/heads/review/candidate`. Keep a completed shadow archive as the prior pin and pass `--current-preparation` to the applicability command. The reviewer approves the exact preparation workflow and source commit before trusting their archive. A completed archive is rejected in the preparation slot, and a preparation archive cannot supply a prior observation. The prospective report records current runtime observations as `not_run`. Protocol, environment, and exact runtime inputs still govern whether a prior result applies. Mandatory CI, full replay and release checks continue to apply.
