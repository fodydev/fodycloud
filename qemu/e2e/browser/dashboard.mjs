// SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// The dashboard in a real browser (headless Chromium, Playwright): what the
// e2e suite's curl checks can't see, its JavaScript (htmx, app.js) under
// the strict CSP. Run by e2e/29-browser.sh in the Playwright image; prints
// one "PASS name" or "FAIL name: why" line per check, then exits 1 if any
// failed.
//
// Environment: FC_URL (https://dashboard.<domain>), FC_RESOLVE (Chromium's
// --host-resolver-rules: the server's IP for every name, the other servers'
// for their latency probes), FC_EMAIL, FC_PASSWORD, FC_APP (a running
// app of that student).
import { chromium } from "playwright";

const { FC_URL, FC_RESOLVE, FC_EMAIL, FC_PASSWORD, FC_APP } = process.env;
let failed = 0;
async function check(name, fn) {
  try {
    await fn();
    console.log(`PASS ${name}`);
  } catch (e) {
    failed++;
    console.log(`FAIL ${name}: ${String(e && e.message || e).split("\n")[0]}`);
  }
}
function must(ok, why) { if (!ok) throw new Error(why); }

const browser = await chromium.launch({ args: [`--host-resolver-rules=${FC_RESOLVE}`] });
// The test CA isn't in the container's trust store; the certificates are
// checked by the curl suites.
const context = await browser.newContext({ ignoreHTTPSErrors: true });
const page = await context.newPage();
const problems = [];
// A refused form answers 422 on purpose (the checks below send some), and
// Chromium logs every 4xx answer as a console error.
page.on("console", (m) => { if (m.type() === "error" && !/status of 422\b/.test(m.text())) problems.push(m.text()); });
page.on("pageerror", (e) => problems.push(String(e)));

