"""End-to-end test: a real HTTP server (via serve(), in a background thread
of THIS process — ThreadingHTTPServer, not a subprocess, but genuine real
sockets and real JSON over real HTTP, not an in-process function call
pretending to be a request), hit with real urllib requests. Mirrors the
spirit of server/client_test.go's "spawn the real thing, talk to it for
real" standard.
"""

import json
import threading
import unittest
import urllib.request

from service import serve


class TestServiceEndToEnd(unittest.TestCase):
    def setUp(self):
        self.server = serve(port=0)  # port 0 = let the OS pick a free one
        self.port = self.server.server_address[1]
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def tearDown(self):
        self.server.shutdown()
        self.thread.join(timeout=5)

    def _post(self, path: str, body: dict) -> tuple[int, dict]:
        data = json.dumps(body).encode("utf-8")
        req = urllib.request.Request(
            f"http://127.0.0.1:{self.port}{path}", data=data, headers={"Content-Type": "application/json"}
        )
        try:
            with urllib.request.urlopen(req) as resp:
                return resp.status, json.loads(resp.read())
        except urllib.error.HTTPError as e:
            with e:
                return e.code, json.loads(e.read())

    def test_health(self):
        status, body = self._post("/health", {})
        self.assertEqual(status, 200)
        self.assertEqual(body, {"ok": True})

    def test_estimate_before_any_feedback_is_zero(self):
        status, body = self._post("/estimate", {"table": "accounts", "column": "status", "value": "active"})
        self.assertEqual(status, 200)
        self.assertEqual(body["learned_estimate"], 0.0)

    def test_feedback_then_estimate_reflects_it(self):
        status, body = self._post(
            "/feedback", {"table": "accounts", "column": "status", "value": "active", "actual_rows": 777}
        )
        self.assertEqual(status, 200)
        self.assertTrue(body["ok"])

        status, body = self._post("/estimate", {"table": "accounts", "column": "status", "value": "active"})
        self.assertEqual(status, 200)
        self.assertEqual(body["learned_estimate"], 777.0)

    def test_estimate_includes_static_baseline_when_total_rows_given(self):
        status, body = self._post(
            "/estimate",
            {"table": "accounts", "column": "status", "value": "active", "total_rows": 1000},
        )
        self.assertEqual(status, 200)
        self.assertEqual(body["static_estimate"], 100.0)  # 10% default selectivity

    def test_malformed_request_returns_400_not_a_crash(self):
        status, body = self._post("/estimate", {"table": "accounts"})  # missing column/value
        self.assertEqual(status, 400)
        self.assertIn("error", body)

    def test_unknown_path_returns_404(self):
        status, body = self._post("/nope", {})
        self.assertEqual(status, 404)


if __name__ == "__main__":
    unittest.main()
