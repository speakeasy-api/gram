from collections.abc import Sequence
from typing import Final

import click

# The environment variables holding each Redis instance's CA. Read again by
# the command: click treats a variable set to an empty value as unset, and an
# empty CA must fail startup rather than mean plaintext.
REDIS_CA_ENVVAR: Final = "GRAM_REDIS_CACHE_CA"
REDIS_NEXT_CA_ENVVAR: Final = "GRAM_REDIS_NEXT_CA"


def enforce_options() -> Sequence[click.Option]:
    """Options for the Presidio enforcement lane (reply inbox + fingerprints).

    In the default ``all`` role, the lane activates only when both the Redis
    address and pepper keyring are set. The dedicated ``enforcement`` role
    requires both. The Redis password and CAs are independently optional.
    """
    return [
        click.Option(
            ["--redis-addr"],
            type=str,
            envvar="GRAM_REDIS_CACHE_ADDR",
            help="Redis address (host:port) for enforcement reply inboxes.",
        ),
        click.Option(
            ["--redis-password"],
            type=str,
            envvar="GRAM_REDIS_CACHE_PASSWORD",
            help="Redis password for enforcement reply inboxes.",
        ),
        click.Option(
            ["--redis-ca"],
            type=str,
            envvar=REDIS_CA_ENVVAR,
            help="PEM CA certificate(s) of the Redis instance. When set, "
            "connections use TLS verified against it; unset means plaintext.",
        ),
        click.Option(
            ["--redis-next-addr"],
            type=str,
            envvar="GRAM_REDIS_NEXT_ADDR",
            help="Redis address (host:port) the process moves to when the "
            "switch key on the current instance says so. Unset disables the switch.",
        ),
        click.Option(
            ["--redis-next-password"],
            type=str,
            envvar="GRAM_REDIS_NEXT_PASSWORD",
            help="Redis password for the next instance.",
        ),
        click.Option(
            ["--redis-next-ca"],
            type=str,
            envvar=REDIS_NEXT_CA_ENVVAR,
            help="PEM CA certificate(s) of the next Redis instance. When set, "
            "connections to it use TLS verified against it; unset means plaintext.",
        ),
        click.Option(
            ["--risk-fingerprint-pepper-keyring"],
            type=str,
            envvar="GRAM_RISK_FINGERPRINT_PEPPER_KEYRING",
            help="JSON pepper keyring for tenant-scoped finding fingerprints.",
        ),
    ]
