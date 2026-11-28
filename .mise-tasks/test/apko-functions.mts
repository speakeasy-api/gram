#!/usr/bin/env node

//MISE description="Run safety tests on an apko-built gram function image"
//MISE dir="{{ config_root }}/functions"

//USAGE flag "--image <image>" required=#true help="The name of the OCI image, including tag."
//USAGE flag "--tarball <tarball>" required=#true help="The path to the OCI tarball"

import * as fs from "node:fs/promises";
import * as path from "node:path";
import assert from "node:assert/strict";
import { $, chalk } from "zx";

const cleanups: Array<() => Promise<void>> = [];

async function createTempZip(functionsJS = ""): Promise<string> {
  const { stdout } = await $`mktemp -d`;
  const tmpDir = stdout.trim();
  const zipPath = path.join(tmpDir, "functions.zip");

  await fs.writeFile(path.join(tmpDir, "functions.js"), functionsJS);
  await $`touch ${path.join(tmpDir, "functions.py")}`;
  await $`echo '{}' > ${path.join(tmpDir, "manifest.json")}`;

  await $`cd ${tmpDir} && zip ${zipPath} functions.js functions.py manifest.json`;

  cleanups.push(async () => {
    await fs.rm(tmpDir, { recursive: true, force: true });
  });

  return zipPath;
}

