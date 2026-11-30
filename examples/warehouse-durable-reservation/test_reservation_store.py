from concurrent.futures import ThreadPoolExecutor, TimeoutError
import copy
import hashlib
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch

import reservation_store


HERE = Path(__file__).resolve().parent
NOW = 10_000_000_000
GOLD = "4b1d759ccd29b3b6be7059e9f994a2714fe4036380c7bd827e8601cc34a72a01"


def fixture():
    return {
        "issuer": "fixture-issuer",
        "issuanceId": "fixture-001",
        "target": {
            "receiptSha256": hashlib.sha256(b"fixture hosted receipt").hexdigest(),
            "role": "commit",
            "artifactSha256": hashlib.sha256(b"fixture artifact").hexdigest(),
        },
        "authorization": {
            "operation": {"name": "inventory.reserve_batch", "version": 1},
            "lines": [{"sku": 17, "quantity": 3}, {"sku": 23, "quantity": 4}],
            "scope": [17, 23],
            "principal": "warehouse-approver",
            "invocation": "order-invocation-1",
            "expiresUnixSeconds": 11,
            "expiresNanoseconds": 0,
        },
    }


class ReservationStoreTests(unittest.TestCase):
    def setUp(self):
        self.store = reservation_store
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.db = Path(scratch.name) / "stock #1.sqlite3"
        self.initial = {17: 10, 23: 9, 8080: 11}
        self.store.create(self.db, self.initial)
        self.store.register_issuer(self.db, "fixture-issuer")
        self.request = fixture()

    def reserve(self, request=None, now=NOW):
        return self.store.reserve(self.db, self.request if request is None else request, lambda: now)

    def reconcile(self, request=None):
        request = self.request if request is None else request
        return self.store.reconcile(self.db, request["issuer"], request["issuanceId"])

    def independent_state(self):
        conn = sqlite3.connect(self.db.as_uri() + "?mode=ro", uri=True)
        try:
            stock = dict(conn.execute("SELECT sku, quantity FROM stock"))
            decisions = conn.execute(
                "SELECT issuer, issuance_id, outcome, receipt_id, receipt_lines FROM decisions"
                " ORDER BY issuer, issuance_id"
            ).fetchall()
            return stock, [row[:4] + (json.loads(row[4]) if row[4] is not None else None,) for row in decisions]
        finally:
            conn.close()

    def assert_unconsumed(self, reply):
        self.assertEqual((reply["state"], reply["consumption"], reply["result"]), ("no_dispatch", "unconsumed", None))

    def assert_original_commit(self, reply):
        lines = [{"sku": 17, "quantity": 3}, {"sku": 23, "quantity": 4}]
        self.assertEqual(reply, {
            "requestDigest": GOLD,
            "state": "committed",
            "consumption": "consumed",
            "result": {"outcome": "committed", "receipt": {"id": 1, "lines": lines}},
        })
        self.assertEqual(self.independent_state(), (
            {17: 7, 23: 5, 8080: 11}, [("fixture-issuer", "fixture-001", "committed", 1, lines)],
        ))

    def test_exact_go_binding_gold(self):
        self.assertEqual(self.store.binding_digest(self.request), GOLD)

    def test_issuer_and_issuance_are_independently_provisioned_and_immutable(self):
        self.assertIsNone(self.reconcile())
        self.assert_unconsumed(self.reserve())
        with self.assertRaises(sqlite3.IntegrityError):
            self.store.register_issuer(self.db, "fixture-issuer")
        other = dict(self.request, issuer="other-issuer")
        with self.assertRaises(sqlite3.IntegrityError):
            self.store.issue(self.db, other)
        self.store.issue(self.db, self.request)
        with self.assertRaises(sqlite3.IntegrityError):
            self.store.issue(self.db, self.request)
        edited = copy.deepcopy(self.request)
        edited["authorization"]["principal"] = "another-approver"
        with self.assertRaises(sqlite3.IntegrityError):
            self.store.issue(self.db, edited)
        self.assert_unconsumed(self.reserve(edited))
        self.assert_original_commit(self.reserve())
        self.store.register_issuer(self.db, other["issuer"])
        self.store.issue(self.db, other)
        self.assertEqual(self.reserve(other)["result"]["receipt"]["id"], 2)
        self.assertEqual(self.independent_state()[0], {17: 4, 23: 1, 8080: 11})

    def test_replay_does_not_dispatch_and_reconciliation_is_read_only(self):
        self.store.issue(self.db, self.request)
        self.assert_unconsumed(self.reconcile())
        committed = self.reserve()
        self.assert_unconsumed(self.reserve())
        before = self.db.read_bytes()
        result = self.run_cli("reconcile", str(self.db), "fixture-issuer", "fixture-001")
        self.assertEqual(result, committed)
        self.assertEqual(self.db.read_bytes(), before)
        self.assert_original_commit(result)
        missing = self.db.parent / "uncreated.sqlite3"
        with self.assertRaises(sqlite3.OperationalError):
            self.store.reconcile(missing, "fixture-issuer", "fixture-001")
        self.assertFalse(missing.exists())

    def test_mismatches_and_exact_expiry_preserve_unconsumed_issuance(self):
        self.request["authorization"]["expiresNanoseconds"] = 19
        self.store.issue(self.db, self.request)
        altered = (
            ("", "issuer", "other-issuer"), ("", "issuanceId", "other-issuance"),
            ("target", "receiptSha256", "ab" * 32), ("target", "role", "shortage"),
            ("target", "artifactSha256", "cd" * 32),
            ("authorization", "operation", {"name": "inventory.reserve_batch", "version": 2}),
            ("authorization", "lines", [{"sku": 23, "quantity": 4}, {"sku": 17, "quantity": 3}]),
            ("authorization", "lines", [{"sku": 17, "quantity": 1}]),
            ("authorization", "scope", [17, 23, 8080]),
            ("authorization", "principal", "another-approver"),
            ("authorization", "invocation", "another-invocation"),
            ("authorization", "expiresUnixSeconds", 12),
            ("authorization", "expiresNanoseconds", 20),
        )
        for group, field, value in altered:
            with self.subTest(group=group, field=field, value=value):
                changed = copy.deepcopy(self.request)
                (changed[group] if group else changed)[field] = value
                self.assert_unconsumed(self.reserve(changed))
        self.assert_unconsumed(self.reserve(now=11_000_000_019))
        self.assert_unconsumed(self.reserve(now=11_000_000_020))
        self.assert_unconsumed(self.reconcile())
        self.assertEqual(self.independent_state(), (self.initial, []))
        self.assertEqual(self.reserve(now=11_000_000_018)["state"], "committed")

    def test_issue_requires_commit_operation_and_canonical_scope(self):
        for group, field, value in (
            ("target", "role", "read"),
            ("authorization", "operation", {"name": "inventory.reserve_batch", "version": 2}),
            ("authorization", "scope", [23, 17]),
            ("authorization", "scope", [17, 17, 23]),
            ("authorization", "scope", [17]),
            ("authorization", "lines", [{"sku": 17, "quantity": True}]),
        ):
            with self.subTest(group=group, field=field, value=value):
                changed = copy.deepcopy(self.request)
                changed[group][field] = value
                with self.assertRaises(ValueError):
                    self.store.issue(self.db, changed)
        self.assertEqual(self.independent_state(), (self.initial, []))
        self.assertIsNone(self.reconcile())

    def test_shortage_consumes_issuance_and_rolls_back_all_stock(self):
        self.request["authorization"]["lines"][1]["quantity"] = 10
        self.store.issue(self.db, self.request)
        reply = self.reserve()
        self.assertEqual((reply["state"], reply["consumption"], reply["result"]), (
            "rejected", "consumed", {"outcome": "insufficient_stock", "receipt": None},
        ))
        self.assertEqual(self.independent_state(), (
            self.initial, [("fixture-issuer", "fixture-001", "insufficient_stock", None, None)],
        ))
        self.assert_unconsumed(self.reserve())
        self.assertEqual(self.reconcile(), reply)
        another = dict(fixture(), issuanceId="fixture-002")
        self.store.issue(self.db, another)
        self.assertEqual(self.reserve(another)["result"]["receipt"]["id"], 1)

    def test_repeated_sku_is_aggregated_but_receipt_keeps_lines(self):
        lines = [{"sku": 17, "quantity": 3}, {"sku": 23, "quantity": 4}, {"sku": 17, "quantity": 2}]
        self.request["authorization"]["lines"] = lines
        self.store.issue(self.db, self.request)
        reply = self.reserve()
        self.assertEqual(reply["result"], {"outcome": "committed", "receipt": {"id": 1, "lines": lines}})
        self.assertEqual(self.independent_state(), (
            {17: 5, 23: 5, 8080: 11}, [("fixture-issuer", "fixture-001", "committed", 1, lines)],
        ))

    def test_quantity_overflow_consumes_without_stock_update(self):
        self.request["authorization"]["lines"] = [{"sku": 17, "quantity": 2**63 - 1}, {"sku": 17, "quantity": 1}]
        self.store.issue(self.db, self.request)
        reply = self.reserve()
        self.assertEqual((reply["state"], reply["consumption"], reply["result"]), (
            "rejected", "consumed", {"outcome": "quantity_overflow", "receipt": None},
        ))
        self.assertEqual(self.independent_state(), (
            self.initial, [("fixture-issuer", "fixture-001", "quantity_overflow", None, None)],
        ))

    def run_cli(self, *args, request=None):
        completed = subprocess.run(
            [sys.executable, "-B", str(HERE / "reservation_store.py"), *args],
            input=None if request is None else json.dumps(request),
            text=True, capture_output=True, timeout=10, cwd=self.db.parent, env={"PATH": ""}, check=True,
        )
        self.assertEqual(completed.stderr, "")
        return json.loads(completed.stdout)

    def test_trusted_cli_roundtrip_uses_system_clock(self):
        self.request["authorization"]["expiresUnixSeconds"] = time.time_ns() // 10**9 + 60
        self.store.issue(self.db, self.request)
        reply = self.run_cli("reserve", str(self.db), request=self.request)
        self.assertEqual((reply["state"], reply["consumption"], reply["result"]["receipt"]["id"]), (
            "committed", "consumed", 1,
        ))
        self.assertEqual(self.run_cli("reconcile", str(self.db), "fixture-issuer", "fixture-001"), reply)

    def worker(self, mode):
        child = subprocess.Popen(
            [sys.executable, "-B", str(Path(__file__).resolve()), "worker", str(self.db), mode],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            cwd=self.db.parent, env={"PATH": ""},
        )
        self.addCleanup(self.stop_worker, child)
        return child

    def stop_worker(self, child):
        if child.poll() is None:
            child.kill()
        child.communicate(timeout=10)

    def expect_signal(self, child, expected):
        with ThreadPoolExecutor(max_workers=1) as readers:
            line = readers.submit(child.stdout.readline)
            try:
                self.assertEqual(line.result(timeout=10), expected + "\n")
            except TimeoutError:
                child.kill()
                self.fail(f"worker did not signal {expected}")

    def test_independently_started_processes_race_on_one_issuance(self):
        self.store.issue(self.db, self.request)
        first = self.worker("hold_commit")
        self.expect_signal(first, "transaction open")
        second = self.worker("compete")
        self.assertNotEqual(first.pid, second.pid)
        self.expect_signal(second, "begin immediate")
        replies = []
        for child, command in ((first, "release\n"), (second, None)):
            stdout, stderr = child.communicate(command, timeout=10)
            self.assertEqual((child.returncode, stderr), (0, ""))
            replies.append(json.loads(stdout))
        winner, denied = replies
        self.assert_original_commit(winner)
        self.assert_unconsumed(denied)
        self.assertEqual(self.reconcile(), winner)

    def test_process_exit_before_commit_leaves_issuance_available(self):
        self.store.issue(self.db, self.request)
        child = self.worker("before_commit")
        stdout, stderr = child.communicate(timeout=10)
        self.assertEqual((child.returncode, stdout, stderr), (71, "", ""))
        self.assertEqual(self.independent_state(), (self.initial, []))
        self.assert_unconsumed(self.reconcile())
        restarted = self.worker("race")
        stdout, stderr = restarted.communicate("start\n", timeout=10)
        self.assertEqual((restarted.returncode, stderr), (0, ""))
        self.assert_original_commit(json.loads(stdout))

    def test_lost_reply_after_commit_reconciles_original_receipt(self):
        self.store.issue(self.db, self.request)
        child = self.worker("after_commit")
        stdout, stderr = child.communicate(timeout=10)
        self.assertEqual((child.returncode, stdout, stderr), (72, "", ""))
        result = self.run_cli("reconcile", str(self.db), "fixture-issuer", "fixture-001")
        self.assert_original_commit(result)
        restarted = self.worker("race")
        stdout, stderr = restarted.communicate("start\n", timeout=10)
        self.assertEqual((restarted.returncode, stderr), (0, ""))
        self.assert_unconsumed(json.loads(stdout))
        self.assert_original_commit(self.reconcile())


