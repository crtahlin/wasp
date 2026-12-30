#!/usr/bin/env python3
#
# Tests for the stop timeout checks in check-package-relationships.py
# (issue #1053). Run: python3 packaging/test_check_package_relationships.py

import importlib.util
import os
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location(
    "check", os.path.join(HERE, "check-package-relationships.py")
)
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)

COMPOSE_OK = """
services:
  bee-1:
    image: ghcr.io/crtahlin/wasp:0.1.5
    stop_grace_period: 10m
"""


def unit(*lines):
    return "[Unit]\nDescription=x\n\n[Service]\n" + "\n".join(lines) + "\n"


class Seconds(unittest.TestCase):
    def test_accepted(self):
        for value, want in [
            ("600", 600), ("600s", 600), ("600sec", 600), ("10m", 600),
            ("10min", 600), ("10 min", 600), ("1h", 3600), ("9m60s", 600),
            ("1m30s", 90),
        ]:
            self.assertEqual(check.seconds(value), want, value)

    def test_refused(self):
        for value in ["", "1.5min", "600.0", "infinity", "10M", "2d",
                      "1w", "600ms", "10 minutes", "abc", "-600"]:
            self.assertIsNone(check.seconds(value), value)


class UnitStopTimeout(unittest.TestCase):
    def test_last_line_wins(self):
        self.assertEqual(check.unit_stop_timeout(
            unit("TimeoutStopSec=300", "TimeoutStopSec=600")), "600")

    def test_timeoutsec_counts(self):
        self.assertEqual(check.unit_stop_timeout(
            unit("TimeoutStopSec=600", "TimeoutSec=90")), "90")
        self.assertEqual(check.unit_stop_timeout(
            unit("TimeoutSec=90", "TimeoutStopSec=600")), "600")

    def test_comments_and_other_sections_ignored(self):
        text = "[Unit]\nTimeoutStopSec=1\n[Service]\n#   TimeoutStopSec=1200\nTimeoutStopSec=600\n"
        self.assertEqual(check.unit_stop_timeout(text), "600")
        text = "[Service]\nTimeoutStopSec=600\n[Install]\nTimeoutStopSec=1\n"
        self.assertEqual(check.unit_stop_timeout(text), "600")

    def test_unset(self):
        self.assertIsNone(check.unit_stop_timeout(unit("Restart=always")))


class Problems(unittest.TestCase):
    def test_packaged_files_pass(self):
        with open(os.path.join(HERE, "bee.service")) as u, \
                open(os.path.join(HERE, "docker", "docker-compose.yml")) as c:
            self.assertEqual(check.stop_timeout_problems(u.read(), c.read()), [])

    def test_ok(self):
        self.assertEqual(check.stop_timeout_problems(
            unit("TimeoutStopSec=10min"), COMPOSE_OK), [])

    def test_unparsable_value_is_printed(self):
        out = check.stop_timeout_problems(unit("TimeoutStopSec=infinity"), COMPOSE_OK)
        self.assertEqual(len(out), 1)
        self.assertIn("could not parse TimeoutStopSec value 'infinity'", out[0])

    def test_too_short(self):
        out = check.stop_timeout_problems(unit("TimeoutStopSec=300"), COMPOSE_OK)
        self.assertTrue(any("TimeoutStopSec is 300" in p for p in out), out)

    def test_timeoutsec_overrides(self):
        out = check.stop_timeout_problems(
            unit("TimeoutStopSec=600", "TimeoutSec=90"), COMPOSE_OK)
        self.assertTrue(any("TimeoutStopSec is 90" in p for p in out), out)

    def test_unset(self):
        out = check.stop_timeout_problems(unit("Restart=always"), COMPOSE_OK)
        self.assertTrue(any("sets no TimeoutStopSec" in p for p in out), out)

    def test_grace_differs(self):
        out = check.stop_timeout_problems(
            unit("TimeoutStopSec=600"), COMPOSE_OK.replace("10m", "5m"))
        self.assertTrue(any("stop_grace_period is 5m" in p for p in out), out)

    def test_grace_unparsable(self):
        out = check.stop_timeout_problems(
            unit("TimeoutStopSec=600"), COMPOSE_OK.replace("10m", "10.5m"))
        self.assertTrue(any("could not parse stop_grace_period value '10.5m'" in p
                            for p in out), out)

    def test_image(self):
        for image in ["ethersphere/bee:stable", "ghcr.io/crtahlin/wasp:latest",
                      "ghcr.io/crtahlin/wasp"]:
            out = check.stop_timeout_problems(
                unit("TimeoutStopSec=600"),
                COMPOSE_OK.replace("ghcr.io/crtahlin/wasp:0.1.5", image))
            self.assertTrue(any("image is" in p for p in out), (image, out))

    def test_image_release_candidate(self):
        # A release candidate publishes its own version tag, so the compose
        # file may point at one when new installs should use it.
        for image in ["ghcr.io/crtahlin/wasp:0.1.6-rc.4",
                      "ghcr.io/crtahlin/wasp:0.1.6"]:
            out = check.stop_timeout_problems(
                unit("TimeoutStopSec=600"),
                COMPOSE_OK.replace("ghcr.io/crtahlin/wasp:0.1.5", image))
            self.assertFalse(any("image is" in p for p in out), (image, out))
        for image in ["ghcr.io/crtahlin/wasp:0.1.6-", "ghcr.io/crtahlin/wasp:0.1.6-rc.4-slim-",
                      "ghcr.io/crtahlin/wasp:0.1-rc.4"]:
            out = check.stop_timeout_problems(
                unit("TimeoutStopSec=600"),
                COMPOSE_OK.replace("ghcr.io/crtahlin/wasp:0.1.5", image))
            self.assertTrue(any("image is" in p for p in out), (image, out))


if __name__ == "__main__":
    unittest.main()
