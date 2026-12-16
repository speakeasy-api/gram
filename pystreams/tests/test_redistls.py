"""Tests for Redis clients that use TLS, alone and across the instance switch."""

from __future__ import annotations

import asyncio
import contextlib
import datetime
import ipaddress
import ssl
import threading
from collections.abc import AsyncGenerator, Callable, Generator, Iterator, Sequence
from dataclasses import dataclass
from pathlib import Path

import click
import pytest
import structlog
from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.x509.oid import ExtendedKeyUsageOID, NameOID
from fakeredis import TcpFakeServer
from redis import asyncio as redis_asyncio
from redis.asyncio.connection import Connection
from redis.exceptions import ConnectionError as RedisConnectionError

from pystreams.cmd import multi as multi_mod
from pystreams.cmd.flags_enforce import REDIS_CA_ENVVAR
from pystreams.deps.redistls import (
    CATLSConnection,
    InvalidCAError,
    client_ssl_context,
)
from pystreams.risk.redisswitch import DEFAULT_ROLE, RedisSwitch, state_key

_STATE_KEY = state_key(DEFAULT_ROLE)

# --- certificates --------------------------------------------------------------


@dataclass
class _CA:
    pem: str
    cert: x509.Certificate
    key: ec.EllipticCurvePrivateKey


def _name(common_name: str) -> x509.Name:
    return x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, common_name)])


def _new_ca() -> _CA:
    key = ec.generate_private_key(ec.SECP256R1())
    now = datetime.datetime.now(datetime.UTC)
    cert = (
        x509.CertificateBuilder()
        .subject_name(_name("redis test CA"))
        .issuer_name(_name("redis test CA"))
        .public_key(key.public_key())
        .serial_number(x509.random_serial_number())
        .not_valid_before(now - datetime.timedelta(hours=1))
        .not_valid_after(now + datetime.timedelta(hours=1))
        .add_extension(x509.BasicConstraints(ca=True, path_length=None), critical=True)
        .add_extension(
            x509.KeyUsage(
                digital_signature=False,
                content_commitment=False,
                key_encipherment=False,
                data_encipherment=False,
                key_agreement=False,
                key_cert_sign=True,
                crl_sign=True,
                encipher_only=False,
                decipher_only=False,
            ),
            critical=True,
        )
        .add_extension(
            x509.SubjectKeyIdentifier.from_public_key(key.public_key()), critical=False
        )
        .sign(key, hashes.SHA256())
    )
    pem = cert.public_bytes(serialization.Encoding.PEM).decode()
    return _CA(pem=pem, cert=cert, key=key)


def _server_context(
    ca: _CA, directory: Path, sans: Sequence[x509.GeneralName]
) -> ssl.SSLContext:
    key = ec.generate_private_key(ec.SECP256R1())
    now = datetime.datetime.now(datetime.UTC)
    builder = (
        x509.CertificateBuilder()
        .subject_name(_name("redis test server"))
        .issuer_name(ca.cert.subject)
        .public_key(key.public_key())
        .serial_number(x509.random_serial_number())
        .not_valid_before(now - datetime.timedelta(hours=1))
        .not_valid_after(now + datetime.timedelta(hours=1))
        .add_extension(
            x509.ExtendedKeyUsage([ExtendedKeyUsageOID.SERVER_AUTH]), critical=False
        )
        .add_extension(
            x509.AuthorityKeyIdentifier.from_issuer_public_key(ca.key.public_key()),
            critical=False,
        )
    )
    if sans:
        builder = builder.add_extension(
            x509.SubjectAlternativeName(sans), critical=False
        )
    cert = builder.sign(ca.key, hashes.SHA256())

    directory.mkdir(parents=True, exist_ok=True)
    cert_path = directory / "server.pem"
    key_path = directory / "server.key"
    cert_path.write_bytes(cert.public_bytes(serialization.Encoding.PEM))
    key_path.write_bytes(
        key.private_bytes(
            serialization.Encoding.PEM,
            serialization.PrivateFormat.PKCS8,
            serialization.NoEncryption(),
        )
    )
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(cert_path, key_path)
    return context


# --- servers -------------------------------------------------------------------


