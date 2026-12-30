#!/usr/bin/env python3
#
# Guards issue #177 at the source, cheaply. The distribution was renamed
# bee-experimental -> wasp, and a package that does not declare the old names in
# Conflicts and Replaces cannot take over an existing install's files: dpkg then
# refuses the upgrade, and the only manual route out purges the data directory.
#
# The thorough check is packaging/test-deb-upgrade.sh, which inspects a built
# .deb and performs a real dpkg upgrade. That needs the package built, which
# means the full goreleaser build, which is too slow to run on every pull
# request. This asserts the same relationships directly in .goreleaser.yml, in a
# fraction of a second, so the drift that broke #177 cannot land unnoticed. The
# built-artifact test belongs in the release pipeline, where the debs already
# exist.
#
# Fails with a clear message if any deb or rpm package drops bee or
# bee-experimental from Conflicts or Replaces.

import re
import sys

try:
    import yaml
except ImportError:
    sys.exit("check-package-relationships: PyYAML is required (pip install pyyaml)")

CONFIG = ".goreleaser.yml"
REQUIRED = {"bee", "bee-experimental"}
# #177 was a deb break; the rpm override carries the same fields and the same
# reasoning, so hold both to the rule.
FORMATS = ("deb", "rpm")
FIELDS = ("conflicts", "replaces")

# #1053: a stop that outlasts the service manager's timeout ends in a kill,
# and a kill before the store closes costs a full recovery at the next start.
# The reveal wait alone can last 415 s at 5 s blocks. Prose is not checked.
UNIT = "packaging/bee.service"
COMPOSE = "packaging/docker/docker-compose.yml"
MIN_STOP = 600
# Whole seconds, minutes and hours only. Anything else, such as a decimal,
# "infinity", days, or systemd's "M" (months, not minutes), is refused rather
# than half-parsed. Tests: packaging/test_check_package_relationships.py.
UNITS = {"": 1, "s": 1, "sec": 1, "m": 60, "min": 60, "h": 3600}
DURATION = re.compile(r"(?:\d+ ?(?:sec|min|s|m|h)? ?)+")
# A release tag, optionally with a release candidate's suffix (0.1.6-rc.4):
# a prerelease publishes its own version tag, never latest or a rolling tag.
IMAGE = r"ghcr\.io/crtahlin/wasp:v?\d+\.\d+\.\d+(?:-[0-9A-Za-z]+(?:\.[0-9A-Za-z]+)*)?"


def seconds(value):
    """A duration in whole seconds, or None when it cannot be parsed."""
    text = str(value).strip()
    if not text or not DURATION.fullmatch(text):
        return None
    return sum(int(n) * UNITS[u] for n, u in re.findall(r"(\d+) ?(sec|min|s|m|h)?", text))


def unit_stop_timeout(text):
    """The raw value of the effective stop timeout in a unit file's [Service]
    section: the last TimeoutStopSec= or TimeoutSec= line, since TimeoutSec=
    sets the stop timeout too. None when neither is set."""
    raw, section = None, None
    for line in text.splitlines():
        line = line.strip()
        if line.startswith("["):
            section = line
        elif section == "[Service]":
            m = re.fullmatch(r"(?:TimeoutStopSec|TimeoutSec)\s*=\s*(.*)", line)
            if m:
                raw = m.group(1).strip()
    return raw


def stop_timeout_problems(unit_text, compose_text):
    raw = unit_stop_timeout(unit_text)
    stop = seconds(raw) if raw is not None else None
    out = []
    if raw is None:
        out.append(f"{UNIT} sets no TimeoutStopSec, want at least {MIN_STOP} s")
    elif stop is None:
        out.append(f"{UNIT}: could not parse TimeoutStopSec value {raw!r}")
    elif stop < MIN_STOP:
        out.append(f"{UNIT} TimeoutStopSec is {raw}, want at least {MIN_STOP} s")
    services = (yaml.safe_load(compose_text) or {}).get("services") or {}
    for name, svc in services.items():
        grace = svc.get("stop_grace_period")
        if seconds(grace or "") is None:
            out.append(f"{COMPOSE} {name}: could not parse stop_grace_period value {grace!r}")
        elif stop is not None and seconds(grace) != stop:
            out.append(f"{COMPOSE} {name} stop_grace_period is {grace}, want {stop} s as in {UNIT}")
        if not re.fullmatch(IMAGE, svc.get("image") or ""):
            out.append(f"{COMPOSE} {name} image is {svc.get('image')}, want ghcr.io/crtahlin/wasp with a version tag")
    if not services:
        out.append(f"{COMPOSE} has no services")
    return out


def main() -> int:
    with open(CONFIG) as f:
        cfg = yaml.safe_load(f)

    nfpms = cfg.get("nfpms") or []
    if not nfpms:
        print(f"FAIL: no nfpms section in {CONFIG}")
        return 1

    problems = []
    checked = 0
    for i, pkg in enumerate(nfpms):
        name = pkg.get("package_name") or pkg.get("id") or f"nfpms[{i}]"
        formats = pkg.get("formats") or []
        overrides = pkg.get("overrides") or {}
        for fmt in FORMATS:
            if fmt not in formats:
                continue
            override = overrides.get(fmt) or {}
            for field in FIELDS:
                # An override replaces the top-level value; fall back to it when
                # the override does not set the field.
                values = set(override.get(field, pkg.get(field) or []))
                missing = REQUIRED - values
                checked += 1
                if missing:
                    problems.append(
                        f"{name} [{fmt}] {field} is missing "
                        f"{sorted(missing)} (has {sorted(values)})"
                    )

    if problems:
        print("FAIL: package relationship drift — see issue #177")
        for p in problems:
            print("  - " + p)
        print(
            "\nEvery deb and rpm package must list bee and bee-experimental in "
            "both Conflicts and Replaces, or an upgrade over an earlier install "
            "fails on file conflicts."
        )
        return 1

    if checked == 0:
        print("FAIL: no deb or rpm package found to check")
        return 1

    with open(UNIT) as u, open(COMPOSE) as c:
        stop_problems = stop_timeout_problems(u.read(), c.read())
    if stop_problems:
        print("FAIL: stop timeout drift, see issue #1053")
        for p in stop_problems:
            print("  - " + p)
        return 1

    print(
        "ok: every nfpm deb/rpm package declares bee and bee-experimental "
        "in Conflicts and Replaces, and the unit and the compose file allow "
        f"a stop of at least {MIN_STOP} s"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
