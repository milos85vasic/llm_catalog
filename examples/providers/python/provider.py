#!/usr/bin/env python3
"""A catalogue provider written in Python, in the standard library only.

This file is the proof that the out-of-process provider protocol is language
independent rather than a claim about it: it speaks the same newline-delimited
JSON protocol as the Go reference host in ``pkg/plugin/server.go``, over the same
kind of Unix socket, and passes the same conformance suite
(``pkg/plugin``'s ``Suite``), driven from Go by ``conformance_test.go`` next to
this file.

It imports nothing outside the Python standard library on purpose, so CI cannot
fail because a package index was unreachable, and so a reader can see the whole
protocol implementation without leaving this file.

Usage:

    python3 provider.py /path/to/provider.sock

The process serves until it receives SIGINT or SIGTERM. It prints one ``ready``
line on stdout once the socket is listening; a supervisor that wants proof of
readiness should still poll ``health`` over the protocol, because a listening
socket only proves the process reached ``bind``.

What it implements:

  describe  the manifest: id, name, version, kind, capabilities, protocol version
  health    a fixed healthy answer; this provider has no upstream to be sick about
  search    a small, obviously synthetic catalogue, matched by id or title
  details   the full record for one entry of that catalogue, or a definitive
            ``not_found``

``availability`` and ``artwork`` are deliberately *not* declared, so the
capability gate is exercised rather than assumed: a caller that asks for them
gets an ``unsupported`` protocol error, and a client must refuse to claim them
from the manifest alone. Adding either is one line in ``CAPABILITIES`` plus a
handler in ``_dispatch``.

The catalogue is a fixture, not data. Every title says "Synthetic" and every URL
uses the reserved ``.invalid`` TLD, so nobody can mistake these records for real
films or fetch them.
"""

import contextlib
import json
import os
import signal
import socket
import stat
import sys
import threading

# --- protocol constants ----------------------------------------------------
#
# These are the wire contract. They are repeated here rather than imported
# because a provider in another language has no way to import the Go package --
# which is exactly the point of the exercise.

PROTOCOL_VERSION = "llm-catalog.provider.v1"

#: Largest single request or response line accepted, including its newline.
#: A longer line is a protocol violation: newline framing has no length prefix,
#: so a peer that buffered past this cap could be made to allocate without bound.
MAX_LINE_BYTES = 1024 * 1024

#: Read buffer size for the bounded line reader.
_READ_CHUNK = 65536

CODE_INVALID_REQUEST = "invalid_request"
CODE_UNKNOWN_METHOD = "unknown_method"
CODE_PROTOCOL_VIOLATION = "protocol_violation"
CODE_NOT_FOUND = "not_found"
CODE_UNSUPPORTED = "unsupported"
CODE_INTERNAL = "internal"

# --- this provider's identity ----------------------------------------------

PROVIDER_ID = "python-reference"
PROVIDER_NAME = "Python Reference Provider"
PROVIDER_VERSION = "1.0.0"
PROVIDER_KIND = "metadata"
CAPABILITIES = ["search", "details"]

#: Methods that carry a capability. Asking for one this manifest does not
#: declare is an ``unsupported`` error, not an ``unknown_method`` error.
CAPABILITY_METHODS = ("search", "details", "availability", "artwork")

MANIFEST = {
    "id": PROVIDER_ID,
    "name": PROVIDER_NAME,
    "version": PROVIDER_VERSION,
    "kind": PROVIDER_KIND,
    "capabilities": CAPABILITIES,
    "protocol": PROTOCOL_VERSION,
}

HEALTH_REASON = "synthetic in-process catalogue; this provider makes no network calls"

# --- the synthetic catalogue ----------------------------------------------

