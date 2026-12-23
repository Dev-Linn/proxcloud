"""The rendered gateway in front of the store: the pinned HAProxy image, the pinned RustFS image, a current AWS
client on its default settings, and raw sockets for what no client sends.

Needs Docker, helm, openssl, PyYAML and boto3. Takes about 90 s (one test waits for the gateway's idle timeout).
"""

import base64
import io
import os
from pathlib import Path
import socket
import ssl
import subprocess
import tempfile
from threading import Thread
import time
import unittest
import zlib

import boto3
from boto3.s3.transfer import TransferConfig
from botocore.auth import S3SigV4Auth
from botocore.awsrequest import AWSRequest
from botocore.config import Config
from botocore.credentials import Credentials
from botocore.exceptions import BotoCoreError, ClientError
import yaml

CHART = Path(__file__).resolve().parents[1]
HAPROXY = yaml.safe_load((CHART / "values.yaml").read_text())["image"]
RUSTFS = yaml.safe_load((CHART.parents[1] / "platform/platform-bom.yaml").read_text())["images"]["rustfs"]
MAX = yaml.safe_load((CHART / "values.yaml").read_text())["s3"]["maxBodyBytes"]
HOST = "s3.example.invalid"
KEYS = Credentials("runtime-test", "runtime-test-secret")
NAME = f"pc-gateway-test-{os.getpid()}"
STREAMING = "STREAMING-UNSIGNED-PAYLOAD-TRAILER"
MiB = 1 << 20
PORTS = {}


def docker(*args, check=True):
    return subprocess.run(["docker", *args], check=check, text=True, stdout=subprocess.PIPE).stdout.strip()


def start_gateway(name, namespace, *network, **s3):
    values = {"enabled": True, "address": "192.0.2.10", "tlsSecretName": "gateway-tls",
              "s3": {"hostname": HOST, "tenantNamespace": namespace, "internalNamespace": "private-store",
                     "adminSources": ["192.0.2.0/24"], **s3}}
    docs = subprocess.run(["helm", "template", "sample", str(CHART), "-n", "services-gateway", "-f", "-"],
                          input=yaml.safe_dump(values), text=True, check=True, stdout=subprocess.PIPE).stdout
    config, = [d["data"]["haproxy.cfg"] for d in yaml.safe_load_all(docs) if d["kind"] == "ConfigMap"]
    (folder / name).mkdir()
    (folder / name / "haproxy.cfg").write_text(config)
    # As the chart's Deployment runs it: UID 10001, read-only, no capability.
    docker("run", "-d", "--rm", "--name", f"{NAME}-{name}", "--network", NAME, *network, "--user", "10001:10001",
           "--read-only", "--cap-drop", "ALL", "-p", "127.0.0.1::8443", "-v", f"{folder / name}:/etc/gateway/config:ro",
           "-v", f"{folder / 'tls'}:/etc/gateway/tls:ro",
           HAPROXY, "haproxy", "-W", "-db", "-f", "/etc/gateway/config/haproxy.cfg")
    PORTS[name] = int(docker("port", f"{NAME}-{name}", "8443/tcp").splitlines()[0].rsplit(":", 1)[1])


def client(gateway="gateway", **config):
    # Only the retries, the path style and the certificate are set: checksums and payload signing are the defaults.
    global target
    target = gateway
    return boto3.client("s3", endpoint_url=f"https://{HOST}", aws_access_key_id=KEYS.access_key,
                        aws_secret_access_key=KEYS.secret_key, region_name="us-east-1", verify=str(CA),
                        config=Config(retries={"total_max_attempts": 1}, s3={"addressing_style": "path"}, **config))


def resolve(host, port, *args, _real=socket.getaddrinfo, **kwargs):
    # The gateway takes its own name on port 443 alone, so the client keeps both and only the address changes.
    return _real("127.0.0.1", PORTS[target], *args, **kwargs) if host == HOST else _real(host, port, *args, **kwargs)


