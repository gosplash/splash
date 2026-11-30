# Warehouse VM 2.0

This standalone example processes eleven synthetic orders for three SKUs across west and east warehouses. It runs through the Splash VM using a prebuilt compiler with checked `try` propagation. Build from [`298a782`](https://github.com/gosplash/splash/commit/298a7820754cfbd112fd3674d78090e6b4658270) or a compatible newer revision. The source contains the starting stock, ordered requests, and pricing rules.

```sh
splash check examples/warehouse-vm2/main.splash
splash run examples/warehouse-vm2/main.splash --backend vm
python3 -B examples/warehouse-vm2/oracle.py /absolute/path/to/splash
```

The Python 3.9+ oracle runs the compiler with an empty `PATH`. It compares the decoded report with hand-entered expected outcomes, checks quantity and inventory conservation, and repeats the run to check byte-for-byte determinism. [Fixture inputs](fixture.json) · [Expected outcomes](expected.json)

## Go embedding conformance

```sh
go build -o /tmp/splash ./cmd/splash
python3 -B examples/warehouse-vm2/embedding_oracle.py /tmp/splash
```

The conformance command uses the local Go toolchain to build a consumer in a temporary module that imports `gosplash.dev/splash/vm`. Build dependencies come from the checkout. The harness grades the embedded, portable CLI, and source CLI results against the existing Warehouse and public invoice oracles. Execution uses an empty `PATH`, and artifact runs also use an empty working directory. The harness checks exact limits, partial output, cancellation, and rejection of a governed artifact. The public invoice rounding control fails independent grading in all three execution paths.

## Allocation and pricing

The planner uses an immutable stock ledger. The newest row for a SKU supplies its current balance, and each allocation appends a row only when stock changes. It fills west stock before east stock. Lines and orders follow their linked source records in order.

The planner handles each order against a tentative snapshot. It advances sequential inventory after a successful order. A missing SKU, nonpositive SKU, quantity outside 1–1,000, or price outside 1–100,000 cents rejects the entire order. A typed rejection retains the inventory from earlier accepted orders and discards the rejected order’s tentative changes. Rejections identify the first invalid line and its SKU. An empty order succeeds with zero totals. The order’s partial-shipment setting applies to each line. With `allow_partial: false`, a short line is fully backordered while other lines can still ship. Each line is reported as `filled`, `partial`, or `backordered`.

Pricing applies to the whole order and uses integer cents. The shipped subtotal sums each line's shipped quantity times its unit price. Orders shipping at least ten units receive a 10% bulk discount, rounded half up. Freight is 600 cents per warehouse that shipped stock and is waived at 10,000 discounted goods cents. A fictional 7.25% tax applies to the discounted goods and is rounded half up.

## Output

The format uses one ASCII field per line. The header is `warehouse-vm2-v1`. An opening inventory section comes first, then an order section and its resulting inventory section for each request. The final field is `end`.

- An inventory section starts with `inventory`. Each `stock` row contains SKU, west remaining, and east remaining.
- Each `order` section begins with the order ID and `accepted` or `rejected`. An accepted section lists subtotal, discount, freight, tax, and total cents. Each following `line` row lists the one-based position, SKU, requested quantity, unit cents, west shipped, east shipped, backordered quantity, and line state.
- A rejected section lists a reason, the one-based line position, and SKU. Its inventory repeats the balances from before the order.

The source fixture uses distinct positive order IDs and SKU IDs. Its linked records carry their own order, so the application needs no input counts or list-length operation. VM instruction, frame, and aggregate-slot budgets apply to execution. The oracle caps the report it decodes at 131,072 bytes.

## Exact fixture budgets

The provided report succeeds with 813 aggregate slots and 25,961 dispatched instructions on compiler revision `298a7820754cfbd112fd3674d78090e6b4658270`. A budget of 812 slots stops before the final `end` field. A budget of 25,960 instructions emits all report bytes and stops during termination. The oracle checks both exit status and diagnostic, so a completed-looking report alone cannot pass. It also verifies that malformed source fails before producing output.

## Source-to-result measurement

On an Apple M5, the macOS arm64 CI compiler built with Go 1.26.2 ran the fixture in 4.116 ms median and 4.760 ms p95 over 24 fresh processes. Each run used an empty `PATH` and checked all 1,396 output bytes. Timing includes process startup, analysis, lowering, execution, and output. The measurement used a priming run and inherited OS caches. [Raw samples and artifact hashes](benchmark.json)

Run the oracle first, then use its VM runner to repeat the fresh-process timing. Use the same compiler and machine when comparing with the recorded run.

```sh
cd examples/warehouse-vm2
python3 -B - /absolute/path/to/splash <<'PYCODE'
import json
import math
from pathlib import Path
import statistics
import sys
import time

from oracle import ROOT, grade, run_vm

compiler = Path(sys.argv[1]).resolve()
entry = ROOT / "main.splash"
grade(compiler)
expected = run_vm(compiler, entry).stdout
samples = []
for _ in range(24):
    start = time.perf_counter_ns()
    result = run_vm(compiler, entry)
    samples.append(time.perf_counter_ns() - start)
    assert (result.returncode, result.stdout, result.stderr) == (0, expected, b"")
print(json.dumps({
    "samples_ns": samples,
    "median_ns": statistics.median(samples),
    "p95_ns": sorted(samples)[math.ceil(0.95 * len(samples)) - 1],
}))
PYCODE
```