def run_worker(path, mode):
    if mode == "race":
        if sys.stdin.readline() != "start\n":
            raise ValueError("missing test start signal")
        print(json.dumps(reservation_store.reserve(path, fixture(), lambda: NOW)))
        return

    class TestConnection(sqlite3.Connection):
        def commit(self):
            if mode == "compete":
                super().commit()
                return
            decision = self.execute("SELECT outcome, receipt_id FROM decisions").fetchone()
            quantity = self.execute("SELECT quantity FROM stock WHERE sku = 17").fetchone()
            if decision != ("committed", 1) or quantity != (7,):
                raise AssertionError("failure test did not reach stock and receipt writes")
            if mode == "before_commit":
                os._exit(71)
            if mode == "hold_commit":
                print("transaction open", flush=True)
                if sys.stdin.readline() != "release\n":
                    raise ValueError("missing test release signal")
            super().commit()
            if mode == "after_commit":
                os._exit(72)

    if mode not in {"before_commit", "after_commit", "hold_commit", "compete"}:
        raise ValueError("unknown test mode")
    connect = sqlite3.connect

    def test_connection(*args, **kwargs):
        conn = connect(*args, **kwargs, factory=TestConnection)
        if mode == "compete":
            def announce(sql):
                if sql == "BEGIN IMMEDIATE":
                    print("begin immediate", flush=True)

            conn.set_trace_callback(announce)
        return conn

    with patch.object(sqlite3, "connect", side_effect=test_connection):
        print(json.dumps(reservation_store.reserve(path, fixture(), lambda: NOW)))


if __name__ == "__main__":
    if len(sys.argv) == 4 and sys.argv[1] == "worker":
        run_worker(sys.argv[2], sys.argv[3])
    else:
        unittest.main()
