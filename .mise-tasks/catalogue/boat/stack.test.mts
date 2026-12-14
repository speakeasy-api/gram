import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  mkdirSync,
  mkdtempSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";

// Exercise the resolved task environment (mise.toml can replace shell overrides).
// No real Docker, mise or database client is reachable on the fixture PATH.
test("Boat preflight fails closed before provisioning", (t) => {
  const root = mkdtempSync(join(realpathSync(tmpdir()), "catalogue-boat-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const stub = (name: string, body: string) =>
    writeFileSync(join(root, name), `#!/bin/bash\n${body}\n`, { mode: 0o755 });
  stub("uname", "echo Linux");
  stub("timeout", 'shift 3; exec "$@"');
  stub(
    "docker",
    `[[ $1 == --host && $2 == unix:///var/run/docker.sock ]] || exit 98
    shift 2
    case $1 in
    ps) echo "$CONTAINERS" ;;
    volume) echo "$VOLUMES" ;;
    *) echo 'unexpected Docker mutation' >&2; exit 99 ;;
  esac`,
  );
  const db =
    "postgres://gram:gram@127.0.0.1:5439/gram?sslmode=disable&search_path=public";
  const env = {
    HOME: root,
    PATH: root,
    BOAT_ID: "bx_test",
    DB_HOST: "127.0.0.1",
    GRAM_DATABASE_URL: db,
    GRAM_DATABASE_READ_REPLICA_URL: db,
    GRAM_CLICKHOUSE_URL:
      "clickhouse://gram:gram@127.0.0.1:9440/gram?secure=true&skip_verify=true",
    GRAM_CLICKHOUSE_GOMIGRATE_URL:
      "clickhouse://127.0.0.1:9440?database=gram&username=gram&password=gram&secure=true&skip_verify=true&x-multi-statement=true",
    CLICKHOUSE_HOST: "127.0.0.1",
    CLICKHOUSE_READ_HOST: "127.0.0.1",
    GRAM_REDIS_CACHE_ADDR: "127.0.0.1:5445",
    TEMPORAL_ADDRESS: "127.0.0.1:17233",
    PUBSUB_EMULATOR_HOST: "localhost:8088",
    GRAM_DEVIDP_DB: `file:${root}/local/devidp/devidp.db`,
    GRAM_BIND_IP: "127.0.0.1",
    GRAM_INFRA_BIND_IP: "127.0.0.1",
    GRAM_SITE_URL: "https://localhost:5173",
    GRAM_SERVER_URL: "https://localhost:8080",
    GRAM_DEVIDP_BACKEND: "local",
    GRAM_DEVIDP_EXTERNAL_URL: "https://localhost:35291",
  };
  function refuse(task: string, overrides: NodeJS.ProcessEnv, error: RegExp) {
    const result = spawnSync(
      "/bin/bash",
      [join(import.meta.dirname, `${task}.sh`)],
      {
        cwd: root,
        env: { ...env, ...overrides },
        encoding: "utf8",
      },
    );
    assert.equal(result.status, 1, result.stderr);
    assert.match(result.stderr, error);
    assert.doesNotMatch(result.stderr, /unexpected Docker mutation/);
  }
  refuse("init", { BOAT_ID: "" }, /disposable Boat/);
  refuse("init", { DOCKER_HOST: "tcp://remote.invalid" }, /local Docker/);
  refuse("init", { DOCKER_CONFIG: root }, /Docker configuration/);
  refuse(
    "init",
    { GRAM_DATABASE_URL: `${db}&host=remote.invalid` },
    /non-default/,
  );
  refuse(
    "init",
    { GRAM_CLICKHOUSE_GOMIGRATE_URL: "clickhouse://remote.invalid" },
    /non-default/,
  );
  refuse("init", { VOLUMES: "existing" }, /empty Docker/);
  refuse("init", { CONTAINERS: "existing" }, /empty Docker/);
  const state = join(root, "local/cache/boat");
  mkdirSync(state, { recursive: true });
  refuse("init", {}, /Existing or partial/);
  refuse("resume", {}, /No completed bootstrap/);
  writeFileSync(join(state, "ready"), "fixture");
  refuse("resume", {}, /Missing or linked IDP database/);
});

test("guest Git identity is process-local even with an empty HOME", (t) => {
  const home = mkdtempSync(join(tmpdir(), "boat-identity-"));
  t.after(() => rmSync(home, { recursive: true, force: true }));
  const result = spawnSync(
    "bash",
    [
      "-ec",
      `
    source "$1"
    clean git config --get user.name
    clean git config --get user.email
    ! git config --global --get user.email
  `,
      "bash",
      join(import.meta.dirname, "_stack.sh"),
    ],
    {
      cwd: home,
      env: {
        HOME: home,
        USER: "guest",
        PATH: process.env.PATH,
        BOAT_ID: "bx_test",
      },
      encoding: "utf8",
    },
  );
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stdout.trim(), "Catalogue Guest\ncatalogue@example.test");
});

test("a healthy endpoint without a verifiable owner cannot be reused", () => {
  const result = spawnSync(
    "bash",
    [
      "-ec",
      `
    source "$1"
    ss() { echo 'LISTEN 0 511 127.0.0.1:5173'; }
    probe() { return 0; }
    app_ready 5173 5173 guest:dashboard https://localhost:5173
  `,
      "bash",
      join(import.meta.dirname, "_stack.sh"),
    ],
    { encoding: "utf8" },
  );
  assert.equal(result.status, 1);
  assert.match(result.stderr, /Unknown listener/);
});

test("only an interrupted install blocks the next capture", (t) => {
  const root = mkdtempSync(join(tmpdir(), "boat-capture-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  mkdirSync(join(root, "local/cache/boat"), { recursive: true });
  writeFileSync(
    join(root, "mise"),
    `#!/bin/bash
    case "$*" in
      *"log in to the local dashboard"*) echo '{"value":"authenticated","rpc":[]}' ;;
      *"open the catalogue Add dialog"*) echo "$DIALOG" ;;
      *"find the catalogue install action"*) echo '{"value":"Add to Project","rpc":[]}' ;;
      *"install the catalogue entry"*) echo '{"action":"reach the setup route","rpc":[]}' ;;
    esac
  `,
    { mode: 0o755 },
  );
  function capture(dialog: object, endpoint = "") {
    const result = spawnSync(
      process.execPath,
      [join(import.meta.dirname, "capture.mts")],
      {
        cwd: root,
        encoding: "utf8",
        env: {
          PATH: root,
          usage_entry: "example.test/mcp",
          usage_step: "Setup plan",
          usage_endpoint: endpoint,
          DIALOG: JSON.stringify({ ...dialog, rpc: [] }),
        },
      },
    );
    assert.equal(result.status, 1);
    return result.stderr;
  }
  assert.match(
    capture({ action: "find the dialog" }),
    /Could not find the dialog/,
  );
  const picker = {
    value: JSON.stringify(["Alternate", "Guided\nexample.test"]),
  };
  assert.match(capture(picker), /--endpoint.*Alternate.*Guided example.test/);
  assert.match(capture(picker, "Unknown"), /--endpoint/);
  assert.match(capture({ value: '["Same","Same"]' }, "Same"), /--endpoint/);
  assert.match(capture({ value: "null" }, "Unknown"), /No endpoint picker/);
  assert.match(
    capture(picker, "Guided example.test"),
    /Could not reach the setup route/,
  );
  assert.match(capture(picker), /Incomplete or invalid wizard state/);
});