def setUpModule():
    global CA, folder
    unittest.addModuleCleanup(setattr, socket, "getaddrinfo", socket.getaddrinfo)
    socket.getaddrinfo = resolve
    temp = tempfile.TemporaryDirectory()
    unittest.addModuleCleanup(temp.cleanup)
    folder = Path(temp.name)
    folder.chmod(0o755)
    (folder / "tls").mkdir()
    CA = folder / "tls/server.pem"
    subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2", "-subj", f"/CN={HOST}",
                    "-addext", f"subjectAltName=DNS:{HOST}", "-keyout", f"{CA}.key", "-out", str(CA)],
                   check=True, stderr=subprocess.DEVNULL)
    Path(f"{CA}.key").chmod(0o644)
    docker("network", "create", NAME)
    unittest.addModuleCleanup(docker, "network", "rm", NAME, check=False)
    unittest.addModuleCleanup(docker, "rm", "-f", "-v", *(f"{NAME}-{n}" for n in ("store", "gateway", "limited", "stopping")), check=False)
    docker("run", "-d", "--rm", "--name", f"{NAME}-store", "--network", NAME,
           *(a for ns in ("objectstore-svc.tenant-store", "objectstore-internal-svc.private-store")
             for a in ("--network-alias", f"{ns}.svc.cluster.local")),
           "-e", f"RUSTFS_ACCESS_KEY={KEYS.access_key}", "-e", f"RUSTFS_SECRET_KEY={KEYS.secret_key}", RUSTFS)
    start_gateway("gateway", "tenant-store", requestsPerSecond=10000)
    for _ in range(60):
        try:
            client().create_bucket(Bucket="bucket")
            break
        except (BotoCoreError, ClientError) as error:
            last = error
            time.sleep(1)
    else:
        raise AssertionError(f"the store did not start: {last}\n{docker('logs', NAME + '-store')}")


def crc32(data):
    return base64.b64encode(zlib.crc32(data).to_bytes(4, "big"))


def framed(data, checksum=None):
    """data as one aws-chunked payload with its trailer."""
    return b"%x\r\n%s\r\n0\r\nx-amz-checksum-crc32:%s\r\n\r\n" % (len(data), data, checksum or crc32(data))


def chunk(data):
    return b"%x\r\n%s\r\n" % (len(data), data)


END = b"0\r\n\r\n"
HELLO = chunk(framed(b"hello")) + END


def endless(first=b"", block=chunk(b"z" * 65536)):
    yield first
    while True:
        yield block


class Reply:
    def __init__(self, raw, sent, closed):
        self.raw, self.sent, self.closed = raw, sent, closed
        head, _, self.body = raw.partition(b"\r\n\r\n")
        self.status = int(raw.split(b" ", 2)[1]) if raw else 0
        self.type = next((l.split(b":")[1].strip().decode() for l in head.lower().split(b"\r\n")
                          if l.startswith(b"content-type:")), "")
        self.code = self.body.partition(b"<Code>")[2].partition(b"</Code>")[0].decode()

    def __repr__(self):
        return f"<{self.raw[:600]!r}, {self.sent} body bytes sent, closed={self.closed}>"


def request(method="PUT", path="/bucket/raw", body=(HELLO,), decoded="5", sha=STREAMING, extra=(), first=(),
            chunked=True, version="1.1", sign=True, idle=0.7, limit=64 * MiB, after=0):
    """One signed request over a raw TLS socket. Sends and reads at the same time, and stops to send `after` seconds
    after an answer arrives. `first` and `extra` are header pairs that are not signed, before and after the others."""
    headers = {"X-Amz-Content-SHA256": sha, "Content-Encoding": "aws-chunked", "X-Amz-Trailer": "x-amz-checksum-crc32"}
    if decoded is not None:
        headers["X-Amz-Decoded-Content-Length"] = decoded
    signer, req = S3SigV4Auth(KEYS, "s3", "us-east-1"), AWSRequest(method, f"https://{HOST}{path}", headers)
    signer.payload = lambda _: sha
    signer.add_auth(req)
    headers = [("Host", HOST), *first, *((k, v) for k, v in req.headers.items() if sign or k != "Authorization")]
    if "X-Amz-Content-SHA256" not in dict(headers):
        headers.append(("X-Amz-Content-SHA256", sha))
    if chunked:
        headers.append(("Transfer-Encoding", "chunked"))
    head = f"{method} {path} HTTP/{version}\r\n" + "".join(f"{k}: {v}\r\n" for k, v in (*headers, *extra)) + "\r\n"

    context = ssl.create_default_context(cafile=str(CA))
    raw, sent, pending, body = bytearray(), -len(head), head.encode("latin-1"), iter(body)
    with context.wrap_socket(socket.create_connection(("127.0.0.1", PORTS["gateway"])), server_hostname=HOST) as s:
        s.setblocking(False)
        last, answered = time.monotonic(), None
        while True:
            busy = False
            try:
                data = s.recv(65536)
                if not data:
                    return Reply(bytes(raw), sent, True)
                raw += data
                busy = True
            except (ssl.SSLWantReadError, ssl.SSLWantWriteError):
                pass
            except OSError:
                return Reply(bytes(raw), sent, True)
            if raw and not raw.startswith(b"HTTP/1.1 100"):
                answered = answered or time.monotonic()
            if not answered or time.monotonic() - answered < after:
                pending = pending or next(body, b"")
                if pending and sent < limit:
                    try:
                        n = s.send(pending)
                        sent, pending, busy = sent + n, pending[n:], True
                    except (ssl.SSLWantReadError, ssl.SSLWantWriteError):
                        pass
                    except OSError:
                        pending = b""
            if busy:
                last = time.monotonic()
            elif time.monotonic() - last > (idle if raw else 90):
                return Reply(bytes(raw), sent, False)
            else:
                time.sleep(0.002)


