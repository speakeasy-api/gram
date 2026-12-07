#!/usr/bin/env bash

#MISE description="Start this worktree's paused stack: containers, then daemons"
#MISE dir="{{ config_root }}"

set -e

# A new worktree boots its stack and then pauses it (see .config/wt.toml and
# `git:workboot`), so the containers, migrations and seed data are already
# there and waking is just starting them again. `infra:start` is idempotent and
# does the starting -- `docker compose up -d` starts stopped containers -- plus
# the readiness waits and the Temporal namespace check.

gitdir="$(git rev-parse --absolute-git-dir)"

# See the same block in `mise run pause`: two wakes can be asked for at once
# (the parker's Resume button and an `ensure-stack` dependency), and a wake can
# race a pause. Duplicated rather than sourced from a helper because every file
# under .mise-tasks/ is itself a task.
lock="$gitdir/gram-stack-lock"
lock_identity="$$:unpause"

# `ln -s` is the atomic test-and-set: creating a symlink fails if the name
# exists, and its target carries the owner's pid and intended schedule state,
# so both appear in one step. (A lock file written after a `mkdir` has a window
# where it exists with no owner recorded, which another process reads as
# abandoned.) The target never has to resolve.
release_lock() {
    # Only release a lock this process still owns.
    if [ "$(readlink "$lock" 2> /dev/null)" = "$lock_identity" ]; then
        rm -f "$lock"
    fi
}

# Clearing a dead owner's lock cannot be done from the plain retry loop:
# between reading the owner and removing it, another process can acquire the
# lock, and the removal then evicts a live holder -- two commands end up
# running against the same containers. So removal happens under its own lock,
# which is only ever taken by exclusive create; whoever holds it re-reads the
# owner before removing anything.
reap_stale_lock() {
    local reap="$lock.reap" identity owner
    ln -s "$$" "$reap" 2> /dev/null || return 1
    identity="$(readlink "$lock" 2> /dev/null || true)"
    owner="${identity%%:*}"
    # Re-read after the liveness check: the owner may have released and exited
    # after the first read, letting a new holder in. A dead owner cannot release,
    # so an unchanged identity stays put until the removal below.
    if [ -n "$owner" ] && ! kill -0 "$owner" 2> /dev/null \
        && [ "$(readlink "$lock" 2> /dev/null || true)" = "$identity" ]; then
        echo "Clearing a stack lock left behind by a dead process ($owner)." >&2
        rm -f "$lock"
    fi
    rm -f "$reap"
}

locked=false
for _ in $(seq 1 60); do
    if ln -s "$lock_identity" "$lock" 2> /dev/null; then
        trap release_lock EXIT
        locked=true
        break
    fi
    reap_stale_lock || true
    sleep 1
done

if [ "$locked" != true ]; then
    identity="$(readlink "$lock" 2> /dev/null || true)"
    owner="${identity%%:*}"
    echo "Another pause or wake (pid ${owner:-unknown}) has held this worktree's stack lock for a minute; giving up." >&2
    echo "If nothing is running, remove $lock and retry." >&2
    exit 1
fi

# A boot builds the stack from nothing and ends by pausing it. Waking underneath
# one races its migrations and its seed.
if [ -f "$gitdir/gram-stack-boot.pid" ]; then
    boot_pid=$(cat "$gitdir/gram-stack-boot.pid")
    if ps -o command= -p "$boot_pid" 2> /dev/null | grep -q workboot; then
        echo "This worktree is still booting — watch it with \`mise run git:workstatus\`." >&2
        exit 1
    fi
fi

# Keep the resume page available while infrastructure starts. Pitchfork owns
# the listener and waits for it to stop before the dashboard takes its port.
release_port() {
    if pitchfork supervisor status > /dev/null 2>&1; then
        pitchfork stop park
    fi
}

# No containers at all means this worktree was never booted (or was nuked), so
# there is nothing to wake: migrations have never run and the databases are
# empty. Distinguish that from a compose that failed to answer -- treating an
# error as "no containers" would run `zero`, whose seed rewrites local data.
if ! containers="$(docker compose ps -aq 2> /dev/null)"; then
    echo "\`docker compose ps\` failed — is the Docker daemon running?" >&2
    exit 1
fi

if [ -z "$containers" ]; then
    echo "No containers for this worktree yet — running a full boot instead."
    release_port
    rm -f "$gitdir/gram-stack-paused" "$gitdir/gram-stack-lastseen"
    # Not `exec`: a bare `zero --agent` publishes no boot marker of its own, so
    # this lock is the only thing keeping a pause or another wake off the
    # containers while it migrates and seeds. Running it as a child keeps the
    # EXIT trap, and with it the lock, until the boot is done.
    GRAM_STACK_LOCK_OWNER="$$" INFRA_READINESS_TIMEOUT=300 ./zero --agent
    exit $?
fi

# Nothing is resumed with `docker compose start`: it keeps each container's
# saved config, so a container created before a compose change (such as the
# move to loopback-only ports) would listen with its old settings until
# recreated. infra:start's `compose up` recreates the default services from the
# current compose.yml.
mise run infra:start

# `pause` stops every profile, but infra:start only brings back the default
# services. Recreate the optional ones this worktree already has, again with
# `up` so they pick up the current config. Worktrees that never enabled a
# profile stay without it. On failure the container stays stopped (it was never
# started), so warn rather than abort the wake.
for optional in litellm:litellm mcp-registry-db:local-registry; do
    service="${optional%%:*}"
    profile="${optional#*:}"
    # A failed lookup is not the same as no container: warn instead of
    # silently skipping a service this worktree may have enabled.
    # `ps -a` also lists containers left by `docker compose run`; only a
    # regular service container means the profile was actually brought up.
    if ! oneoff="$(docker compose --profile "$profile" ps -a \
        --format '{{.Label "com.docker.compose.oneoff"}}' "$service" 2> /dev/null)"; then
        echo "⚠️  Could not check for an existing $service container; if this worktree uses it, run \`docker compose --profile $profile up -d $service\`." >&2
        continue
    fi
    if grep -qx False <<< "$oneoff"; then
        if ! docker compose --profile "$profile" up -d --no-deps "$service" > /dev/null; then
            echo "⚠️  Could not start $service; it stays stopped. Retry with \`docker compose --profile $profile up -d $service\`." >&2
        fi
    fi
done

release_port
mise run start --lock-owner "$$"

# Schedule registration runs when the worker starts. Resume only schedules
# that `pause` changed; schedules paused manually remain paused.
if ! mise run temporal:schedules --state unpause --lock-owner "$$"; then
    echo "⚠️  Some Temporal schedules remain paused; retry with \`mise run wake\`." >&2
fi

# A stack that is up is no longer paused, is no longer failed (a `failed`
# marker outranks `paused` in git:workstatus, so a recovered worktree would
# keep reading as broken), and starts its idle clock from now.
rm -f "$gitdir/gram-stack-paused" "$gitdir/gram-stack-boot.failed" \
    "$gitdir/gram-stack-lastseen"
