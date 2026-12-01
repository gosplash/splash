"""Grade the public Warehouse VM 2.0 fixture against literal outcomes."""

import argparse
import json
from pathlib import Path
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parent
HEADER = "warehouse-vm2-v1"
LINE_STATES = {"filled", "partial", "backordered"}
ERROR_KINDS = {"unknown_sku", "invalid_sku", "invalid_quantity", "invalid_unit_cents"}
AGGREGATE_SLOTS = 813
INSTRUCTIONS = 25_961


class ReportReader:
    def __init__(self, data):
        if len(data) > 131_072 or not data.endswith(b"\n"):
            raise ValueError("report exceeds the fixture size limit or is missing its final newline")
        self.lines = iter(data.decode("ascii").split("\n")[:-1])
        self.current = next(self.lines, None)

    def take(self, allowed=None):
        value = self.current
        if value is None or (allowed is not None and value not in allowed):
            raise ValueError(f"expected {sorted(allowed) if allowed else 'a field'}, got {value!r}")
        self.current = next(self.lines, None)
        return value

    def integers(self, count):
        values = []
        for _ in range(count):
            raw = self.take()
            if len(raw) > 20:
                raise ValueError(f"integer outside signed 64-bit range: {raw!r}")
            number = int(raw)
            if str(number) != raw or not -(1 << 63) <= number < 1 << 63:
                raise ValueError(f"invalid signed 64-bit integer: {raw!r}")
            values.append(number)
        return values

    def inventory(self):
        self.take({"inventory"})
        rows = []
        while self.current == "stock":
            self.take({"stock"})
            rows.append(self.integers(3))
        return rows


def decode_report(data):
    reader = ReportReader(data)
    reader.take({HEADER})
    initial = reader.inventory()
    orders = []
    while reader.current == "order":
        reader.take({"order"})
        [order_id] = reader.integers(1)
        status = reader.take({"accepted", "rejected"})
        order = {"id": order_id}
        if status == "accepted":
            order["pricing"] = reader.integers(5)
            order["lines"] = []
            while reader.current == "line":
                reader.take({"line"})
                order["lines"].append(reader.integers(7) + [reader.take(LINE_STATES)])
        else:
            order["rejection"] = [reader.take(ERROR_KINDS)] + reader.integers(2)
        order["inventory"] = reader.inventory()
        orders.append(order)
    reader.take({"end"})
    if reader.current is not None:
        raise ValueError("trailing data after the end of the report")
    return {"initial": initial, "orders": orders}


def validate_fixture(fixture):
    skus = set()
    for sku, west, east in fixture["inventory"]:
        if sku <= 0 or sku in skus or not 0 <= min(west, east) <= max(west, east) <= 1_000_000:
            raise ValueError("opening stock requires distinct positive SKUs and bounded nonnegative quantities")
        skus.add(sku)
    order_ids = [order["id"] for order in fixture["orders"]]
    if any(order_id <= 0 for order_id in order_ids) or len(set(order_ids)) != len(order_ids):
        raise ValueError("the source fixture requires distinct positive order IDs")


def check_conservation(fixture, report):
    if fixture["inventory"] != report["initial"]:
        raise ValueError("opening inventory differs from the fixture")
    if len(fixture["orders"]) != len(report["orders"]):
        raise ValueError("report order count differs from the fixture")
    previous = report["initial"]
    for source, actual in zip(fixture["orders"], report["orders"]):
        order_id = source["id"]
        if order_id != actual["id"]:
            raise ValueError(f"order {order_id} is missing or out of sequence")
        if "rejection" in actual:
            _, line, sku = actual["rejection"]
            if not 1 <= line <= len(source["lines"]) or source["lines"][line - 1][0] != sku:
                raise ValueError(f"order {order_id} rejection does not identify a requested line")
            if actual["inventory"] != previous:
                raise ValueError(f"order {order_id} changed inventory despite rejection")
            continue

        balances = {sku: [west, east] for sku, west, east in previous}
        if len(source["lines"]) != len(actual["lines"]):
            raise ValueError(f"order {order_id} line count differs from the request")
        subtotal = 0
        for position, (request, fulfilled) in enumerate(zip(source["lines"], actual["lines"]), 1):
            ordinal, sku, quantity, price, west, east, backordered, state = fulfilled
            if ordinal != position or [sku, quantity, price] != request:
                raise ValueError(f"order {order_id} line {position} differs from the request")
            if min(west, east, backordered) < 0 or west + east + backordered != quantity:
                raise ValueError(f"order {order_id} line {position} does not conserve quantity")
            if sku not in balances:
                raise ValueError(f"order {order_id} accepted unknown SKU {sku}")
            available_west, available_east = balances[sku]
            expected_west = min(quantity, available_west)
            expected_east = min(quantity - expected_west, available_east)
            if not source["allow_partial"] and expected_west + expected_east < quantity:
                expected_west = expected_east = 0
            if (west, east) != (expected_west, expected_east):
                raise ValueError(f"order {order_id} line {position} violates the allocation policy")
            expected_state = "filled"
            if west + east == 0:
                expected_state = "backordered"
            elif backordered:
                expected_state = "partial"
            if state != expected_state:
                raise ValueError(f"order {order_id} line {position} has the wrong fulfillment state")
            balances[sku][0] -= west
            balances[sku][1] -= east
            if min(balances[sku]) < 0:
                raise ValueError(f"order {order_id} line {position} overships stock")
            subtotal += (west + east) * price
        observed = [[sku, *balance] for sku, balance in balances.items()]
        if observed != actual["inventory"]:
            raise ValueError(f"order {order_id} does not conserve stock by SKU and warehouse")
        reported_subtotal, discount, freight, tax, total = actual["pricing"]
        if subtotal != reported_subtotal or subtotal - discount + freight + tax != total:
            raise ValueError(f"order {order_id} monetary components do not reconcile")
        previous = actual["inventory"]


