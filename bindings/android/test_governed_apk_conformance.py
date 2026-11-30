import json
import unittest

from apk_conformance import app_fixture_path
from governed_conformance import verify_launch


class GovernedAndroidProbeTests(unittest.TestCase):
    def test_private_stage_paths_allow_one_fixture_directory(self):
        self.assertEqual(app_fixture_path("normal/stock.sqlite").as_posix(), "files/normal/stock.sqlite")
        for path in ("/stock.sqlite", "../stock.sqlite", "normal/../stock.sqlite", "a/b/stock.sqlite"):
            with self.subTest(path=path), self.assertRaises(ValueError):
                app_fixture_path(path)

    def test_requires_matching_launch_and_typed_result(self):
        expected = {"status": 0, "receipt": 1}
        identity = {"nonce": "a" * 32, "fixture": "normal", "mode": "commit"}
        result = {**identity, "pid": 42, "result": expected}
        arguments = (identity["nonce"], identity["fixture"], identity["mode"], expected)
        self.assertEqual(verify_launch(json.dumps(result).encode(), *arguments), 42)
        for change in ({"nonce": "b" * 32}, {"fixture": "lost"}, {"mode": "wrong-pin"}, {"pid": True},
                       {"pid": 0}, {"result": {"status": False, "receipt": 1}}, {"extra": None}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                verify_launch(json.dumps({**result, **change}).encode(), *arguments)


if __name__ == "__main__":
    unittest.main()
