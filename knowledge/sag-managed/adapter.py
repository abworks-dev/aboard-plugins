"""Typed fast retrieval with exact, Host-scoped source verification.

This is an adapter library, not a Host SDK or a service supervisor. The Host
owns authorization, staging, generation checks and revalidation on delivery.
"""

from dataclasses import dataclass
from hashlib import sha256
from http.client import HTTPConnection
import json
import ntpath
import os
from pathlib import Path
import re
from typing import Mapping


VERSION = "1.0.5"
MAX_RESPONSE_BYTES = 512 * 1024
MAX_REQUEST_BYTES = 32 * 1024
SHA256 = re.compile(r"[0-9a-f]{64}\Z")


class SagError(RuntimeError):
    """The service or its response could not satisfy the request."""


@dataclass(frozen=True)
class Snapshot:
    source_id: str
    content_version: str
    sha256: str


@dataclass(frozen=True)
class Passage:
    source_id: str
    content_version: str
    filename: str
    start_line: int
    end_line: int
    content: str


@dataclass(frozen=True)
class SearchResult:
    request_id: str
    elapsed_ms: int
    passages: tuple[Passage, ...]
    truncated: bool


@dataclass(frozen=True)
class Status:
    api_healthy: bool
    index_ready: bool
    indexed_files: int


@dataclass(frozen=True)
class Scope:
    """A canonical, Host-authorized directory and its allowed snapshots."""

    root: Path
    sources: Mapping[str, Snapshot]


class SagClient:
    """Only loopback HTTP, fast mode, and the single staged directory."""

    def __init__(self, port: int, bearer: str, *, timeout: float = 5.0):
        if type(port) is not int or not 1 <= port <= 65535:
            raise ValueError("invalid SAG port")
        if (not bearer or not bearer.isascii() or not bearer.isprintable()
                or any(c.isspace() for c in bearer)):
            raise ValueError("invalid SAG bearer")
        if not 0 < timeout <= 31:
            raise ValueError("invalid SAG timeout")
        self._port = port
        self._bearer = bearer
        self._timeout = timeout

    def status(self, scope: Scope) -> Status:
        root, _ = _scope_files(scope)
        body = self._request("GET", "/v1/status")
        api, roots = body.get("api"), body.get("roots")
        if (body.get("version") != VERSION or not isinstance(api, dict)
                or not isinstance(roots, list)):
            raise SagError("invalid SAG status or version")
        if any(type(api.get(field)) is not bool for field in ("enabled", "running")):
            raise SagError("invalid SAG API status flags")
        healthy = api["enabled"] and api["running"]
        matches = []
        for entry in roots:
            if (not isinstance(entry, dict) or not isinstance(entry.get("path"), str)
                    or type(entry.get("indexed_files")) is not int or entry["indexed_files"] < 0
                    or not isinstance(entry.get("status"), str)):
                raise SagError("invalid SAG root status")
            if _same_path(entry["path"], root):
                matches.append(entry)
        if len(matches) > 1:
            raise SagError("duplicate SAG index status")
        if not matches:
            return Status(healthy, False, 0)
        entry = matches[0]
        ready = entry["status"] == "ready" and entry["indexed_files"] == len(scope.sources)
        return Status(healthy, ready, entry["indexed_files"])

    def search(self, scope: Scope, query: str, *, limit: int = 10) -> SearchResult:
        if not isinstance(query, str) or not query.strip() or len(query) > 2000:
            raise ValueError("SAG query must contain 1–2000 characters")
        if type(limit) is not int or not 1 <= limit <= 100:
            raise ValueError("SAG limit must be between 1 and 100")
        root, snapshots = _scope_files(scope)
        if not snapshots:
            raise SagError("SAG search requires a nonempty authorized scope")
        body = self._request("POST", "/v1/search", {
            "query": query,
            "mode": "fast",
            "paths": [str(root)],
            "limit": limit,
        })
        request_id = body.get("request_id")
        elapsed_ms = body.get("elapsed_ms")
        results = body.get("results")
        truncated = body.get("truncated")
        if (body.get("mode") != "fast" or not isinstance(request_id, str) or not request_id
                or type(elapsed_ms) is not int or elapsed_ms < 0
                or not isinstance(results, list) or len(results) > limit
                or type(truncated) is not bool):
            raise SagError("invalid SAG search response")
        passages = tuple(_passage(result, root, snapshots) for result in results)
        return SearchResult(request_id, elapsed_ms, passages, truncated)

    def _request(self, method: str, route: str, body: dict | None = None) -> dict:
        connection = HTTPConnection("127.0.0.1", self._port, timeout=self._timeout)
        headers = {"Authorization": f"Bearer {self._bearer}", "Accept": "application/json"}
        encoded = None
        if body is not None:
            headers["Content-Type"] = "application/json"
            encoded = json.dumps(body, ensure_ascii=False).encode("utf-8")
            if len(encoded) > MAX_REQUEST_BYTES:
                raise ValueError("SAG request exceeds the 32 KiB JSON budget")
        try:
            connection.request(method, route, body=encoded, headers=headers)
            response = connection.getresponse()
            if response.status != 200:
                raise SagError(f"SAG {route} failed with HTTP {response.status}")
            data = response.read(MAX_RESPONSE_BYTES + 1)
            if len(data) > MAX_RESPONSE_BYTES:
                raise SagError("SAG response exceeds the 512 KiB byte budget")
            parsed = json.loads(data)
        except (ValueError, OSError) as exc:
            raise SagError(f"SAG {route} did not return a valid response") from exc
        finally:
            connection.close()
        if not isinstance(parsed, dict):
            raise SagError("SAG returned a non-object response")
        return parsed