CATALOGUE = [
    {
        "title": "Synthetic Feature Alpha",
        "year": 2001,
        "tmdb_id": 900001,
        "imdb_id": "tt9900001",
        "overview": "Synthetic record from the Python reference provider. Not a real film: "
        "this entry exists so the search and details methods have something to return.",
        "runtime": 101,
        "genres": ["Synthetic"],
        "rating": 1.0,
        "poster_url": "https://example.invalid/poster/900001.jpg",
        "backdrop_url": "https://example.invalid/backdrop/900001.jpg",
    },
    {
        "title": "Synthetic Feature Beta",
        "year": 2004,
        "tmdb_id": 900002,
        "imdb_id": "tt9900002",
        "overview": "Synthetic record from the Python reference provider. Not a real film: "
        "this entry makes a title query return more than one candidate.",
        "runtime": 102,
        "genres": ["Synthetic", "Placeholder"],
        "rating": 2.0,
        "poster_url": "https://example.invalid/poster/900002.jpg",
        "backdrop_url": "https://example.invalid/backdrop/900002.jpg",
    },
    {
        "title": "Synthetic Feature Gamma",
        "year": 2007,
        "tmdb_id": 900003,
        "imdb_id": "tt9900003",
        "overview": "Synthetic record from the Python reference provider. Not a real film: "
        "this entry is reachable only through a full-title or id lookup.",
        "runtime": 103,
        "genres": ["Synthetic"],
        "rating": 3.0,
        "poster_url": "https://example.invalid/poster/900003.jpg",
        "backdrop_url": "https://example.invalid/backdrop/900003.jpg",
    },
]


# --- framing ---------------------------------------------------------------


class FrameViolation(Exception):
    """The peer broke the framing rules, so the connection can no longer be trusted.

    Raised for a line longer than ``MAX_LINE_BYTES`` and for a stream that ends in
    the middle of a line: in both cases there is no way to know where the next
    request begins, which is why the caller answers once with
    ``protocol_violation`` and closes the connection.
    """


class BadRequest(Exception):
    """A request that parsed but cannot be honoured: the caller gets ``invalid_request``."""


class LineReader:
    """Reads newline-terminated lines from a socket, refusing to buffer past the cap.

    This is the Python equivalent of the Go host's ``readBoundedLine``. The
    important property is that memory stays bounded by the cap even when a peer
    sends a line without a terminator: the reader stops as soon as the cap is
    crossed instead of reading to EOF first.

    The cap is inclusive of the terminating newline, so a line of exactly
    ``MAX_LINE_BYTES - 1`` payload bytes plus its newline is accepted and one
    byte more is a violation.
    """

    def __init__(self, sock, limit=MAX_LINE_BYTES):
        self._sock = sock
        self._limit = limit
        self._buffer = b""
        self._at_eof = False

    def next_line(self):
        """Return the next line without its terminator, or None at a clean end of stream.

        Raises ``FrameViolation`` on an over-cap line or on a truncated final line.
        """
        while True:
            index = self._buffer.find(b"\n")
            if index >= 0:
                line = self._buffer[:index]
                self._buffer = self._buffer[index + 1:]
                if len(line) + 1 > self._limit:
                    raise FrameViolation(
                        f"request line of at least {len(line) + 1} bytes exceeds "
                        f"the {self._limit} byte cap"
                    )
                # Accommodate a peer that sends CRLF without loosening the frame.
                if line.endswith(b"\r"):
                    line = line[:-1]
                return line

            # No newline yet. If the buffer has already reached the cap then any
            # completion, even a single newline, would break it, so stop reading
            # now rather than buffer more.
            if len(self._buffer) + 1 > self._limit:
                raise FrameViolation(
                    f"request line exceeds the {self._limit} byte cap"
                )

            if self._at_eof:
                raise FrameViolation(
                    "connection closed after "
                    f"{len(self._buffer)} bytes without a terminating newline"
                )

            chunk = self._sock.recv(_READ_CHUNK)
            if not chunk:
                self._at_eof = True
                if not self._buffer:
                    return None
                continue
            self._buffer += chunk