class DefaultClient(unittest.TestCase):
    """botocore, which the AWS CLI is built on, with the settings of a new installation."""

    @classmethod
    def setUpClass(cls):
        cls.sent = []
        cls.s3 = client()
        cls.s3.meta.events.register("before-send.s3", lambda request, **_: cls.sent.append(request))

    def last_framing(self):
        headers = {k.lower(): v.decode() if isinstance(v, bytes) else v for k, v in self.sent[-1].headers.items()}
        return headers.get("transfer-encoding"), headers.get("x-amz-content-sha256")

    def check(self, key, data):
        self.assertEqual(self.s3.get_object(Bucket="bucket", Key=key)["Body"].read(), data)

    def test_put_object(self):
        for key, data in {"small": b"hello", "zero": b"", "large": os.urandom(9 * MiB)}.items():
            with self.subTest(key):
                self.s3.put_object(Bucket="bucket", Key=key, Body=io.BytesIO(data))
                # If this fails the client changed its default, and this file no longer tests what issue #1166 is about.
                self.assertEqual(self.last_framing(), ("chunked", STREAMING))
                self.check(key, data)
        self.s3.put_object(Bucket="bucket", Key="no-body")
        self.check("no-body", b"")

    def test_multipart(self):
        data = os.urandom(12 * MiB + 1)
        upload = self.s3.create_multipart_upload(Bucket="bucket", Key="parts")["UploadId"]
        parts = []
        for number, start in enumerate(range(0, len(data), 6 * MiB), 1):
            part = self.s3.upload_part(Bucket="bucket", Key="parts", UploadId=upload, PartNumber=number,
                                       Body=io.BytesIO(data[start:start + 6 * MiB]))
            self.assertEqual(self.last_framing(), ("chunked", STREAMING))
            parts.append({k: part[k] for k in part if k == "ETag" or k.startswith("ChecksumC")} | {"PartNumber": number})
        self.s3.complete_multipart_upload(Bucket="bucket", Key="parts", UploadId=upload, MultipartUpload={"Parts": parts})
        self.check("parts", data)

    def test_stream_of_unknown_length(self):
        # What `aws s3 cp -` does: the transfer manager reads a pipe that cannot seek and has no size.
        data = os.urandom(9 * MiB)
        for key, content in {"pipe": data, "pipe-small": b"hello", "pipe-zero": b""}.items():
            with self.subTest(key), subprocess.Popen(["cat"], stdin=subprocess.PIPE, stdout=subprocess.PIPE) as cat:
                writer = Thread(target=lambda: (cat.stdin.write(content), cat.stdin.close()))
                writer.start()
                self.s3.upload_fileobj(cat.stdout, "bucket", key, Config=TransferConfig(multipart_chunksize=5 * MiB))
                writer.join()
                self.check(key, content)

    def test_the_largest_request(self):
        self.s3.put_object(Bucket="bucket", Key="max", Body=io.BytesIO(bytes(MAX)))
        self.assertEqual(self.s3.head_object(Bucket="bucket", Key="max")["ContentLength"], MAX)
        self.s3.delete_object(Bucket="bucket", Key="max")
        with self.assertRaises(ClientError) as caught:
            self.s3.put_object(Bucket="bucket", Key="max", Body=io.BytesIO(bytes(MAX + 1)))
        self.assertEqual(caught.exception.response["Error"]["Code"], "EntityTooLarge")
        self.assertIn(str(MAX), caught.exception.response["Error"]["Message"])

    def test_a_refused_upload_does_not_break_the_next_request(self):
        # The client waits for "100 Continue", so it never sends the refused body and keeps the connection if it may.
        for name, bucket, key, size in (("size", "bucket", "key", MAX + 1), ("path", "bucket", "a/../b", 5),
                                        ("store", "no-such-bucket", "key", 5)):
            for mode in ("when_supported", "when_required"):
                with self.subTest(name, mode=mode):
                    s3 = client(request_checksum_calculation=mode, read_timeout=5)
                    with self.assertRaises(ClientError):
                        s3.put_object(Bucket=bucket, Key=key, Body=io.BytesIO(bytes(size)))
                    s3.list_objects_v2(Bucket="bucket", MaxKeys=1)

    def test_the_workaround_for_older_gateways_still_works(self):
        s3 = client(request_checksum_calculation="when_required")
        s3.put_object(Bucket="bucket", Key="length", Body=io.BytesIO(b"hello"))
        self.check("length", b"hello")


