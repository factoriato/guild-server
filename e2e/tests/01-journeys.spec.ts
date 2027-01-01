import { expect, test, type Page } from "@playwright/test";
import { consoleApi, gameClient, owner, relayProbe, setupToken } from "./helpers";

// The four main journeys (IMPLEMENTATION_PROMPT M5), in order, on one account.
test.describe.configure({ mode: "serial" });

let page: Page;
let devKey = "";
let prodKey = "";
let gamePath = "";

test.beforeAll(async ({ browser }) => {
  page = await browser.newPage();
});

test("sign-up → onboarding → first player visible", async () => {
  await page.goto("/");
  await page.waitForURL("**/setup");
  await page.getByLabel(/Setup token/).fill(setupToken);
  await page.getByLabel("Your name").fill(owner.name);
  await page.getByLabel("Email").fill(owner.email);
  await page.getByLabel(/Password/).fill(owner.password);
  await page.getByLabel("Organization name").fill(owner.org);
  await page.getByRole("button", { name: "Create owner account" }).click();

  await page.waitForURL("**/new-game");
  await page.getByLabel("Game name").fill("Skyward Crew");
  await page.getByRole("button", { name: "Create game" }).click();
  await page.waitForURL("**/dev/get-started");
  gamePath = new URL(page.url()).pathname.replace(/\/dev\/get-started$/, "");
  await expect(page.getByText("1 of 6 steps observed").or(page.getByText("2 of 6 steps observed"))).toBeVisible();

  devKey = (await page.locator("dd.mono", { hasText: "pk_dev_" }).first().innerText()).trim().split(/\s/)[0];
  expect(devKey).toMatch(/^pk_dev_/);
  const player = await gameClient(devKey);
  // The step turns done from observation (the page polls every 5 s).
  await expect(page.locator('[data-step="2"]')).toHaveAttribute("data-done", "true", { timeout: 20_000 });
  await page.getByRole("link", { name: "See your players" }).click();
  await expect(page.getByRole("button", { name: player.id })).toBeVisible();

  // Save data from the "game": the storage step completes too.
  await player.api.put("/squire/v1/players/me/storage/save.slot1", { data: { value: { level: 3 } } });
  await page.goto(`${gamePath}/dev/get-started`);
  await expect(page.locator('[data-step="3"]')).toHaveAttribute("data-done", "true", { timeout: 20_000 });
});

test("Remote Config publish", async () => {
  await page.goto(`${gamePath}/prod/config`);
  await expect(page.getByRole("heading", { name: "Remote Config" })).toBeVisible();
  for (const [key, type, value] of [["cabin_chaos_level", "int", "3"], ["enemy_spawn_rate", "float", "1.0"]]) {
    await page.getByRole("button", { name: "Add key" }).click();
    const dlg = page.getByRole("dialog");
    await dlg.getByLabel("Key", { exact: true }).fill(key);
    await dlg.getByRole("combobox", { name: /^Type/ }).selectOption(type);
    await dlg.getByRole("textbox", { name: /^Value/ }).fill(value);
    await dlg.getByRole("button", { name: "Save to draft" }).click();
    await expect(dlg).toBeHidden();
  }
  await expect(page.getByText("2 changes")).toBeVisible();
  await page.getByRole("button", { name: "Publish to Production" }).click();
  const dlg = page.getByRole("dialog");
  await dlg.getByLabel(/What changed/).fill("Initial tuning");
  await dlg.getByRole("button", { name: "Publish to Production" }).click();
  await expect(page.getByText("live version v1")).toBeVisible();
  await expect(page.getByText("Initial tuning")).toBeVisible();

  const keys = await consoleApi(page, "GET", `/squire/api${gamePath.replace("/o/", "/orgs/").replace("/g/", "/games/")}/envs/${await envId(page, "production")}/keys`);
  prodKey = keys.body[0].display;
  const client = await gameClient(prodKey);
  const cfg = await (await client.api.get("/squire/v1/config")).json();
  expect(cfg.version).toBe(1);
  expect(cfg.values.cabin_chaos_level).toBe(3);
});

