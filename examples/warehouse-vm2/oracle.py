"""Grade the public Warehouse VM 2.0 fixture against literal outcomes."""

import argparse
import json
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parent
HEADER = "warehouse-vm2-v1"
LINE_STATES = {"filled", "partial", "backordered"}
ERROR_KINDS = {"unknown_sku", "invalid_sku", "invalid_quantity", "invalid_unit_cents"}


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
            if actual["inventory"] != previous:
                raise ValueError(f"order {order_id} changed inventory despite rejection")
            continue

        balances = {sku: [west, east] for sku, west, east in previous}
        if len(source["lines"]) != len(actual["lines"]):
            raise ValueError(f"order {order_id} line count differs from the request")
        subtotal = 0
        for position, (request, fulfilled) in enumerate(zip(source["lines"], actual["lines"]), 1):
            ordinal, sku, quantity, price, west, east, backordered, _ = fulfilled
            if ordinal != position or [sku, quantity, price] != request:
                raise ValueError(f"order {order_id} line {position} differs from the request")
            if min(west, east, backordered) < 0 or west + east + backordered != quantity:
                raise ValueError(f"order {order_id} line {position} does not conserve quantity")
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


def grade(compiler):
    fixture = json.loads((ROOT / "fixture.json").read_text(encoding="utf-8"))
    expected = json.loads((ROOT / "expected.json").read_text(encoding="utf-8"))
    entry = ROOT / "main.splash"
    first = run_vm(compiler, entry)
    if first.returncode or first.stderr:
        raise ValueError(f"VM exit {first.returncode}: {first.stderr.decode(errors='replace').strip()}")
    report = decode_report(first.stdout)
    check_conservation(fixture, report)
    if report != expected:
        raise ValueError("report differs from literal expectations:\n" + json.dumps(report, indent=2))
    repeat = run_vm(compiler, entry)
    if (repeat.returncode, repeat.stdout, repeat.stderr) != (0, first.stdout, b""):
        raise ValueError("repeated execution produced a different report")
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
    print(f"Accepted {count} orders, stock conservation, and deterministic output with Go absent from PATH.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
