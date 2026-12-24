from dataclasses import replace
from hashlib import sha256
import json
from pathlib import Path
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import adapter
from adapter import Passage, SagClient, SagError, Scope, Snapshot


class Reply:
    def __init__(self, status=200, body=None):
        self.status = status
        self.data = json.dumps(body if body is not None else {}).encode("utf-8")

    def read(self, limit):
        return self.data[:limit]


class Connection:
    reply = Reply()
    calls = []

    def __init__(self, host, port, timeout):
        self.host, self.port, self.timeout = host, port, timeout
        self.closed = False

    def request(self, method, route, body=None, headers=None):
        self.calls.append((self.host, self.port, method, route, headers,
                           json.loads(body) if body else None))

    def getresponse(self):
        return self.reply

    def close(self):
        self.closed = True


class AdapterTests(unittest.TestCase):
    def setUp(self):
        self.temp = TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        self.doc = self.root / "guide.md"
        self.data = "# Fixture guide\r\n\r\nApricot lighthouse 中文.\r\n".encode("utf-8")
        self.doc.write_bytes(self.data)
        self.scope = Scope(self.root, {"guide.md": Snapshot("fixture-source", "v1", sha256(self.data).hexdigest())})
        self.client = SagClient(38123, "fixture-bearer", timeout=2)
        Connection.calls = []
        Connection.reply = Reply()
        patcher = patch.object(adapter, "HTTPConnection", Connection)
        patcher.start()
        self.addCleanup(patcher.stop)

    def status_reply(self, **overrides):
        root = {"path": str(self.root), "status": "ready", "indexed_files": 1}
        root.update(overrides)
        Connection.reply = Reply(body={"version": "1.0.5", "api": {"enabled": True, "running": True}, "roots": [root]})

    def search_reply(self, results=None, **overrides):
        body = {"request_id": "fixture-request", "mode": "fast", "elapsed_ms": 4,
                "results": results if results is not None else [
                    {"path": str(self.doc), "heading": "Fixture guide", "start_line": 3,
                     "end_line": 3, "content": "Apricot lighthouse 中文."}],
                "truncated": False}
        body.update(overrides)
        Connection.reply = Reply(body=body)

    def test_status_requires_api_and_index_readiness(self):
        self.status_reply()
        self.assertEqual(self.client.status(self.scope), adapter.Status(True, True, 1))
        self.assertEqual(Connection.calls[-1][:4], ("127.0.0.1", 38123, "GET", "/v1/status"))
        self.assertEqual(Connection.calls[-1][4]["Authorization"], "Bearer fixture-bearer")
        self.status_reply(indexed_files=0)
        self.assertEqual(self.client.status(self.scope), adapter.Status(True, False, 0))
        self.status_reply(status="indexing")
        self.assertEqual(self.client.status(self.scope), adapter.Status(True, False, 1))
        Connection.reply = Reply(body={"version": "1.0.5", "api": {"enabled": True, "running": True}, "roots": []})
        self.assertEqual(self.client.status(self.scope), adapter.Status(True, False, 0))

    def test_windows_verbatim_service_paths_match_only_that_directory(self):
        self.status_reply(path="\\\\?\\" + str(self.root))
        self.assertEqual(self.client.status(self.scope), adapter.Status(True, True, 1))
        self.status_reply(path="\\\\?\\" + str(self.root) + "-other")
        self.assertEqual(self.client.status(self.scope), adapter.Status(True, False, 0))

    def test_status_rejects_wrong_version_and_invalid_shapes(self):
        for version in ("1.0.4", None, 105):
            self.status_reply()
            Connection.reply.data = json.dumps({"version": version, "api": {"enabled": True, "running": True}, "roots": []}).encode()
            with self.assertRaises(SagError):
                self.client.status(self.scope)
        for bad in ({"indexed_files": True}, {"indexed_files": -1}, {"status": None}, {"path": None}):
            self.status_reply(**bad)
            with self.assertRaises(SagError):
                self.client.status(self.scope)

    def test_fast_search_pins_mode_scope_limit_and_bearer(self):
        self.search_reply()
        result = self.client.search(self.scope, "Apricot", limit=7)
        host, port, method, route, headers, sent = Connection.calls[-1]
        self.assertEqual((host, port, method, route), ("127.0.0.1", 38123, "POST", "/v1/search"))
        self.assertEqual(headers["Authorization"], "Bearer fixture-bearer")
        self.assertEqual(sent, {"query": "Apricot", "mode": "fast", "paths": [str(self.root)], "limit": 7})
        self.assertEqual(result, adapter.SearchResult("fixture-request", 4, (
            Passage("fixture-source", "v1", "guide.md", 3, 3, "Apricot lighthouse 中文."),
        ), False))

    def test_no_match_is_not_truncation(self):
        self.search_reply(results=[])
        self.assertEqual(self.client.search(self.scope, "absent").passages, ())

    def test_reported_truncation_is_preserved(self):
        self.search_reply(truncated=True)
        self.assertTrue(self.client.search(self.scope, "Apricot").truncated)

    def test_response_mode_must_be_fast(self):
        for mode in ("deep", None, "FAST"):
            self.search_reply(mode=mode)
            with self.assertRaises(SagError):
                self.client.search(self.scope, "Apricot")

    def test_invalid_limits_and_queries(self):
        for query in ("", "  \n", None, "x" * 2001, 3):
            with self.assertRaises(ValueError):
                self.client.search(self.scope, query)
        for limit in (0, 101, True, "10", None):
            with self.assertRaises(ValueError):
                self.client.search(self.scope, "Apricot", limit=limit)
        self.assertEqual(Connection.calls, [])

    def test_invalid_client_configuration(self):
        for port in (0, 65536, True, "38123"):
            with self.assertRaises(ValueError):
                SagClient(port, "fixture-bearer")
        for bearer in ("", "with space", "with\nnewline", "密钥", None):
            with self.assertRaises(ValueError):
                SagClient(38123, bearer)
        for timeout in (0, -1, 32, float("nan"), float("inf")):
            with self.assertRaises(ValueError):
                SagClient(38123, "fixture-bearer", timeout=timeout)

    def test_http_error_is_not_reported_as_no_match(self):
        for status in (400, 401, 403, 408, 500, 504):
            Connection.reply = Reply(status=status, body={"results": []})
            with self.assertRaisesRegex(SagError, f"HTTP {status}"):
                self.client.search(self.scope, "Apricot")

    def test_invalid_response_json_and_budget(self):
        for data in (b"{broken", b"[]", b"null", b" " * (512 * 1024 + 1)):
            Connection.reply = Reply()
            Connection.reply.data = data
            with self.assertRaises(SagError):
                self.client.search(self.scope, "Apricot")

    def test_missing_source_cannot_be_returned_as_citation(self):
        self.search_reply()
        self.doc.unlink()
        with self.assertRaises(SagError):
            self.client.search(self.scope, "Apricot")

    def test_extra_file_blocks_before_network(self):
        (self.root / "not-authorized.md").write_text("outside the Host snapshot", encoding="utf-8")
        self.search_reply()
        with self.assertRaises(SagError):
            self.client.search(self.scope, "Apricot")
        with self.assertRaises(SagError):
            self.client.status(self.scope)
        self.assertEqual(Connection.calls, [])

    def test_only_native_root_index_metadata_is_tolerated(self):
        self.status_reply()
        (self.root / ".sagignore").write_text("# native index options\n", encoding="utf-8")
        self.assertEqual(self.client.status(self.scope), adapter.Status(True, True, 1))
        nested = self.root / "section"
        nested.mkdir()
        (nested / ".sagignore").write_text("# not expected here\n", encoding="utf-8")
        with self.assertRaises(SagError):
            self.client.status(self.scope)
        (nested / ".sagignore").unlink()
        self.search_reply(results=[{"path": str(self.root / ".sagignore"), "start_line": 1,
                                     "end_line": 1, "content": "# native index options"}])
        with self.assertRaises(SagError):
            self.client.search(self.scope, "native")

    def test_modified_snapshot_is_rejected(self):
        self.search_reply()
        self.doc.write_text("# Fixture guide\n\nChanged after indexing.\n", encoding="utf-8")
        with self.assertRaisesRegex(SagError, "content changed"):
            self.client.search(self.scope, "Apricot")

    def test_wrong_line_or_content_is_rejected(self):
        for overrides in ({"start_line": 1}, {"end_line": 4}, {"start_line": 0},
                          {"start_line": True}, {"end_line": "3"}, {"content": "Apricot lighthouse"},
                          {"content": "Apricot lighthouse 中文.\n"}, {"content": "不同正文"}):
            result = {"path": str(self.doc), "heading": "Fixture guide", "start_line": 3,
                      "end_line": 3, "content": "Apricot lighthouse 中文."}
            result.update(overrides)
            self.search_reply(results=[result])
            with self.assertRaises(SagError):
                self.client.search(self.scope, "Apricot")

    def test_unauthorized_result_path_is_rejected_before_read(self):
        other = self.root.parent / "not-this-scope.md"
        for path in (str(other), "guide.md", str(self.doc) + ":$DATA"):
            self.search_reply(results=[{"path": path, "start_line": 3, "end_line": 3,
                                         "content": "Apricot lighthouse 中文."}])
            with self.assertRaises(SagError):
                self.client.search(self.scope, "Apricot")

    def test_snapshot_inventory_rejects_traversal_and_unknown_types(self):
        for name in ("../guide.md", "/guide.md", "a/../guide.md", "guide.json", "", ".\\guide.md"):
            with self.assertRaises(SagError):
                self.client.search(Scope(self.root, {name: self.scope.sources["guide.md"]}), "Apricot")
        self.assertEqual(Connection.calls, [])

    def test_snapshot_hash_and_identity_are_required(self):
        snapshot = self.scope.sources["guide.md"]
        for bad in (replace(snapshot, sha256="xyz"), replace(snapshot, source_id=""),
                    replace(snapshot, content_version="")):
            with self.assertRaises(SagError):
                self.client.search(Scope(self.root, {"guide.md": bad}), "Apricot")
        with self.assertRaises(SagError):
            self.client.search(Scope(self.root, {"guide.md": object()}), "Apricot")

    def test_empty_scope_never_falls_back_to_whole_library(self):
        with self.assertRaises(SagError):
            self.client.search(Scope(self.root, {}), "Apricot")
        self.assertEqual(Connection.calls, [])

    def test_relative_scope_is_rejected(self):
        with self.assertRaises(SagError):
            self.client.search(replace(self.scope, root=Path("relative")), "Apricot")

    def test_joined_passage_checks_every_line(self):
        body = {"path": str(self.doc), "heading": "Fixture guide", "start_line": 1,
                "end_line": 3, "content": "# Fixture guide\n\nApricot lighthouse 中文."}
        self.search_reply(results=[body])
        self.assertEqual(self.client.search(self.scope, "Apricot").passages[0].end_line, 3)

    def test_nested_filename_is_relative_in_provenance(self):
        self.doc.unlink()
        nested = self.root / "section"
        nested.mkdir()
        document = nested / "note.txt"
        data = "First\nApricot line\n".encode("utf-8")
        document.write_bytes(data)
        scope = Scope(self.root, {"section/note.txt": Snapshot("nested-id", "v2", sha256(data).hexdigest())})
        self.search_reply(results=[{"path": "\\\\?\\" + str(document), "start_line": 2, "end_line": 2,
                                     "content": "Apricot line"}])
        result = self.client.search(scope, "Apricot").passages[0]
        self.assertEqual((result.source_id, result.content_version, result.filename, result.start_line),
                         ("nested-id", "v2", "section/note.txt", 2))


if __name__ == "__main__":
    unittest.main()
