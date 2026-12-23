import argparse
import socket
import threading
import time
import unittest
from unittest import mock

import reliability_faults as faults
from reliability_core import Run, Traffic

REJECTION = b"HTTP/1.1 413 Request Entity Too Large\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}"


def serve_once(listener, reply):
    connection, _ = listener.accept()
    with connection:
        connection.recv(65536)
        if reply:
            connection.sendall(reply)
            connection.shutdown(socket.SHUT_WR)
        time.sleep(0.5)


class EarlyReplyServer(unittest.TestCase):
    def serve(self, reply):
        listener = socket.create_server(("127.0.0.1", 0))
        worker = threading.Thread(target=serve_once, args=(listener, reply), daemon=True)
        worker.start()
        self.addCleanup(listener.close)
        self.addCleanup(worker.join, 5)
        return f"http://127.0.0.1:{listener.getsockname()[1]}"

    def scenario(self, url):
        traffic = Traffic(latencies=[1.0], total=1, seconds=1.0)
        with mock.patch.object(faults, "read_traffic", return_value=traffic):
            _, checks = faults.oversized_body(Run(argparse.Namespace(url=url), "oversized-body"))
        return checks[0]

    def test_the_scenario_reads_the_early_413(self):
        check = self.scenario(self.serve(REJECTION))
        self.assertEqual(("413", True), (check["actual"], check["passed"]))

    def test_a_dropped_connection_never_passes(self):
        check = self.scenario(self.serve(b""))
        self.assertEqual(("0", False), (check["actual"], check["passed"]))

    def test_another_client_error_does_not_prove_a_size_limit(self):
        check = self.scenario(self.serve(REJECTION.replace(b"413 Request Entity Too Large", b"422 Unprocessable Entity")))
        self.assertFalse(check["passed"])


if __name__ == "__main__":
    unittest.main()