def _encode(response):
    """Render one response as a single framed line.

    A response that cannot be encoded, or that would break the line cap, is
    replaced by an ``internal`` error rather than being sent oversized: a peer
    must never be handed a line it is required to reject.
    """
    request_id = response.get("id", 0) if isinstance(response, dict) else 0
    try:
        payload = json.dumps(
            response, separators=(",", ":"), ensure_ascii=True, allow_nan=False
        ).encode("utf-8")
    except (TypeError, ValueError) as exc:
        payload = json.dumps(
            error_response(
                request_id, CODE_INTERNAL, f"response cannot be encoded: {exc}"
            ),
            separators=(",", ":"),
            ensure_ascii=True,
        ).encode("utf-8")
    if len(payload) + 1 > MAX_LINE_BYTES:
        payload = json.dumps(
            error_response(
                request_id,
                CODE_INTERNAL,
                f"response of {len(payload) + 1} bytes exceeds "
                f"the {MAX_LINE_BYTES} byte line cap",
            ),
            separators=(",", ":"),
            ensure_ascii=True,
        ).encode("utf-8")
    return payload + b"\n"


def result_response(request_id, result):
    """Build a success response."""
    return {"id": request_id, "result": result}


def error_response(request_id, code, message):
    """Build an error response. Exactly one of result and error is ever present."""
    return {"id": request_id, "error": {"code": code, "message": message}}


# --- request validation ----------------------------------------------------


def _as_object(value, path):
    """Coerce an optional JSON object field, rejecting a wrong type.

    ``null`` and an absent field both mean "no params", which is how the Go host
    treats them: the params envelope member is optional.
    """
    if value is None:
        return {}
    if not isinstance(value, dict):
        raise BadRequest(f"{path} must be a JSON object")
    return value


def _str_field(obj, key, path):
    value = obj.get(key)
    if value is None:
        return ""
    if not isinstance(value, str):
        raise BadRequest(f"{path}.{key} must be a string")
    return value


def _int_field(obj, key, path):
    value = obj.get(key)
    if value is None:
        return 0
    # bool is an int subclass in Python; a JSON true is not an id.
    if isinstance(value, bool) or not isinstance(value, int):
        raise BadRequest(f"{path}.{key} must be an integer")
    return value


def _query_from(params):
    """Decode the search params body into a plain dict of query fields."""
    obj = _as_object(params, "params")
    query = _as_object(obj.get("query"), "params.query")
    return {
        "title": _str_field(query, "title", "params.query"),
        "year": _int_field(query, "year", "params.query"),
        "imdb_id": _str_field(query, "imdb_id", "params.query"),
        "tmdb_id": _int_field(query, "tmdb_id", "params.query"),
    }


def _ref_from(params):
    """Decode the details/availability/artwork params body into a plain dict of ref fields."""
    obj = _as_object(params, "params")
    ref = _as_object(obj.get("ref"), "params.ref")
    return {
        "tmdb_id": _int_field(ref, "tmdb_id", "params.ref"),
        "imdb_id": _str_field(ref, "imdb_id", "params.ref"),
        "simkl_id": _int_field(ref, "simkl_id", "params.ref"),
        "trakt_id": _int_field(ref, "trakt_id", "params.ref"),
        "watchmode_id": _int_field(ref, "watchmode_id", "params.ref"),
        "title": _str_field(ref, "title", "params.ref"),
        "year": _int_field(ref, "year", "params.ref"),
    }


def _query_identifies(query):
    """A search with no title and no id has no answer, so it is rejected instead of matching all."""
    return bool(query["title"]) or query["tmdb_id"] != 0 or query["imdb_id"] != ""


def _ref_identifies(ref):
    """A details call with no id and no title can only produce a fabricated answer."""
    return (
        ref["tmdb_id"] != 0
        or ref["imdb_id"] != ""
        or ref["simkl_id"] != 0
        or ref["trakt_id"] != 0
        or ref["watchmode_id"] != 0
        or ref["title"] != ""
    )


def _describe_ref(ref):
    """Render a ref for an error message, the way the Go host does."""
    if ref["tmdb_id"] != 0:
        return f"tmdb_id={ref['tmdb_id']}"
    if ref["imdb_id"] != "":
        return f"imdb_id={ref['imdb_id']}"
    if ref["title"] != "":
        return f"title={ref['title']!r} year={ref['year']}"
    return "an empty ref"