@dataclass
class _Backend:
    """A plaintext fakeredis server reachable over TCP."""

    server: TcpFakeServer
    addr: str

    async def get(self, key: str) -> bytes | str | None:
        """Read a key directly, as an operator would."""
        async with self._client() as client:
            return await client.get(key)

    async def set(self, key: str, value: str) -> None:
        """Write a key directly, as an operator would."""
        async with self._client() as client:
            await client.set(key, value)

    def _client(self) -> redis_asyncio.Redis:
        host, port = self.server.server_address[:2]
        return redis_asyncio.Redis(host=str(host), port=port)


@contextlib.contextmanager
def _backend() -> Generator[_Backend]:
    server = TcpFakeServer(("127.0.0.1", 0))
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    host, port = server.server_address[:2]
    try:
        yield _Backend(server=server, addr=f"{host}:{port}")
    finally:
        server.shutdown()
        server.server_close()


@dataclass
class _TLSFront:
    """Terminates TLS and forwards each connection to a plaintext backend."""

    addr: str
    accepted: int = 0


async def _pipe(reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
    try:
        while data := await reader.read(65536):
            writer.write(data)
            await writer.drain()
    except ConnectionError, ssl.SSLError:
        pass
    finally:
        writer.close()


@contextlib.asynccontextmanager
async def _tls_front(
    context: ssl.SSLContext, backend: _Backend
) -> AsyncGenerator[_TLSFront]:
    host, port = backend.server.server_address[:2]
    front = _TLSFront(addr="")
    tasks: set[asyncio.Task[None]] = set()

    async def handle(
        client_reader: asyncio.StreamReader, client_writer: asyncio.StreamWriter
    ) -> None:
        front.accepted += 1
        backend_reader, backend_writer = await asyncio.open_connection(str(host), port)
        await asyncio.gather(
            _pipe(client_reader, backend_writer),
            _pipe(backend_reader, client_writer),
        )

    def track(reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
        task = asyncio.ensure_future(handle(reader, writer))
        tasks.add(task)
        task.add_done_callback(tasks.discard)

    listener = await asyncio.start_server(track, "127.0.0.1", 0, ssl=context)
    port_ = listener.sockets[0].getsockname()[1]
    front.addr = f"127.0.0.1:{port_}"
    async with listener:
        try:
            yield front
        finally:
            for task in tasks:
                task.cancel()


_NO_NAMES: Sequence[x509.GeneralName] = []


@pytest.fixture
def ca() -> _CA:
    return _new_ca()


@pytest.fixture
def server_context(ca: _CA, tmp_path: Path) -> ssl.SSLContext:
    # The certificate names no address, as a client dialling by IP may meet.
    return _server_context(ca, tmp_path / "server", _NO_NAMES)


@pytest.fixture
def backend() -> Iterator[_Backend]:
    with _backend() as b:
        yield b


@pytest.fixture
def other_backend() -> Iterator[_Backend]:
    with _backend() as b:
        yield b


# --- the TLS context ---------------------------------------------------------


def test_context_trusts_only_the_ca_and_requires_tls12(ca: _CA) -> None:
    context = client_ssl_context(ca.pem)

    assert context.minimum_version == ssl.TLSVersion.TLSv1_2
    assert context.verify_mode == ssl.CERT_REQUIRED
    assert not context.check_hostname
    assert len(context.get_ca_certs()) == 1, "the system trust store is not loaded"


def test_context_accepts_several_cas(ca: _CA) -> None:
    context = client_ssl_context(ca.pem + _new_ca().pem)
    assert len(context.get_ca_certs()) == 2


@pytest.mark.parametrize(
    "pem",
    [
        "",
        " \n\t",
        "not a certificate",
        "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n",
        "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n",
    ],
    ids=["empty", "whitespace", "not pem", "private key", "damaged certificate"],
)
def test_context_rejects_a_bad_ca(pem: str) -> None:
    with pytest.raises(InvalidCAError) as raised:
        client_ssl_context(pem)
    if pem.strip():
        assert pem.strip() not in str(raised.value), "an error must not quote the CA"


@pytest.mark.parametrize("damaged_first", [True, False], ids=["before", "after"])
def test_context_rejects_a_damaged_block_beside_a_good_one(
    ca: _CA, damaged_first: bool
) -> None:
    # An empty block next to a good CA: the bundle must not start with only
    # the good one loaded.
    empty = "-----BEGIN CERTIFICATE-----\n-----END CERTIFICATE-----\n"
    bundle = empty + ca.pem if damaged_first else ca.pem + empty
    with pytest.raises(InvalidCAError, match="cannot be read"):
        client_ssl_context(bundle)


def test_context_rejects_two_certificates_in_one_block(ca: _CA) -> None:
    der = ca.cert.public_bytes(serialization.Encoding.DER)
    der += _new_ca().cert.public_bytes(serialization.Encoding.DER)
    with pytest.raises(InvalidCAError, match="cannot be read"):
        client_ssl_context(ssl.DER_cert_to_PEM_cert(der))


def test_context_accepts_crlf_and_cr_line_endings(ca: _CA) -> None:
    other = _new_ca()
    bundle = ca.pem.replace("\n", "\r\n") + "\n" + other.pem.replace("\n", "\r")
    assert len(client_ssl_context(bundle).get_ca_certs()) == 2


def test_context_trusts_a_configured_intermediate(ca: _CA) -> None:
    context = client_ssl_context(ca.pem)
    assert context.verify_flags & ssl.VERIFY_X509_PARTIAL_CHAIN


def test_context_rejects_trailing_text(ca: _CA) -> None:
    with pytest.raises(InvalidCAError, match="not a PEM certificate"):
        client_ssl_context(ca.pem + "junk")


# --- configuration -------------------------------------------------------------


def test_configured_ca_is_none_when_unset(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv(REDIS_CA_ENVVAR, raising=False)
    assert multi_mod._configured_ca(None, REDIS_CA_ENVVAR, "--redis-ca") is None


def test_configured_ca_refuses_a_set_but_empty_variable(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # click reads an empty variable as unset and passes None.
    monkeypatch.setenv(REDIS_CA_ENVVAR, "")
    with pytest.raises(click.UsageError, match=REDIS_CA_ENVVAR):
        multi_mod._configured_ca(None, REDIS_CA_ENVVAR, "--redis-ca")


def test_configured_ca_refuses_a_bad_ca(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv(REDIS_CA_ENVVAR, raising=False)
    with pytest.raises(click.UsageError, match="--redis-ca") as raised:
        multi_mod._configured_ca("not a certificate", REDIS_CA_ENVVAR, "--redis-ca")
    assert "not a certificate" not in raised.value.message


def test_configured_ca_returns_a_good_ca(
    ca: _CA, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.delenv(REDIS_CA_ENVVAR, raising=False)
    assert multi_mod._configured_ca(ca.pem, REDIS_CA_ENVVAR, "--redis-ca") == ca.pem


async def test_startup_fails_on_a_bad_ca(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(multi_mod.logging, "configure_logging", lambda **_kwargs: None)
    monkeypatch.delenv(REDIS_CA_ENVVAR, raising=False)

    with pytest.raises(click.UsageError, match="is not a usable CA"):
        await multi_mod.multi(
            service_version=None,
            environment="local",
            partition="us",
            git_sha=None,
            log_level="INFO",
            pretty_log=False,
            enable_tracing=False,
            enable_metrics=False,
            role="all",
            gcp_project_id="test-project",
            pubsub_emulator_host=None,
            control_host="127.0.0.1",
            control_port=0,
            max_scan_concurrency=None,
            scan_workers=0,
            scan_max_tasks_per_child=1,
            scan_timeout=1,
            scan_slot_timeout=1,
            max_inflight=None,
            redis_addr="10.0.0.1:6378",
            redis_password=None,
            redis_next_addr=None,
            redis_next_password=None,
            risk_fingerprint_pepper_keyring=None,
            redis_ca="",
        )


# --- clients -------------------------------------------------------------------


async def test_client_without_a_ca_is_plaintext() -> None:
    client = multi_mod._enforce_redis_client("10.0.0.1:6379", "pw", armed=False)
    try:
        pool = client.connection_pool
        assert pool.connection_class is Connection
        assert "ssl_ca_data" not in pool.connection_kwargs
    finally:
        await client.aclose()


async def test_armed_tls_client_never_retries(ca: _CA) -> None:
    client = multi_mod._enforce_redis_client(
        "10.0.0.1:6378", "pw", armed=True, ca=ca.pem
    )
    try:
        pool = client.connection_pool
        assert pool.connection_class is CATLSConnection
        assert pool.connection_kwargs["retry"].get_retries() == 0
    finally:
        await client.aclose()


async def test_tls_client_connects_to_a_server_signed_by_the_ca(
    ca: _CA, server_context: ssl.SSLContext, backend: _Backend
) -> None:
    async with _tls_front(server_context, backend) as front:
        client = multi_mod._enforce_redis_client(
            front.addr, None, armed=False, ca=ca.pem
        )
        try:
            await client.set("k", "v")
        finally:
            await client.aclose()

    assert await backend.get("k") == b"v"


async def test_tls_client_ignores_the_names_in_the_certificate(
    ca: _CA, tmp_path: Path, backend: _Backend
) -> None:
    # A certificate for another address and host name still identifies the
    # instance: only its CA signs certificates.
    context = _server_context(
        ca,
        tmp_path / "elsewhere",
        [
            x509.IPAddress(ipaddress.ip_address("10.9.9.9")),
            x509.DNSName("elsewhere.invalid"),
        ],
    )
    async with _tls_front(context, backend) as front:
        client = multi_mod._enforce_redis_client(
            front.addr, None, armed=False, ca=ca.pem
        )
        try:
            assert await client.ping()
        finally:
            await client.aclose()


async def test_tls_client_refuses_a_server_signed_by_another_ca(
    server_context: ssl.SSLContext, backend: _Backend
) -> None:
    async with _tls_front(server_context, backend) as front:
        client = multi_mod._enforce_redis_client(
            front.addr, "secret", armed=True, ca=_new_ca().pem
        )
        try:
            with pytest.raises(RedisConnectionError):
                await client.set("k", "v")
        finally:
            await client.aclose()
        assert front.accepted == 0, (
            "nothing, not even the password, reaches the backend"
        )

    assert await backend.get("k") is None


async def test_tls_client_reuses_pooled_connections(
    ca: _CA, server_context: ssl.SSLContext, backend: _Backend
) -> None:
    async with _tls_front(server_context, backend) as front:
        client = multi_mod._enforce_redis_client(
            front.addr, None, armed=True, ca=ca.pem
        )
        try:
            for _ in range(20):
                await client.set("k", "v")
        finally:
            await client.aclose()
        assert front.accepted == 1


async def test_tls_client_cannot_talk_to_a_plaintext_server(
    ca: _CA, backend: _Backend
) -> None:
    client = multi_mod._enforce_redis_client(backend.addr, None, armed=True, ca=ca.pem)
    try:
        with pytest.raises(RedisConnectionError):
            await client.set("k", "v")
    finally:
        await client.aclose()

    assert await backend.get("k") is None


# --- the switch ------------------------------------------------------------------


async def _switch_writes(
    current: redis_asyncio.Redis,
    next_client: redis_asyncio.Redis,
    current_backend: _Backend,
    next_backend: _Backend,
) -> None:
    """Write before and after a move and check where each write landed."""
    await current_backend.set(_STATE_KEY, "current")
    switch = RedisSwitch(current, next_client, structlog.get_logger())
    await switch.start()

    def write(key: str) -> Callable[[redis_asyncio.client.Pipeline], None]:
        def queue(pipe: redis_asyncio.client.Pipeline) -> None:
            pipe.set(key, "v")

        return queue

    await switch.execute(write("before"))
    await current_backend.set(_STATE_KEY, "moved:run-1")
    await switch.execute(write("after"))

    assert switch.moved
    assert await current_backend.get("before") == b"v"
    assert await current_backend.get("after") is None
    assert await next_backend.get("after") == b"v"


async def test_switch_moves_from_plaintext_to_tls(
    ca: _CA,
    server_context: ssl.SSLContext,
    backend: _Backend,
    other_backend: _Backend,
) -> None:
    async with _tls_front(server_context, other_backend) as front:
        current = multi_mod._enforce_redis_client(backend.addr, None, armed=True)
        next_client = multi_mod._enforce_redis_client(
            front.addr, None, armed=True, ca=ca.pem
        )
        try:
            await _switch_writes(current, next_client, backend, other_backend)
        finally:
            await current.aclose()
            await next_client.aclose()


async def test_switch_moves_from_tls_to_plaintext(
    ca: _CA,
    server_context: ssl.SSLContext,
    backend: _Backend,
    other_backend: _Backend,
) -> None:
    async with _tls_front(server_context, backend) as front:
        current = multi_mod._enforce_redis_client(
            front.addr, None, armed=True, ca=ca.pem
        )
        next_client = multi_mod._enforce_redis_client(
            other_backend.addr, None, armed=True
        )
        try:
            await _switch_writes(current, next_client, backend, other_backend)
        finally:
            await current.aclose()
            await next_client.aclose()