try {
  await check("sign in through the form", async () => {
    await page.goto(`${FC_URL}/login`);
    await page.fill('input[name="email"]', FC_EMAIL);
    await page.fill('input[name="password"]', FC_PASSWORD);
    await Promise.all([page.waitForURL(/\/apps/), page.click('form[action="/login"] button[type="submit"], form[action="/login"] button')]);
  });

  await check("a link can't put its own text in the alert box (?error=)", async () => {
    await page.goto(`${FC_URL}/apps?error=Your+account+is+suspended`);
    must(await page.locator(".flash.err").count() === 0, "an error box is shown");
    must(!(await page.content()).includes("suspended"), "the link's text is on the page");
  });

  await check("a failed New app form keeps what was typed", async () => {
    await page.goto(`${FC_URL}/apps/new`);
    await page.fill('input[name="name"]', "e2e-kept");
    await page.fill('input[name="repo_url"]', "https://example.com/not/a-forge");
    await page.fill('textarea[name="env"]', "KEEP_ME=1");
    await Promise.all([page.waitForEvent("load"), page.click('form[action="/apps"] button')]);
    await page.waitForSelector(".flash.err", { timeout: 10000 });
    must(await page.inputValue('input[name="name"]') === "e2e-kept", "the name is lost");
    must(await page.inputValue('input[name="repo_url"]') === "https://example.com/not/a-forge", "the URL is lost");
    must((await page.inputValue('textarea[name="env"]')).includes("KEEP_ME=1"), "the variables are lost");
  });

  // A second click while the page loads sends nothing more (positive
  // control: the first click posts once).
  await check("a form posts once, however many clicks", async () => {
    let posts = 0;
    const count = (r) => { if (r.method() === "POST" && new URL(r.url()).pathname === "/apps") posts++; };
    page.on("request", count);
    await Promise.all([page.waitForEvent("load"), page.dblclick('form[action="/apps"] button')]);
    await page.waitForSelector(".flash.err", { timeout: 10000 });
    page.off("request", count);
    must(posts === 1, `${posts} posts`);
  });

  await check("the first Tab reaches a Skip to content link", async () => {
    await page.goto(`${FC_URL}/apps`);
    await page.keyboard.press("Tab");
    must(await page.evaluate(() => document.activeElement && document.activeElement.textContent.trim()) === "Skip to content", "no skip link first");
  });

  await check("the app page runs htmx 4 and app.js", async () => {
    await page.goto(`${FC_URL}/apps/${FC_APP}`);
    const v = await page.evaluate(() => window.htmx && window.htmx.version);
    must(typeof v === "string" && v.startsWith("4."), `htmx.version = ${v}`);
  });

  await check("the tabs are plain links: Logs opens the app's logs", async () => {
    await Promise.all([page.waitForURL(`**/apps/${FC_APP}/logs`), page.click('nav.tabs a:text-is("Logs")')]);
    must(await page.locator('nav.tabs a[aria-current="page"]').textContent() === "Logs", "Logs isn't the current tab");
  });

  await check("htmx fills the runtime log (hx-trigger load)", async () => {
    const pre = page.locator(`pre.log[data-log="runtime-${FC_APP}"]`);
    await page.waitForFunction((sel) => {
      const el = document.querySelector(sel);
      return el && el.textContent.trim() !== "…";
    }, `pre.log[data-log="runtime-${FC_APP}"]`, { timeout: 15000 });
    must(await pre.count() === 1, "one runtime log");
  });

  await check("the runtime log's next poll sends back its content's hash", async () => {
    const req = await page.waitForRequest((r) => r.url().includes(`/apps/${FC_APP}/runtime-log`) && !!r.headers()["fc-content-hash"], { timeout: 15000 });
    must(/^[0-9a-f]{24}$/.test(req.headers()["fc-content-hash"]), `hash ${req.headers()["fc-content-hash"]}`);
  });

  await check("the stack picker re-renders the frameworks of another language", async () => {
    await page.goto(`${FC_URL}/apps/${FC_APP}/settings`);
    await page.locator("details:has(form[action$='/stack']) summary").first().click();
    const form = page.locator(`form[action="/apps/${FC_APP}/stack"]`).first();
    await form.locator('select[name="language"]').selectOption("python");
    await page.waitForFunction((sel) => {
      const f = document.querySelector(sel);
      return f && [...f.querySelectorAll('select[name="framework"] option')].some((o) => o.value === "django");
    }, `form[action="/apps/${FC_APP}/stack"]`, { timeout: 10000 });
  });

  await check("Restart asks first; Cancel sends nothing", async () => {
    await page.goto(`${FC_URL}/apps/${FC_APP}`);
    await page.click(`form[action="/apps/${FC_APP}/restart"] button`);
    const dialog = page.locator("dialog.confirm-dialog[open]");
    await dialog.waitFor({ timeout: 5000 });
    must((await dialog.locator("#confirm-title").textContent()).includes(`Restart ${FC_APP}?`), "dialog title");
    await dialog.locator('button[value="cancel"]').click();
    await dialog.waitFor({ state: "hidden", timeout: 5000 }); // a closed dialog is never "visible"
    must(new URL(page.url()).pathname === `/apps/${FC_APP}`, `moved to ${page.url()}`);
  });

  let headPolled = false;
  await check("confirming restarts, and its log streams live (EventSource)", async () => {
    await page.click(`form[action="/apps/${FC_APP}/restart"] button`);
    const dialog = page.locator("dialog.confirm-dialog[open]");
    await dialog.waitFor({ timeout: 5000 });
    // The next "load" event: waitForLoadState would return at once, on the
    // page still showing the app before its restart.
    await Promise.all([page.waitForEvent("load"), dialog.locator('button[value="ok"]').click()]);
    headPolled = await page.locator("#app-head[hx-get]").count() === 1; // checked below
    await page.waitForSelector("[data-log-box][data-streaming]", { timeout: 30000 });
    await page.waitForSelector("[data-log-status].running, [data-log-status].failed", { timeout: 300000 });
    must(await page.locator("[data-log-status].running").count() > 0, "the restart failed");
  });

  // The header polled itself while the restart ran (no meta refresh, no
  // reload) and stops once the app settles.
  await check("the app's header updates itself, then stops polling", async () => {
    must(headPolled, "the header didn't poll while the restart ran");
    await page.waitForSelector("#app-head:not([hx-get]) .status.running", { timeout: 30000 });
    must(await page.locator('meta[http-equiv="refresh"]').count() === 0, "the page still has a meta refresh");
  });

  // On a phone the header folds into a menu (positive control: on the
  // desktop page above the links were in the bar, or the clicks would fail).
  await check("on a phone the header's links are behind a Menu button", async () => {
    const phone = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 390, height: 800 }, storageState: await context.storageState() });
    const p = await phone.newPage();
    p.on("pageerror", (e) => problems.push(String(e)));
    try {
      await p.goto(`${FC_URL}/apps`);
      const toggle = p.locator(".menu-toggle"), account = p.locator('#topmenu a:text-is("Account & API")');
      must(await toggle.isVisible(), "no Menu button");
      must(!(await account.isVisible()), "the menu is open before a tap");
      await toggle.click();
      must(await account.isVisible() && await toggle.getAttribute("aria-expanded") === "true", "the menu doesn't open");
      await p.keyboard.press("Escape");
      must(!(await account.isVisible()) && await toggle.getAttribute("aria-expanded") === "false", "Escape doesn't close it");
      must(await p.locator(".brand .wordmark").isVisible(), "the FodyCloud text is hidden");
    } finally {
      await phone.close();
    }
  });

  await check("on a desktop the links stay in the bar", async () => {
    await page.goto(`${FC_URL}/apps`);
    must(!(await page.locator(".menu-toggle").isVisible()) && await page.locator('#topmenu a:text-is("Account & API")').isVisible(), "the desktop header folds");
  });

  await check("no JavaScript error and no CSP violation on these pages", async () => {
    must(problems.length === 0, problems.join(" | "));
  });
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
