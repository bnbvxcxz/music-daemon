import { chromium, firefox } from "playwright";

const BASE_URL = (process.env.BASE_URL || "http://localhost:8081").replace(/\/+$/, "");
const BROWSER_ARG = (process.env.BROWSER || "firefox").toLowerCase();

function selectBrowsers() {
  if (BROWSER_ARG === "all") return ["firefox", "chromium"];
  if (BROWSER_ARG === "firefox" || BROWSER_ARG === "chromium") return [BROWSER_ARG];
  throw new Error(`Unsupported BROWSER=${BROWSER_ARG}; expected firefox, chromium, or all`);
}

async function runAuthFlow(browserName, isFirstBrowser) {
  const launcher = browserName === "chromium" ? chromium : firefox;
  const browser = await launcher.launch({ headless: true });
  const context = await browser.newContext();
  const page = await context.newPage();

  const failures = [];
  page.on("pageerror", (err) => {
    failures.push(`[${browserName}-auth] pageerror: ${err?.message || String(err)}`);
  });

  try {
    await page.goto(`${BASE_URL}/`, { waitUntil: "networkidle" });
    if (isFirstBrowser && page.url().includes("/setup")) {
      await page.locator('input[name="username"]').fill("admin");
      await page.locator('input[name="password"]').fill("e2e-admin-pass");
      await page.locator('input[name="confirm_password"]').fill("e2e-admin-pass");
      await Promise.all([
        page.waitForURL((u) => !u.pathname.startsWith("/setup"), { timeout: 10000 }),
        page.locator('form[action="/setup"] button[type="submit"]').click(),
      ]);
      await page.waitForLoadState("networkidle").catch(() => {});
    }

    // Ensure unauthenticated access redirects to /login
    if (page.url().includes("/login") === false) {
      await page.goto(`${BASE_URL}/logout`, { waitUntil: "networkidle" }).catch(() => {});
      // Also test POST /logout if /logout is POST-only
      await page.request.post(`${BASE_URL}/logout`).catch(() => {});
      await context.clearCookies();
      await page.goto(`${BASE_URL}/settings`, { waitUntil: "networkidle" });
    }
    if (!page.url().includes("/login")) {
      failures.push(`[${browserName}-auth] expected unauthenticated /settings to redirect to /login, got ${page.url()}`);
    }

    // Bad password shows error banner on /login
    await page.locator('input[name="username"]').fill("admin");
    await page.locator('input[name="password"]').fill("wrong-pass");
    await Promise.all([
      page.waitForLoadState("networkidle").catch(() => {}),
      page.locator('form[action="/login"] button[type="submit"]').click(),
    ]);
    if ((await page.locator(".err").count()) === 0) {
      failures.push(`[${browserName}-auth] expected .err banner on invalid /login`);
    }

    // Valid login succeeds and grants access to /settings
    await page.locator('input[name="username"]').fill("admin");
    await page.locator('input[name="password"]').fill("e2e-admin-pass");
    await Promise.all([
      page.waitForURL((u) => !u.pathname.startsWith("/login"), { timeout: 10000 }),
      page.locator('form[action="/login"] button[type="submit"]').click(),
    ]);
    await page.goto(`${BASE_URL}/settings`, { waitUntil: "networkidle" });
    if (page.url().includes("/login")) {
      failures.push(`[${browserName}-auth] authenticated admin was redirected to /login on /settings`);
    }

    // Create a non-admin member user (on first browser) and verify member is blocked from /settings (403)
    if (isFirstBrowser) {
      await page.request.post(`${BASE_URL}/settings/users`, {
        form: { username: "e2emember", password: "e2e-member-pass", role: "member" },
      });
    }
    await page.request.post(`${BASE_URL}/logout`).catch(() => {});
    await context.clearCookies();
    await page.goto(`${BASE_URL}/login`, { waitUntil: "networkidle" });
    await page.locator('input[name="username"]').fill("e2emember");
    await page.locator('input[name="password"]').fill("e2e-member-pass");
    await Promise.all([
      page.waitForURL((u) => !u.pathname.startsWith("/login"), { timeout: 10000 }),
      page.locator('form[action="/login"] button[type="submit"]').click(),
    ]);
    const memberSettingsRes = await page.goto(`${BASE_URL}/settings`, { waitUntil: "networkidle" });
    if (!memberSettingsRes || memberSettingsRes.status() !== 403) {
      failures.push(`[${browserName}-auth] expected member GET /settings = 403, got ${memberSettingsRes ? memberSettingsRes.status() : "null"}`);
    }

    if (failures.length > 0) {
      throw new Error(`E2E auth failures (${browserName}):\n- ${failures.join("\n- ")}`);
    }
    console.log(`[${browserName}] E2E auth smoke passed cleanly`);
  } finally {
    await browser.close();
  }
}

async function main() {
  const browsers = selectBrowsers();
  for (let i = 0; i < browsers.length; i++) {
    await runAuthFlow(browsers[i], i === 0);
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
