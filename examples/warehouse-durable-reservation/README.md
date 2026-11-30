# Durable Warehouse reservation reference

The trusted adapter uses Python 3.9+ and standard-library SQLite. A supervisor owns the database path, stock, issuing namespaces, exact promoted artifact identity, and clock. The adapter accepts the versioned `inventory.reserve_batch` operation for the Warehouse `commit` role. Provision stock and authority independently of the dispatched request.

Run the transaction conformance suite from the checkout root. It creates temporary databases and starts separate Python processes using the current interpreter's absolute path and an empty `PATH`.

```sh
python3 -B -m unittest discover -s examples/warehouse-durable-reservation -p test_reservation_store.py
```

Run the same suite with the promoted VM worker tests from the checkout root.

```sh
go test ./examples/warehouse-governed/testdata/durable-worker
python3 -B -m unittest discover -s examples/warehouse-durable-reservation -v
```

The worker tests collect one signed synthetic promotion through the existing protected collector and replay the unchanged Warehouse oracle. They launch separately started Go workers with the exact admitted envelope, receipt pin, trusted configuration, and an empty working directory and `PATH`. The workers verify one receipt across competing processes and restart. A separate database process verifies rollback before commit and reconciliation when the committed reply is lost.

The typed worker tests collect a profile-3 promotion through the typed collector and invoke the example's Go `WarehouseCommitter` using the same SQLite adapter. The supervisor provisions the exact issued target and lines independently of the input order and authenticated grant. Two worker processes compete for the first issuance and a restarted worker is denied. A second order commits and a quoted-valid live stock rejection consumes its issuance without changing stock. The typed path also exercises rollback before commit and reconciliation after a lost reply. Its protected promotion records and GitHub metadata come from the local fixture.

## Stage and run a hosted typed promotion