class Framing(unittest.TestCase):
    def refused(self, reply, status=400, code="InvalidRequest"):
        self.assertEqual((reply.status, reply.code, reply.type), (status, code, "application/xml"), reply)

    def parser_refused(self, reply, status=400):
        # Refused by HAProxy's parser, before the rules: its built-in HTML, and the connection ends.
        self.assertEqual((reply.status, reply.type, reply.closed), (status, "text/html", True), reply)

    def absent(self, key="raw"):
        with self.assertRaises(ClientError) as caught:
            client().head_object(Bucket="bucket", Key=key)
        self.assertEqual(caught.exception.response["ResponseMetadata"]["HTTPStatusCode"], 404)

    def setUp(self):
        client().delete_object(Bucket="bucket", Key="raw")

    def test_the_raw_request_itself_is_good(self):
        # The control of every refusal below: the same request, unchanged, is stored.
        self.assertEqual(request().status, 200)
        self.assertEqual(client().get_object(Bucket="bucket", Key="raw")["Body"].read(), b"hello")
        reply = request(extra=[("Expect", "100-continue")])
        self.assertTrue(reply.raw.startswith(b"HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 OK"), reply)

    def test_chunked_needs_a_declared_streaming_payload(self):
        self.refused(request(decoded=None))
        self.refused(request(decoded=None, sha="UNSIGNED-PAYLOAD"))
        self.refused(request(sha="UNSIGNED-PAYLOAD"))
        self.refused(request(sha="e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"))
        self.refused(request(extra=[("X-Amz-Decoded-Content-Length", "6")]))
        self.refused(request(first=[("X-Amz-Decoded-Content-Length", "6")]))
        for method in ("POST", "GET", "HEAD", "DELETE", "OPTIONS"):
            with self.subTest(method):
                reply = request(method)
                self.assertEqual(reply.status, 400, reply)
        self.refused(request(chunked=False))  # neither a length nor chunked
        self.absent()

    def test_the_declared_size_is_bounded(self):
        for size in (MAX + 1, 10 ** 10, 10 ** 30, "-5", "5, 5", "0x5", "5e9", ""):
            with self.subTest(size):
                reply = request(decoded=str(size))
                self.refused(reply, 413, "EntityTooLarge")
        self.refused(request(chunked=False, extra=[("Content-Length", str(MAX + 1))]), 413, "EntityTooLarge")
        self.absent()

    def test_both_lengths(self):
        # RFC 9112 6.1: the coding wins, the length is not forwarded, and the connection ends. HAProxy does that before
        # the rules run, so the request is not refused; nothing after it on the connection is read as a request.
        after = f"GET /bucket?list-type=2 HTTP/1.1\r\nHost: {HOST}\r\n\r\n".encode()
        for order in ({"first": [("Content-Length", "4")]}, {"extra": [("Content-Length", "4")]}):
            with self.subTest(order):
                reply = request(body=(HELLO + after,), **order)
                self.assertEqual((reply.status, reply.closed, reply.raw.count(b"HTTP/1.1 ")), (200, True, 1), reply)
                self.assertEqual(client().get_object(Bucket="bucket", Key="raw")["Body"].read(), b"hello")
                # Without a STREAMING payload the same pair is refused, like chunked alone.
                self.refused(request(sha="UNSIGNED-PAYLOAD", **order))

    def test_other_codings_and_repeated_headers(self):
        for value, status in {"gzip": 400, "identity": 400, "xchunked": 400, "chunked;a=b": 400, '"chunked"': 400,
                              "\x0bchunked": 400, "": 400, "chunked, chunked": 400, "chunked, gzip": 400,
                              "gzip, chunked": 422}.items():
            with self.subTest(value):
                self.parser_refused(request(chunked=False, extra=[("Transfer-Encoding", value)]), status)
        self.parser_refused(request(extra=[("Transfer-Encoding", "chunked")]))
        self.parser_refused(request(extra=[("Transfer-Encoding", "identity")]))
        self.parser_refused(request(chunked=False, extra=[("Transfer-Encoding ", "chunked")]))
        self.parser_refused(request(chunked=False, extra=[("Content-Length", "5"), ("Content-Length", "6")]))
        self.parser_refused(request(chunked=False, extra=[("Content-Length", "+5")]))
        self.refused(request(extra=[("Upgrade", "other"), ("Connection", "Upgrade")]))
        self.absent()

    def test_other_versions(self):
        self.refused(request(version="1.0"))
        self.refused(request(version="1.0", chunked=False, extra=[("Content-Length", "5")]))
        # No way around the rules and the parser through HTTP/2, which ALPN does not offer.
        preface = b"PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n" + b"\0\0\0\4\0\0\0\0\0"
        context = ssl.create_default_context(cafile=str(CA))
        with context.wrap_socket(socket.create_connection(("127.0.0.1", PORTS["gateway"])), server_hostname=HOST) as s:
            s.settimeout(10)
            s.sendall(preface)
            self.assertTrue(s.recv(100).startswith(b"HTTP/1.1 400 "))
        self.absent()

    def test_malformed_chunks(self):
        for body in (b"zz\r\nhello\r\n", b"-5\r\nhello\r\n", b"0x5\r\nhello\r\n", b"f" * 17 + b"\r\nhello\r\n",
                     b"5\nhello\n0\n\n", chunk(framed(b"hello"))[:-2] + b"XX" + END):
            with self.subTest(body[:20]):
                reply = request(body=(body,))
                self.assertEqual((reply.status, reply.closed), (400, True), reply)
        self.absent()

    def test_what_follows_the_last_chunk_is_a_request_of_its_own(self):
        for path in ("/rustfs/admin/v3/info", "/bucket/../rustfs/admin/v3/info"):
            after = f"GET {path} HTTP/1.1\r\nHost: {HOST}\r\n\r\n".encode()
            reply = request(body=(HELLO + after,))
            self.assertEqual(reply.raw.count(b"HTTP/1.1 "), 2, reply)
            self.assertTrue(reply.raw.startswith(b"HTTP/1.1 200 "), reply)
            self.assertIn(b"\r\n\r\nHTTP/1.1 403 Forbidden\r\n", reply.raw)
            self.assertIn(b"The gateway does not serve", reply.raw)