def run_vm(compiler, entry, *flags):
    return subprocess.run(
        [str(compiler), "run", str(entry), "--backend", "vm", *flags],
        env={"PATH": ""}, capture_output=True, timeout=15, check=False,
    )


def check_limits(compiler, entry, output):
    cases = [
        ("--max-aggregate-slots", AGGREGATE_SLOTS, output.removesuffix(b"end\n"),
         b"SPLASH_VM_AGGREGATE_SLOT_LIMIT: aggregate construction needs 5 slots with 4 remaining"),
        ("--max-instructions", INSTRUCTIONS, output, b"SPLASH_VM_INSTRUCTION_LIMIT"),
    ]
    for option, bound, denied_output, diagnostic in cases:
        exact = run_vm(compiler, entry, option, str(bound))
        if (exact.returncode, exact.stdout, exact.stderr) != (0, output, b""):
            raise ValueError(f"{option} {bound} did not produce the full report")
        denied = run_vm(compiler, entry, option, str(bound - 1))
        if denied.returncode != 1 or denied.stdout != denied_output or diagnostic not in denied.stderr:
            raise ValueError(f"{option} {bound - 1} returned an unexpected limit result")


def check_malformed_source(compiler):
    with tempfile.TemporaryDirectory() as temporary:
        entry = Path(temporary) / "main.splash"
        entry.write_text('module invalid\nfn main() { println(123) let units: Int = "invalid" }\n', encoding="utf-8")
        result = run_vm(compiler, entry)
    if result.returncode != 1 or result.stdout or b"cannot assign String to Int" not in result.stderr:
        raise ValueError("malformed source did not fail type checking before output")


def check_report(output):
    fixture = json.loads((ROOT / "fixture.json").read_text(encoding="utf-8"))
    expected = json.loads((ROOT / "expected.json").read_text(encoding="utf-8"))
    validate_fixture(fixture)
    report = decode_report(output)
    check_conservation(fixture, report)
    if report != expected:
        raise ValueError("report differs from literal expectations:\n" + json.dumps(report, indent=2))
    return report


def grade(compiler):
    entry = ROOT / "main.splash"
    first = run_vm(compiler, entry)
    if first.returncode or first.stderr:
        raise ValueError(f"VM exit {first.returncode}: {first.stderr.decode(errors='replace').strip()}")
    report = check_report(first.stdout)
    repeat = run_vm(compiler, entry)
    if (repeat.returncode, repeat.stdout, repeat.stderr) != (0, first.stdout, b""):
        raise ValueError("repeated execution produced a different report")
    check_limits(compiler, entry, first.stdout)
    check_malformed_source(compiler)
    return len(report["orders"])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("compiler", type=Path, help="path to the prebuilt Splash CLI")
    args = parser.parse_args()
    try:
        count = grade(args.compiler.resolve())
    except (ValueError, KeyError, OSError, subprocess.TimeoutExpired) as err:
        print(f"Warehouse VM 2.0 oracle: {err}", file=sys.stderr)
        return 1
    print(f"Graded {count} orders, conservation, deterministic output, and exact VM limits with Go absent from PATH.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
