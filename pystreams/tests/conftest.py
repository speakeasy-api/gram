"""Enforce event-loop blocking detection across the whole test suite.

Mirrors the runtime guard wired into ``cmd/multi.py`` (see
``pystreams.deps.blocking``) so blocking code in an async handler fails a test
instead of silently saturating the loop in production. Always fatal — there is no
warn-only mode here; CI and local behave identically.

aiocop works by patching the *running* event loop's scheduling methods, and
pytest-asyncio creates a fresh loop per test. So the global audit/slow-task setup
runs once per session, but the loop patch + raise-on-violations must be armed from
inside each test's own loop — hence the function-scoped async fixture.
"""

import functools

import aiocop
import pytest
import redis.utils

from pystreams.deps.blocking import DEFAULT_THRESHOLD_MS


@pytest.fixture(scope="session", autouse=True)
def _cache_redis_lib_version():
    """Read redis-py's version from its package metadata once per session.

    redis-py reads its own package metadata from disk for every connection it
    opens, inside the caller's event loop. Tests open many short-lived
    connections, so on a slow runner that read alone can cross the blocking
    threshold and fail whichever test happens to open the next one. Caching it
    keeps the detector measuring the code under test.
    """
    cached = functools.cache(redis.utils.get_lib_version)
    cached()
    with pytest.MonkeyPatch.context() as patch:
        patch.setattr(redis.utils, "get_lib_version", cached)
        yield


@pytest.fixture(scope="session", autouse=True)
def _configure_aiocop():
    """Register the audit hook and slow-task detection once for the session.

    These are loop-independent globals; ``detect_slow_tasks`` itself guards
    against being configured more than once.
    """
    aiocop.patch_audit_functions()
    aiocop.start_blocking_io_detection()
    aiocop.detect_slow_tasks(threshold_ms=DEFAULT_THRESHOLD_MS)
    return


@pytest.fixture(autouse=True)
async def _enforce_no_blocking(_configure_aiocop):
    """Patch this test's running loop and raise on high-severity blocking IO.

    ``activate()`` runs aiocop's on-activate hooks against the loop that is live
    right now (idempotent per loop); ``enable_raise_on_violations`` arms the
    raise for this test's context. A high-severity blocking call then surfaces as
    a ``HighSeverityBlockingIoException`` that fails the test.
    """
    aiocop.activate()
    aiocop.enable_raise_on_violations()
    return
