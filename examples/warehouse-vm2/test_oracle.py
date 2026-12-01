"""Regression checks for the standalone benchmark oracle."""

import unittest

import oracle


class WarehouseOracleTest(unittest.TestCase):
    def test_unrecognized_accepted_sku_is_an_oracle_failure(self):
        fixture = {
            "inventory": [[17, 5, 0]],
            "orders": [{"id": 1, "allow_partial": True, "lines": [[99, 1, 20]]}],
        }
        report = {
            "initial": [[17, 5, 0]],
            "orders": [{
                "id": 1, "inventory": [[17, 5, 0]], "pricing": [0, 0, 0, 0, 0],
                "lines": [[1, 99, 1, 20, 0, 0, 1, "backordered"]],
            }],
        }
        with self.assertRaisesRegex(ValueError, "unknown SKU"):
            oracle.check_conservation(fixture, report)
