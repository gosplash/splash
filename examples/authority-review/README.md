# Protected Splash authority review

This reference runs `splash authority preserve` from a separate reviewer-owned GitHub repository. Its workflow reads the public candidate repository as Git objects. The protected repository supplies the baseline, policy, workflow and executable digest. The dispatcher supplies the exact candidate commit SHA.

## Install in the review repository

Copy `protected_review.py`, `.github/workflows/authority-review.yml` and `policy.example.json` to the review repository. Save the configured policy as `policy.json` and commit it on the protected default branch. Keep candidate authors outside the write and dispatch permissions of that repository. The workflow uses manual dispatch, read-only repository permissions, and actions pinned to full commits. [GitHub workflow dispatch](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#workflow_dispatch) · [GitHub secure use reference](https://docs.github.com/en/actions/reference/security/secure-use)

Set `candidateRepository` to the public GitHub repository under review. Choose an approved baseline commit and an application directory holding the reviewable `.splash` sources. Set `entry` to its repository-relative entry file. Capture the approved baseline with the trusted compiler and store the `identity.analysisId` from `splash check ENTRY --json`. Select the required properties in `preserve` using their v2 wire names. [Preservation contract](../../docs/design/semantic-compiler-interface.md#entry-closure-preservation-contracts)

For a module contract, set `schemaVersion` to 2 and add `modules`, for example `[{"path":"inventory.splash","module":"inventory"}]`. The policy still names the full entry closure. Module paths are relative to the entry's directory. Both snapshots must contain the exact selected identities, which also appear in the signed request. Each contract and scope requires its own signed decision. [Module preservation contract](../../docs/design/semantic-compiler-interface.md#module-preservation-contracts)

Provide an HTTPS URL for the approved Linux amd64 Splash executable and record its SHA-256 from the independently approved binary. The runner checks the downloaded bytes against this digest and invokes a private executable copy of those bytes. It fetches the two exact commits into a bare Git repository and materializes regular application source blobs. Tracked file and submodule changes outside the source allowlist fail this gate.

Dispatch **Protected Splash authority review** from the protected default branch with the full candidate SHA. The runner verifies the captured baseline identity against the policy, verifies the candidate snapshot, and generates the preservation contract in a temporary review directory. It calls the verifier again to evaluate that contract against fresh captures.

## Authorize a specific change

The protected review repository can grant signing authority through an `allowed_signers` file on its protected default branch. Add each authorized reviewer's OpenSSH public key under the `splash-authority-review` principal, with the review-specific namespace. Keep private keys with their reviewers. [OpenSSH allowed signers](https://man.openbsd.org/ssh-keygen.1#ALLOWED_SIGNERS)

```text
splash-authority-review namespaces="authority-review@gosplash.dev" ssh-ed25519 <reviewer-public-key>
```

When complete evidence establishes a protected change, the failed review run retains its report and a `splash-authority-request.json` in the artifact. Use the request from the authenticated review run for the exact candidate and inspect its `authorizedChanges` alongside the full comparison. Sign the file as downloaded if all listed changes are authorized. The signature covers the two commit and analysis identities, protected policy digest, contract ID, comparison digest, verifier digest, and exact changed properties and rows. The runner serializes the request and hashed comparison as compact ASCII JSON with sorted keys and a trailing line feed.

```sh
ssh-keygen -Y sign -f /path/to/reviewer_key -n authority-review@gosplash.dev splash-authority-request.json
```

Store the resulting detached signature under `decisions/<candidate-sha>.sig` in the protected review repository. Dispatch the same candidate again after that signature is available on the protected default branch. The workflow evaluates fresh snapshots and uses OpenSSH to verify the signature over the regenerated request against the checked-out signer policy. A valid signature produces the outer verdict `authorized` and retains the compiler's `review_required` in the report. A new candidate commit, policy or comparison needs a fresh decision. Every selected property must have complete evidence before the workflow can issue a request or accept an authorization.

Removing a key from `allowed_signers` takes effect for fresh dispatches from the updated protected branch. GitHub reruns retain their original checkout revision and signer policy. [GitHub rerun behavior](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/re-run-workflows-and-jobs)

## Consume the result

Use the authenticated run in the reviewer-owned repository and its `splash-authority-review` artifact. Match a successful run for the exact candidate SHA and configured repository to the currently approved review checkout revision, including its workflow, policy and signer list. The report binds both Git commits, the protected policy digest, the verifier digest and the nested preservation result. A passing result carries `preserved` with complete agreement for every selected property, or `authorized` with a valid review decision for the changed properties. An authorized report records the signing principal and digests of the exact request and signature. A prerequisite failure can leave the artifact absent, so require both a successful trusted run and its matching report.

The path allowlist permits source-only changes in the configured application directory. The preservation evidence covers the configured entry and its transitive imports. Unimported files and other entry points need their own review before relying on any preservation guarantee for them. Artifact promotion requires a separate workflow stage.

## Exercise the gate locally

From the Splash repository root with Go, Git, Python 3, and an OpenSSH version with `ssh-keygen -Y` installed:

```sh
python3 -B -m unittest discover -s examples/authority-review -p test_protected_review.py -v
```

The fixture builds the current Splash binary, creates disposable Git repositories and signing keys, and invokes the same local evaluator used by the workflow. It covers changes to candidate-side review inputs, stale imported source, a preserving edit, and rejection of missing or contradictory comparison evidence. It also checks that a signed review decision applies to the exact comparison and candidate and that unrecognized signing keys are refused.

## Hosted validation

The reference workflow from Splash revision `f278901` ran from a protected default branch in a separate GitHub repository. It reviewed a synthetic application with a v2 module contract and a digest-pinned Linux verifier. The preserving edit and exact signed candidate passed. The unsigned authority change required review. An unavailable scope, candidate-supplied metadata, a non-default dispatch, reuse of a signature against a new commit with identical source, and fresh review after key revocation all failed closed.

The validation checked each uploaded artifact against its downloaded bytes and matched the authorized run to its exact historical review revision. The manifest identifies that revision, the current revoked signer policy, and the digest and run URL of each available artifact. One administrator operated both fixture repositories and used a disposable signing key. [Hosted evidence manifest](https://github.com/gosplash/splash-authority-review-fixture/blob/bf720338d95d7b16399d343e06d89b30ad693d40/hosted-auth003-evidence.json) · [Verifier build](https://github.com/gosplash/splash-authority-candidate-fixture/releases/tag/auth003-verifier-fixture-f278901)

## Build a native executable from the verified capture

The optional **Protected Splash native build** workflow produces build evidence for an exact candidate commit. Install `protected_build.py` and `.github/workflows/native-build.yml` alongside the review workflow. Copy `native-build.example.json` to `native-build.json` on the protected default branch. The profile pins an independently approved Linux amd64 Go archive by SHA-256 and specifies its expected Go version. The archive must support `go telemetry off`. The builder runs it against a private configuration directory before invoking the toolchain. The protected source policy pins a Linux amd64 Splash binary that supports `splash emit ENTRY --json --executable`. Dispatch from the protected branch with the same full commit SHA as the authority review.

The builder materializes the candidate's regular Splash blobs from Git. It checks the entry closure and matches the executable Go report to the checked source and independently measured verifier digest. It compiles the exact reported UTF-8 bytes with the pinned Go toolchain. The fixed recipe uses an empty dependency set beyond that toolchain's standard library, a fixed `go.mod`, no cgo, no Go workspace, no dependency downloads and no toolchain switching. The candidate executable is stored without running it.

The `splash-native-build` artifact includes four files.

| File | Contents |
| --- | --- |
| `main.go` | Exact generated Go bytes compiled |
| `go.mod` | Fixed native build module |
| `splash-app` | Linux amd64 executable |
| `build-receipt.json` | Versioned derivation evidence for the executable |

The receipt records the candidate repository and commit, entry, source policy and build profile digests, captured Splash analysis and verification identities, exact generated Go identity, Go archive and version, telemetry mode, build environment and flags, and executable SHA-256 and byte length. `receiptId` hashes the receipt without that field, using compact ASCII JSON with sorted keys and one trailing line feed. Archive and policy digests are lowercase hex. File digests use the `sha256:` prefix.

Use the authenticated workflow run in the protected repository and match its checkout revision, candidate, uploaded artifact identity and digest to the intended build. The GitHub download archive may discard executable permissions. Restore execute permission only when staging digest-checked bytes for the authorized release. The receipt itself is unsigned. It records source verification and build derivation. Authority preservation or authorization, current signer policy, and release eligibility require separate evidence. The reference trusts the selected workflow, runner, verifier and Go toolchain. Byte-for-byte reproducibility across runners is outside this profile's contract.

On Linux amd64, point `SPLASH_TEST_GO_ARCHIVE` at the downloaded archive pinned in `native-build.example.json` and run this from Splash's repository root.

```sh
SPLASH_TEST_GO_ARCHIVE=/path/to/go.tar.gz \
  python3 -B -m unittest discover -s examples/authority-review -p test_protected_build.py -v
```

## Derive a governed VM artifact

The reference governed builder reads the candidate from Git objects and copies the digest-pinned Splash verifier into its private workspace. It verifies the configured entry, then derives an artifact for the exact capture and independently checks the returned identities, frame, byte digest and tool selection. An output bundle contains `application.spb` and the canonical `build-receipt.json`.

Set the entry in the source policy. Use [governed-build.example.json](governed-build.example.json) to select the exact inventory read tool, or set `"tool": null` for a batch application. Provide both configurations from the protected environment.

For the typed Warehouse write tool, set the source policy entry to `commit_order.splash` under the configured source root. Use format version 1, profile 3, and the checked selector `{"path":"commit_order.splash","module":"governed_order","name":"commit_order"}` as the build profile's `tool`. The integration bundle can be verified against that protected profile. The existing three-artifact Warehouse promotion still uses profile 2.

```sh
python3 -B examples/authority-review/protected_governed_build.py \
  --policy "$POLICY" --profile "$PROFILE" --objects "$OBJECTS" \
  --candidate "$CANDIDATE" --verifier "$VERIFIER" --output "$BUNDLE"
```

The receipt binds the integration and baseline commits, source policy and profile digests, verification identity, and exact governed artifact. Promotion must authenticate the build and link the receipt to a current protected authority decision before a runtime admits these bytes.

## Link the authority decision to the integration build

Install `protected_integration.py` and `.github/workflows/integration-build.yml` alongside the protected review and build files. Commit `integration.json` from `integration.example.json` on the protected default branch. Set `candidateRef` to the full branch ref in the candidate repository. Also commit `allowed_signers`. An empty file allows preservation and configures no authorized reviewer keys.

Dispatch **Protected Splash integration build** with the expected full commit SHA. The workflow fetches the configured branch into a fresh bare Git repository and requires its captured tip to match the dispatch input. The runner reads the policy, native build profile, branch configuration, signer list, and any decision for that commit from the exact protected checkout revision. It reruns the authority review on the captured integration commit before invoking the native builder. When the change requires approval, use the protected authority review workflow to obtain and sign the request for that exact integration commit, then dispatch the integration build again after committing its signature.

Successful runs upload `splash-integration-build`. It contains the four native build files, `authority-review.json`, and `integration-receipt.json`. For an authorized change it also contains `review-request.json` and `decision.sig`. The integration receipt binds the captured branch and commit, protected repository and revision, policy, contract, selected scope, full authority comparison, signer list, and native build receipt. The `files` map identifies each payload by its exact SHA-256. The `integrationId` hashes the rest of the receipt as compact ASCII JSON with sorted keys and one trailing line feed. A missing or invalid required review leaves the linked bundle absent.

Use the authenticated run and artifact records from the protected repository to establish where the bundle came from. The integration runner verifies the branch tip and protected revision captured for that run. A promotion verifier still needs to establish the currently approved revisions and inputs, authenticate the run, and verify the bytes independently before release. When reproducing locally, provision the captured candidate branch at `refs/splash/integration` in the candidate object store before invoking the runner.

### Link a governed VM artifact offline

Commit `governed-build.json` to the protected reviewer repository alongside `integration.json`, `policy.json`, and `allowed_signers`. Configure the policy entry and select the exact tool in the profile, or use `"tool": null` for a main entry. Capture the candidate branch tip at `refs/splash/integration` in the local Git object store.

```sh
python3 -B examples/authority-review/protected_governed_integration.py \
  --review-objects /path/to/reviewer.git --review-revision "$review_revision" \
  --review-repository owner/reviewer --objects /path/to/candidate.git \
  --candidate "$candidate_commit" --verifier /path/to/pinned/splash \
  --output /path/to/governed-integration
```

The runner reads the inputs and any signature for the candidate from the pinned reviewer commit. It reruns the same authority review and derives the artifact after the decision is preserved or authorized. It checks the build receipt against that review and the protected profile before publishing. The bundle contains `application.spb`, `authority-review.json`, `build-receipt.json`, and `integration-receipt.json`. An authorized bundle also includes `review-request.json` and the detached `decision.sig`.

The governed integration receipt uses the `splash-governed-vm-integration-v1:sha256:` identity. It binds the candidate and baseline, scoped authority comparison, signer and source policy, build profile, verification identity, and exact artifact kind, entry or tool selection, digest, and size. The identity hashes the remaining canonical receipt fields. Hosted attestation, independent promotion, and runtime admission require separate checks.

### Independently verify a governed integration bundle

`governed_promotion_evidence.verify_governed_bundle(bundle, config, candidate, review_objects)` checks a local bundle for a trusted caller. Supply the current protected `reviewRepository` and `reviewRevision`, expected `candidateRepository` and `candidateRef`, and exact candidate commit from independently established inputs. The verifier uses that reviewer revision to read the source policy, integration configuration, governed build profile, allowed signers, and any required decision.

The verifier captures only the required bounded regular files and the optional review-request and signature pair. It checks the canonical authority report and current authorization, then recomputes the typed governed build and integration linkage. The result has `link` with the checked integration and artifact identities and `artifact_bytes` from the same verified snapshot for later grading. Authenticating the origin of a hosted bundle, grading its behavior, and final promotion are separate stages.

### Run governed integration on GitHub

Install [the governed integration workflow](.github/workflows/governed-integration-build.yml) in the protected reviewer repository with `protected_governed_integration.py`, `protected_governed_build.py`, `protected_integration.py`, `protected_build.py`, and `protected_review.py`. Commit the same source policy, integration configuration, build profile, signer list, and required decisions as for offline linkage. One reviewer configuration builds one exact entry or tool.

Dispatch **Protected Splash governed integration build** from the protected default branch with the full current candidate commit. The workflow requires a first attempt, captures that exact candidate and reviewer revision, and rechecks the current tips before uploading `splash-governed-integration-build`. The independent promotion caller authenticates the uploaded record and verifies its evidence separately.

### Authenticate governed integration evidence

The protected caller can use `protected_governed_hosted_evidence.collect_governed_evidence` with a trusted expected reviewer repository, revision, workflow ID, candidate repository/ref, and candidate commit. It checks the current refs, validates the exact governed workflow and artifact, bounds and checks the archive, and passes it to the independent local verifier. The returned record holds the verified bytes, their GitHub origin and the original trusted origin policy identity. Call `check_governed_freshness` after grading when publishing a hosted result.

### Grade and stage the verified Warehouse artifacts locally

`protected_warehouse_staging.stage_warehouse_promotion` takes the independently verified `read`, `commit`, and `shortage` snapshots, a trusted `CandidatePin` for their common repository, ref and commit, and a protected `WarehouseOracle` with the prebuilt Linux amd64 grader, its SHA-256 digest, a digest-pinned image and the exact expected transcript. Each snapshot must select the Warehouse entry or tool for its assigned role. Publishing the complete directory requires filesystem support for atomic exclusive rename.

The isolated native runner receives the canonical base64 envelope of the three exact snapshots and compares its entire stdout to the expected transcript. A supplied `check_freshness` callback must return `True` after grading for staging to proceed. The fresh output directory contains `read.spb`, `commit.spb`, `shortage.spb`, and a canonical `promotion-receipt.json` binding the candidate, grader, image and transcript digest and each artifact's typed identity, protected review and build evidence. The receipt describes local grading and staging. Hosted callers still need to authenticate the bundle origin and supply a current-state check before they use this path.

### Grade and stage the verified typed Warehouse order locally

`protected_warehouse_staging.stage_warehouse_typed_order_promotion` takes one independently verified bundle under the `commit` key, a trusted `CandidatePin`, and a protected `WarehouseOracle`. It requires format version 1, profile 3, and the exact checked tool selection `commit_order.splash:governed_order:commit_order`. The pinned grader receives `--typed-order-fixture` and the canonical JSON object containing the base64 `commit` artifact on stdin. Its complete stdout must agree with the protected transcript.

After grading, the required `check_freshness` callback must return `True` before publication. The atomically published directory contains `commit.spb` and `promotion-receipt.json`. The receipt records the selected integration and artifact identities and the grader, image, and transcript digests. Its identity has the prefix `splash-governed-warehouse-typed-order-promotion-v1:sha256:` and its oracle kind is `warehouse-governed-typed-order-fixture`. This checks the local staging path with inputs independently supplied by the caller. Hosted origin authentication and runtime admission require their own evidence.

### Compose hosted Warehouse evidence into one promotion bundle

The protected caller can use `protected_hosted_warehouse_promotion.create_hosted_warehouse_promotion` with a trusted V1 policy, three run and artifact selector pairs, and a protected `WarehouseOracle`. The policy pins `promotionRepository`, `promotionRepositoryId`, `promotionBranch`, and `promotionRevision` along with one `candidateRepository`, `candidateRepositoryId`, `candidateRef`, and `candidateCommit`. Its `roles` object supplies `reviewRepository`, `reviewRepositoryId`, `reviewBranch`, `reviewRevision`, and `workflowId` for each of `read`, `commit`, and `shortage`. Each selector supplies a `runId` and `artifactId` for the corresponding role.

The core authenticates and verifies all three origins before grading their exact bytes. After a passing grade it rechecks each origin and the current reviewer and candidate refs. It checks the protected promotion revision before publishing the complete local directory. The outer `hosted-promotion-receipt.json` binds the protected policy and all three run, artifact and archive identities to the inner `promotion-receipt.json` through `localPromotionId` and `localReceiptSha256`. The latter is the lowercase hexadecimal SHA-256 of the exact staged receipt bytes. A deployment must independently trust the outer receipt before it uses the inner digest to check a bundle. Upload orchestration and runtime admission remain separate stages.

### Run hosted Warehouse promotion

Install [the Warehouse promotion workflow](.github/workflows/governed-warehouse-promotion.yml) in a separate protected promotion repository. Include `protected_hosted_warehouse_cli.py`, `protected_hosted_warehouse_promotion.py`, `protected_warehouse_staging.py`, `protected_governed_hosted_evidence.py`, `governed_promotion_evidence.py`, `protected_governed_integration.py`, `protected_governed_build.py`, `protected_promotion.py`, `promotion_evidence.py`, `protected_integration.py`, `protected_build.py`, and `protected_review.py`.

Use [warehouse-promotion.example.json](warehouse-promotion.example.json) as the template for `warehouse-promotion.json`. Pin the three current reviewer workflows and the common candidate ref. Provide the URL and SHA-256 digest of the prebuilt Linux amd64 Warehouse grader, and commit the independently checked transcript as `warehouse-oracle.txt` with its digest in the policy. The [public Warehouse transcript](warehouse-oracle.example.txt) is the expected transcript for this fixture. The CLI uses the exact dispatched candidate and the SHA of its own protected promotion checkout.

Dispatch **Protected Splash Warehouse promotion** on its protected default branch with the expected candidate commit and the authenticated integration run and artifact IDs for each role. This reference fetches reviewer Git objects over public HTTPS. The workflow uses a read-only token for GitHub API requests. If the setup requires an explicit API credential, set `REVIEW_EVIDENCE_TOKEN` with read access to the integration runs, their artifacts, and the configured branches. Successful runs upload `splash-promoted-warehouse` with the three staged bytecode files, the local promotion receipt, and the hosted origin receipt.

For a single typed-order release, use policy schema version 2 with only the `commit` role. Pin its protected reviewer workflow to the profile-3 build and use the [typed-order oracle transcript](../warehouse-governed/testdata/typed-order-oracle.txt). The candidate, reviewer, and promotion repository IDs must be distinct. Dispatch with the current candidate commit and the commit integration run and artifact IDs. Leave the read and shortage selectors empty. The workflow uploads `splash-promoted-warehouse-typed-order` containing `commit.spb`, the typed local promotion receipt, and a schema-2 hosted receipt binding the exact origin and local receipt digest. The protected CLI uses `--typed-order` for the same policy. A typed deployment supervisor must authenticate this separate inventory before providing runtime input.

### Collect trusted input for the Warehouse host

The deployment supervisor independently supplies the concrete protected V1 promotion policy, including the approved promotion checkout revision and expected candidate commit, and pins the numeric workflow ID for `.github/workflows/governed-warehouse-promotion.yml`. Use the run ID and artifact ID to select a successful first-attempt dispatch and its associated `splash-promoted-warehouse` artifact. Those selectors identify evidence for verification. The approved policy and workflow ID come from deployment configuration.

`protected_warehouse_admission_input.collect_warehouse_admission_input(policy, workflow_id, run_id, artifact_id)` checks the current promotion, candidate, and reviewer refs, authenticates and captures the exact five-file archive, checks the recorded policy and raw inner receipt digest, and rechecks the refs and archive identity. It returns the archived bytes as `envelope` and the exact outer receipt SHA-256 as a separate `receipt_sha256` pin. The default GitHub provider makes read-only requests. For a local reproduction, use a provider backed by captured metadata and the exact archive, as in `test_protected_warehouse_admission_input.py`.

The trusted supervisor sends `envelope` to the prebuilt [Warehouse host](../warehouse-governed/README.md) on stdin and passes `receipt_sha256` separately as `--promoted-fixture --receipt-sha256`. The synthetic host can run from an empty directory with `PATH` empty. Live deployment and production runtime provisioning require their own protected configuration and evidence.

### Collect trusted input for the typed Warehouse order

Use `protected_warehouse_admission_input.collect_warehouse_typed_order_admission_input(policy, workflow_id, run_id, artifact_id)` with the supervisor's schema-2 policy and pinned promotion workflow ID. It authenticates the first-attempt promotion run and its `splash-promoted-warehouse-typed-order` archive, checks the current promotion, candidate and commit-reviewer refs before and after capture, and verifies the typed hosted identity, local receipt linkage, and exact profile-3 selection and frame.

The result contains a canonical base64 envelope with `hostedReceipt`, `localReceipt`, and `commit`, alongside the lowercase SHA-256 of the exact archived outer receipt. Keep the pin separate from the envelope. The local conformance fixture authenticates simulated hosted metadata against real locally protected build evidence. The [typed deployment handoff](../warehouse-durable-reservation/README.md#stage-and-run-a-hosted-typed-promotion) stages the authenticated envelope and separate pins for the supervisor and issuer.

## Independently verify and stage a native release

Install `protected_promotion.py`, `promotion_evidence.py`, `protected_integration.py`, `protected_review.py`, `protected_build.py`, and `.github/workflows/native-promotion.yml` in a separate protected promotion repository. Configure `promotion.json` from the example and commit it with an independent `oracle.json`. Pin the reviewer repository and its numeric ID, current protected default branch and revision, integration workflow ID, and candidate repository, numeric ID, and branch ref. Pin the approved oracle image by digest and record the SHA-256 of the exact oracle file. The example's oracle expects output from a small fixture and should be replaced with application-specific cases.

The workflow uses its built-in read-only token for the public reference. If your setup requires an explicit credential, set `REVIEW_EVIDENCE_TOKEN` to a protected credential scoped to reading the integration run, its artifact and the configured branches. The reference uses GitHub-hosted Linux amd64 runners and a public reviewer repository for the Git object capture. Dispatch **Protected Splash native promotion** from its current protected default branch with the integration run ID and artifact ID. The selectors identify records to fetch from GitHub. The workflow checks the protected promotion revision before running the gate and again before uploading. [GitHub workflow run API](https://docs.github.com/en/rest/actions/workflow-runs) · [GitHub artifact API](https://docs.github.com/en/rest/actions/artifacts)

The runner requires a successful first-attempt integration dispatch at the currently approved review revision. It checks the artifact association, ZIP digest and bounded file inventory. It independently resolves the current integration tip and reads the exact review controls from the protected reviewer Git revision. It checks scope and completeness for each selected property, verifies any exact signed decision against the current signer list, and checks the native receipt and executable against the pinned build profile. Rebuilding on a different machine is a separate reproducibility check.

Each oracle case provides an argument list, standard-input bytes encoded as text, and exact expected stdout from a zero-exit invocation. The protected runner compares stdout outside the container. It executes only the digest-checked bytes in the digest-pinned image with network access disabled, a read-only root filesystem and executable mount, an unprivileged user, and resource limits. It rechecks the bytes and current candidate and reviewer revisions before staging. The initial profile accepts ZIP archives up to 64 MiB and uses bounded per-file and oracle input limits.

Successful runs upload `splash-promoted-native`, containing the exact checked executable and a versioned promotion receipt. The receipt records artifact kind and identity, integration and authority evidence, and oracle identity. The native verifier checks the exact Go source, build receipt, toolchain settings, and the executable’s ELF64 x86-64 target header. A portable bytecode profile can define its own representation checks and artifact kind while using the same candidate, authority, and promotion evidence. The reference stages a release artifact for deployment. Production deployment remains a separate operation using the authenticated promotion result.

## Hosted release conformance

The [AUTH-004e evidence manifest](hosted-release-evidence.json) pins the compiler, synthetic candidate, reviewer and promotion repositories, hosted run identities, downloaded ZIP digests, decisions and executable digests. One administrator operated all three fixture repositories. The reviewer and promotion workflows used separate protected branches, roles and read credentials. The candidate contained only a synthetic Warehouse-shaped application.

| Control | Observed result |
| --- | --- |
| Preserving integration with a passing oracle | Promotion staged the exact integration executable |
| Composition of two separately preserving edits | The combined candidate added an `inventory.preview` → `supplier.plan` privilege edge. Integration rejected it until an exact signed decision was present. |
| Fresh authorized integration | Promotion staged the exact authorized executable |
| Successful but unrelated workflow or wrong run and artifact pairing | Promotion rejected the evidence and produced no artifact |
| New commit with identical source and a prior signature | Promotion rejected the earlier integration evidence. A separate signature for the new commit allowed a fresh build and promotion. |
| Revoked signer policy | Promotion rejected the earlier successful run. A fresh integration rejected the revoked signature. |
| Build input outside the approved source scope | Integration rejected the change |
| Verified authority with the wrong functional result | The independent oracle rejected promotion |
| Passing standalone functional grade with incomplete selected effects | Protected integration rejected the candidate and staged nothing |
| Changed Go, forged receipt, substituted binary, or wrong kind or target | Local controls using downloaded hosted evidence rejected the change before staging |
| Executable bytes replaced during grading | The staging regression test detected the changed digest and published nothing |

Across 27 hosted runs, four successful promotions were downloaded and compared byte for byte with their authenticated integration executables. The final preserving and authorized promotions exercised the native target guard. Two repeated hosted integrations produced identical generated Go, module files, native receipts and executables. The authority reports retain run-local entry paths, so the integration receipts and ZIP archives can have different digests.

To check the exact bytes for the authorized promotion, use the run and artifact IDs recorded in the manifest. GitHub requires read authentication for the ZIP downloads. Downloaded Actions artifacts remain subject to GitHub retention.

```sh
file=examples/authority-review/hosted-release-evidence.json
build=$(jq -r '.runs["integrate-new-authorization"].artifact.id' "$file")
release=$(jq -r '.runs["promote-new-authorization"].artifact.id' "$file")
gh api "repos/gosplash/splash-release-review-fixture/actions/artifacts/$build/zip" > integration.zip
gh api "repos/gosplash/splash-release-promotion-fixture/actions/artifacts/$release/zip" > promotion.zip
shasum -a 256 integration.zip promotion.zip
unzip -p integration.zip splash-app | shasum -a 256
unzip -p promotion.zip splash-app | shasum -a 256
```

Match each archive digest to its manifest entry, then match both executable digests. The promotion receipt also names the source run, artifact and exact integration receipt. The gate stages a release artifact for later deployment.

## Record protected pure-VM shadow evidence

`protected_closed_vm.py` is a local reference for one closed pure-VM verification probe. The protected caller supplies a trusted reviewer Git object store and revision, a separate bare candidate object store, and an approved prebuilt Linux amd64 Splash worker that supports `closed-vm-evidence`. Use the ordinary full CI path for all other and mandatory suites.

Commit `closed-vm-shadow.json` at the root of the reviewer repository. This example uses placeholder pins. Replace them with the approved baseline and worker revisions and the exact worker SHA-256. Set `analysisRulesVersion` to the version in the approved worker's compiler. Preload the pinned image into the local Docker daemon for the target platform.

```json
{
  "schemaVersion": 1,
  "candidateRepository": "https://github.com/example/candidate",
  "candidateRef": "refs/heads/integration",
  "baselineCommit": "1111111111111111111111111111111111111111",
  "sourcePath": "probe/main.splash",
  "workerRevision": "2222222222222222222222222222222222222222",
  "workerDigest": "sha256:3333333333333333333333333333333333333333333333333333333333333333",
  "workerImage": "python@sha256:f0fa218d5b06f9b9235024fa061cde2cb141f726de52134471053d2d9b5324a3",
  "analysisRulesVersion": "9",
  "oracle": "42\n",
  "limits": {"instructions": 100, "frames": 4, "aggregateSlots": 16, "outputBytes": 32},
  "mandatory": false
}
```

Provision the candidate object store with the baseline and the configured ref at the exact candidate, then run the trusted reference checkout.

```sh
python3 -B examples/authority-review/protected_closed_vm.py \
  --review-objects /trusted/reviewer.git --review-repository example/reviewer \
  --review-revision "$REVIEW_SHA" --objects /trusted/candidate.git \
  --candidate "$CANDIDATE_SHA" --worker /trusted/splash-linux-amd64 \
  --output /trusted/new-shadow-evidence
```

The runner reads the protected profile from the specified Git revision. The candidate ref must match the expected commit. Only the named regular source blob, bounded to 64 KiB, enters each staging directory. It is staged as `main.splash` and must define `verification_probe.main`. The protected profile supplies the oracle and limits. Missing source or a missing selected blob is recorded from the provisioned objects without fetching. The other admitted side still replays. The worker pin is checked before execution. The isolated worker has a read-only root, worker and fixture mounts, empty `PATH`, no network, an unprivileged user, resource limits, and a fresh writable evidence mount.

`shadow-receipt.json` records the two commits and trees, staged inputs, protected profile and worker identities, and the independent literal grade alongside each execution outcome. For matched evidence the runner derives admitted source and analysis identities from the staged bytes and rules version, then binds the exact `proposal.json` and `replay.json` bytes. Supply `--run-id` and `--attempt` together to record caller-supplied provenance. A zero exit means the complete receipt bundle was published. Check its `evidenceStatus`, `decision`, and per-side replay status to distinguish a pass, failure, unavailable evidence, and `not_run`. When no worker attempt occurred, the receipt says so. An unavailable or mismatched worker or unverified ledger produces fallback and leaves no matched ledger attachments. An unaffected shadow proposal still requires fresh replay of both admitted sides. No receipt authorizes test skipping, promotion, or reuse of a prior result.

### Prepare protected local evidence

Add `--prepare-only` to the same local command with a pinned worker that supports preparation. It captures the same commits and staged inputs, validates both snapshots, and binds the worker report without replaying either side. The output contains `preparation-receipt.json` in `prepare_only` mode. With matched evidence it also contains the exact worker `preparation.json` bytes identified by `workerPreparationDigest`.

A `ready` receipt means both staged sides passed the closed preparation checks with a stable pinned worker. A `fallback` receipt binds a verified report with a preparation issue, and an `unavailable` receipt records why the worker or its evidence could not be accepted. Preparation describes admission and captured inputs. Behavioral outcomes come from the ordinary shadow evidence bundle, and full replay, ordinary CI, and release verification remain required.

### Provision the shadow probe on GitHub Actions

Install [.github/workflows/closed-vm-shadow.yml](.github/workflows/closed-vm-shadow.yml) and these reference modules at the corresponding paths in a separate reviewer repository:

- `protected_closed_vm_hosted.py` and `protected_closed_vm.py`
- `protected_build.py`, `protected_review.py`, and `protected_integration.py`
- `protected_promotion.py` and `promotion_evidence.py`

On the protected default branch commit the `closed-vm-shadow.json` described above and a `native-build.json` with the approved Linux amd64 Go archive URL, SHA-256, and version. Use [native-build.example.json](native-build.example.json) as the format reference. The worker revision comes from the public `gosplash/splash` repository. The candidate must live in a separate public repository. Dispatch **Protected Splash closed-VM shadow** with the full commit SHA at the configured candidate branch tip. Dispatch a fresh run from the protected default branch for each revision.

The workflow checks the protected reviewer tip and its repository and workflow identities before preparation and again immediately before publishing. It fetches the configured baseline and candidate ref into a fresh bare Git store. A separate Git archive captures the exact approved Splash revision. The workflow verifies the pinned Go distribution and version, compiles a Linux amd64 worker with `-trimpath -buildvcs=false` and module-network access disabled, then matches the worker digest against the protected profile. It pulls the image pinned by OCI digest and checks the observed digest before replay. The existing protected driver runs the probe in isolation and independently grades its literal output.

The `splash-closed-vm-shadow` artifact always contains `preparation.json` when the protected checks succeed. That record identifies the verified reviewer revision, workflow context, expected candidate and baseline, profile digests, approved toolchain, worker archive and binary, and image pin where they were observed. A completed replay can also include the driver receipt and matching ledger bytes, each bound by its SHA-256 in the preparation record. Unavailable preparation records a reason. A worker mismatch can include a fallback receipt without launching the worker. Successful upload establishes publication of a shadow observation. Read the independent replay outcomes for the behavioral result. Run and artifact authentication, hosted conformance validation, and eligibility for selective verification remain separate.

### Capture preparation on GitHub Actions

Select `prepare_only` in the same **Protected Splash closed-VM shadow** workflow and dispatch the exact commit at the configured candidate tip. Use an approved Splash worker revision that supports preparation. The workflow uses the same protected checkout, candidate capture, pinned Go toolchain, worker, and OCI image. The default `shadow` mode still replays the probe.

Preparation runs have the title `Closed VM preparation · <candidate SHA>` and publish the `splash-closed-vm-preparation` artifact. The step checks the first-attempt run metadata and protected reviewer tip before preparing and again before publishing. Its `hosted-preparation.json` records the run identity, pinned inputs, and file digests. Matched evidence also includes `preparation-receipt.json` and the exact worker `preparation.json`. A worker or provisioning failure leaves an unavailable envelope and includes a local receipt when its provenance can be verified. A validated fallback preserves the worker's reasons.

This bundle records preparation and admission. The ordinary shadow bundle carries behavioral observations, and full replay, ordinary CI, and release verification remain required.

### Assess earlier evidence against a later candidate

Run the read-only applicability assessor from a trusted reference checkout with Git and an authenticated `gh` that can read the reviewer repository and Actions artifacts. Use two completed first-attempt shadow runs from the same reviewer revision. Wait for the prior run and its named artifact to finish before dispatching the current run. The candidates must be distinct commits, and the current candidate must still be the tip of the branch configured in the protected shadow profile.

Keep the applicability policy under reviewer control. The repository IDs and workflow ID are numeric GitHub IDs. The pinned reviewer revision must still be the tip of the protected default branch. The assessor obtains the baseline, candidate ref, probe, worker, image, analysis rules, limits, and Go toolchain from `closed-vm-shadow.json` and `native-build.json` in that exact revision.

```json
{
  "schemaVersion": 1,
  "reviewRepository": "example/reviewer",
  "reviewRepositoryId": 10001,
  "reviewBranch": "main",
  "reviewRevision": "1234567890123456789012345678901234567890",
  "workflowId": 20001,
  "candidateRepository": "https://github.com/example/source",
  "candidateRepositoryId": 10002
}
```

```sh
python3 -B examples/authority-review/protected_closed_vm_applicability.py \
  --policy /trusted/applicability.json \
  --prior-candidate "$PRIOR_SHA" --prior-run-id "$PRIOR_RUN_ID" --prior-artifact-id "$PRIOR_ARTIFACT_ID" \
  --current-candidate "$CURRENT_SHA" --current-run-id "$CURRENT_RUN_ID" --current-artifact-id "$CURRENT_ARTIFACT_ID"
```

Read the versioned JSON on standard output. `applicable` means that the two authenticated candidate observations matched the same closed inputs, bytecode, and execution environment, and each fresh replay passed the independent literal oracle. A prior `required` proposal can supply a passing result. `fresh_replay_required` includes a reason for missing, stale, mismatched, failed, or mandatory evidence. The single case reports both candidate lineages and their independently observed replay statuses where evidence was available.

Both statuses retain `ordinaryFullCIRequired: true`. The assessor reads completed evidence and leaves CI, fresh shadow replay, and release verification required. GitHub artifact retention can make a previously readable run unavailable.

### Compare a prior replay to current preparation

Add `--current-preparation` to the assessor command, keeping the prior pins on a completed shadow replay and using the current pins for a completed `prepare_only` run and its `splash-closed-vm-preparation` artifact. Use the same protected revision and profile for both runs. The prior replay must finish strictly before the preparation dispatch.

The JSON uses `mode: "prospective"`. It reports the prior literal replay statuses and a `preparationStatus` for the current candidate. An `applicable` result means the prior baseline and candidate both passed and their closed inputs, analysis identities, bytecode, and worker matched the ready current preparation. Fall back to fresh replay for unavailable inputs, unsupported profiles, mandatory obligations, or mismatched evidence.

Both `fullReplayRequired` and `ordinaryFullCIRequired` remain true. Collect a separate current shadow replay when comparing prospective results with behavioral outcomes.

### Hosted shadow conformance

On November 30, 2026, eleven public synthetic cases matched the outcomes frozen before the rollout. An independent auditor checked each first-attempt workflow run, artifact SHA-256, Git capture, preparation and ledger bindings, and recorded output against the reviewer-owned literal. It checked the current protected branch during each audit. Seven cases used the standard profile. Four used reviewer-owned variants for mandatory replay, a tighter output limit, a mismatched worker digest, and a mismatched analysis rules version. The deployment exercised separate repositories under one administrative account. [Hosted evidence manifest](hosted-closed-vm-evidence.json) · [Reviewer fixture](https://github.com/gosplash/splash-cv004-review-fixture)

| Observation | Counts |
| --- | --- |
| Proposed decision | 1 unaffected, 3 required, 7 fallback |
| Candidate replay | 3 passed, 2 failed, 5 `not_run`, 1 unavailable |

Separate boundary controls recorded only unavailable preparation for a candidate SHA different from the configured branch tip and blocked publication from an unprotected ref. A fresh run under the restored standard profile confirmed the outside-only change and graded both sides. The median hosted preparation and replay step took 19 seconds across the eleven original cases, including Git fetches, worker bootstrap and any admitted replay. Ordinary full CI and release verification remain required.

The manifest pins the candidate commits and trees, reviewer revisions and profiles, workflow runs and artifact digests. To repeat a case, provision the corresponding protected profile and candidate commit and dispatch the workflow described above. The pinned commits record the original inputs. Original artifacts are subject to GitHub Actions retention.

### Closed-lane shadow eligibility

A second, independently frozen cohort exercised sixteen public synthetic cases with the same evaluator and worker. It covered a record layout change, helper restructuring, checked faults, aggregate and frame limits, output limits, unsupported declarations, and reviewer-owned configuration changes. Every case authenticated against the current protected reviewer revision and exact candidate ref at the time of audit. Seven candidate replays passed, seven failed, and two recorded `not_run`. A fresh run under the restored standard profile passed both replays. [Second hosted evidence manifest](hosted-closed-vm-eligibility.json) · [Second reviewer fixture](https://github.com/gosplash/splash-cv004-second-review-fixture)

| Hosted cohort | Candidate cases | Observed candidate replay failures | Required decisions among failures | Required or fallback decisions among failures |
| --- | ---: | ---: | ---: | ---: |
| Conformance | 11 | 2 | 1 of 2 | 2 of 2 |
| Additional evaluation | 16 | 7 | 6 of 7 | 7 of 7 |

These counts cover admitted candidate replays. Admission failures and unavailable captures remain visible in the case records. The cohorts each confirmed one unaffected edit, with matching staged input, source, analysis and bytecode identities and two independently passed literal replays. The evidence supports read-only applicability evaluation for this fixed single-entry pure VM probe. Generalization to native, stateful, or externally dependent tests needs separate evidence. Both workflows retain fresh replay and ordinary full CI.

### Hosted prospective calibration

On November 30, 2026, nine frozen public synthetic cases each had a preparation run and a separate shadow run for the same candidate. The prospective assessor read the earlier shadow observation and current preparation. The independent current shadow supplied the observed replay outcome. The manifest records the frozen expectations, candidate commits and trees, reviewer profiles, workflow timestamps, artifact IDs and SHA-256 digests, and reasons for each prospective result. [Calibration evidence manifest](hosted-closed-vm-calibration.json) · [Reviewer fixture](https://github.com/gosplash/splash-cv005-preparation-fixture)

| Observation | Counts |
| --- | --- |
| Current preparation | 5 ready, 3 fallback, 1 unavailable |
| Independent candidate replay | 4 passed, 2 failed, 3 `not_run` |
| Prospective applicability | 1 applicable, 8 `fresh_replay_required` |

The outside-only edit was the sole applicable case. Both observed failures, a literal mismatch and a checked runtime fault, had ready preparation and required fresh replay in the prospective report. The three reviewer-profile variants lacked a prior replay from their exact reviewer revision. Their reports retain that verification result alongside the current preparation status. A wrong candidate pin produced an unavailable preparation envelope, and an unprotected reviewer ref produced no artifact.

Across the nine cases, the median GitHub Actions provisioning step was 19 seconds in each mode. These timings cover the protected checks, Git capture, provisioning, preparation or admitted replay, and local publication. Full replay, ordinary CI, and release verification remain required.

The restored standard profile produced a separate positive pair. To repeat the read-only comparison, use the manifest's `positiveReproduction.policy` as the policy file and its `pins.prior` and `pins.currentPreparation` with the `--current-preparation` command above. Use `pins.currentShadow` to check the separate passing replay with the default assessor. The original fixture tips and retained GitHub artifacts are required for these exact pins. [Restored current preparation](https://github.com/gosplash/splash-cv005-preparation-fixture/actions/runs/46399706481) · [Independent current replay](https://github.com/gosplash/splash-cv005-preparation-fixture/actions/runs/46399801619)
