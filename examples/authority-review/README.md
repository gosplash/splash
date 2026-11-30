# Protected Splash authority review

This reference runs `splash authority preserve` from a separate reviewer-owned GitHub repository. Its workflow reads the public candidate repository as Git objects. The protected repository supplies the baseline, policy, workflow and executable digest. The dispatcher supplies the exact candidate commit SHA.

## Install in the review repository

Copy `protected_review.py`, `.github/workflows/authority-review.yml` and `policy.example.json` to the review repository. Save the configured policy as `policy.json` and commit it on the protected default branch. Keep candidate authors outside the write and dispatch permissions of that repository. The workflow uses manual dispatch, read-only repository permissions, and actions pinned to full commits. [GitHub workflow dispatch](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#workflow_dispatch) · [GitHub secure use reference](https://docs.github.com/en/actions/reference/security/secure-use)

Set `candidateRepository` to the public GitHub repository under review. Choose an approved baseline commit and an application directory holding the reviewable `.splash` sources. Set `entry` to its repository-relative entry file. Capture the approved baseline with the trusted compiler and store the `identity.analysisId` from `splash check ENTRY --json`. Select the required properties in `preserve` using their v2 wire names. [Preservation contract](../../docs/design/semantic-compiler-interface.md#entry-closure-preservation-contracts)

Provide an HTTPS URL for the approved Linux amd64 Splash executable and record its SHA-256 from the independently approved binary. The runner checks the downloaded bytes against this digest and invokes a private executable copy of those bytes. It fetches the two exact commits into a bare Git repository and materializes regular application source blobs. Tracked file and submodule changes outside the source allowlist fail this gate.

Dispatch **Protected Splash authority review** from the protected default branch with the full candidate SHA. The runner verifies the captured baseline identity against the policy, verifies the candidate snapshot, and generates the preservation contract in a temporary review directory. It calls the verifier again to evaluate that contract against fresh captures.

## Consume the result

Use the authenticated run in the reviewer-owned repository and its `splash-authority-review` artifact. Match the trusted workflow and policy revision, success conclusion, configured repository, and exact candidate SHA. The report binds both Git commits, the protected policy digest, the verifier digest and the nested preservation result. A passing result requires `preserved` with complete agreement for every selected property. A prerequisite failure can leave the artifact absent, so require both a successful trusted run and its matching report.

The path allowlist permits source-only changes in the configured application directory. The preservation evidence covers the configured entry and its transitive imports. Unimported files and other entry points need their own review before relying on any preservation guarantee for them. Artifact promotion and acceptance of authorized authority changes require separate workflow stages.

## Exercise the gate locally

From the Splash repository root with Go, Git, and Python 3 installed:

```sh
python3 -B -m unittest discover -s examples/authority-review -p test_protected_review.py -v
```

The fixture builds the current Splash binary, creates disposable Git repositories, and invokes the same local evaluator used by the workflow. It covers changes to candidate copies of the baseline, policy, compiler, and workflow, a reported success supplied as candidate data, a stale imported snapshot, and a preserving edit. The tests also confirm executable digest checking, rejection of a nonregular source entry, a selected change requiring review, and rejection when comparison evidence is missing or contradicts the summary.
