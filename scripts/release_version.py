#!/usr/bin/env python3
"""Validate application CalVer without changing the Go module version contract."""
import datetime
import json
import os
import re
import sys
from pathlib import Path

PATTERN = re.compile(r"([0-9]{4})\.([0-9]{2})\.([0-9]{2})(?:\.([1-9][0-9]*))?\Z")


def parse(value):
    match = PATTERN.fullmatch(value)
    if not match:
        raise ValueError(f"invalid application CalVer: {value}")
    year, month, day, sequence = match.groups()
    date = datetime.date(int(year), int(month), int(day))
    return date, int(sequence or 0)


def inspect(current, previous, published, dispatch=False):
    target = parse(current)
    calendars = []
    for tag in published:
        value = tag.removeprefix("v")
        if re.match(r"[0-9]{4}\.", value):
            calendars.append((value, parse(value)))
    if previous == "0.48.1":
        if any(value != current for value, _ in calendars):
            raise ValueError("semver migration is allowed only before the first CalVer release")
    elif previous:
        prior = parse(previous)
        # An unissued source version may be corrected after cancelled CI.
        # Published versions and the next release sequence remain authoritative.
        if target < prior and f"v{previous}" in published:
            raise ValueError("application version regressed from previous commit")
    elif not calendars and "v0.48.1" not in published:
        raise ValueError("cannot establish the 0.48.1 migration baseline")
    if any(target < version for _, version in calendars):
        raise ValueError("application version is older than a published CalVer release")
    if f"v{current}" in published:
        return False
    if any(target <= version for _, version in calendars):
        raise ValueError("new release must follow every published CalVer release")
    same_day = [version[1] for _, version in calendars if version[0] == target[0]]
    expected_sequence = max(same_day) + 1 if same_day else 0
    if target[1] != expected_sequence:
        raise ValueError("new release must use the next sequential version for its date")
    return dispatch or previous != current


def main():
    source = Path("internal/buildversion/version.go").read_text()
    matches = re.findall(r'^const Version = "([^"]+)"$', source, re.MULTILINE)
    if len(matches) != 1:
        raise ValueError("expected one explicit application version constant")
    current = matches[0]
    published = json.loads(Path(sys.argv[1]).read_text())
    needed = inspect(current, os.getenv("PREVIOUS_VERSION", ""), published,
                     os.getenv("EVENT_NAME") == "workflow_dispatch")
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        output.write(f"version={current}\nrelease_needed={str(needed).lower()}\n")


if __name__ == "__main__":
    main()
