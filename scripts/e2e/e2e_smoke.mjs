import { chromium, firefox } from "playwright";

const BASE_URL = (process.env.BASE_URL || "http://localhost:8080").replace(/\/+$/, "");
const BROWSER_ARG = (process.env.BROWSER || "firefox").toLowerCase();

function selectBrowsers() {
  if (BROWSER_ARG === "all") return ["firefox", "chromium"];
  if (BROWSER_ARG === "firefox" || BROWSER_ARG === "chromium") return [BROWSER_ARG];
  throw new Error(`Unsupported BROWSER=${BROWSER_ARG}; expected firefox, chromium, or all`);
}

async function runForBrowser(browserName) {
  const launcher = browserName === "chromium" ? chromium : firefox;
  const browser = await launcher.launch({ headless: true });
  const context = await browser.newContext();
  const page = await context.newPage();

  const failures = [];
  const monitoredTypes = new Set(["document", "script", "stylesheet", "xhr", "fetch"]);

  page.on("pageerror", (err) => {
    failures.push(`[${browserName}] pageerror: ${err?.message || String(err)}`);
  });
  page.on("console", (msg) => {
    if (msg.type() === "error") {
      failures.push(`[${browserName}] console.error: ${msg.text()}`);
    }
  });
  page.on("response", (res) => {
    const req = res.request();
    if (monitoredTypes.has(req.resourceType()) && res.status() >= 400) {
      failures.push(`[${browserName}] HTTP ${res.status()} on ${req.method()} ${res.url()} (${req.resourceType()})`);
    }
  });

  async function assertLayoutClean(stepLabel) {
    const sidebarCount = await page.locator(".sidebar").count();
    const mainCount = await page.locator("#main-content").count();
    if (sidebarCount !== 1 || mainCount !== 1) {
      failures.push(`[${browserName}] ${stepLabel}: expected 1 .sidebar & 1 #main-content, got sidebar=${sidebarCount} main=${mainCount}`);
    }
    const missingDisinherit = await page.evaluate(() => {
      const main = document.getElementById("main-content");
      if (!main) return [];
      return Array.from(main.querySelectorAll('[hx-select="unset"]'))
        .filter((el) => {
          const d = (el.getAttribute("hx-disinherit") || "").split(/\s+/);
          return !(d.includes("hx-select") && d.includes("hx-target") && d.includes("hx-swap"));
        })
        .map((el) => el.id || el.tagName);
    });
    if (missingDisinherit.length > 0) {
      failures.push(`[${browserName}] ${stepLabel}: hx-select="unset" missing hx-disinherit on: ${missingDisinherit.join(", ")}`);
    }
  }

  async function clickSidebarAndCheck(path) {
    const link = page.locator(`aside.sidebar a[href="${path}"]`).first();
    await link.waitFor({ state: "visible", timeout: 10000 });
    await Promise.all([
      page.waitForLoadState("networkidle").catch(() => {}),
      link.click(),
    ]);
    await page.waitForTimeout(200);
    await assertLayoutClean(`sidebar -> ${path}`);
  }

  try {
    console.log(`[${browserName}] Opening ${BASE_URL}/`);
    await page.goto(`${BASE_URL}/`, { waitUntil: "networkidle" });
    if (page.url().includes("/setup")) {
      await Promise.all([
        page.waitForURL((u) => !u.pathname.startsWith("/setup"), { timeout: 10000 }),
        page.locator('form[action="/setup"] button[type="submit"]').click(),
      ]);
      await page.waitForLoadState("networkidle").catch(() => {});
    }
    await assertLayoutClean("initial /");

    const navRoutes = [
      "/",
      "/library",
      "/search",
      "/stats",
      "/artists",
      "/activity",
      "/import",
      "/maintenance/health",
      "/duplicates",
      "/review",
      "/quarantine",
      "/settings",
      "/audit",
      "/logs",
    ];
    for (const route of navRoutes) {
      await clickSidebarAndCheck(route);
    }

    // Settings tabs, Test connection badge, and Flash toast routing
    await clickSidebarAndCheck("/settings");
    const settingsTabs = ["roots", "downloaders", "upgrades", "schedule", "appearance", "backup"];
    for (const tab of settingsTabs) {
      const tabLink = page.locator(`.tabs a[href="/settings?tab=${tab}"]`).first();
      await tabLink.waitFor({ state: "visible", timeout: 10000 });
      await Promise.all([
        page.waitForLoadState("networkidle").catch(() => {}),
        tabLink.click(),
      ]);
      await page.waitForTimeout(150);
      await assertLayoutClean(`settings tab=${tab}`);
    }

    // Downloaders tab: Test button inline badge (graceful degradation if slskd/yt-dlp unreachable)
    await page.locator('.tabs a[href="/settings?tab=downloaders"]').first().click();
    await page.waitForTimeout(200);
    const testBtn = page.locator('button[hx-post^="/settings/test-connection?service="]').first();
    await testBtn.waitFor({ state: "visible", timeout: 10000 });
    const svc = await testBtn.getAttribute("hx-post");
    const svcName = new URL(svc, BASE_URL).searchParams.get("service");
    await testBtn.click();
    const badgeTarget = page.locator(`#conn-test-${svcName} .badge`);
    await badgeTarget.waitFor({ state: "visible", timeout: 10000 });
    await assertLayoutClean(`settings test-connection (${svcName})`);

    // Upgrades tab: Save setting & verify .flash-toast routes to #flash-toast-stack and auto-dismisses
    await page.locator('.tabs a[href="/settings?tab=upgrades"]').first().click();
    await page.waitForTimeout(200);
    const saveUpgradesBtn = page.locator('form[action="/settings/upgrades"] button[type="submit"]').first();
    await saveUpgradesBtn.waitFor({ state: "visible", timeout: 10000 });
    await Promise.all([
      page.waitForLoadState("networkidle").catch(() => {}),
      saveUpgradesBtn.click(),
    ]);
    await page.waitForTimeout(250);
    await assertLayoutClean("settings save upgrades");

    const toastState = await page.evaluate(() => {
      const stack = document.getElementById("flash-toast-stack");
      const inStack = stack ? stack.querySelectorAll(".flash-toast").length : 0;
      const inMain = document.querySelectorAll("#main-content .flash-toast").length;
      return { hasStack: !!stack, inStack, inMain };
    });
    if (!toastState.hasStack || toastState.inStack < 1 || toastState.inStack > 3 || toastState.inMain !== 0) {
      failures.push(`[${browserName}] flash toast routing unexpected: ${JSON.stringify(toastState)}`);
    }
    // Verify auto-dismiss clears the toast within ~6s
    await page.waitForFunction(
      () => {
        const stack = document.getElementById("flash-toast-stack");
        return !stack || stack.querySelectorAll(".flash-toast").length === 0;
      },
      null,
      { timeout: 7000 }
    );

    // Sticky cookie persistence on /logs (md_logs_prefs)
    await page.goto(`${BASE_URL}/logs`, { waitUntil: "networkidle" });
    const levelSelect = page.locator('select[name="level"]').first();
    await levelSelect.waitFor({ state: "visible", timeout: 10000 });
    await Promise.all([
      page.waitForLoadState("networkidle").catch(() => {}),
      levelSelect.selectOption("ERROR"),
    ]);
    await page.goto(`${BASE_URL}/logs`, { waitUntil: "networkidle" });
    const persistedLevel = await page.locator('select[name="level"]').first().inputValue();
    if (persistedLevel !== "ERROR") {
      failures.push(`[${browserName}] md_logs_prefs did not persist level=ERROR across reload (got ${persistedLevel})`);
    }
    await Promise.all([
      page.waitForLoadState("networkidle").catch(() => {}),
      page.locator('select[name="level"]').first().selectOption("ALL"),
    ]);

    // Local search + Cover endpoint graceful degradation (must not 5xx)
    await page.goto(`${BASE_URL}/search?scope=local&q=test`, { waitUntil: "networkidle" });
    await assertLayoutClean("search local");

    const coverRes = await page.request.get(`${BASE_URL}/covers/11111111-1111-4111-8111-111111111111`);
    if (coverRes.status() >= 500) {
      failures.push(`[${browserName}] /covers/{mbid} returned HTTP ${coverRes.status()}`);
    }

    // Queue page polling container & HTMX delete safety
    await page.goto(`${BASE_URL}/queue`, { waitUntil: "networkidle" });
    await assertLayoutClean("queue page");
    const delBtn = page.locator('#queue-rows form[hx-post*="/delete"] button[type="submit"]').first();
    if ((await delBtn.count()) > 0) {
      await delBtn.click();
      await page.waitForTimeout(300);
      await assertLayoutClean("queue row delete");
    }

    // Mobile viewport horizontal-overflow check
    await page.setViewportSize({ width: 390, height: 844 });
    for (const mobilePath of ["/library", "/settings"]) {
      await page.goto(`${BASE_URL}${mobilePath}`, { waitUntil: "networkidle" });
      await assertLayoutClean(`mobile ${mobilePath}`);
      const overflow = await page.evaluate(() => ({
        scroll: document.documentElement.scrollWidth,
        client: document.documentElement.clientWidth,
      }));
      if (overflow.scroll > overflow.client) {
        failures.push(`[${browserName}] mobile ${mobilePath} horizontal overflow: scrollWidth=${overflow.scroll} > clientWidth=${overflow.client}`);
      }
    }

    if (failures.length > 0) {
      throw new Error(`E2E smoke failures (${browserName}):\n- ${failures.join("\n- ")}`);
    }
    console.log(`[${browserName}] E2E smoke passed cleanly`);
  } finally {
    await browser.close();
  }
}

async function main() {
  const browsers = selectBrowsers();
  for (const b of browsers) {
    await runForBrowser(b);
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});