async function main() {
  const imageBase = process.env["usage_image"];
  assert(imageBase, "--image is required");
  const tarballPath = process.env["usage_tarball"];
  assert(tarballPath, "--tarball is required");

  if (!imageBase.includes(":")) {
    throw new Error("--image must include a tag");
  }

  let arch: string = process.arch;
  if (arch === "x64") {
    arch = "amd64";
  }

  const image = `${imageBase}-${arch}`;

  let proc = await $`docker images --format json`;
  const existing = proc.stdout.split("\n").find((l) => {
    try {
      const { Repository, Tag } = JSON.parse(l);
      return `${Repository}:${Tag}` === image;
    } catch (e) {
      return false;
    }
  });

  if (existing) {
    console.log(`Image ${image} already exists locally, deleting it.`);
    await $`docker image rm --force ${image}`;
  }

  await $`docker image load -i ${tarballPath}`;
  proc = await $`docker images --format json`;
  const updated = proc.stdout.split("\n").find((l) => {
    try {
      const { Repository, Tag } = JSON.parse(l);
      return `${Repository}:${Tag}` === image;
    } catch (e) {
      return false;
    }
  });
  assert(updated, `Image ${image} not found after loading tarball`);

  const zipPath = await createTempZip();
  const codeBind = `${zipPath}:/data/code.zip`;
  const runScript = containerTester({ image, codeBind });

  let fail = false;
  console.log(chalk.yellowBright(`⏳ Running safety tests on image ${image}`));
  console.log(chalk.yellowBright("1. Checking world-writable directories"));
  let output = await runScript(
    String.raw`find / -type d -perm -0002 ! -perm -1000 -exec ls -ld {} \;`,
  );
  if (output) {
    console.error(chalk.redBright("Found world-writable directories:"));
    console.error(output);
    fail = true;
  } else {
    console.log(chalk.greenBright("No world-writable directories found"));
  }

  console.log(chalk.yellowBright("2. Checking for setuid/setgid files"));
  output = await runScript(String.raw`find / -perm /6000 -type f`);
  if (output) {
    console.error(chalk.redBright("Found setuid/setgid files:"));
    console.error(output);
    fail = true;
  } else {
    console.log(chalk.greenBright("No setuid/setgid files found"));
  }

  for (const user of ["gram", "gram-fn"]) {
    console.log(
      chalk.yellowBright(`3. Checking ${user} user only owns /home/${user}`),
    );
    output = await runScript(`find / -xdev -user ${user} 2>/dev/null`);
    if (output !== `/home/${user}`) {
      console.error(
        chalk.redBright(`Found other files owned by the ${user} user:`),
      );
      console.error(output);
      fail = true;
    } else {
      console.log(chalk.greenBright(`${user} owns only /home/${user}`));
    }
  }

  console.log(
    chalk.yellowBright(
      "4. Checking the running runner's /proc entries and privileges",
    ),
  );
  // Start the runner the way the image entrypoint does, then read its /proc
  // entries as both unprivileged users.
  output = await runScript(String.raw`
${startRunner}
for user in gram gram-fn; do
  for f in environ mem maps; do
    if su-exec $user cat /proc/$pid/$f >/dev/null 2>&1; then
      echo "/proc/<runner>/$f is readable by $user"
    fi
  done
done
status=$(grep -E '^(Uid|Gid|CapInh|CapPrm|CapEff|CapBnd|CapAmb|NoNewPrivs):' /proc/$pid/status | tr -s '\t ' ' ')
expected="Uid: 10000 10000 10000 10000
Gid: 10000 10000 10000 10000
CapInh: 0000000000000000
CapPrm: 00000000000000e0
CapEff: 00000000000000e0
CapBnd: 00000000000000e0
CapAmb: 0000000000000000
NoNewPrivs: 1"
[ "$status" = "$expected" ] || { echo "unexpected runner status:"; echo "$status"; }
[ -d /proc/$pid ] || { echo "runner exited during the check:"; cat /tmp/runner.log; }
kill $pid
`);
  if (output) {
    console.error(chalk.redBright("Runner process is not isolated:"));
    console.error(output);
    fail = true;
  } else {
    console.log(
      chalk.greenBright(
        "Runner /proc entries are private and privileges are minimal",
      ),
    );
  }

  console.log(
    chalk.yellowBright(
      "5. Checking what function code can reach in a tool call",
    ),
  );
  const probeZip = await createTempZip(functionProbe);
  const runProbe = containerTester({
    image,
    codeBind: `${probeZip}:/data/code.zip`,
  });
  output = await runProbe(String.raw`
[ "$RUNNER_LANGUAGE" = javascript ] || { echo '{"skipped":true}'; exit 0; }
${startRunner}
cat > /tmp/call.mjs <<'SCRIPT'
${toolCallClient}
SCRIPT
node /tmp/call.mjs
kill $pid
`);
  try {
    const probe = JSON.parse(output);
    if (probe.skipped) {
      console.log(
        chalk.greenBright("Skipped: image has no JavaScript runtime"),
      );
    } else {
      assert.deepEqual(probe, {
        status: 200,
        body: {
          uid: 10001,
          gid: 10001,
          groups: [10001],
          readParentEnviron: false,
          readParentMaps: false,
          signalParent: false,
          listRunnerHome: false,
          writeWorkDir: false,
          readCode: true,
        },
      });
      console.log(
        chalk.greenBright(
          "Function code runs as gram-fn and cannot reach the runner",
        ),
      );
    }
  } catch (e) {
    console.error(chalk.redBright("Function code isolation check failed:"));
    console.error(output);
    console.error(e);
    fail = true;
  }

  console.log(
    chalk.yellowBright("6. Checking a cancelled call stops function code"),
  );
  // The runner cancels a call when the client goes away or the call times
  // out, and must be able to stop function code running as gram-fn.
  output = await runProbe(String.raw`
[ "$RUNNER_LANGUAGE" = javascript ] || { echo SKIPPED; exit 0; }
${startRunner}
cat > /tmp/call.mjs <<'SCRIPT'
${toolCallClient}
SCRIPT
fnprocs() { grep -ls '^Uid:[[:space:]]*10001[[:space:]]' /proc/[0-9]*/status 2>/dev/null | wc -l; }
TOOL_NAME=hang ABORT_MS=3000 node /tmp/call.mjs >/tmp/call.out 2>&1 &
client=$!
for _ in $(seq 1 25); do
  [ "$(fnprocs)" -gt 0 ] && break
  sleep 0.1
done
[ "$(fnprocs)" -gt 0 ] || { echo "function code did not start"; cat /tmp/runner.log; exit 0; }
wait $client || true
grep -q '"aborted":true' /tmp/call.out || { echo "call was not cancelled:"; cat /tmp/call.out; }
for _ in $(seq 1 50); do
  [ "$(fnprocs)" -eq 0 ] && break
  sleep 0.1
done
[ "$(fnprocs)" -eq 0 ] || { echo "function code still running after the call was cancelled"; grep -i 'kill\|sub-process' /tmp/runner.log | tail -5; }
kill $pid
`);
  if (output === "SKIPPED") {
    console.log(chalk.greenBright("Skipped: image has no JavaScript runtime"));
  } else if (output) {
    console.error(chalk.redBright("Cancelled call check failed:"));
    console.error(output);
    fail = true;
  } else {
    console.log(chalk.greenBright("Cancelling a call stops its function code"));
  }
  console.log();
  if (fail) {
    console.error(chalk.redBright("❌ One or more safety tests failed"));
    process.exit(1);
  } else {
    console.log(chalk.greenBright("✅ All safety tests passed"));
  }
}

// startRunner starts the runner as the image entrypoint does, as root with
// -user and -function-user, and waits for it to listen. 8888 is 0x22B8 in
// /proc/net/tcp.
const startRunner = String.raw`
gram-runner -user gram -function-user gram-fn -language $RUNNER_LANGUAGE >/tmp/runner.log 2>&1 &
pid=$!
for _ in $(seq 1 100); do
  [ -d /proc/$pid ] || break
  grep -qi ':22B8 ' /proc/net/tcp /proc/net/tcp6 2>/dev/null && break
  sleep 0.1
done
if [ ! -d /proc/$pid ] || ! grep -qi ':22B8 ' /proc/net/tcp /proc/net/tcp6; then
  echo "runner failed to start:"
  cat /tmp/runner.log
  exit 0
fi
`;

