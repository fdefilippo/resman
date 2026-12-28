#!/usr/bin/env python3
"""Tests of the measurements that decide the node report scenarios."""
import io
import os
import socket
import tarfile
import tempfile
import threading
import unittest
from datetime import datetime

import checks
import rename_archive

BASE = datetime(2026, 1, 2, 3, 4, 0).timestamp()
GOOD = "cpu.weight=10000 memory.max=1"


def cycle(second, number, trigger="ticker", outcome="success"):
    when = datetime.fromtimestamp(BASE + second).strftime("%Y-%m-%d %H:%M:%S")
    return (f"[{when}] [DEBUG] Control cycle completed cycle_id={number} trigger={trigger} "
            f"decision_reason=Limits active, still above total_cpu_usage=1 outcome={outcome} deferred_error_count=0\n")


class CadenceTest(unittest.TestCase):
    def problems(self, *lines, end=16):
        return checks.cadence(checks.cycles(lines, BASE, BASE + end), 5, BASE, BASE + end)

    def test_cadence(self):
        regular = [cycle(2, 1), cycle(7, 2), cycle(12, 3)]
        for name, lines, end, expected in (
                ("regular", regular, 16, ""),
                ("short window without a cycle", [], 5, ""),
                ("no cycle at all", [], 16, "missing"),
                ("stopped before the end", regular, 25, "missing"),
                ("late cycle", [cycle(2, 1), cycle(10, 2), cycle(15, 3)], 16, "missing"),
                ("additional cycle", regular + [cycle(13, 4)], 16, "1 s before cycle 4"),
                ("lost number", [cycle(2, 1), cycle(7, 3), cycle(12, 4)], 16, "cycle 1 is followed by 3"),
                ("other trigger", [cycle(2, 1), cycle(7, 2, "psi"), cycle(12, 3)], 16, "trigger=psi"),
                ("degraded", [cycle(2, 1), cycle(7, 2, outcome="degraded"), cycle(12, 3)], 16, "outcome=degraded"),
        ):
            with self.subTest(name):
                found = "; ".join(self.problems(*lines, end=end))
                (self.assertIn if expected else self.assertEqual)(expected, found)

    def test_other_lines_are_ignored(self):
        self.assertEqual([], checks.cycles(["[2026-01-02 03:04:02] [INFO] Starting control cycle cycle_id=1\n", "x\n"], 0, 9e12))


class LimitsTest(unittest.TestCase):
    def test_limits(self):
        for name, samples, seen, problems in (
                ("unchanged", [f"1 {GOOD}\n", f"2 {GOOD}\n"], 2, 0),
                ("outside of the window", [f"1 {GOOD}\n", "99 other\n"], 1, 0),
                ("changed", [f"1 {GOOD}\n", "2 cpu.weight=100 memory.max=max\n"], 2, 1),
                ("gone", ["2 cpu.weight=none memory.max=none\n"], 1, 1),
                ("no sample", [], 0, 1),
        ):
            with self.subTest(name):
                count, found = checks.limits(samples, 0, 10, GOOD)
                self.assertEqual((seen, problems), (count, len(found)))


class HostCPUTest(unittest.TestCase):
    def test_host_cpu(self):
        now = "2026-01-02T03:04:20.123456789Z"
        for name, percent, sampled, source, expected in (
                ("cycle", 12.5, "2026-01-02T03:04:12.1Z", "cycle", True),
                ("cycle, but live expected", 12.5, "2026-01-02T03:04:12.1Z", "live", False),
                ("cycle too old", 12.5, "2026-01-02T03:04:09.1Z", "cycle", False),
                ("cycle in the future", 12.5, "2026-01-02T03:04:21.1Z", "cycle", False),
                ("live", 0, None, "live", True),
                ("live, but cycle expected", 0, None, "cycle", False),
                ("unknown", None, None, "live", False),
                ("unknown with a time", None, "2026-01-02T03:04:12.1Z", "cycle", False),
        ):
            with self.subTest(name):
                status = {"now": now, "host_cpu_percent": percent, "host_cpu_sampled_at": sampled}
                self.assertEqual(expected, checks.host_cpu(status, 5, source)[0])


class RefusedTest(unittest.TestCase):
    def end(self, serve, limit=5):
        """The end that a client sees when serve handles its connection."""
        with tempfile.TemporaryDirectory() as directory, socket.socket(socket.AF_UNIX) as listener:
            path = os.path.join(directory, "s")
            listener.bind(path)
            listener.listen(1)

            def handle():
                connection, _ = listener.accept()
                with connection:
                    serve(connection)

            server = threading.Thread(target=handle)
            server.start()
            found = checks.ask(path, limit)
            server.join()
            return found

    def test_only_a_connection_without_an_answer_is_closed(self):
        self.assertEqual("closed", self.end(lambda connection: None))
        self.assertEqual("closed", self.end(lambda connection: connection.recv(1)))
        self.assertEqual("data", self.end(lambda connection: (connection.recv(999), connection.sendall(b"HTTP/1.1 403"))))
        self.assertEqual("silence", self.end(lambda connection: (connection.recv(999), connection.recv(1)), limit=0.2))


class RenameTest(unittest.TestCase):
    @staticmethod
    def archive(files):
        target = io.BytesIO()
        with tarfile.open(fileobj=target, mode="w") as tar:
            for name, data in files.items():
                member = tarfile.TarInfo(name)
                member.size = len(data)
                tar.addfile(member, io.BytesIO(data))
        return io.BytesIO(target.getvalue())

    def test_only_the_name_changes(self):
        target = io.BytesIO()
        old = self.archive({"layer.tar": b"layer", "repositories": b"{}", "manifest.json": b'[{"RepoTags":["a:1","b:1"],"Layers":["layer.tar"]}]'})
        rename_archive.rename(old, target, "localhost/new:latest")
        with tarfile.open(fileobj=io.BytesIO(target.getvalue())) as tar:
            self.assertEqual(["layer.tar", "manifest.json"], tar.getnames())
            self.assertEqual(b"layer", tar.extractfile("layer.tar").read())
            self.assertIn(b'"RepoTags": ["localhost/new:latest"]', tar.extractfile("manifest.json").read())

    def test_other_archives_are_refused(self):
        for files in ({"layer.tar": b""}, {"manifest.json": b"[{},{}]"}):
            with self.assertRaises(SystemExit):
                rename_archive.rename(self.archive(files), io.BytesIO(), "x")


if __name__ == "__main__":
    unittest.main()
