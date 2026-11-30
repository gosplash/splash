"""Exercise durable reservation across separately launched, promoted VM workers."""

import base64
import hashlib
import json
import os
from copy import deepcopy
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
REPO = HERE.parents[1]
ADAPTER = HERE / "reservation_store.py"
PYTHON = Path(sys.executable).resolve()
OPENING = {1412: 10, 2307: 9}
CLOSING = {1412: 6, 2307: 6}
ORDER = [{"sku": 2307, "quantity": 3}, {"sku": 1412, "quantity": 4}]
RECEIPT = {"outcome": "committed", "receipt": {"id": 1, "lines": ORDER}}
NO_PATH = {"PATH": ""}


class DurableWorkerTests(unittest.TestCase):
    typed_order = False

    @classmethod
    def setUpClass(cls):
        root = tempfile.TemporaryDirectory(prefix="splash-durable-worker-fixture-")
        cls.addClassCleanup(root.cleanup)
        cls.fixture_dir = Path(root.name).resolve()
        cls.worker_binary = cls.fixture_dir / "worker"
        subprocess.run(
            ["go", "build", "-trimpath", "-buildvcs=false", "-o", cls.worker_binary,
             "./examples/warehouse-governed/testdata/durable-worker"],
            cwd=REPO, env={**os.environ, "CGO_ENABLED": "0", "GOTOOLCHAIN": "local", "GOPROXY": "off"},
            check=True, timeout=120,
        )

        sys.path.insert(0, str(REPO / "examples/authority-review"))
        import test_protected_warehouse_admission_input as admission_test
        from protected_warehouse_admission_input import (
            collect_warehouse_admission_input, main as stage_typed_admission,
        )
        from test_protected_warehouse_staging import TRANSCRIPT

        fixture = admission_test.WarehouseAdmissionInputTests(
            "test_signed_promotion_archive_reaches_the_empty_path_warehouse_host"
        )
        cls.addClassCleanup(fixture.doClassCleanups)
        fixture.setUpClass()
        cls.addClassCleanup(fixture.doCleanups)
        fixture.setUp()
        staged_target = None
        if cls.typed_order:
            policy, provider, _ = fixture.promotion_fixture(typed_order=True)
            policy_path = cls.fixture_dir / "supervisor-policy.json"
            policy_path.write_text(json.dumps(policy), encoding="utf-8")
            output = cls.fixture_dir / "admitted"
            with patch("protected_warehouse_admission_input.GitHub", return_value=provider):
                stage_typed_admission(["--policy", str(policy_path), "--workflow-id", "71", "--run-id", "81",
                                       "--artifact-id", "91", "--output", str(output)])
            cls.envelope = output / "envelope.json"
            staged_target = json.loads((output / "target.json").read_bytes())
            cls.pin = staged_target["receiptSha256"]
        else:
            policy, provider, _ = fixture.promotion_fixture(authorized=True)
            admitted = collect_warehouse_admission_input(policy, 71, 81, 91, provider=provider)
            cls.envelope = cls.fixture_dir / "promoted.json"
            cls.envelope.write_bytes(admitted.envelope)
            cls.pin = admitted.receipt_sha256
        staged = json.loads(cls.envelope.read_bytes())
        receipt = base64.b64decode(staged["hostedReceipt"], validate=True)
        commit = base64.b64decode(staged["commit"], validate=True)
        if hashlib.sha256(receipt).hexdigest() != cls.pin:
            raise AssertionError("collector pin did not match the exact hosted receipt bytes")
        cls.target = {"receiptSha256": cls.pin, "role": "commit", "artifactSha256": hashlib.sha256(commit).hexdigest()}
        if staged_target is not None and staged_target != cls.target:
            raise AssertionError("staged target did not match the exact hosted receipt and bytecode")
        if not cls.typed_order:
            empty = cls.fixture_dir / "empty"
            empty.mkdir()
            legacy = subprocess.run(
                [fixture.native_grader, "--promoted-fixture", "--receipt-sha256", cls.pin],
                cwd=empty, env=NO_PATH, input=admitted.envelope, capture_output=True, check=True, timeout=15,
            )
            if (legacy.stdout, legacy.stderr) != (TRANSCRIPT, b"") or any(empty.iterdir()):
                raise AssertionError("unchanged signed Warehouse transcript did not match")

    def setUp(self):
        directory = tempfile.TemporaryDirectory(prefix="splash-durable-worker-db-")
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve()
        self.cwd = self.root / "empty"
        self.cwd.mkdir()
        self.db = self.root / "stock.sqlite"
        self.issuer = "warehouse-supervisor"
        self.issuance_id = "order-1"
        self.authorization = {
            "operation": {"name": "inventory.reserve_batch", "version": 1},
            "lines": ORDER,
            "scope": [1412, 2307],
            "principal": "warehouse-operator",
            "invocation": "commit-order-1",
            "expiresUnixSeconds": int(time.time()) + 600,
            "expiresNanoseconds": 0,
        }
        self.issued = {"issuer": self.issuer, "issuanceId": self.issuance_id,
                       "target": self.target, "authorization": self.authorization}
        self.grant = {"role": "commit", "principal": "warehouse-operator",
                      "invocation": "commit-order-1", "scope": [2307, 1412]}
        reservation_store.create(self.db, OPENING)
        reservation_store.register_issuer(self.db, self.issuer)
        reservation_store.issue(self.db, self.issued)

    def tearDown(self):
        self.assertEqual(list(self.cwd.iterdir()), [])

    def command(self, adapter=ADAPTER, pin=None, *, order=None, issued=None, grant=None):
        issued = self.issued if issued is None else issued
        config = self.root / f"{adapter.stem}-config.json"
        values = {
            "python": str(PYTHON), "adapter": str(adapter), "database": str(self.db),
            "issuer": issued["issuer"], "issuanceId": issued["issuanceId"], "authorization": issued["authorization"],
            "grant": {key: self.authorization[key] for key in ("principal", "invocation", "scope")},
        }
        if self.typed_order:
            values.update(order=ORDER if order is None else order, target=issued["target"],
                          grant=self.grant if grant is None else grant)
        config.write_text(json.dumps(values), encoding="utf-8")
        mode = ["--typed-order"] if self.typed_order else []
        return [self.worker_binary, *mode, "--envelope", self.envelope,
                "--receipt-sha256", pin or self.pin, "--config", config]

    def adapter_for(self, mode):
        script = self.root / f"{mode}.py"
        script.write_text(
            f"import sys\nsys.path.insert(0, {str(HERE)!r})\n"
            f"from test_worker_integration import run_adapter\nrun_adapter({mode!r})\n",
            encoding="utf-8",
        )
        return script

    def invocation(self, adapter=ADAPTER, pin=None, **inputs):
        result = subprocess.run(self.command(adapter, pin, **inputs), cwd=self.cwd, env=NO_PATH,
                                capture_output=True, check=False, timeout=35)
        return result.returncode, result.stdout, result.stderr

    def read_database(self):
        read = """
import json
from contextlib import closing
from pathlib import Path
import sqlite3
import sys
with closing(sqlite3.connect(Path(sys.argv[1]).as_uri() + '?mode=ro', uri=True)) as db:
    print(json.dumps([dict(db.execute('SELECT sku, quantity FROM stock')),
                      list(db.execute('SELECT outcome, receipt_id, receipt_lines FROM decisions'))]))
"""
        result = subprocess.run([PYTHON, "-B", "-c", read, self.db], cwd=self.cwd, env=NO_PATH,
                                check=True, capture_output=True, timeout=10)
        stock, decisions = json.loads(result.stdout)
        return {int(key): balance for key, balance in stock.items()}, decisions

    def reconcile(self, issued=None):
        issued = self.issued if issued is None else issued
        result = subprocess.run(
            [PYTHON, "-B", ADAPTER, "reconcile", self.db, issued["issuer"], issued["issuanceId"]],
            cwd=self.cwd, env=NO_PATH, check=True, capture_output=True, timeout=10,
        )
        self.assertEqual(result.stderr, b"")
        reply = json.loads(result.stdout)
        self.assertEqual(reply["requestDigest"], reservation_store.binding_digest(issued))
        return reply

    def assert_committed(self, invocation):
        code, stdout, stderr = invocation
        self.assertEqual((code, stderr), (0, b""))
        self.assertEqual(json.loads(stdout), {
            "state": "committed", "consumption": "consumed", "result": RECEIPT, "error": None,
        })

    def assert_uncertain(self, invocation):
        code, stdout, stderr = invocation
        self.assertEqual((code, stderr), (1, b""))
        result = json.loads(stdout)
        self.assertEqual((result["state"], result["consumption"], result["result"]), ("unknown", "unknown", None))
        self.assertEqual(result["error"]["code"], "SPLASH_VM_HOST_UNAVAILABLE")
        self.assertTrue(result["error"]["outcomeUnknown"])

    def assert_replay_denied(self, invocation):
        code, stdout, stderr = invocation
        self.assertEqual((code, stderr), (1, b""))
        result = json.loads(stdout)
        self.assertEqual((result["state"], result["consumption"], result["result"]), ("no_dispatch", "unconsumed", None))
        self.assertEqual(result["error"]["code"], "SPLASH_VM_HOST_OPERATION_DENIED")
        self.assertFalse(result["error"]["outcomeUnknown"])

    def assert_database_committed(self):
        stock, decisions = self.read_database()
        self.assertEqual(stock, CLOSING)
        self.assertEqual(len(decisions), 1)
        outcome, receipt_id, lines = decisions[0]
        self.assertEqual((outcome, receipt_id, json.loads(lines)), ("committed", 1, ORDER))
        self.assertEqual(self.reconcile()["result"], RECEIPT)

    def test_two_workers_and_restart_commit_once(self):
        command = self.command(self.adapter_for("race"))
        workers = []
        try:
            for _ in range(2):
                workers.append(subprocess.Popen(command, cwd=self.cwd, env=NO_PATH,
                                                stdout=subprocess.PIPE, stderr=subprocess.PIPE))
            self.assertNotEqual(workers[0].pid, workers[1].pid)
            replies = []
            for worker in workers:
                stdout, stderr = worker.communicate(timeout=35)
                replies.append((worker.returncode, stdout, stderr))
        finally:
            for worker in workers:
                if worker.poll() is None:
                    worker.kill()
                worker.communicate(timeout=10)
        committed, denied = sorted(replies)
        self.assert_committed(committed)
        self.assert_replay_denied(denied)
        self.assertEqual(len(list(self.root.glob("arrived-*"))), 2)
        self.assert_replay_denied(self.invocation())
        self.assert_database_committed()

    def test_worker_loses_reply_before_commit(self):
        self.assert_uncertain(self.invocation(self.adapter_for("before_commit")))
        self.assertTrue((self.root / "before_commit-writes-ready").is_file())
        self.assertEqual(self.read_database(), (OPENING, []))
        self.assertEqual(self.reconcile()["state"], "no_dispatch")
        self.assert_committed(self.invocation())
        self.assert_database_committed()

    def test_worker_loses_reply_after_commit(self):
        self.assert_uncertain(self.invocation(self.adapter_for("after_commit")))
        self.assertTrue((self.root / "after_commit-writes-ready").is_file())
        self.assert_database_committed()
        self.assert_replay_denied(self.invocation())
        self.assert_database_committed()

    def test_wrong_pin_never_reaches_adapter(self):
        code, stdout, stderr = self.invocation(self.adapter_for("race"), pin="0" * 64)
        self.assertEqual((code, stdout), (2, b""))
        self.assertIn(b"receipt digest mismatch", stderr)
        self.assertEqual(list(self.root.glob("arrived-*")), [])
        self.assertEqual(self.read_database(), (OPENING, []))



