import re
from pathlib import Path
import unittest
from release_version import inspect, parse


class ReleaseVersionTests(unittest.TestCase):
    def test_checked_in_application_version(self):
        source = (Path(__file__).resolve().parents[1] / "internal/buildversion/version.go").read_text()
        versions = re.findall(r'^const Version = "([^"]+)"$', source, re.MULTILINE)
        self.assertEqual(len(versions), 1)
        parse(versions[0])

    def test_dates_and_sequences(self):
        for value in ("2026.11.04", "2026.11.04.1", "2024.02.29", "2026.11.04.123"):
            parse(value)
        for value in ("2026.2.04", "2026.02.29", "2026.04.31", "2026.11.04.0",
                      "2026.11.04.01", "2026.11.04-1", "2026.11.04\n", "0000.01.01"):
            with self.subTest(value=value), self.assertRaises(ValueError):
                parse(value)

    def test_migration_and_idempotence(self):
        self.assertTrue(inspect("2026.11.04", "0.48.1", ["v0.48.1"]))
        self.assertFalse(inspect("2026.11.04", "0.48.1", ["v0.48.1", "v2026.11.04"]))
        self.assertTrue(inspect("2026.11.04", "", ["v0.48.1"]))
        self.assertFalse(inspect("2026.11.04", "2026.11.04", ["v2026.11.04"], True))
        self.assertFalse(inspect("2026.11.04", "2026.11.04", []))
        self.assertTrue(inspect("2026.11.04", "2026.11.04", [], True))

    def test_release_sequence(self):
        with self.assertRaises(ValueError):
            inspect("2026.11.04.1", "0.48.1", ["v0.48.1"])
        with self.assertRaises(ValueError):
            inspect("2026.11.04.3", "2026.11.04.1", ["v2026.11.04", "v2026.11.04.1"])
        with self.assertRaises(ValueError):
            inspect("2026.11.05.1", "2026.11.04.3", ["v2026.11.04.3"])
        self.assertTrue(inspect("2026.11.05", "2026.11.04.3", ["v2026.11.04.3"]))
        self.assertTrue(inspect("2026.11.04.2", "2026.11.04.1", ["v2026.11.04.1"]))
        self.assertFalse(inspect("2026.11.04.2", "2026.11.04.2", ["v2026.11.04.2"], True))

    def test_correct_cancelled_unpublished_version(self):
        published = ["v2026.11.04", "v2026.11.04.1"]
        self.assertTrue(inspect("2026.11.04.2", "2026.11.04.3", published))
        with self.assertRaises(ValueError):
            inspect("2026.11.04.2", "2026.11.04.3", published + ["v2026.11.04.3"])
        with self.assertRaises(ValueError):
            inspect("2026.11.04.4", "2026.11.04.3", published)

    def test_order(self):
        self.assertTrue(inspect("2026.11.04.10", "2026.11.04.9", ["v2026.11.04.9"]))
        self.assertTrue(inspect("2026.11.05", "2026.11.04.10", ["v2026.11.04.10"]))
        for previous, published in (("0.48.0", []), ("2026.11.05", ["v2026.11.05"]),
                                    ("2026.11.04", ["v2026.11.04.1"]),
                                    ("0.48.1", ["v2026.11.03"]), ("", [])):
            with self.subTest(previous=previous, published=published), self.assertRaises(ValueError):
                inspect("2026.11.04", previous, published)


if __name__ == "__main__":
    unittest.main()
