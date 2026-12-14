#!/usr/bin/env node

//MISE description="Capture a guided catalogue setup on the disposable stack"
//MISE dir="{{ config_root }}"
//USAGE flag "--entry <entry>" required=#true help="Canonical catalogue ID, e.g. com.github/mcp"
//USAGE flag "--step <step>" required=#true help="Expected label in the setup plan, e.g. Enter app credentials"
//USAGE flag "--endpoint <endpoint>" help="Exact endpoint label printed by capture when Configure offers multiple choices"

import { execFileSync, spawnSync } from "node:child_process";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";

const entry = process.env.usage_entry;
const step = process.env.usage_step?.trim();
const endpoint = process.env.usage_endpoint?.trim().replace(/\s+/g, " ");
if (!entry || !/^[a-zA-Z0-9._-]+\/[a-zA-Z0-9._-]+$/.test(entry) || !step) {
  throw new Error(
    "Provide --entry <canonical catalogue ID> and --step <expected label>.",
  );
}

// Figma has no guided setup, and advancing past endpoint selection can
// auto-install it without a separate confirmation.
if (entry === "com.figma.mcp/mcp") {
  throw new Error("This catalogue entry does not have a guided setup.");
}

execFileSync("mise", ["run", "catalogue:boat:resume"], { stdio: "inherit" });