class LyingClient(unittest.TestCase):
    """HAProxy passes a chunked body on without counting it. These show that RustFS counts, so a pin of either image
    that changes this fails here."""

    def refused_by_the_store(self, codes=("IncompleteBody",), **kwargs):
        client().delete_object(Bucket="bucket", Key="lie")
        reply = request(path="/bucket/lie", **kwargs)
        self.assertGreaterEqual(reply.status, 400, reply)
        self.assertIn(reply.code, codes, reply)
        with self.assertRaises(ClientError) as caught:
            client().head_object(Bucket="bucket", Key="lie")
        self.assertEqual(caught.exception.response["ResponseMetadata"]["HTTPStatusCode"], 404)
        return reply

    def test_checksum_trailer(self):
        self.refused_by_the_store(("BadDigest",), body=(chunk(framed(b"hello", crc32(b"other"))) + END,))
        self.refused_by_the_store(("BadDigest",), body=(chunk(b"5\r\nhello\r\n0\r\n\r\n") + END,))

    def test_more_or_less_than_declared(self):
        self.refused_by_the_store(decoded="4")
        self.refused_by_the_store(decoded="6")
        self.refused_by_the_store(decoded="0")

    def test_endless_bodies(self):
        # Each body never ends: that an answer comes at all shows the store stopped at the declared size. The bytes sent
        # until then are what the sockets and proxies on the way buffer.
        piece = chunk(b"10000\r\n" + b"z" * 65536 + b"\r\n")
        for name, body in {
            "aws chunks": endless(block=piece),
            "one aws chunk": endless(chunk(b"40000000\r\n")),
            "bytes after the trailer": endless(chunk(framed(b"hello"))),
            "a trailer": endless(chunk(b"5\r\nhello\r\n0\r\nx-amz-checksum-crc32:")),
            "an aws chunk header": endless(),
            "empty aws chunks": endless(block=chunk(b"0;" + b"e" * 90 + b"\r\n") * 600),
        }.items():
            with self.subTest(name):
                reply = self.refused_by_the_store(("IncompleteBody", "EntityTooLarge", "BadDigest"), body=body)
                self.assertLess(reply.sent, 32 * MiB)
        with self.subTest("8 MiB declared"):
            reply = self.refused_by_the_store(decoded=str(8 * MiB), body=endless(block=piece))
            self.assertLess(reply.sent, 40 * MiB)
        with self.subTest("no signature"):
            reply = self.refused_by_the_store(("AccessDenied",), sign=False, body=endless(block=piece))
            self.assertLess(reply.sent, 32 * MiB)

    def test_sending_on_after_the_refusal_is_slow(self):
        # Read and dropped at 10 MiB/s: about 30 MiB in 3 s and what the way buffers. Without the limit it is hundreds.
        reply = request(path="/bucket/on", body=endless(block=chunk(b"10000\r\n" + b"z" * 65536 + b"\r\n")), limit=1024 * MiB, after=3)
        self.assertEqual(reply.status, 400, reply)
        self.assertLess(reply.sent, 80 * MiB)

    def test_a_body_that_stops(self):
        started = time.monotonic()
        reply = request(path="/bucket/idle", body=(chunk(b"5\r\nab"),))
        self.assertEqual(reply.status, 400, reply)
        self.assertLess(time.monotonic() - started, 75)  # timeout client 60s


