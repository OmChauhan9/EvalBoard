import { test, expect } from "@playwright/test";

test("filter standings, inspect a benchmark and triage its findings", async ({
  page,
}) => {
  await page.goto("/");
  await page.getByLabel("Effort", { exact: true }).selectOption("medium");
  await expect(page.locator(".standings tbody tr")).toHaveCount(1);
  await page.getByLabel("Effort", { exact: true }).selectOption("");
  await page.getByRole("link", { name: "Code Reviews" }).click();
  await page.getByRole("link", { name: /Gemini 4 Neon/ }).click();
  await expect(
    page.getByRole("heading", { name: "Review findings" }),
  ).toBeVisible();
  await page.keyboard.press("w");
  await expect(page.locator(".metrics")).toContainText("80.0%");
  await page.keyboard.press("p");
  await expect(page.locator(".metrics")).toContainText("70.0%");
  await page.keyboard.press("ArrowUp");
  await page.keyboard.press("v");
  await expect(page.locator(".metrics")).toContainText("80.0%");
  await page.keyboard.press("ArrowUp");
  await page.keyboard.press("ArrowUp");
  await page.getByLabel("Ground truth").selectOption("rows-leak");
  await expect(page.getByLabel("Ground truth")).toHaveValue("rows-leak");
  await page.getByRole("heading", { name: "Review findings" }).click();
  await page.keyboard.press("v");
  await expect(page.locator(".finding .plain span").first()).toHaveText(
    "valid",
  );
  await page.reload();
  await expect(page.locator(".metrics")).toContainText("80.0%");
  await page.getByLabel("Ground truth").selectOption("sql-injection");
  await expect(page.locator(".metrics")).toContainText("90.0%");
  await page
    .getByPlaceholder("Describe a finding")
    .fill("Check the empty response");
  await page.getByRole("button", { name: "Add finding" }).click();
  await expect(page.getByText(/Check the empty response/)).toBeVisible();
});

test("run mock suite, stream progress, inspect failures and tag a span", async ({
  page,
}) => {
  await page.goto("/");
  await page.getByText("Run bench", { exact: true }).click();
  await page
    .getByRole("combobox", { name: "Benchmark", exact: true })
    .selectOption("rule-follow");
  await page.getByRole("button", { name: "Start mock run" }).click();
  await expect(page.getByRole("status")).toHaveText(/(\d+) of \1 complete/);
  await page.getByRole("button", { name: /View run/ }).click();
  await page
    .getByRole("button", { name: /linkedin-note-with-portfolio/ })
    .click();
  await page.getByRole("button", { name: /Checks/ }).click();
  await expect(page.locator(".check .bad").last()).toBeVisible();
  await page.getByRole("button", { name: /Trace/ }).click();
  await page.getByRole("button", { name: /fetch_url/ }).click();
  await page.getByLabel("Tag span").selectOption("ignored_rule");
  await page.getByRole("button", { name: "Remove ignored_rule" }).click();
  await expect(
    page.getByRole("button", { name: "Remove ignored_rule" }),
  ).toHaveCount(0);
  await page.getByLabel("Tag case").selectOption("missing_context");
  await expect(
    page.getByRole("button", { name: "Remove missing_context" }),
  ).toBeVisible();
  await page.getByRole("link", { name: "Error analysis" }).click();
  await page
    .getByRole("combobox", { name: "Benchmark", exact: true })
    .selectOption("rule-follow");
  await expect(page.getByText("missing_context")).toBeVisible();
});

test("local inbox and JSONL file imports grade the chosen case", async ({
  page,
}) => {
  await page.goto("/#benchmarks/rule-follow");
  await page.getByRole("button", { name: "Import session" }).click();
  await page.getByText("Write a conventional commit").click();
  await page
    .getByRole("combobox", { name: "Case", exact: true })
    .selectOption("commit-message-format");
  await page.getByRole("button", { name: "Import & grade" }).click();
  await expect(page.locator(".metrics")).toContainText("1 / 1");
  await page.getByRole("button", { name: "Import session" }).click();
  await page.getByLabel("Upload transcript").setInputFiles({
    name: "test.jsonl",
    mimeType: "application/json",
    buffer: Buffer.from('{"type":"PLANNER_RESPONSE","content":"bad title"}'),
  });
  await page
    .getByRole("combobox", { name: "Benchmark", exact: true })
    .selectOption("rule-follow");
  await page
    .getByRole("combobox", { name: "Case", exact: true })
    .selectOption("commit-message-format");
  await page.getByRole("button", { name: "Import & grade" }).click();
  await expect(page.locator(".metrics")).toContainText("0 / 1");
  await page.getByRole("button", { name: /Checks/ }).click();
  await expect(page.locator(".check").first()).toContainText("regex");
  await page.getByRole("link", { name: "Run history" }).click();
  await page.getByLabel("Run source").selectOption("import");
  await expect(page.locator("tbody tr")).toHaveCount(2);
});

test("narrow screens keep the run and diff accessible", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 820 });
  await page.goto("/");
  const model = page.locator(".standings .model").first();
  await expect(model).toBeVisible();
  expect(await model.evaluate((el) => el.clientHeight)).toBeLessThan(80);
  await page.getByRole("link", { name: "OSS Fixes" }).click();
  await page.getByRole("link", { name: /Claude Sonnet/ }).click();
  await page.getByRole("button", { name: "Diff", exact: true }).click();
  await expect(page.locator("pre")).toContainText("out.Duration");
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(
    390,
  );
});

test("import project previews sessions, skips duplicates and reports failures", async ({
  page,
}) => {
  await page.goto("/");
  await page.getByRole("button", { name: "Import session" }).click();
  await page.getByRole("tab", { name: "Import project" }).click();
  await expect(page.getByRole("button", { name: /archive/ })).toBeVisible();
  await expect(page.getByRole("button", { name: /example/ })).toBeVisible();
  await page.getByRole("button", { name: /Select all/ }).click();
  await expect(
    page.getByText(/3 sessions \(2 new, 1 already imported\)/),
  ).toBeVisible();
  await page.getByRole("button", { name: /Import 2 new sessions/ }).click();
  await expect(page.getByRole("status")).toContainText(
    "1 imported · 1 skipped · 1 failed",
  );
  await expect(page.locator(".batch-results")).toContainText("broken.jsonl");
  await page.getByRole("button", { name: "View run history" }).click();
  await expect(
    page.getByRole("heading", { name: "Run history" }),
  ).toBeVisible();
  await page.getByLabel("Run source").selectOption("import");
  await expect(page.locator("tbody tr")).toHaveCount(3);
});