class TypedDurableWorkerTests(DurableWorkerTests):
    typed_order = True

    def test_wrong_order_issued_target_and_grant_never_reach_store(self):
        marker = self.adapter_for("race")
        other_target = deepcopy(self.issued)
        other_target["target"]["artifactSha256"] = "e" * 64
        for inputs, expected_code in (
            ({"order": list(reversed(ORDER))}, "SPLASH_VM_HOST_OPERATION_DENIED"),
            ({"issued": other_target}, "SPLASH_VM_HOST_OPERATION_DENIED"),
            ({"grant": dict(self.grant, principal="different-principal")}, "SPLASH_VM_HOST_OPERATION_DENIED"),
            ({"grant": dict(self.grant, role="warehouse-observer")}, "SPLASH_VM_TOOL_INVOCATION_DENIED"),
        ):
            with self.subTest(field=next(iter(inputs)), code=expected_code):
                code, stdout, stderr = self.invocation(marker, **inputs)
                self.assertEqual((code, stderr), (1, b""))
                self.assertEqual(json.loads(stdout), {
                    "state": "no_dispatch", "consumption": "unconsumed", "result": None,
                    "error": {"code": expected_code, "canceled": False, "deadlineExceeded": False, "outcomeUnknown": False},
                })
                self.assertEqual(self.read_database(), (OPENING, []))
                self.assertEqual(self.reconcile()["state"], "no_dispatch")
        self.assertEqual(list(self.root.glob("arrived-*")), [])
        self.assert_committed(self.invocation())

    def test_distinct_orders_and_stock_rejection_share_admitted_artifact(self):
        second = [{"sku": 1412, "quantity": 2}, {"sku": 2307, "quantity": 1}]
        shortage = [{"sku": 2307, "quantity": 2}, {"sku": 1412, "quantity": 8}]
        new_issues = []
        for number, order in ((2, second), (3, shortage)):
            issued = dict(self.issued, issuanceId=f"order-{number}", authorization=dict(
                self.authorization, lines=order, invocation=f"commit-order-{number}", expiresNanoseconds=123,
            ))
            reservation_store.issue(self.db, issued)
            new_issues.append(issued)

        self.assert_committed(self.invocation())
        self.assert_database_committed()
        second_receipt = {"outcome": "committed", "receipt": {"id": 2, "lines": second}}
        rejected = {"outcome": "insufficient_stock", "receipt": None}
        for number, order, issued, expected_state, expected_result in (
            (2, second, new_issues[0], "committed", second_receipt),
            (3, shortage, new_issues[1], "rejected", rejected),
        ):
            code, stdout, stderr = self.invocation(
                order=order, issued=issued, grant=dict(self.grant, invocation=f"commit-order-{number}"),
            )
            self.assertEqual((code, stderr), (0, b""))
            self.assertEqual(json.loads(stdout), {
                "state": expected_state, "consumption": "consumed", "result": expected_result, "error": None,
            })
            reconciled = self.reconcile(issued)
            self.assertEqual((reconciled["state"], reconciled["consumption"], reconciled["result"]),
                             (expected_state, "consumed", expected_result))
            self.assertEqual(self.read_database()[0], {1412: 4, 2307: 5})
        self.assertEqual(self.reconcile()["result"], RECEIPT)
        stock, decisions = self.read_database()
        self.assertEqual(stock, {1412: 4, 2307: 5})
        self.assertCountEqual(
            [(outcome, receipt, json.loads(lines) if lines is not None else None) for outcome, receipt, lines in decisions],
            [("committed", 1, ORDER), ("committed", 2, second), ("insufficient_stock", None, None)],
        )