def _same_path(value: str, root: Path) -> bool:
    # Windows paths are case-insensitive, and separators may differ in JSON.
    return ntpath.normcase(_service_path(value)) == ntpath.normcase(str(root))


def _service_path(value: str) -> str:
    # Rust canonicalize returns verbatim drive paths (\\?\E:\...) to the API.
    # Strip only that representation, not any arbitrary path or namespace.
    if value.startswith("\\\\?\\UNC\\"):
        return "\\\\" + value[8:]
    if value.startswith("\\\\?\\") and len(value) >= 7 and value[5:7] == ":\\":
        return value[4:]
    return value


def _scope_files(scope: Scope) -> tuple[Path, dict[Path, Snapshot]]:
    root = scope.root
    if not root.is_absolute() or root.resolve(strict=True) != root or not root.is_dir():
        raise SagError("SAG scope requires a canonical directory")
    files = {}
    for filename, snapshot in scope.sources.items():
        if not isinstance(filename, str) or not isinstance(snapshot, Snapshot):
            raise SagError("SAG scope contains an unsupported snapshot")
        relative = Path(filename)
        if (not filename
                or relative.anchor or relative.as_posix() != filename or ".." in relative.parts
                or relative.suffix.lower() not in (".md", ".txt")
                or not snapshot.source_id or not snapshot.content_version
                or not isinstance(snapshot.sha256, str) or not SHA256.fullmatch(snapshot.sha256)):
            raise SagError("SAG scope contains an unsupported snapshot")
        target = root.joinpath(*relative.parts)
        try:
            resolved = target.resolve(strict=True)
        except OSError as exc:
            raise SagError("SAG scope is missing a snapshot file") from exc
        if resolved != target:
            raise SagError("SAG scope contains a link or non-canonical path")
        files[target] = snapshot
    observed = set()
    pending = [root]
    while pending:
        directory = pending.pop()
        with os.scandir(directory) as entries:
            for entry in entries:
                path = Path(entry.path)
                # Candidate is for trusted Windows-local code. Reject links and
                # junctions rather than following content outside the staging root.
                if (path.is_symlink() or getattr(entry, "is_junction", lambda: False)()
                        or path.resolve(strict=True) != path):
                    raise SagError("SAG scope contains a link or non-canonical path")
                if entry.is_dir(follow_symlinks=False):
                    pending.append(path)
                    continue
                # The released native indexer writes its extension controls to
                # <root>/.sagignore. It is service metadata, never a citation.
                # Only tolerate that exact root file, after link checks above.
                if path == root / ".sagignore" and entry.is_file(follow_symlinks=False):
                    continue
                if not entry.is_file(follow_symlinks=False) or path not in files:
                    raise SagError("SAG scope contains an unauthorized file")
                observed.add(path)
    if observed != set(files):
        raise SagError("SAG scope does not match its snapshot inventory")
    return root, files


def _passage(result: object, root: Path, snapshots: Mapping[Path, Snapshot]) -> Passage:
    if not isinstance(result, dict) or not isinstance(result.get("path"), str):
        raise SagError("invalid SAG passage path")
    path = Path(_service_path(result["path"]))
    snapshot = snapshots.get(path)
    if snapshot is None or path.resolve(strict=True) != path:
        raise SagError("SAG passage does not belong to the authorized snapshots")
    start, end, content = result.get("start_line"), result.get("end_line"), result.get("content")
    if type(start) is not int or type(end) is not int or not 1 <= start <= end or not isinstance(content, str):
        raise SagError("invalid SAG passage line range or content")
    if result.get("heading") is not None and not isinstance(result["heading"], str):
        raise SagError("invalid SAG passage heading")
    data = path.read_bytes()
    if sha256(data).hexdigest() != snapshot.sha256:
        raise SagError("SAG snapshot content changed")
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise SagError("SAG passage source is not UTF-8") from exc
    # SAG's passage lines are normalized to LF even when the staged file is CRLF.
    lines = text.replace("\r\n", "\n").split("\n")
    if lines[-1] == "":
        lines.pop()
    if end > len(lines) or content != "\n".join(lines[start - 1:end]):
        raise SagError("SAG passage does not match the supplied source lines")
    return Passage(snapshot.source_id, snapshot.content_version,
                   path.relative_to(root).as_posix(), start, end, content)
