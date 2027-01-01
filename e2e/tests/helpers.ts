import { execFile } from "node:child_process";
import { request, type APIRequestContext, type Page } from "@playwright/test";

export const base = process.env.E2E_BASE_URL ?? "http://localhost:8700";
export const owner = { name: "Alex M.", email: "alex@skyward.example", password: "correct horse battery", org: "Skyward Studio" };
export const setupToken = process.env.E2E_SETUP_TOKEN ?? "e2e-setup-token";
export const composeFile = new URL("../../deploy/compose/docker-compose.yml", import.meta.url).pathname;

export async function signIn(page: Page) {
  await page.goto("/signin");
  await page.getByLabel("Email").fill(owner.email);
  await page.getByLabel("Password").fill(owner.password);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  // Wait for the redirect to the first game, not just the org.
  await page.waitForURL(/\/o\/org_[^/]+\/g\/gam_[^/]+\/(dev|prod)\//);
}

/** A game client, like the SDK: public key, then a player token. */
export async function gameClient(publicKey: string) {
  const ctx = await request.newContext({ baseURL: base, extraHTTPHeaders: { "X-Guild-Key": publicKey } });
  const res = await ctx.post("/squire/v1/auth/anonymous", { data: { platform: "windows", app_version: "1.4.1" } });
  if (!res.ok()) throw new Error(`sign-in failed: ${res.status()} ${await res.text()}`);
  const tokens = (await res.json()) as { player_id: string; access_token: string };
  const player = await request.newContext({ baseURL: base, extraHTTPHeaders: { "X-Guild-Key": publicKey, Authorization: `Bearer ${tokens.access_token}` } });
  return { id: tokens.player_id, api: player as APIRequestContext };
}

/** Console API calls with the page's session (cookies + CSRF). */
export async function consoleApi(page: Page, method: string, path: string, body?: unknown) {
  return page.evaluate(async ([m, p, b]) => {
    const csrf = document.cookie.match(/guild_csrf=([^;]+)/)?.[1] ?? "";
    const r = await fetch(p as string, { method: m as string, headers: { "Content-Type": "application/json", "X-Guild-CSRF": decodeURIComponent(csrf) }, body: b ? JSON.stringify(b) : undefined });
    return { status: r.status, body: r.status === 204 ? null : await r.json() };
  }, [method, path, body] as const);
}

/** Runs the relay's probe client inside the relay container (UDP stays inside Docker). */
export function relayProbe(token: string, seconds = 13): Promise<string> {
  return new Promise((resolve, reject) => {
    execFile("docker", ["compose", "-f", composeFile, "exec", "-T", "relay", "/usr/local/bin/relay", "probe", "-addr", "127.0.0.1:7777", "-token", token, "-seconds", String(seconds)],
      { encoding: "utf8", timeout: (seconds + 30) * 1000 }, (err, stdout, stderr) => (err ? reject(new Error(`${err.message}\n${stderr}`)) : resolve(stdout)));
  });
}