def run_adapter(mode):
    """Fault and synchronization controls for this test supervisor only."""
    if len(sys.argv) != 3 or sys.argv[1] != "reserve":
        raise ValueError("expected reserve and the test database")
    database = Path(sys.argv[2])
    request = json.load(sys.stdin)
    if mode == "race":
        (database.parent / f"arrived-{os.getpid()}").touch()
        deadline = time.monotonic() + 8
        while len(list(database.parent.glob("arrived-*"))) < 2:
            if time.monotonic() >= deadline:
                raise TimeoutError("second independent adapter did not reach the barrier")
            time.sleep(0.01)
        print(json.dumps(reservation_store.reserve(database, request)))
        return

    class InterruptingConnection(sqlite3.Connection):
        def commit(self):
            self.assert_writes_ready()
            (database.parent / f"{mode}-writes-ready").touch()
            if mode == "before_commit":
                os._exit(71)
            super().commit()
            os._exit(72)

        def assert_writes_ready(self):
            stock = dict(self.execute("SELECT sku, quantity FROM stock"))
            decision = self.execute("SELECT outcome, receipt_id FROM decisions").fetchone()
            if (stock, decision) != (CLOSING, ("committed", 1)):
                raise AssertionError("controlled exit did not reach the stock and receipt writes")

    if mode not in {"before_commit", "after_commit"}:
        raise ValueError("unknown fault control")
    connect = sqlite3.connect
    with patch.object(sqlite3, "connect", side_effect=lambda *args, **kwargs: connect(
        *args, **kwargs, factory=InterruptingConnection
    )):
        reservation_store.reserve(database, request)
    raise AssertionError("fault adapter returned without interrupting the reply")


if __name__ == "__main__":
    unittest.main()