# --- the catalogue, behind search and details ------------------------------


def _candidate(film, score):
    return {
        "provider_id": PROVIDER_ID,
        "provider_name": PROVIDER_NAME,
        "title": film["title"],
        "year": film["year"],
        "tmdb_id": film["tmdb_id"],
        "imdb_id": film["imdb_id"],
        "overview": film["overview"],
        "poster_url": film["poster_url"],
        "score": score,
    }


def _search(query):
    """Match the synthetic catalogue by id, or by title, and return every hit with a score.

    An unanswerable query returns an empty list, not an error: "I have no film
    called that" is a definitive answer, and reporting it as a failure would make
    a caller retry a provider that already answered.
    """
    wanted = query["title"].strip().lower()
    results = []
    for film in CATALOGUE:
        if query["tmdb_id"] != 0:
            score = 1.0 if query["tmdb_id"] == film["tmdb_id"] else 0.0
        elif query["imdb_id"] != "":
            score = 1.0 if query["imdb_id"] == film["imdb_id"] else 0.0
        elif wanted == "":
            continue
        else:
            # A stated year that contradicts the entry excludes it, so two films
            # with a similar title are never conflated.
            if query["year"] != 0 and query["year"] != film["year"]:
                continue
            title = film["title"].lower()
            if title == wanted:
                score = 1.0
            elif title.startswith(wanted):
                score = 0.75
            elif wanted in title:
                score = 0.5
            else:
                score = 0.0
        if score > 0:
            results.append(_candidate(film, score))
    return results


def _record(film):
    """Project one catalogue entry onto the details result body."""
    return {
        "title": film["title"],
        "year": film["year"],
        "overview": film["overview"],
        "runtime": film["runtime"],
        "genres": film["genres"],
        "tmdb_id": film["tmdb_id"],
        "imdb_id": film["imdb_id"],
        "poster_url": film["poster_url"],
        "backdrop_url": film["backdrop_url"],
        "rating": film["rating"],
    }


def _lookup(ref):
    """Resolve a ref against the catalogue by id, or by an exact title.

    Returns the matching entry, or None. It never guesses between two entries:
    a title that matches more than one film (with the year given, if any) is a
    no-match, because picking one would fabricate a resolution.
    """
    if ref["tmdb_id"] != 0:
        for film in CATALOGUE:
            if film["tmdb_id"] == ref["tmdb_id"]:
                return film
        return None
    if ref["imdb_id"] != "":
        for film in CATALOGUE:
            if film["imdb_id"] == ref["imdb_id"]:
                return film
        return None
    if ref["title"] != "":
        wanted = ref["title"].strip().lower()
        matches = [
            film
            for film in CATALOGUE
            if film["title"].lower() == wanted
            and (ref["year"] == 0 or ref["year"] == film["year"])
        ]
        if len(matches) == 1:
            return matches[0]
    return None


# --- dispatch --------------------------------------------------------------


