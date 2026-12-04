"""Guard the inventory and disposable database boundaries of the race suite."""
import os
import unittest
from unittest.mock import patch

from go_tests import WORKSPACE_TEST, disposable_databases, partition


class GoTestsTest(unittest.TestCase):
    def test_includes_new_tests_examples_and_fuzz_seeds_exactly_once(self):
        names = [WORKSPACE_TEST, "TestNew", "FuzzSQL", "Example", "TestOther"]
        shards = partition(names)
        self.assertEqual(shards[0], [WORKSPACE_TEST])
        self.assertCountEqual([name for group in shards for name in group], names)
        with self.assertRaises(ValueError):
            partition(names + ["TestNew"])
        with self.assertRaises(ValueError):
            partition(["TestNew"])

    def test_rejects_non_disposable_database_before_provisioning(self):
        base = "postgres://opscairn_ci@127.0.0.1:5432/"
        with patch.dict(os.environ, OPSCAIRN_TEST_DSN=base + "opscairn_ci?sslmode=require",
                        OPSCAIRN_DATABASE_TEST_DSN=base + "other?sslmode=require"):
            with self.assertRaisesRegex(ValueError, "OPSCAIRN_DATABASE_TEST_DSN"):
                disposable_databases()