const origin = "https://localhost:5173";
const catalogPath = "/speakeasy/projects/default/mcp/catalog";
const setupPath = /^\/speakeasy\/projects\/default\/mcp\/[a-z0-9-]+\/setup$/;
const rpcPath =
  /^https?:\/\/localhost:(?:8080|5173)\/rpc\/([a-zA-Z0-9_.]+)(?:[?#]|$)/;
const key = encodeURIComponent(entry);
const cacheDir = "local/cache/boat";
const pathFile = `${cacheDir}/${key}.setup-path`;
const screenshot = `.playwright-cli/boat-${key}.png`;
const session = `-s=boat-capture-${process.pid}`;
const saved = existsSync(pathFile)
  ? readFileSync(pathFile, "utf8").trim()
  : null;
if (saved !== null && !setupPath.test(saved)) {
  throw new Error(
    "Incomplete or invalid wizard state. Use a new guest rather than adding the entry twice.",
  );
}

const endpointFile = `${cacheDir}/${key}.endpoint`;
if (
  saved !== null &&
  endpoint &&
  (!existsSync(endpointFile) || readFileSync(endpointFile, "utf8") !== endpoint)
) {
  throw new Error(
    "The saved setup does not match --endpoint. Use a new guest.",
  );
}

function playwright(command: string, ...args: string[]): string {
  const result = spawnSync(
    "mise",
    ["run", "--skip-deps", "playwright", "--", session, command, ...args],
    {
      encoding: "utf8",
      timeout: 150_000,
      env: { ...process.env, NO_UPDATE_NOTIFIER: "1", MISE_QUIET: "1" },
    },
  );
  const output = `${result.stdout ?? ""}\n${result.stderr ?? ""}`;
  if (result.status !== 0 || /^### Error\b/m.test(output)) {
    const hint = output.includes("Chromium distribution 'chrome' is not found")
      ? " Install system Google Chrome before running this task."
      : "";
    throw new Error(`Playwright ${command} failed.${hint}`);
  }
  return result.stdout;
}

function runCode(body: string): string {
  const stdout = playwright(
    "run-code",
    `async page => {
    const rpc = new Set();
    const onResponse = response => {
      const method = ${rpcPath}.exec(response.url())?.[1];
      if (method && response.status() >= 400) {
        rpc.add(response.status() + ' ' + method);
      }
    };
    page.on('response', onResponse);
    let action = 'open wizard';
    try {
      const value = await (async () => { ${body} })();
      return { value, rpc: [...rpc] };
    } catch {
      return { action, rpc: [...rpc] };
    } finally {
      page.off('response', onResponse);
    }
  }`,
    "--raw",
  );
  const result = JSON.parse(stdout) as {
    value?: string;
    action?: string;
    rpc: string[];
  };
  for (const error of result.rpc) console.error(`RPC ${error}`);
  if (result.action) throw new Error(`Could not ${result.action}.`);
  if (!result.value) throw new Error("Playwright returned no capture result.");
  return result.value;
}

try {
  playwright("open", "about:blank", "--config=.playwright/cli.config.json");
  runCode(`
    action = 'log in to the local dashboard';
    const catalog = ${JSON.stringify(origin + catalogPath)};
    await page.goto(catalog, {timeout: 90000});
    await page.getByRole('button', { name: 'Log in', exact: true }).click({timeout: 30000});
    await page.waitForURL(catalog, {timeout: 20000});
    return 'authenticated';
  `);
  let installButton: string | null = null;
  if (saved === null) {
    const labels = JSON.parse(
      runCode(`
      page.setDefaultTimeout(15000);
      action = 'open the catalogue Add dialog';
      await page.locator(${JSON.stringify(`a[href$="/mcp/catalog/${key}"]`)})
        .getByRole('button', { name: 'Add', exact: true }).click();
      const endpoints = page.getByRole('dialog', { name: /^Configure / });
      const configure = page.getByRole('dialog', { name: 'Add to Project', exact: true });
      action = 'find the endpoint selection or configuration step';
      await endpoints.or(configure).first().waitFor();
      if (!await endpoints.isVisible()) return 'null';
      const choices = endpoints.locator('label').filter({ has: page.getByRole('checkbox') });
      return JSON.stringify(await choices.allInnerTexts());
    `),
    ) as string[] | null;
    const choices = labels?.map((label) => label.trim().replace(/\s+/g, " "));
    const selected =
      endpoint || (choices?.length === 1 ? choices[0] : undefined);
    if (
      choices &&
      (!selected || choices.filter((label) => label === selected).length !== 1)
    ) {
      throw new Error(
        `Pass --endpoint with one unique guided endpoint label: ${JSON.stringify(choices)}`,
      );
    }
    if (!choices && endpoint)
      throw new Error("No endpoint picker was shown. Omit --endpoint.");

    installButton = runCode(`
      page.setDefaultTimeout(15000);
      const configure = page.getByRole('dialog', { name: 'Add to Project', exact: true });
      const guardrails = page.getByRole('dialog', { name: /^Guardrails for / });
      const continueButton = { name: 'Continue', exact: true };
      const selected = ${JSON.stringify(selected ?? null)};
      if (selected) {
        action = 'select only the requested endpoint';
        const endpoints = page.getByRole('dialog', { name: /^Configure / });
        const target = endpoints.getByRole('checkbox', { name: selected, exact: true });
        if (await target.count() !== 1) throw new Error();
        const checked = endpoints.getByRole('checkbox', { checked: true });
        for (const box of (await checked.all()).reverse()) await box.uncheck();
        await target.check();
        if (await checked.count() !== 1 || !await target.isChecked()) throw new Error();
        await endpoints.getByRole('button', continueButton).click();
      }

      action = 'find the catalogue install action';
      const next = configure.getByRole('button', continueButton);
      const add = configure.getByRole('button', { name: 'Add to Project', exact: true });
      await next.or(add).first().waitFor();
      if (await next.isVisible()) {
        action = 'continue to Guardrails';
        await next.click();
        action = 'find the Guardrails Skip button';
        await guardrails.getByRole('button', { name: 'Skip', exact: true }).click({ trial: true });
        return 'Skip';
      }
      await add.click({ trial: true });
      return 'Add to Project';
    `);
    if (installButton !== "Skip" && installButton !== "Add to Project") {
      throw new Error("Unexpected catalogue install action.");
    }
    // Reserve only once the install action is ready. An interrupted or
    // concurrent capture must not install a second copy of the entry.
    writeFileSync(pathFile, "pending", { flag: "wx" });
    if (selected) writeFileSync(endpointFile, selected);
  }
  const wizard = runCode(`
    page.setDefaultTimeout(15000);
    const saved = ${JSON.stringify(saved)};
    if (saved !== null) {
      action = 'open the cached setup path';
      await page.goto(${JSON.stringify(origin)} + saved);
    } else {
      action = 'install the catalogue entry';
      const name = ${JSON.stringify(installButton)};
      const dialogName = name === 'Skip' ? /^Guardrails for / : /^Add to Project$/;
      await page.getByRole('dialog', { name: dialogName })
        .getByRole('button', { name, exact: true }).click();
    }
    action = 'reach the setup route';
    await page.waitForURL(url => url.origin === ${JSON.stringify(origin)} && ${setupPath}.test(url.pathname));
    return page.evaluate(() => location.pathname);
  `);
  if (!setupPath.test(wizard) || (saved !== null && wizard !== saved)) {
    throw new Error("Unexpected setup path. No screenshot taken.");
  }
  if (saved === null) {
    writeFileSync(pathFile, `${wizard}\n`);
  }

  mkdirSync(".playwright-cli", { recursive: true });
  runCode(`
    page.setDefaultTimeout(15000);
    action = 'find the setup plan';
    const rail = page.getByRole('navigation', { name: / setup steps$/ });
    const wizard = rail.locator('xpath=ancestor::*[.//h2 and .//section][1]');
    await wizard.getByRole('heading', { name: 'Setup plan', exact: true }).waitFor();
    action = 'find the expected setup step';
    await rail.getByText(${JSON.stringify(step)}, { exact: true }).waitFor();
    action = 'capture the setup wizard';
    await wizard.screenshot({ path: ${JSON.stringify(resolve(screenshot))} });
    return 'captured';
  `);
  console.log(screenshot);
} finally {
  try {
    playwright("close");
  } catch {
    console.error("Could not close the capture browser.");
  }
}
