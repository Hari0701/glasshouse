"""The Python intelligence service from docs/architecture.md: EstimateRows
and Feedback over HTTP, backed by `estimator.Estimator`. Stdlib-only
(`http.server`) — a toy service doesn't need a web framework dependency, and
this keeps `python3 intelligence/service.py` runnable with nothing to
install.

Per the architecture doc: "It is optional. If it is down, the Go planner
falls back to static statistics." This process is not in the critical path
of any query — it only ever *informs* the trace, never blocks it (Go-side
wiring is tracked in docs/roadmap.md as the next integration step).
"""

from __future__ import annotations

import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from estimator import Estimator, static_estimate


class Handler(BaseHTTPRequestHandler):
    estimator: Estimator  # set on the class by serve() below

    def _read_json(self) -> dict:
        length = int(self.headers.get("Content-Length", 0))
        raw = self.rfile.read(length) if length else b"{}"
        return json.loads(raw or b"{}")

    def _write_json(self, status: int, body: dict) -> None:
        payload = json.dumps(body).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def do_POST(self):  # noqa: N802 (BaseHTTPRequestHandler's naming convention)
        try:
            req = self._read_json()
            if self.path == "/estimate":
                table, column, value = req["table"], req["column"], req["value"]
                total_rows = req.get("total_rows")
                body = {"learned_estimate": self.estimator.estimate(table, column, value)}
                if total_rows is not None:
                    body["static_estimate"] = static_estimate(total_rows)
                self._write_json(200, body)
            elif self.path == "/feedback":
                self.estimator.observe(req["table"], req["column"], req["value"], req["actual_rows"])
                self._write_json(200, {"ok": True})
            elif self.path == "/health":
                self._write_json(200, {"ok": True})
            else:
                self._write_json(404, {"error": f"no such endpoint {self.path!r}"})
        except (KeyError, ValueError, TypeError) as e:
            self._write_json(400, {"error": str(e)})

    def do_GET(self):  # noqa: N802
        if self.path == "/health":
            self._write_json(200, {"ok": True})
        else:
            self._write_json(404, {"error": f"no such endpoint {self.path!r}"})

    def log_message(self, fmt, *args):  # quiet by default; uncomment to debug
        pass


def serve(host: str = "127.0.0.1", port: int = 8090) -> ThreadingHTTPServer:
    Handler.estimator = Estimator()
    server = ThreadingHTTPServer((host, port), Handler)
    return server


if __name__ == "__main__":
    import sys

    port = int(sys.argv[1]) if len(sys.argv) > 1 else 8090
    server = serve(port=port)
    print(f"glasshouse intelligence service listening on http://127.0.0.1:{port}")
    server.serve_forever()