def _dispatch(request_id, method, params):
    """Route one parsed request to its handler and return the response object."""
    if method == "describe":
        # No capability and no params: a caller cannot even name this provider
        # without the manifest, so describe must always be answerable.
        return result_response(request_id, MANIFEST)

    if method == "health":
        # Also capability-free: an unhealthy provider must still be able to say why.
        return result_response(request_id, {"state": "healthy", "reason": HEALTH_REASON})

    if method in CAPABILITY_METHODS:
        # Capability before params, deliberately: a caller that asks for work
        # this provider never promised should be told exactly that rather than
        # being given a complaint about the shape of its arguments.
        if method not in CAPABILITIES:
            return error_response(
                request_id,
                CODE_UNSUPPORTED,
                f'provider "{PROVIDER_ID}" does not declare capability "{method}"',
            )

        if method == "search":
            query = _query_from(params)
            if not _query_identifies(query):
                raise BadRequest("params.query needs a title, tmdb_id or imdb_id")
            return result_response(request_id, {"candidates": _search(query)})

        if method == "details":
            ref = _ref_from(params)
            if not _ref_identifies(ref):
                raise BadRequest(
                    "params.ref needs at least one identifier or a title"
                )
            film = _lookup(ref)
            if film is None:
                return error_response(
                    request_id,
                    CODE_NOT_FOUND,
                    f"{PROVIDER_ID} has no record for {_describe_ref(ref)}",
                )
            return result_response(request_id, {"record": _record(film)})

        # Unreachable while CAPABILITIES and these handlers agree; an internal
        # error is the honest answer if a future edit ever lets them diverge.
        return error_response(
            request_id,
            CODE_INTERNAL,
            f'capability "{method}" is declared but has no handler',
        )

    # Unknown methods are refused with a named code, never with an empty result:
    # a caller must not mistake "this provider does not know that method" for
    # "this provider found nothing".
    return error_response(
        request_id, CODE_UNKNOWN_METHOD, f"unknown method {method!r}"
    )


def handle_request(line):
    """Parse one request line and return the response object for it.

    A line that does not parse is answered with id 0: the id cannot be trusted
    from a line that never parsed, and echoing a guess would defeat the
    id-matching rule callers rely on to detect a desynchronised peer.
    """
    try:
        request = json.loads(line.decode("utf-8"))
    except (UnicodeDecodeError, ValueError) as exc:
        return error_response(
            0, CODE_INVALID_REQUEST, f"request is not valid JSON: {exc}"
        )

    if not isinstance(request, dict):
        return error_response(0, CODE_INVALID_REQUEST, "request must be a JSON object")

    request_id = request.get("id")
    if isinstance(request_id, bool) or not isinstance(request_id, int) or request_id < 0:
        return error_response(
            0, CODE_INVALID_REQUEST, "request id must be a non-negative integer"
        )

    # The protocol string is repeated on every request rather than negotiated
    # once, so talking to the wrong socket is caught on the first call.
    protocol = request.get("protocol")
    if protocol != PROTOCOL_VERSION:
        return error_response(
            request_id,
            CODE_INVALID_REQUEST,
            f"unsupported protocol {protocol!r}, expected {PROTOCOL_VERSION!r}",
        )

    method = request.get("method")
    if method is not None and not isinstance(method, str):
        return error_response(
            request_id, CODE_INVALID_REQUEST, "method must be a string"
        )

    try:
        return _dispatch(request_id, method, request.get("params"))
    except BadRequest as exc:
        return error_response(request_id, CODE_INVALID_REQUEST, str(exc))
    except Exception as exc:  # noqa: BLE001 - the Go host recovers panics the same way
        # One bad call must not take the process, and therefore every other
        # in-flight request, down with it.
        return error_response(
            request_id,
            CODE_INTERNAL,
            f"provider failed: {type(exc).__name__}: {exc}",
        )


# --- the server ------------------------------------------------------------


