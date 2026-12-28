"""Tests for the local endpoint in front of headless Claude.

Run with: python3 -m unittest benchmarks.phase_a.test_claude_shim
"""

from __future__ import annotations

import http.client
import json
import unittest
from unittest import mock

from benchmarks.phase_a import claude_shim


class OnlyItsOwnClient(unittest.TestCase):
    def setUp(self):
        patcher = mock.patch.object(claude_shim.claude_cli, "complete", return_value=("ok", 0.0))
        self.complete = patcher.start()
        self.addCleanup(patcher.stop)
        self.server, _ = claude_shim.serve("a-model")
        self.port = self.server.server_address[1]
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)

    def post(self, headers: dict[str, str]) -> tuple[int, bytes]:
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        self.addCleanup(conn.close)
        body = json.dumps({"messages": [{"role": "user", "content": "hi"}]})
        conn.request("POST", "/v1/chat/completions", body, headers)
        resp = conn.getresponse()
        return resp.status, resp.read()

    def test_the_client_of_the_run_is_answered(self):
        for headers in ({}, {"Host": f"localhost:{self.port}"}, {"Origin": f"http://127.0.0.1:{self.port}"}):
            status, body = self.post(headers)
            self.assertEqual(status, 200, headers)
            self.assertEqual(json.loads(body)["choices"][0]["message"]["content"], "ok")

    def test_a_foreign_host_or_origin_is_refused(self):
        for headers in ({"Host": f"example.com:{self.port}"}, {"Host": "127.0.0.1:1"},
                        {"Origin": "https://example.com"}, {"Origin": "null"}):
            self.assertEqual(self.post(headers)[0], 403, headers)
        self.complete.assert_not_called()


if __name__ == "__main__":
    unittest.main()
