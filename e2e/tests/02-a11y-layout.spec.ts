import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { signIn } from "./helpers";

// Accessibility (axe: no serious or critical issues) and layout at the three
// widths from the brief: 390, 1000 and 1440 px.
const widths = [390, 1000, 1440];
const pages = ["overview", "get-started", "players", "config", "modules", "coop", "deployment", "lantern", "lantern/crashes", "crossroads"];

test("pages pass axe and fit at 390, 1000 and 1440 px", async ({ page }) => {
  test.setTimeout(240_000);
  await signIn(page);
  const gamePath = new URL(page.url()).pathname.replace(/\/(dev|prod)\/.*$/, "");
  const errors: string[] = [];
  page.on("console", (m) => m.type() === "error" && errors.push(`${page.url()}: ${m.text()}`));
  const targets = [...pages.map((p) => `${gamePath}/prod/${p}`), `${gamePath.replace(/\/g\/.*/, "")}/members`, "/states"];
  for (const path of targets) {
    for (const w of widths) {
      await page.setViewportSize({ width: w, height: 900 });
      await page.goto(path);
      await page.waitForLoadState("networkidle");
      // A real page rendered: its h1, and no router "Not Found".
      await expect(page.locator("h1").first(), `${path} has no heading`).toBeVisible();
      await expect(page.getByText("Not Found", { exact: true })).toHaveCount(0);
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
      expect(overflow, `${path} overflows horizontally at ${w}px by ${overflow}px`).toBeLessThanOrEqual(1);
      await page.screenshot({ path: `test-results/screens/${path.replaceAll("/", "_")}-${w}.png`, fullPage: true });
      if (w === 1440 || w === 390) {
        const res = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"]).analyze();
        const bad = res.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
        expect(bad.map((v) => `${path}@${w}: ${v.id} (${v.nodes.length}) ${v.nodes[0]?.target}`)).toEqual([]);
      }
    }
  }
  expect(errors).toEqual([]);
});

test("sign-in page passes axe", async ({ page }) => {
  await page.goto("/signin");
  const res = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag22aa"]).analyze();
  expect(res.violations.filter((v) => v.impact === "serious" || v.impact === "critical").map((v) => v.id)).toEqual([]);
});