test("experiment ship", async () => {
  await page.goto(`${gamePath}/prod/crossroads`);
  await page.getByRole("button", { name: "New experiment" }).click();
  const dlg = page.getByRole("dialog");
  await dlg.getByLabel("Name").fill("Cabin chaos level 5");
  await dlg.getByLabel("Key", { exact: true }).fill("cabin_chaos_v2");
  await dlg.getByRole("combobox", { name: /^Remote Config key/ }).selectOption("cabin_chaos_level");
  await dlg.getByLabel("Variant B value").fill("5");
  await dlg.getByRole("button", { name: "Create draft" }).click();
  await expect(page.getByRole("heading", { name: "Cabin chaos level 5" })).toBeVisible();
  await page.getByRole("button", { name: "Start" }).click();
  await expect(page.getByText("Running")).toBeVisible();

  // Players get the experiment with their config.
  const client = await gameClient(prodKey);
  const cfg = await (await client.api.get("/squire/v1/config")).json();
  expect(cfg.experiments[0].config_key).toBe("cabin_chaos_level");

  await page.getByRole("button", { name: "Ship…" }).click();
  const ship = page.getByRole("dialog");
  await ship.getByRole("combobox", { name: /^Variant to ship/ }).selectOption("b");
  await ship.getByRole("button", { name: "Publish to Production" }).click();
  await expect(page.getByText(/Shipped b as Remote Config v2/)).toBeVisible();
  const after = await (await client.api.get("/squire/v1/config")).json();
  expect(after.version).toBe(2);
  expect(after.values.cabin_chaos_level).toBe(5);
  expect(after.experiments).toHaveLength(0);
});

test("Co-op session troubleshooting", async () => {
  await page.goto(`${gamePath}/dev/modules`);
  await page.getByRole("switch", { name: /Co-op Sessions/ }).click();
  await expect(page.getByText(/On since/)).toBeVisible();

  const host = await gameClient(devKey);
  const guest = await gameClient(devKey);
  const lobby = await (await host.api.post("/squire/v1/coop/lobbies", { data: { max_players: 4 } })).json();
  expect(lobby.code).toMatch(/^[A-HJ-NP-Z2-9]{6}$/);
  await guest.api.post("/squire/v1/coop/join", { data: { code: lobby.code } });
  const started = await (await host.api.post(`/squire/v1/coop/lobbies/${lobby.id}/start`)).json();
  const guestView = await (await guest.api.get(`/squire/v1/coop/lobbies/${lobby.id}`)).json();
  // Both players connect to the real relay for one telemetry report (every 10 s).
  const [h, g] = await Promise.all([relayProbe(started.relay.token), relayProbe(guestView.relay.token)]);
  expect(JSON.parse(h).bound).toBe(true);
  expect(JSON.parse(g).data_received).toBeGreaterThan(0);

  await page.goto(`${gamePath}/dev/coop`);
  await page.getByRole("link", { name: lobby.code }).click();
  await expect(page.getByRole("heading", { name: `Session ${lobby.code}` })).toBeVisible();
  await expect(page.getByText(/avg RTT \d+ ms/).first()).toBeVisible({ timeout: 30_000 });
  await expect(page.getByText(/relayed · \d+ samples/).first()).toBeVisible();

  // End the session with the typed code.
  if (await page.getByRole("button", { name: "End session" }).isVisible()) {
    await page.getByRole("button", { name: "End session" }).click();
    const dlg = page.getByRole("dialog");
    await dlg.getByLabel(/to confirm/).fill(lobby.code);
    await dlg.getByRole("button", { name: `End ${lobby.code}` }).click();
    await page.waitForURL(/\/coop$/);
  }
});

async function envId(p: Page, kind: string): Promise<string> {
  const org = gamePath.split("/")[2];
  const game = gamePath.split("/")[4];
  const g = await consoleApi(p, "GET", `/squire/api/orgs/${org}/games/${game}`);
  return g.body.environments.find((e: { kind: string }) => e.kind === kind).id;
}
