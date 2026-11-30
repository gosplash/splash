# Concurrent integration study

This follow-up to TTCS Pilot 004 asks whether compiler-derived evidence helps an engineer integrate two concurrent changes. The study measures the whole path from a released pair of tickets to a verified deployment in a disposable environment. Each assigned execution of a ticket pair is one trial. The authors' individual completion times are recorded as intermediate outcomes. [Pilot 004](https://gosplash.dev/research/#ttcs-pilot-004) · [TTCS protocol](time-to-correct-software.md)

## Comparison

Both arms use the same language, model snapshot, independent author workspaces, integration tools, references, budgets, and protected grading pipeline. The two authors start together from one pinned base. Each gets one ticket and can submit only to its own candidate ref. Their sessions stay separate until handoff. Record each immutable submission when it arrives. Once the coordinator validates both component acceptance receipts, it hands the accepted proposals to the integration agent. A missing or rejected component leaves the pair incomplete.

| Arm | Evidence delivered at integration |
| --- | --- |
| Conventional | The two source diffs, public acceptance commands, source verification verdicts, and a conventional summary of the integration checks. |
| Compiler-derived | The same materials plus checked impact, changed authority, coverage gaps, and provenance for the exact integration revision. |

The common packet arrives at handoff. Deliver the assigned evidence for each combined revision after the coordinator validates the corresponding verifier receipts. Both arms can derive facts with the same allowed tools. Log independently retrieved equivalent evidence as a crossover and analyze by assigned arm. Keep the verification rules and exposed functional results identical. Revise the starter packet only between cohorts.

Use four fresh ticket pairs for the feasibility cohort, with two independent trials per arm per pair. Block by pair and model execution window, rotate author assignment, and randomize arm order within the block. Pin both author and integration budgets, the common deployment deadline, timeouts, caches, and service versions before releasing the tickets. Use the feasibility cohort to estimate variability and detect harness problems before setting confirmatory targets.

## Workloads and protected checks

Each author ticket must admit a separate correct patch. Seal an independently verified combined solution and exercise the controls below before admitting the workload. Include a clean composition, a functional interaction, and a policy interaction of the kind shown by the historical example. Vary which ticket introduces the dependency. Retain task and grader digests privately so the same pair can be run in both arms.

| Control | Required observation |
| --- | --- |
| Separate correct proposals | Both component candidates pass their own acceptance requirements. |
| Correct composition | A fresh combined candidate passes the joint behavioral and authority requirements. |
| Functional interaction | Both components can pass individually. The joint functional oracle rejects their composed behavior. |
| Policy interaction | The protected verifier detects the changed authority on the combined revision. |
| Stale evidence | An earlier decision cannot satisfy the later candidate's gate, including a distinct commit with identical source. |
| Artifact handoff | The deployer retrieves the promoted artifact by digest and records the exact bytes observed at startup. A mismatched artifact leaves the deployment incomplete. |

A study coordinator owns immutable source capture and timestamps. Separate protected runners own the baseline, preservation contract, functional oracle, toolchain and artifact verification. Pin each ticket's scoped preservation criteria before launch. The joint gate checks both scopes on the combined revision. A review-required verdict ends that candidate attempt. The integration agent can repair a rejected candidate and submit again within the original deadline and budget. Only public tests and the arm's approved evidence reach the agent. The deployment target is a disposable environment with fixture state, bounded runtime and no egress.

For each candidate attempt, the protected coordinator records a manifest with the shared base, both accepted component commits, the combined commit and the attempt ID. Verify the manifest against the component acceptance receipts and check the exact combined commit and source analysis throughout the review, build, promotion and deployment receipt chain. The protected publisher verifies the current policy, receipt chain, artifact identity and functional result before handing off the executable. The deployer verifies that identity at launch and records an independent smoke result. Each change to the combined revision starts a fresh verification attempt. [Protected native pipeline](../../examples/authority-review/README.md#independently-verify-and-stage-a-native-release)

## Endpoints and reporting

Read elapsed times from one coordinator's monotonic clock. Record arrival and completed validation of each bound receipt separately. Acceptance and deployment endpoints use completed coordinator validation. Record coordinator wait separately from remote job durations, leaving missing durations explicit.

| Event | Evidence |
| --- | --- |
| Intent release | Release of both frozen tickets against the same base. This begins the trial. |
| Component handoff | Both exact component acceptance receipts have validated. Record submission and acceptance times for each author. |
| First accepted integration | First combined commit with independently passing joint behavior and authority evidence and an authenticated matching artifact. |
| Promotion | Verified publisher receipt for the accepted candidate and artifact. This timestamp can coincide with integration acceptance. |
| Deployment | Validated deployer receipt for the same candidate and artifact digest, with a passing smoke check. |

The primary sandbox TTProd endpoint is elapsed time from intent release to the verified deployment receipt. Report time to accepted integration separately, along with both component times. Report each author's elapsed time, integration and reviewer effort, queue time, repair rounds, rechecks after integration changes, and cost. Report overlapping activity as separate cumulative intervals. Include unsuccessful attempts, authority-review outcomes, and stale-evidence rejections. The deployment experiment measures workflow behavior inside the stated environment.

Retain all assigned trials. Report deployment completion and deadline-capped elapsed time together. Charge the deadline to trials without a verified deployment. Permit one fresh trial attempt in the assigned arm for an independently logged infrastructure failure before a valid outcome. Reset the clock at the repeated intent release. Use the retry outcome for the same assigned trial in the primary denominator, preserving both attempts and their costs. In sensitivity reporting, count the initial infrastructure failure as incomplete and charge its deadline. Rejected candidates can be repaired within the original trial. Final candidate failure, ordinary timeouts, and exhausted budgets are ineligible for an infrastructure retry. Summarize paired differences by workload block, with variation and completion denominators. Publish aggregate traces and pin compiler, model, task manifest, policy, oracle and environment identities. Keep task variants and hidden expected outputs sealed through trial completion.

## Preflight evidence

The historical Warehouse composition control found that two separately preserving changes required review when combined. The functional checks passed. The hosted release controls bind review, build, grading and staging to the integration candidate. [Composition control](https://gosplash.dev/research/#warehouse-composition-control) · [Hosted release evidence](../../examples/authority-review/hosted-release-evidence.json)

The rehearsal at `9d55e73` passed five integration tests in a network-disabled Linux amd64 container on macOS arm64 and 21 promotion tests on macOS arm64, including the real offline Linux oracle. They check composed-candidate review, rejection of stale evidence, fresh protected decisions, the exact staged bytes and functional grading. The test provider metadata is synthetic. The fixture's local publication event is staging, and the future study's deployer must supply the separate deployment receipt. These controls establish the feasibility of the acceptance gates. Recorded authoring and deployment times require the instrumented trial runner.

Use the protected review setup and pinned Linux amd64 Go archive and oracle image from CI to repeat the rehearsal. Run the integration tests on Linux amd64 with `SPLASH_TEST_GO_ARCHIVE` pointing to the pinned archive. Set `SPLASH_TEST_ORACLE_IMAGE` to the pinned locally available image for the promotion suite. [CI setup](../../.github/workflows/ci.yml)

```sh
python3 -B -m unittest discover -s examples/authority-review -p test_protected_integration.py -v
python3 -B -m unittest discover -s examples/authority-review -p test_protected_promotion.py -v
```

Before releasing study tickets, replay the complete coordinator timeline in all arms and check immutable event bindings, artifact receipt validation, clock resolution, deadlines, isolation and hidden result handling.
