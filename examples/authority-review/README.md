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