class ProviderServer:
    """A Unix-socket server that answers the provider protocol on every connection.

    Connections are handled on their own threads, so a peer that connects and
    then says nothing cannot delay anybody else -- the same isolation the Go
    reference host gets from one goroutine per connection.
    """

    def __init__(self, socket_path):
        self.socket_path = socket_path
        self._listener = None
        self._stop = threading.Event()
        self._lock = threading.Lock()
        self._connections = set()
        self._threads = []

    def bind(self):
        """Create and bind the socket, replacing a stale socket file but nothing else."""
        self._remove_stale_socket()
        listener = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        try:
            listener.bind(self.socket_path)
            listener.listen(128)
        except OSError:
            listener.close()
            raise
        self._listener = listener
        return listener

    def _remove_stale_socket(self):
        """Remove a leftover socket file from a previous run.

        Only a socket is removed: if the configured path is some other kind of
        file, that is a misconfiguration and deleting it would destroy data
        nobody asked us to touch.
        """
        try:
            mode = os.stat(self.socket_path).st_mode
        except FileNotFoundError:
            return
        if not stat.S_ISSOCK(mode):
            raise RuntimeError(
                f"{self.socket_path} exists and is not a socket; refusing to remove it"
            )
        # The socket may have been removed between the stat above and this call by
        # whatever left it behind; that race is the outcome we wanted anyway.
        try:
            os.unlink(self.socket_path)
        except FileNotFoundError:
            return

    def serve_forever(self):
        """Accept connections until ``shutdown`` is called."""
        listener = self._listener
        if listener is None:
            raise RuntimeError("serve_forever called before bind")
        while not self._stop.is_set():
            try:
                conn, _ = listener.accept()
            except OSError:
                if self._stop.is_set():
                    return
                raise
            thread = threading.Thread(target=self._handle_connection, args=(conn,))
            thread.daemon = True
            with self._lock:
                self._connections.add(conn)
                self._threads.append(thread)
            thread.start()

    def shutdown(self):
        """Stop accepting, close open connections, and wait briefly for handlers."""
        self._stop.set()
        listener = self._listener
        if listener is not None:
            with contextlib.suppress(OSError):
                listener.close()
        with self._lock:
            connections = list(self._connections)
            threads = list(self._threads)
        for conn in connections:
            with contextlib.suppress(OSError):
                conn.close()
        for thread in threads:
            thread.join(timeout=5)

    def _handle_connection(self, conn):
        """Answer requests on one connection until the peer closes it or breaks the framing."""
        try:
            reader = LineReader(conn)
            while not self._stop.is_set():
                try:
                    line = reader.next_line()
                except FrameViolation as exc:
                    # The request id is unknown from a stream that cannot be
                    # framed, so the answer carries id 0 and the connection ends:
                    # there is no way to know where the next request starts.
                    self._send(
                        conn,
                        error_response(0, CODE_PROTOCOL_VIOLATION, str(exc)),
                    )
                    self._drain(conn)
                    return
                except OSError:
                    return

                if line is None:
                    return

                if not line.strip():
                    if not self._send(
                        conn,
                        error_response(0, CODE_INVALID_REQUEST, "empty request line"),
                    ):
                        return
                    continue

                if not self._send(conn, handle_request(line)):
                    return
        finally:
            with contextlib.suppress(OSError):
                conn.close()
            with self._lock:
                self._connections.discard(conn)

    @staticmethod
    def _send(conn, response):
        """Write one framed response. Returns False when the connection is gone."""
        try:
            conn.sendall(_encode(response))
            return True
        except OSError:
            return False

    @staticmethod
    def _drain(conn):
        """Read and discard whatever the peer already sent, then let the caller close.

        After a framing violation the peer may still be blocked writing the rest
        of its over-cap line. Reading it before closing means the peer receives
        the violation answer instead of a connection reset that would hide it.
        The read is bounded in both size and time.
        """
        try:
            conn.settimeout(1.0)
            drained = 0
            while drained < 4 * MAX_LINE_BYTES:
                chunk = conn.recv(_READ_CHUNK)
                if not chunk:
                    return
                drained += len(chunk)
        except OSError:
            return


def main(argv):
    if len(argv) != 2:
        sys.stderr.write(
            f"usage: {os.path.basename(argv[0])} <socket-path>\n"
            "  Serves the llm-catalog provider protocol on a Unix socket.\n"
        )
        return 2

    socket_path = argv[1]
    server = ProviderServer(socket_path)

    def stop(_signum, _frame):
        server.shutdown()

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)

    try:
        server.bind()
    except OSError as exc:
        sys.stderr.write(
            f"provider: cannot listen on {socket_path}: {exc}\n"
        )
        return 1

    # A supervisor may wait for this line, but it is not proof of readiness:
    # the only proof is answering a health request over the protocol.
    sys.stdout.write(f"ready {socket_path}\n")
    sys.stdout.flush()

    try:
        server.serve_forever()
    finally:
        server.shutdown()
        with contextlib.suppress(OSError):
            os.unlink(socket_path)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