class Unavailable(unittest.TestCase):
    def test_rate_limit_and_missing_store(self):
        # A gateway of its own: the name of its store is the gateway itself, where nothing listens on port 9000.
        start_gateway("limited", "gone-store", "--network-alias", "objectstore-svc.gone-store.svc.cluster.local",
                      "--network-alias", "objectstore-internal-svc.private-store.svc.cluster.local", requestsPerSecond=2)
        s3, seen = client("limited"), {}
        for _ in range(200):
            try:
                s3.put_object(Bucket="bucket", Key="key", Body=io.BytesIO(b"hello"))
            except ClientError as error:
                seen[error.response["ResponseMetadata"]["HTTPStatusCode"]] = error.response["Error"]["Code"]
            except BotoCoreError:  # not started yet
                time.sleep(0.2)
            if len(seen) == 2:
                break
        self.assertEqual(seen, {503: "ServiceUnavailable", 429: "SlowDown"})


class SlowBody(io.BytesIO):
    """A client on a slow line: half a second for each read."""
    def read(self, *args):
        time.sleep(0.5)
        return super().read(*args)


class Stopping(unittest.TestCase):
    def test_a_stopping_gateway_finishes_the_upload_it_holds(self):
        # A pod is stopped with the image's own signal, as `docker stop` does it. SIGTERM would cut the upload at once.
        start_gateway("stopping", "tenant-store")
        s3, data, failed = client("stopping"), os.urandom(12 * MiB), []
        for _ in range(50):
            try:
                s3.list_objects_v2(Bucket="bucket", MaxKeys=1)
                break
            except (BotoCoreError, ClientError):  # not started yet
                time.sleep(0.2)

        def upload():
            try:
                s3.put_object(Bucket="bucket", Key="held", Body=SlowBody(data))
            except (BotoCoreError, ClientError) as error:
                failed.append(error)
        held = Thread(target=upload)
        held.start()
        time.sleep(2)
        stop = Thread(target=docker, args=("stop", "-t", "300", f"{NAME}-stopping"))
        stop.start()
        time.sleep(1)
        self.assertTrue(held.is_alive(), "the upload ended before the gateway was told to stop")
        with self.assertRaises(OSError):  # its listeners are closed: the pod must have left the Service by now
            with socket.create_connection(("127.0.0.1", PORTS["stopping"]), timeout=5) as raw:
                ssl.create_default_context(cafile=str(CA)).wrap_socket(raw, server_hostname=HOST).close()
        held.join()
        ended = time.monotonic()
        stop.join()
        self.assertEqual(failed, [])
        self.assertLess(time.monotonic() - ended, 30)  # it stops with its last request, not when the time is over
        self.assertEqual(client().get_object(Bucket="bucket", Key="held")["Body"].read(), data)


if __name__ == "__main__":
    unittest.main()