// functionProbe is function code that reports its identity and what it can
// reach of the runner and the image.
const functionProbe = `
import fs from "node:fs";

function attempt(fn) {
  try {
    fn();
    return true;
  } catch {
    return false;
  }
}

export async function handleToolCall({ name }) {
  if (name === "hang") {
    // Never respond. The interval keeps the event loop alive and holds
    // resolve, so the pending call (and its response pipe) stays reachable
    // and is not garbage collected.
    await new Promise((resolve) => setInterval(() => void resolve, 1000));
  }

  const ppid = process.ppid;
  const body = {
    uid: process.getuid(),
    gid: process.getgid(),
    groups: process.getgroups(),
    readParentEnviron: attempt(() => fs.readFileSync("/proc/" + ppid + "/environ")),
    readParentMaps: attempt(() => fs.readFileSync("/proc/" + ppid + "/maps")),
    signalParent: attempt(() => process.kill(ppid, 0)),
    listRunnerHome: attempt(() => fs.readdirSync("/home/gram")),
    writeWorkDir: attempt(() => fs.writeFileSync("/var/task/probe.txt", "x")),
    readCode: attempt(() => fs.readFileSync("/var/task/functions.js")),
  };
  return new Response(JSON.stringify(body), {
    headers: { "Content-Type": "application/json" },
  });
}
`;

// toolCallClient sends one tool call to the runner with a v01 bearer token
// sealed with the test GRAM_FUNCTION_AUTH_SECRET, and prints the status and
// JSON body. TOOL_NAME picks the tool (default "probe"). With ABORT_MS set, it
// cancels the request after that many milliseconds and prints
// {"aborted":true}.
const toolCallClient = `
import crypto from "node:crypto";

const key = Buffer.from(process.env.GRAM_FUNCTION_AUTH_SECRET, "base64");
const nonce = crypto.randomBytes(12);
const cipher = crypto.createCipheriv("aes-256-gcm", key, nonce);
const claims = JSON.stringify({
  id: crypto.randomUUID(),
  exp: Math.floor(Date.now() / 1000) + 60,
  sub: "tools:function:probe:probe",
});
const sealed = Buffer.concat([
  nonce,
  cipher.update(claims),
  cipher.final(),
  cipher.getAuthTag(),
]);

const abortMs = Number(process.env.ABORT_MS || 0);
let res;
try {
  res = await fetch("http://127.0.0.1:8888/tool-call", {
    method: "POST",
    headers: {
      Authorization: "Bearer v01." + sealed.toString("base64"),
      "Content-Type": "application/json",
    },
    body: JSON.stringify({ name: process.env.TOOL_NAME || "probe", input: {} }),
    signal: abortMs > 0 ? AbortSignal.timeout(abortMs) : undefined,
  });
} catch (e) {
  if (abortMs > 0 && e.name === "TimeoutError") {
    console.log(JSON.stringify({ aborted: true }));
    process.exit(0);
  }
  throw e;
}
const text = await res.text();
let body;
try {
  body = JSON.parse(text);
} catch {
  body = text;
}
console.log(JSON.stringify({ status: res.status, body }));
`;
function containerTester(opts: { image: string; codeBind: string }) {
  return async (script: string) => {
    const { image, codeBind } = opts;
    const wrapped = String.raw`
set -e
export GRAM_FUNCTION_AUTH_SECRET="dGVzdC1rZXktMTIzNDU2Nzg5MDEyMzQ1Njc4OTAxMjM="
export GRAM_PROJECT_ID="019b0849-297e-7d12-85d8-feceb2bee6ef"
export GRAM_DEPLOYMENT_ID="019b0849-7c1f-7b5c-8326-da62cb20aabd"
export GRAM_FUNCTION_ID="019b0849-a74f-7945-9ce1-1f0323b379da"
export GRAM_SERVER_URL="https://localhost:8080"
gram-runner -init -language $RUNNER_LANGUAGE
echo ==START==
${script}
`.trim();
    const proc =
      await $`docker run --entrypoint "" -v ${codeBind} --rm ${image} sh -c ${wrapped}`;
    const output = proc.stdout.split("==START==\n")[1].trim();
    return output;
  };
}

try {
  await main();
} finally {
  const res = await Promise.allSettled(cleanups.map((c) => c()));
  for (const r of res) {
    if (r.status === "rejected") {
      console.error("Cleanup error:", r.reason);
    }
  }
}
