"""Trusted single-machine SQLite adapter for the promoted Warehouse commit role."""

import argparse
from contextlib import closing, contextmanager
from dataclasses import dataclass
import hashlib
import json
from pathlib import Path
import sqlite3
from struct import pack
import sys
import time


_MAX_I64 = (1 << 63) - 1
_NS = 10**9
_OPERATION = ("inventory.reserve_batch", 1)
_SCHEMA = (
    "CREATE TABLE stock (sku INTEGER PRIMARY KEY CHECK (sku > 0), quantity INTEGER NOT NULL CHECK (quantity >= 0))",
    "CREATE TABLE issuers (issuer TEXT NOT NULL PRIMARY KEY)",
    """CREATE TABLE issuances (
           issuer TEXT NOT NULL REFERENCES issuers,
           issuance_id TEXT NOT NULL,
           binding BLOB NOT NULL,
           PRIMARY KEY (issuer, issuance_id)
       )""",
    """CREATE TABLE decisions (
           issuer TEXT NOT NULL,
           issuance_id TEXT NOT NULL,
           outcome TEXT NOT NULL,
           receipt_id INTEGER UNIQUE CHECK (receipt_id > 0),
           receipt_lines TEXT,
           PRIMARY KEY (issuer, issuance_id),
           FOREIGN KEY (issuer, issuance_id) REFERENCES issuances,
           CHECK ((outcome = 'committed' AND receipt_id IS NOT NULL AND receipt_lines IS NOT NULL)
                  OR (outcome IN ('insufficient_stock', 'quantity_overflow', 'receipt_exhausted')
                      AND receipt_id IS NULL AND receipt_lines IS NULL))
       )""",
)


@dataclass(frozen=True)
class _Binding:
    issuer: str
    issuance_id: str
    role: str
    operation: tuple
    lines: tuple
    expires_ns: int
    data: bytes

    @property
    def key(self):
        return self.issuer, self.issuance_id


def _fields(value, *names):
    if not isinstance(value, dict) or value.keys() != set(names):
        raise ValueError("expected exact fields: " + ", ".join(names))
    return (value[name] for name in names)


def _text(value):
    if not isinstance(value, str) or not value:
        raise ValueError("expected a nonempty UTF-8 string")
    return value.encode("utf-8")


def _integer(value, minimum, maximum):
    if type(value) is not int or not minimum <= value <= maximum:
        raise ValueError(f"expected an integer from {minimum} to {maximum}")
    return value


def _raw_digest(value):
    if not isinstance(value, str) or len(value) != 64:
        raise ValueError("expected a lowercase SHA-256 digest")
    digest = bytes.fromhex(value)
    if digest.hex() != value:
        raise ValueError("expected a lowercase SHA-256 digest")
    return digest


def _binding(request):
    issuer, issuance_id, target, authorization = _fields(request, "issuer", "issuanceId", "target", "authorization")
    receipt, role, artifact = _fields(target, "receiptSha256", "role", "artifactSha256")
    operation, lines, scope, principal, invocation, seconds, nanos = _fields(
        authorization, "operation", "lines", "scope", "principal", "invocation", "expiresUnixSeconds", "expiresNanoseconds",
    )
    name, version = _fields(operation, "name", "version")
    version = _integer(version, 0, (1 << 32) - 1)
    seconds = _integer(seconds, -1 << 63, _MAX_I64)
    nanos = _integer(nanos, 0, _NS - 1)
    if not isinstance(lines, list) or not 1 <= len(lines) <= 32:
        raise ValueError("reservation batch requires 1 to 32 lines")
    lines = tuple(tuple(_integer(item, 1, _MAX_I64) for item in _fields(line, "sku", "quantity")) for line in lines)
    if not isinstance(scope, list) or not scope:
        raise ValueError("expected a nonempty canonical scope")
    scope = [_integer(sku, 1, _MAX_I64) for sku in scope]
    skus = set(scope)
    if scope != sorted(skus) or any(sku not in skus for sku, _ in lines):
        raise ValueError("expected a canonical scope covering each line")

    def text(value):
        encoded = _text(value)
        return pack(">Q", len(encoded)) + encoded

    # This encoding is shared with DurableReservationBatchRequest.BindingDigest.
    data = b"".join((
        b"splash-durable-reservation-batch-v1\x00",
        text(issuer), text(issuance_id), _raw_digest(receipt), text(role), _raw_digest(artifact),
        text(name), pack(">QQ", version, len(lines)),
        b"".join(pack(">QQ", sku, quantity) for sku, quantity in lines),
        pack(">Q", len(scope)), b"".join(pack(">Q", sku) for sku in scope),
        text(principal), text(invocation), pack(">qQ", seconds, nanos),
    ))
    return _Binding(issuer, issuance_id, role, (name, version), lines, seconds * _NS + nanos, data)


def binding_digest(request):
    return hashlib.sha256(_binding(request).data).hexdigest()


def _connect(path, mode):
    uri = Path(path).resolve().as_uri() + "?mode=" + mode
    return sqlite3.connect(uri, uri=True, isolation_level=None)