Follow the [protected build and promotion setup](../authority-review/README.md#run-governed-integration-on-github) through a successful first-attempt profile-3 promotion. The supervisor owns a concrete admission policy for the approved deployment. Include these fields.

- `schemaVersion` set to `2`
- `candidateRepository`, `candidateRepositoryId`, `candidateRef` and `candidateCommit`
- `promotionRepository`, `promotionRepositoryId`, `promotionBranch` and `promotionRevision`
- `roles.commit` with `reviewRepository`, `reviewRepositoryId`, `reviewBranch`, `reviewRevision` and `workflowId`

Use an exact `https://github.com/owner/name` candidate URL and `owner/name` for reviewer and promotion repositories. Use numeric IDs, a full `refs/heads/...` candidate ref, short reviewer and promotion branch names, and full commit SHAs. The workflow's promotion template contains grader configuration and uses a different schema.

Stage the result from the checkout root. Use a supervisor-controlled parent directory and a GitHub CLI credential that can read the required repositories, runs and artifacts. The supervisor supplies the approved policy and numeric promotion workflow ID independently of the selected run and artifact.

```sh
python3 -B examples/authority-review/protected_warehouse_admission_input.py \
  --policy "$supervisor_policy" --workflow-id "$approved_workflow_id" \
  --run-id "$promotion_run_id" --artifact-id "$promotion_artifact_id" \
  --output "$admission"
```

On success, the command publishes a new private directory after authenticating the promotion against the approved policy. `envelope.json` contains the exact captured input for the Go committer. `target.json` carries the separate raw hosted receipt and artifact SHA-256 pins and the `commit` role. Use a filesystem that supports atomic exclusive directory publication. Failed admission leaves the destination absent, and an existing destination is preserved.

The supervisor and issuer now provision stock, the authenticated grant, and the stored issuance for the exact target and ordered request. Use `target.json` as the issuance target. Construct worker configuration with the `issuer`, `issuanceId`, `target`, and `authorization` fields of the stored issuance, the submitted `order` array, and a separately authenticated `grant` containing `role`, `principal`, `invocation`, and `scope`. Add the absolute `python`, `adapter`, and `database` paths controlled by the supervisor. Provisioning the grant and issuance remains a separate authorized step.

Build the reference worker from a trusted checkout on the supervisor's platform. Invoke it with absolute paths from an empty runtime directory.

```sh
(
  set -e
  go build -trimpath -o "$worker" ./examples/warehouse-governed/testdata/durable-worker
  pin=$(jq -er '.receiptSha256' "$admission/target.json")
  cd "$empty_runtime_directory"
  env -i PATH= "$worker" --typed-order --envelope "$admission/envelope.json" \
    --receipt-sha256 "$pin" --config "$trusted_worker_config"
)
```

Keep the staged files, worker configuration and adapter under supervisor control through invocation. Apply the reconciliation contract below if the worker reply is lost. The local typed suite runs this handoff with simulated GitHub metadata. A hosted acceptance run requires the actual promotion evidence and separately administered candidate, reviewer and promotion inputs.

## Supervisor interface

Import `reservation_store` in the trusted supervisor. Call `create(database, stock)` with an integer SKU-to-balance mapping for a fresh database, then `register_issuer(database, issuer)` and `issue(database, request)`. Each issuer has its own unique issuance IDs. Both provisioning calls insert once and reject a duplicate. The stored issuance contains the full binary binding, including authorized request and scope, authenticated identities, expiry, and exact target.

The supervisor can run the following adapter commands with absolute paths. `reserve` takes one JSON object on stdin with the shape shown below. The database path and the process clock come from the host. The Python API also accepts a trusted `clock_ns` callable returning Unix nanoseconds.

```sh
"$python" -B "$adapter" reserve "$database" < "$issued_request"
"$python" -B "$adapter" reconcile "$database" "$issuer" "$issuance_id"
```

```json
{
  "issuer": "warehouse-issuer",
  "issuanceId": "fixture-001",
  "target": {
    "receiptSha256": "<64 lowercase hex characters for the raw hosted receipt>",
    "role": "commit",
    "artifactSha256": "<64 lowercase hex characters for the exact commit bytecode>"
  },
  "authorization": {
    "operation": {"name": "inventory.reserve_batch", "version": 1},
    "lines": [{"sku": 2307, "quantity": 3}, {"sku": 1412, "quantity": 4}],
    "scope": [1412, 2307],
    "principal": "warehouse-approver",
    "invocation": "order-invocation-1",
    "expiresUnixSeconds": 2000000000,
    "expiresNanoseconds": 0
  }
}
```

The adapter preserves line order and repetitions. Scope is a sorted set of positive SKUs covering every request line. The two target digests encode 32 raw bytes each. `binding_digest(request)` returns the lowercase SHA-256 hex digest of the exact V1 binary binding used by the VM.

## Dispatch and reconciliation

`reserve` returns one JSON object with `requestDigest`, `state`, `consumption`, and `result`. A well-formed request with a mismatched binding, unknown issuance, expired approval, or replay returns `no_dispatch`, `unconsumed`, and `null` to describe this attempt. A terminal decision returns `consumed` with `committed` or `rejected` and a result containing `outcome` and `receipt`. The commit receipt includes a positive `id` and the exact ordered `lines`. `insufficient_stock`, `quantity_overflow`, and `receipt_exhausted` have a null receipt and leave stock unchanged.

`reconcile` opens the existing database read-only and takes the exact issuer and issuance ID through trusted arguments. It returns JSON `null` for an unknown issuance, the stored digest and `no_dispatch` for a known issuance with no decision at the time of the read, or the original terminal reply. The lookup spends no approval and performs no reservation. Treat a missing reply or command error as an unknown outcome and reconcile through the trusted store before deciding further action. A pending snapshot alone never authorizes retrying a dispatch that may be in flight.

The adapter uses a SQLite immediate write transaction and `synchronous=FULL`. The authorization check, stock change, and consumption record with its exact receipt or known rejection share one commit. The conformance suite matches the Go digest vector, checks the database independently, and exercises a two-process race, replay, expiry, mismatched bindings, shortage, restart after process termination before commit, and a lost reply after commit. Termination hooks live in the test worker. The reference evidence covers one local SQLite database and process restart. Protected hosted deployment and cross-host durability require separate evidence. The independent [Warehouse Governed grader](../warehouse-governed) continues to use its original synthetic in-memory stock and transcript.
