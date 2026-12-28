#!/usr/bin/env python3
"""Checks of the node report guest that need more than a shell comparison.

Every command prints one line of measurements and exits with 0 (holds) or 1.
"""
import json
import re
import socket
import sys
import time
from datetime import datetime

CYCLE = re.compile(r"^\[([0-9: -]{19})\] \[(?:INFO|DEBUG)\] Control cycle completed .*?cycle_id=(\d+) trigger=(\w+).*? outcome=(\w+)")


def cycles(log, start, end):
    """Return (time, id, trigger, outcome) of the control cycles between two epochs."""
    found = []
    for line in log:
        match = CYCLE.match(line)
        if match:
            when = datetime.strptime(match.group(1), "%Y-%m-%d %H:%M:%S").timestamp()
            if start <= when <= end:
                found.append((when, int(match.group(2)), match.group(3), match.group(4)))
    return found


def cadence(found, interval, start, end):
    """Every cycle follows the previous one after the polling interval, by the ticker.

    The log has whole seconds, so a gap may differ by one, and by one more for the
    time that a cycle takes on a loaded host.
    """
    problems = []
    edges = [start] + [when for when, *_ in found] + [end]
    if max(after - before for before, after in zip(edges, edges[1:])) > interval + 2:
        problems.append("a control cycle is missing")
    for before, after in zip(found, found[1:]):
        gap = after[0] - before[0]
        if after[1] != before[1] + 1:
            problems.append(f"cycle {before[1]} is followed by {after[1]}")
        if abs(gap - interval) > 2:
            problems.append(f"{gap:.0f} s before cycle {after[1]}")
    problems += [f"cycle {i} trigger={t} outcome={o}" for _, i, t, o in found if (t, o) != ("ticker", "success")]
    return problems


def limits(samples, start, end, expected):
    """Every sample of the limits between two epochs equals the expected one."""
    seen, problems = 0, []
    for line in samples:
        when, _, value = line.rstrip("\n").partition(" ")
        if start <= float(when) <= end:
            seen += 1
            if value != expected:
                problems.append(f"{value!r} at {when}")
    if not seen:
        problems.append("no sample of the limits")
    return seen, problems


def undisturbed(log_path, samples_path, interval, expected, windows):
    problems, cycle_count, sample_count = [], 0, 0
    for start, end in windows:
        with open(log_path, encoding="utf-8") as log:
            found = cycles(log, start, end)
        with open(samples_path, encoding="utf-8") as samples:
            seen, wrong = limits(samples, start, end, expected)
        problems += cadence(found, interval, start, end) + wrong
        cycle_count += len(found)
        sample_count += seen
    text = f"{cycle_count} control cycles, {sample_count} samples of the limits"
    return not problems, text + ("" if not problems else ": " + "; ".join(problems[:4]))


def moment(text):
    # Python 3.6 reads at most six digits of a second and no "Z".
    return datetime.strptime(re.sub(r"(\.\d{1,6})\d*Z$", r"\1Z", text), "%Y-%m-%dT%H:%M:%S.%fZ")


def host_cpu(status, interval, source):
    """Whether host_cpu_percent is known and comes from source: 'cycle' or 'live'."""
    percent, sampled = status["host_cpu_percent"], status["host_cpu_sampled_at"]
    known = isinstance(percent, (int, float)) and not isinstance(percent, bool)
    if not known:
        return False, "host_cpu_percent is unknown"
    if sampled is None:
        return source == "live", f"{percent:.1f} % live"
    age = (moment(status["now"]) - moment(sampled)).total_seconds()
    return source == "cycle" and 0 <= age <= 2 * interval, f"{percent:.1f} % of a cycle {age:.1f} s ago"


def ask(path, limit=5):
    """What a request at the socket gives: denied, closed, data, or silence.

    curl cannot judge this. The versions of Enterprise Linux 8 and 9 wait for their whole
    time limit when the peer closes the connection before they send.
    """
    with socket.socket(socket.AF_UNIX) as connection:
        connection.settimeout(limit)
        try:
            connection.connect(path)
        except PermissionError:
            return "denied"
        try:
            connection.sendall(b"GET /v1/status HTTP/1.1\r\nHost: socket\r\n\r\n")
        except (BrokenPipeError, ConnectionResetError):
            pass  # Closed already. An answer sent before that can still be read.
        try:
            return "data" if connection.recv(1) else "closed"
        except ConnectionResetError:
            return "closed"
        except socket.timeout:
            return "silence"


def refused(path, expected, attempts=20):
    """Whether every one of several connections has the expected end."""
    ends, longest = [], 0
    for _ in range(attempts):
        began = time.monotonic()
        ends.append(ask(path))
        longest = max(longest, time.monotonic() - began)
        if ends[-1] != expected:
            return False, f"connection {len(ends)}: {ends[-1]} instead of {expected}"
    return True, f"{attempts} connections {expected}, the longest after {longest * 1000:.0f} ms"


def main(arguments):
    command, rest = arguments[0], arguments[1:]
    if command == "undisturbed":  # LOG SAMPLES INTERVAL EXPECTED START END [START END ...]
        edges = [float(value) for value in rest[4:]]
        holds, text = undisturbed(rest[0], rest[1], int(rest[2]), rest[3], list(zip(edges[::2], edges[1::2])))
    elif command == "count":  # LOG START
        with open(rest[0], encoding="utf-8") as log:
            holds, text = True, len(cycles(log, float(rest[1]), float("inf")))
    elif command == "host-cpu":  # INTERVAL cycle|live, the status on standard input
        holds, text = host_cpu(json.load(sys.stdin), int(rest[0]), rest[1])
    elif command == "refused":  # SOCKET closed|denied, as the user that is refused
        holds, text = refused(rest[0], rest[1])
    else:
        raise SystemExit(f"unknown command {command}")
    print(text)
    return 0 if holds else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