@contextmanager
def _write(path, mode="rw"):
    with closing(_connect(path, mode)) as conn:
        conn.execute("PRAGMA foreign_keys = ON")
        conn.execute("PRAGMA synchronous = FULL")
        # Serialize authorization and stock checks with every competing writer.
        conn.execute("BEGIN IMMEDIATE")
        yield conn
        conn.commit()


def create(path, stock):
    """Initialize an empty test or reference store with supervisor-owned stock."""
    rows = [(_integer(sku, 1, _MAX_I64), _integer(quantity, 0, _MAX_I64)) for sku, quantity in stock.items()]
    with _write(path, "rwc") as conn:
        for statement in _SCHEMA:
            conn.execute(statement)
        conn.executemany("INSERT INTO stock (sku, quantity) VALUES (?, ?)", rows)


def register_issuer(path, issuer):
    """Register a trusted namespace. Duplicate registration fails."""
    _text(issuer)
    with _write(path) as conn:
        conn.execute("INSERT INTO issuers (issuer) VALUES (?)", (issuer,))


def issue(path, request):
    """Record an immutable issuance through the trusted provisioning path."""
    bound = _binding(request)
    if bound.role != "commit" or bound.operation != _OPERATION or bound.expires_ns == -62135596800 * _NS:
        raise ValueError("issuance requires the Warehouse commit operation and an expiry")
    with _write(path) as conn:
        conn.execute("INSERT INTO issuances (issuer, issuance_id, binding) VALUES (?, ?, ?)", (*bound.key, bound.data))


def _decision(conn, lines):
    totals = {}
    for sku, quantity in lines:
        totals[sku] = totals.get(sku, 0) + quantity
        if totals[sku] > _MAX_I64:
            return "quantity_overflow", None, None
    for sku, quantity in totals.items():
        row = conn.execute("SELECT quantity FROM stock WHERE sku = ?", (sku,)).fetchone()
        if row is None or row[0] < quantity:
            return "insufficient_stock", None, None
    last_id, = conn.execute("SELECT COALESCE(MAX(receipt_id), 0) FROM decisions").fetchone()
    if last_id == _MAX_I64:
        return "receipt_exhausted", None, None
    conn.executemany("UPDATE stock SET quantity = quantity - ? WHERE sku = ?", ((quantity, sku) for sku, quantity in totals.items()))
    return "committed", last_id + 1, json.dumps([{"sku": sku, "quantity": quantity} for sku, quantity in lines])


def _reply(binding, outcome=None, receipt_id=None, lines=None):
    if outcome is None:
        state, consumption, result = "no_dispatch", "unconsumed", None
    else:
        state, consumption = ("committed" if outcome == "committed" else "rejected"), "consumed"
        receipt = None if receipt_id is None else {"id": receipt_id, "lines": json.loads(lines)}
        result = {"outcome": outcome, "receipt": receipt}
    return {"requestDigest": hashlib.sha256(binding).hexdigest(), "state": state, "consumption": consumption, "result": result}


def reserve(path, request, clock_ns=time.time_ns):
    """Check one issued binding and return facts after the transaction commits."""
    bound = _binding(request)
    with _write(path) as conn:
        row = conn.execute(
            """SELECT i.binding, d.outcome FROM issuances i LEFT JOIN decisions d USING (issuer, issuance_id)
               WHERE i.issuer = ? AND i.issuance_id = ?""", bound.key,
        ).fetchone()
        if row is None or row[0] != bound.data or row[1] is not None or clock_ns() >= bound.expires_ns:
            return _reply(bound.data)
        decision = _decision(conn, bound.lines)
        conn.execute(
            "INSERT INTO decisions (issuer, issuance_id, outcome, receipt_id, receipt_lines) VALUES (?, ?, ?, ?, ?)",
            (*bound.key, *decision),
        )
    return _reply(bound.data, *decision)


def reconcile(path, issuer, issuance_id):
    """Read one trusted issuance snapshot. An unknown identity returns None."""
    _text(issuer)
    _text(issuance_id)
    with closing(_connect(path, "ro")) as conn:
        row = conn.execute(
            """SELECT i.binding, d.outcome, d.receipt_id, d.receipt_lines
               FROM issuances i LEFT JOIN decisions d USING (issuer, issuance_id)
               WHERE i.issuer = ? AND i.issuance_id = ?""", (issuer, issuance_id),
        ).fetchone()
    return None if row is None else _reply(*row)


def _object(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("duplicate JSON member")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("reserve").add_argument("database")
    lookup = commands.add_parser("reconcile")
    lookup.add_argument("database")
    lookup.add_argument("issuer")
    lookup.add_argument("issuance_id")
    args = parser.parse_args()
    try:
        if args.command == "reserve":
            reply = reserve(args.database, json.load(sys.stdin, object_pairs_hook=_object))
        else:
            reply = reconcile(args.database, args.issuer, args.issuance_id)
    except (ValueError, sqlite3.Error) as err:
        parser.exit(1, f"reservation store: {err}\n")
    print(json.dumps(reply))


if __name__ == "__main__":
    main()
