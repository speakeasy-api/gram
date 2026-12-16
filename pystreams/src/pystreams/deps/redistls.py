"""TLS for connections to a Redis instance that encrypts them in transit.

Python counterpart of ``tunnel/redistls``; keep the two in step. An instance
is configured with the PEM text of the CA that signs its server certificate,
as Memorystore for Redis with in-transit encryption provides. A client of it
uses TLS 1.2 or newer and accepts a server only if the certificate chain it
presents verifies against that CA, and nothing else: the system trust store is
not loaded.

The names in the server certificate are not checked. Clients reach the
instance by IP address, and Memorystore issues a CA per instance, so a
certificate that chains to the configured CA already identifies the instance;
whether its certificate also lists the IP address is not something a client may
rely on. Everything else in the chain is verified: the signatures up to the CA,
the validity period of each certificate, and that the server certificate may be
used by a TLS server.

redis-py's own TLS connection adds the system trust store to the CA it is
given, so :class:`CATLSConnection` replaces the context it would build with one
from :func:`client_ssl_context`.
"""

from __future__ import annotations

import functools
import re
import ssl
from collections.abc import Mapping
from typing import Any, Final

from redis import asyncio as redis_asyncio
from redis.asyncio.connection import SSLConnection

# One PEM certificate block. Base64 text and line breaks only.
_PEM_CERTIFICATE: Final = re.compile(
    r"-----BEGIN CERTIFICATE-----[A-Za-z0-9+/=\s]*-----END CERTIFICATE-----"
)


class InvalidCAError(ValueError):
    """A configured CA cannot be used. The message never quotes the CA."""


def client_ssl_context(ca_pem: str) -> ssl.SSLContext:
    """The client TLS context for an instance whose CA is ``ca_pem``.

    ``ca_pem`` holds one or more PEM certificates and nothing else. Anything
    else, including an empty string, raises InvalidCAError, so a damaged CA
    fails at startup instead of when the first connection opens.
    """
    blocks = _PEM_CERTIFICATE.findall(ca_pem)
    if not blocks:
        raise InvalidCAError("redis CA holds no PEM certificate")
    if _PEM_CERTIFICATE.sub("", ca_pem).strip():
        raise InvalidCAError("redis CA holds text that is not a PEM certificate")

    # PROTOCOL_TLS_CLIENT loads no trust store of its own, unlike
    # ssl.create_default_context.
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    context.check_hostname = False
    context.verify_mode = ssl.CERT_REQUIRED
    # A configured certificate is trusted as it stands, as Go does, even when
    # it is an intermediate whose own issuer is not configured.
    context.verify_flags |= ssl.VERIFY_X509_PARTIAL_CHAIN
    # Each block is loaded on its own: loading the whole text at once can stop
    # at a damaged block and keep only the certificates before it.
    for number, block in enumerate(blocks, start=1):
        try:
            der = ssl.PEM_cert_to_DER_cert(block)
        except ValueError as err:
            raise InvalidCAError(
                f"redis CA certificate {number} cannot be read"
            ) from err
        # OpenSSL reads DER data as a stream of certificates; a block must hold
        # exactly one, as it does for Go.
        if _der_length(der) != len(der):
            raise InvalidCAError(f"redis CA certificate {number} cannot be read")
        try:
            context.load_verify_locations(cadata=der)
        except (ssl.SSLError, ValueError) as err:
            raise InvalidCAError(
                f"redis CA certificate {number} cannot be read"
            ) from err
    return context


# The longest DER length field accepted, in bytes. Four bytes describe up to
# 4 GiB, far beyond any certificate.
_MAX_DER_LENGTH_BYTES: Final = 4


def _der_length(der: bytes) -> int | None:
    """The size of the DER SEQUENCE that starts ``der``, or None if it is not one."""
    if len(der) < 2 or der[0] != 0x30:
        return None
    first = der[1]
    if first < 0x80:
        return 2 + first
    count = first & 0x7F
    if count == 0 or count > _MAX_DER_LENGTH_BYTES or len(der) < 2 + count:
        return None
    return 2 + count + int.from_bytes(der[2 : 2 + count], "big")


@functools.cache
def _shared_context(ca_pem: str) -> ssl.SSLContext:
    """One context per CA, shared by every connection that uses it."""
    return client_ssl_context(ca_pem)


class CATLSConnection(SSLConnection):
    """A TLS connection that trusts only the configured CA.

    It takes redis-py's ``ssl_*`` settings, so a client built with ``ssl=True``
    can use it, but connects with the context :func:`client_ssl_context` builds
    from ``ssl_ca_data`` instead of one that also trusts the system store.
    """

    def _connection_arguments(self) -> Mapping[str, Any]:
        ca_data = self.ca_data
        if not isinstance(ca_data, str):
            raise InvalidCAError("redis TLS connection has no CA")
        return {
            "host": self.host,
            "port": self.port,
            "ssl": _shared_context(ca_data),
        }


def use_ca_only(client: redis_asyncio.Redis) -> redis_asyncio.Redis:
    """Make a client built with ``ssl=True`` and ``ssl_ca_data`` trust only that CA.

    Call it before the client opens a connection. It returns the client.
    """
    pool = client.connection_pool
    if not issubclass(pool.connection_class, SSLConnection):
        raise TypeError("redis client is not configured for TLS")
    pool.connection_class = CATLSConnection
    return client
