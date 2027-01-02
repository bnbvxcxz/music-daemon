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
  let expectBadDirPost = false;
  let expectBadWantedPost = false;
  let expectBadCoverPost = false;
  const monitoredTypes = new Set(["document", "script", "stylesheet", "xhr", "fetch"]);

  page.on("pageerror", (err) => {
    failures.push(`[${browserName}] pageerror: ${err?.message || String(err)}`);
  });
  page.on("console", (msg) => {
    if (msg.type() === "error") {
      if (expectBadDirPost && (msg.text().includes("/settings/directories") || msg.text().includes("status of 400"))) return;
      if (expectBadWantedPost && (msg.text().includes("/wanted") || msg.text().includes("status of 400"))) return;
      if (expectBadCoverPost && (msg.text().includes("/cover") || msg.text().includes("status of 400"))) return;
      failures.push(`[${browserName}] console.error: ${msg.text()}`);
    }
  });
  page.on("response", (res) => {
    const req = res.request();
    if (expectBadDirPost && res.status() === 400 && req.method() === "POST" && req.url().includes("/settings/directories")) return;
    if (expectBadWantedPost && res.status() === 400 && req.method() === "POST" && req.url().includes("/wanted")) return;
    if (expectBadCoverPost && res.status() === 400 && req.method() === "POST" && req.url().includes("/cover")) return;
    if (res.status() >= 400) {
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
      "/artists",
      "/activity",
      "/import",
      "/maintenance/health",
      "/review",
      "/settings",
      "/logs",
    ];
    for (const route of navRoutes) {
      await clickSidebarAndCheck(route);
    }
    const auditTab = page.locator('.tabs a[href="/logs?tab=audit"]').first();
    await auditTab.waitFor({ state: "visible", timeout: 10000 });
    await auditTab.click();
    await page.waitForTimeout(150);
    await assertLayoutClean("logs tab=audit");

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
    const pauseBtn = page.locator('#logs-pause-btn[data-ui-action="logs-pause"]');
    if ((await pauseBtn.count()) === 1) {
      const beforeTxt = (await pauseBtn.textContent() || "").trim();
      await pauseBtn.click();
      await page.waitForTimeout(100);
      const afterTxt = (await pauseBtn.textContent() || "").trim();
      if (beforeTxt === afterTxt) {
        failures.push(`[${browserName}] delegated logs-pause did not toggle button text (${beforeTxt})`);
      }
      await pauseBtn.click();
    }

    // Local search + Cover endpoint graceful degradation (must not 5xx)
    await page.goto(`${BASE_URL}/search?scope=local&q=test`, { waitUntil: "networkidle" });
    await assertLayoutClean("search local");

    const coverRes = await page.request.get(`${BASE_URL}/covers/11111111-1111-4111-8111-111111111111`);
    if (coverRes.status() >= 500) {
      failures.push(`[${browserName}] /covers/{mbid} returned HTTP ${coverRes.status()}`);
    }

    // Unmatched local artist page renders unified header without dead Remote MBZ View split toggle
    await page.goto(`${BASE_URL}/artists/local?name=E2EArtist`, { waitUntil: "networkidle" });
    await assertLayoutClean("local artist view");
    await page.evaluate(() => { window.__e2eSessionMarker = "alive"; });
    const localViewText = await page.locator("#main-content").innerText();
    if (!localViewText.includes("Local Artist Profile")) {
      failures.push(`[${browserName}] /artists/local expected 'Local Artist Profile'`);
    }
    if (localViewText.includes("Remote MBZ View") || localViewText.includes("MBZ View")) {
      failures.push(`[${browserName}] /artists/local must not render deprecated Remote MBZ View / MBZ View split buttons`);
    }
    for (const label of ["Match to MB", "Merge Artists", "Change Artwork"]) {
      if (!localViewText.includes(label)) {
        failures.push(`[${browserName}] /artists/local missing unified header button '${label}'`);
      }
    }

    const hasOpenModal = await page.evaluate(() => typeof window.OverlayManager?.openModal === "function");
    if (!hasOpenModal) {
      failures.push(`[${browserName}] window.OverlayManager.openModal is not a function`);
    }

    // Back / Forward navigation (page.goBack/goForward & Alt+ArrowLeft/Right) without full reload
    await clickSidebarAndCheck("/library");
    await page.evaluate(() => { window.__e2eNavMarker = "alive"; });
    await page.locator('.tabs a[href^="/library?tab=artists"]').first().click();
    await page.waitForTimeout(250);
    await page.locator('.tabs a[href^="/library?tab=tracks"]').first().click();
    await page.waitForTimeout(250);
    if (!page.url().includes("tab=tracks")) {
      failures.push(`[${browserName}] expected tab=tracks before back nav, got ${page.url()}`);
    }

    await page.goBack();
    await page.waitForTimeout(300);
    await assertLayoutClean("browser goBack -> tab=artists");
    if (!page.url().includes("tab=artists")) {
      failures.push(`[${browserName}] goBack expected tab=artists, got ${page.url()}`);
    }
    if ((await page.evaluate(() => window.__e2eNavMarker)) !== "alive") {
      failures.push(`[${browserName}] goBack triggered full page reload instead of HTMX history restore`);
    }

    await page.goForward();
    await page.waitForTimeout(300);
    await assertLayoutClean("browser goForward -> tab=tracks");
    if (!page.url().includes("tab=tracks")) {
      failures.push(`[${browserName}] goForward expected tab=tracks, got ${page.url()}`);
    }
    if ((await page.evaluate(() => window.__e2eNavMarker)) !== "alive") {
      failures.push(`[${browserName}] goForward triggered full page reload instead of HTMX history restore`);
    }

    const altArrowBlocked = await page.evaluate(() => {
      let blocked = false;
      for (const key of ["ArrowLeft", "ArrowRight"]) {
        const ev = new KeyboardEvent("keydown", { key, altKey: true, cancelable: true, bubbles: true });
        document.dispatchEvent(ev);
        if (ev.defaultPrevented) blocked = true;
      }
      return blocked;
    });
    if (altArrowBlocked) {
      failures.push(`[${browserName}] JS keydown listener called preventDefault() on Alt+ArrowLeft/Right`);
    }

    await page.evaluate(() => window.history.back());
    await page.waitForTimeout(300);
    await assertLayoutClean("history.back() -> tab=artists");
    if (!page.url().includes("tab=artists")) {
      failures.push(`[${browserName}] history.back() expected tab=artists, got ${page.url()}`);
    }
    if ((await page.evaluate(() => window.__e2eNavMarker)) !== "alive") {
      failures.push(`[${browserName}] history.back() triggered full page reload instead of HTMX history restore`);
    }

    await page.evaluate(() => window.history.forward());
    await page.waitForTimeout(300);
    await assertLayoutClean("history.forward() -> tab=tracks");
    if (!page.url().includes("tab=tracks")) {
      failures.push(`[${browserName}] history.forward() expected tab=tracks, got ${page.url()}`);
    }
    if ((await page.evaluate(() => window.__e2eNavMarker)) !== "alive") {
      failures.push(`[${browserName}] history.forward() triggered full page reload instead of HTMX history restore`);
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

    // Stateful HTMX flow: live filter focus preservation + MBZ Sync tab + persistent player check
    await page.goto(`${BASE_URL}/library?tab=tracks`, { waitUntil: "networkidle" });
    await assertLayoutClean("library tracks");
    await page.evaluate(() => { window.__e2eFilterMarker = "alive"; });
    const filterInput = page.locator('#main-content input[name="q"]').first();
    await filterInput.click();
    await filterInput.type("test", { delay: 20 });
    await page.waitForTimeout(450);
    await assertLayoutClean("library live filter");
    const focusPreserved = await page.evaluate(() => {
      const ae = document.activeElement;
      return window.__e2eFilterMarker === "alive" && ae && ae.tagName === "INPUT" && ae.getAttribute("name") === "q" && !!document.getElementById("library-results");
    });
    if (!focusPreserved) {
      failures.push(`[${browserName}] library live filter lost focus or reloaded page`);
    }
    await page.goto(`${BASE_URL}/library?tab=tracks&q=test`, { waitUntil: "networkidle" });
    const activeChip = page.locator("#library-active-filters");
    if ((await activeChip.count()) !== 1 || !(await activeChip.isVisible())) {
      failures.push(`[${browserName}] expected #library-active-filters chip on filtered /library`);
    } else {
      await activeChip.locator("a.btn").click();
      await page.locator("#library-active-filters").waitFor({ state: "hidden", timeout: 5000 }).catch(() => {});
      if (await page.locator("#library-active-filters").isVisible()) {
        failures.push(`[${browserName}] clicking Clear on #library-active-filters did not clear filter`);
      }
    }

    await page.goto(`${BASE_URL}/activity?tab=mbz_sync`, { waitUntil: "networkidle" });
    await assertLayoutClean("activity mbz_sync");
    const hasPlayer = await page.locator("#player-play-btn").count();
    if (hasPlayer !== 1) {
      failures.push(`[${browserName}] expected persistent #player-play-btn, got ${hasPlayer}`);
    }

    // Color-scheme reporting + fixed-mode preset reset flow on /settings?tab=appearance
    await page.goto(`${BASE_URL}/settings?tab=appearance`, { waitUntil: "networkidle" });
    const nordBtn = page.locator('.theme-preset-btn[data-preset="nord"]');
    if ((await nordBtn.count()) === 1) {
      await nordBtn.click();
      await page.waitForTimeout(100);
      const noteTxt = (await page.locator("#theme-preset-mode-note").textContent() || "").trim();
      const themeAttr = await page.evaluate(() => document.documentElement.dataset.theme || "");
      if (!noteTxt.includes("Fixed Dark preset active") || themeAttr !== "nord") {
        failures.push(`[${browserName}] fixed preset nord note/theme mismatch: note=${JSON.stringify(noteTxt)} theme=${themeAttr}`);
      }
      await page.locator('.theme-mode-btn[data-mode="light"]').click();
      await page.waitForTimeout(100);
      const clearedNote = (await page.locator("#theme-preset-mode-note").textContent() || "").trim();
      const resetTheme = await page.evaluate(() => document.documentElement.dataset.theme || "");
      if (clearedNote !== "" || resetTheme !== "default-light") {
        failures.push(`[${browserName}] switching color mode after preset did not reset: note=${JSON.stringify(clearedNote)} theme=${resetTheme}`);
      }
      await page.locator('.theme-mode-btn[data-mode="system"]').click();
    }

    const colorSchemeCheck = await page.evaluate(() => {
      if (typeof window.setThemeMode !== "function") return { ok: false, reason: "missing setThemeMode" };
      const results = {};
      for (const m of ["system", "light", "dark"]) {
        window.setThemeMode(m);
        results[m] = {
          style: document.documentElement.style.colorScheme,
          meta: document.querySelector('meta[name="color-scheme"]')?.getAttribute("content") || "",
        };
      }
      window.setThemeMode("system");
      return { ok: true, results };
    });
    if (
      !colorSchemeCheck.ok ||
      colorSchemeCheck.results.system.style !== "light dark" ||
      colorSchemeCheck.results.light.style !== "light" ||
      colorSchemeCheck.results.dark.style !== "dark"
    ) {
      failures.push(`[${browserName}] color-scheme reporting mismatch: ${JSON.stringify(colorSchemeCheck)}`);
    }

    // Invalid root rejection guardrail on /settings?tab=roots
    await page.goto(`${BASE_URL}/settings?tab=roots`, { waitUntil: "networkidle" });
    const mrInput = page.locator('input[name="music_root"]').first();
    if ((await mrInput.count()) === 1) {
      const origRoot = await mrInput.inputValue();
      await mrInput.fill("/nonexistent/e2e/invalid-root-path");
      expectBadDirPost = true;
      const [dirResp] = await Promise.all([
        page.waitForResponse((r) => r.request().method() === "POST" && r.url().includes("/settings/directories"), { timeout: 10000 }),
        page.locator('form[action="/settings/directories"] button[type="submit"]').click(),
      ]);
      await page.waitForTimeout(200);
      expectBadDirPost = false;
      if (dirResp.status() !== 400) {
        failures.push(`[${browserName}] expected HTTP 400 for non-existent music_root, got ${dirResp.status()}`);
      }
      const errCount = await page.locator(".flash-toast-err, .badge-err").count();
      if (errCount === 0) {
        failures.push(`[${browserName}] expected error toast/badge for non-existent music_root`);
      }
      await page.goto(`${BASE_URL}/settings?tab=roots`, { waitUntil: "networkidle" });
      const afterRoot = await page.locator('input[name="music_root"]').first().inputValue();
      if (origRoot && afterRoot !== origRoot) {
        failures.push(`[${browserName}] invalid music_root overwrote saved root (${afterRoot} != ${origRoot})`);
      }
    }

    // Health sub-tabs, Library tabs + Grid/List toggle, Stats smart view
    for (const hTab of ["jobs", "corrupt", "missing_tags", "missing_covers", "missing_mbids"]) {
      await page.goto(`${BASE_URL}/maintenance/health?tab=${hTab}`, { waitUntil: "networkidle" });
      await assertLayoutClean(`health tab=${hTab}`);
    }
    for (const lTab of ["albums", "artists", "genres", "folders"]) {
      await page.goto(`${BASE_URL}/library?tab=${lTab}`, { waitUntil: "networkidle" });
      await assertLayoutClean(`library tab=${lTab}`);
    }
    await page.goto(`${BASE_URL}/library?tab=albums&view=list`, { waitUntil: "networkidle" });
    await assertLayoutClean("library albums list view");
    await page.goto(`${BASE_URL}/stats?smart=lossless`, { waitUntil: "networkidle" });
    await assertLayoutClean("stats smart=lossless");

    // Modal OverlayManager Esc & backdrop close on artist page
    await page.goto(`${BASE_URL}/artists/local?name=E2EArtist`, { waitUntil: "networkidle" });
    const mergeModalBtn = page.locator('[data-ui-action="artist-merge"]').first();
    if ((await mergeModalBtn.count()) === 1) {
      await mergeModalBtn.click();
      await page.waitForTimeout(100);
      const isOpen = await page.locator("#artist-merge-modal.open").count();
      if (isOpen !== 1) {
        failures.push(`[${browserName}] expected #artist-merge-modal to open`);
      } else {
        await page.keyboard.press("Escape");
        await page.waitForTimeout(100);
        if ((await page.locator("#artist-merge-modal.open").count()) !== 0) {
          failures.push(`[${browserName}] Esc did not close #artist-merge-modal`);
        }
      }
    }

    // Rapid navigation away from artist page (must not overwrite new page)
    await page.goto(`${BASE_URL}/artists/local?name=E2EArtist`, { waitUntil: "domcontentloaded" });
    await clickSidebarAndCheck("/library");
    if (!page.url().includes("/library")) {
      failures.push(`[${browserName}] rapid navigation away from polling page failed (url=${page.url()})`);
    }

    // Topbar global search scope toggle + submit
    const topSearchInp = page.locator('#global-search-form input[name="q"]');
    if ((await topSearchInp.count()) === 1) {
      await topSearchInp.fill("e2e-topbar");
      await Promise.all([
        page.waitForURL((u) => u.pathname === "/search", { timeout: 10000 }),
        topSearchInp.press("Enter"),
      ]);
      await assertLayoutClean("topbar search submit");
    }

    // data-confirm cancel behavior on /queue Clear
    await page.goto(`${BASE_URL}/queue`, { waitUntil: "networkidle" });
    const clearQueueForm = page.locator('form[action="/queue/clear"][data-confirm]');
    if ((await clearQueueForm.count()) === 1) {
      let clearPostFired = false;
      const onClearReq = (req) => {
        if (req.method() === "POST" && req.url().includes("/queue/clear")) clearPostFired = true;
      };
      page.on("request", onClearReq);
      page.once("dialog", (d) => d.dismiss());
      await clearQueueForm.locator('button[type="submit"]').click();
      await page.waitForTimeout(200);
      page.off("request", onClearReq);
      if (clearPostFired) {
        failures.push(`[${browserName}] dismissing data-confirm still submitted /queue/clear`);
      }
    }

    // Spam-click / double-submit guard check on footer Scan Library button (if enabled)
    const footerScanBtn = page.locator('#status-footer button[hx-post="/library/scan?inline=1"]');
    if ((await footerScanBtn.count()) === 1 && !(await footerScanBtn.isDisabled())) {
      let scanPostCount = 0;
      const onReq = (req) => {
        if (req.method() === "POST" && req.url().includes("/library/scan")) scanPostCount++;
      };
      page.on("request", onReq);
      await footerScanBtn.dblclick();
      await page.waitForTimeout(300);
      page.off("request", onReq);
      if (scanPostCount > 1) {
        failures.push(`[${browserName}] double-clicking Scan Library fired ${scanPostCount} POST requests (expected <= 1)`);
      }
    }

    // Seeded library scan -> player playback, keyboard shortcuts, bulk bar, and context menu
    await page.request.post(`${BASE_URL}/library/scan`).catch(() => {});
    for (let i = 0; i < 15; i++) {
      await page.goto(`${BASE_URL}/library?tab=tracks`, { waitUntil: "networkidle" });
      if ((await page.locator("tr.track-row[data-track-id]").count()) >= 2) break;
      await page.waitForTimeout(300);
    }
    const seededCount = await page.locator("tr.track-row[data-track-id]").count();
    if (seededCount >= 2) {
      // Click first track play button (or quality badge cell) to launch audio preview bar
      const playBtn = page.locator("tr.track-row[data-track-id] button[title='Play preview'], tr.track-row[data-track-id] .play-preview-btn").first();
      if ((await playBtn.count()) === 1) {
        await playBtn.click();
      } else {
        await page.locator("tr.track-row[data-track-id] td:last-child").first().click({ position: { x: 4, y: 4 } });
      }
      await page.waitForTimeout(250);
      const hasPreview = await page.evaluate(() => document.body.classList.contains("has-audio-preview"));
      if (!hasPreview) {
        failures.push(`[${browserName}] clicking track row did not activate audio preview bar`);
      } else {
        // Stamp active <audio> node, ensure playback actually started, and verify continuous playback across player-bar link navigation
        const playerSetup = await page.evaluate(async () => {
          const a = document.getElementById("audio-preview-a");
          const b = document.getElementById("audio-preview-b");
          const active = (a && a.getAttribute("src")) ? a : ((b && b.getAttribute("src")) ? b : a);
          if (!active) return { ok: false, reason: "missing audio element" };
          active.loop = true;
          active.muted = true;
          if (active.paused) {
            try {
              await active.play();
            } catch (_) {}
          }
          for (let i = 0; i < 10 && active.paused; i++) {
            await new Promise((r) => setTimeout(r, 50));
          }
          active.__e2eAudioMarker = "kept";
          window.__e2eAudioEl = active;
          window.__e2ePlayerNavAlive = "1";
          return {
            ok: true,
            wasPlaying: !active.paused,
            titleHref: document.getElementById("player-title-link")?.getAttribute("href") || "",
            artistHref: document.getElementById("player-artist-link")?.getAttribute("href") || "",
            albumHref: document.getElementById("player-album-link")?.getAttribute("href") || "",
          };
        });
        if (!playerSetup.ok) {
          failures.push(`[${browserName}] player setup failed: ${playerSetup.reason}`);
        } else {
          if (!playerSetup.wasPlaying) {
            failures.push(`[${browserName}] seeded audio playback did not start (active.paused === true)`);
          }
          const navChecks = [
            { sel: "#player-title-link", href: playerSetup.titleHref, expectPath: "/albums/local/" },
            { sel: "#player-artist-link", href: playerSetup.artistHref, expectPath: "/artists/local" },
            { sel: "#player-album-link", href: playerSetup.albumHref, expectPath: "/albums/local/" },
          ];
          for (const nc of navChecks) {
            if (!nc.href || nc.href === "#") {
              failures.push(`[${browserName}] ${nc.sel} had empty/hash href: ${JSON.stringify(nc.href)}`);
              continue;
            }
            await Promise.all([
              page.waitForURL((u) => u.pathname.startsWith(nc.expectPath), { timeout: 10000 }),
              page.locator(nc.sel).click(),
            ]);
            await page.waitForLoadState("networkidle").catch(() => {});
            await assertLayoutClean(`player nav ${nc.sel}`);
            const navState = await page.evaluate(() => {
              const el = window.__e2eAudioEl;
              return {
                alive: window.__e2ePlayerNavAlive === "1",
                sameNode: Boolean(el && el.isConnected && el.__e2eAudioMarker === "kept"),
                hasBar: document.body.classList.contains("has-audio-preview"),
                hasSrc: Boolean(el && el.getAttribute("src")),
                paused: el ? el.paused : true,
                ended: el ? el.ended : true,
              };
            });
            if (!navState.alive || !navState.sameNode || !navState.hasBar || !navState.hasSrc || navState.ended || navState.paused) {
              failures.push(`[${browserName}] player nav ${nc.sel} broke playback/persistence: ${JSON.stringify(navState)}`);
            }
          }

          // Tag editor modal open -> edit -> save round-trip without redirecting away or cutting off playback
          await clickSidebarAndCheck("/library");
          await Promise.all([
            page.waitForURL((u) => u.pathname === "/library" && u.searchParams.get("tab") === "tracks", { timeout: 10000 }),
            page.locator('.tabs a[href^="/library?tab=tracks"]').first().click(),
          ]);
          await page.waitForLoadState("networkidle").catch(() => {});
          await page.waitForTimeout(150);
          await page.locator("tr.track-row[data-track-id]").first().waitFor({ state: "visible", timeout: 10000 });
          const firstTrackId = await page.locator("tr.track-row[data-track-id]").first().getAttribute("data-track-id");
          if (firstTrackId) {
            const beforeURL = page.url();
            await Promise.all([
              page.waitForResponse((r) => r.url().includes(`/tracks/${firstTrackId}/inspect`), { timeout: 10000 }),
              page.evaluate((id) => window.openEditTrackModal && window.openEditTrackModal(id), firstTrackId),
            ]);
            await page.locator("#edit-track-modal.open").waitFor({ state: "visible", timeout: 5000 });
            const titleInp = page.locator("#et-title");
            await titleInp.waitFor({ state: "visible", timeout: 5000 });
            const origTitle = await titleInp.inputValue();
            await titleInp.fill(origTitle || "E2E Edited Track");
            await Promise.all([
              page.waitForResponse((r) => r.request().method() === "POST" && r.url().includes("/tags"), { timeout: 10000 }),
              page.locator('#edit-track-form button[type="submit"]').click(),
            ]);
            await page.waitForTimeout(250);
            await assertLayoutClean("tag editor save round-trip");
            const tagSaveState = await page.evaluate((expectedPath) => {
              const el = window.__e2eAudioEl;
              return {
                samePage: (window.location.pathname + window.location.search).includes(expectedPath),
                modalClosed: !document.getElementById("edit-track-modal")?.classList.contains("open"),
                alive: window.__e2ePlayerNavAlive === "1",
                sameNode: Boolean(el && el.isConnected && el.__e2eAudioMarker === "kept"),
                paused: el ? el.paused : true,
              };
            }, "/library?tab=tracks");
            if (!tagSaveState.samePage || !tagSaveState.modalClosed || !tagSaveState.alive || !tagSaveState.sameNode || tagSaveState.paused) {
              failures.push(`[${browserName}] tag editor save broke state/playback (before=${beforeURL}): ${JSON.stringify(tagSaveState)}`);
            }
          }

          // Footer upload pill & floating upload popup navigation via mdNavigate without killing playback
          await page.evaluate(() => {
            window.__mdUploadState = {
              id: "e2e-nav-check",
              uploading: true,
              received: 512,
              total: 1024,
              label: "e2e-nav.wav"
            };
            if (typeof window.refreshUploadStatusPill === "function") window.refreshUploadStatusPill();
          });
          await page.waitForTimeout(150);
          const pillLink = page.locator("#footer-upload-pill");
          if ((await pillLink.count()) === 1 && (await pillLink.isVisible())) {
            await Promise.all([
              page.waitForURL((u) => u.pathname.startsWith("/import"), { timeout: 10000 }),
              pillLink.click(),
            ]);
            await page.waitForLoadState("networkidle").catch(() => {});
            await assertLayoutClean("footer-upload-pill mdNavigate");
            const pillNavState = await page.evaluate(() => {
              const el = window.__e2eAudioEl;
              return {
                alive: window.__e2ePlayerNavAlive === "1",
                sameNode: Boolean(el && el.isConnected && el.__e2eAudioMarker === "kept"),
                paused: el ? el.paused : true,
              };
            });
            if (!pillNavState.alive || !pillNavState.sameNode || pillNavState.paused) {
              failures.push(`[${browserName}] #footer-upload-pill navigation killed playback: ${JSON.stringify(pillNavState)}`);
            }
          }
          await page.evaluate(() => {
            window.__mdUploadState = { id: "", uploading: false };
            localStorage.removeItem("md_active_upload");
            if (typeof window.refreshUploadStatusPill === "function") window.refreshUploadStatusPill();
          });
        }

        await page.keyboard.press("Space");
        await page.keyboard.press("ArrowRight");
        const qBtn = page.locator("#player-queue-btn");
        if ((await qBtn.count()) === 1) {
          await qBtn.click();
          await page.waitForTimeout(100);
          await page.keyboard.press("Escape");
        }
      }

      // Keyset pagination Next -> Prev via HTMX (core.js prevLink fix)
      await page.goto(`${BASE_URL}/library?tab=tracks&limit=1`, { waitUntil: "networkidle" });
      const nextPgLink = page.locator("a[data-lib-next]").first();
      if ((await nextPgLink.count()) === 1) {
        await page.evaluate(() => { window.__e2ePaginationAlive = "1"; });
        await Promise.all([
          page.waitForURL((u) => u.searchParams.has("cursor"), { timeout: 10000 }),
          nextPgLink.click(),
        ]);
        await page.waitForLoadState("networkidle").catch(() => {});
        await assertLayoutClean("library keyset next");
        const prevPgLink = page.locator("a[data-lib-prev]").first();
        if ((await prevPgLink.count()) !== 1) {
          failures.push(`[${browserName}] expected a[data-lib-prev] on page 2 of /library?tab=tracks&limit=1`);
        } else {
          await Promise.all([
            page.waitForURL((u) => !u.searchParams.has("cursor"), { timeout: 10000 }),
            prevPgLink.click(),
          ]);
          await page.waitForLoadState("networkidle").catch(() => {});
          await assertLayoutClean("library keyset prev");
          const pgAlive = await page.evaluate(() => window.__e2ePaginationAlive === "1");
          if (!pgAlive) {
            failures.push(`[${browserName}] clicking a[data-lib-prev] triggered a full page reload`);
          }
        }
      }

      // Return to full /library?tab=tracks for bulk selection bar & context menu checks
      await page.goto(`${BASE_URL}/library?tab=tracks`, { waitUntil: "networkidle" });

      // Bulk selection bar check
      const cbs = page.locator("tr.track-row .track-select");
      await cbs.nth(0).check();
      await cbs.nth(1).check();
      await page.waitForTimeout(100);
      if ((await page.locator("#track-bulk-bar.open").count()) !== 1) {
        failures.push(`[${browserName}] checking 2 tracks did not open #track-bulk-bar`);
      }
      await cbs.nth(0).uncheck();
      await cbs.nth(1).uncheck();

      // Context menu (⋯) open & Esc close
      const moreBtn = page.locator("tr.track-row .track-more").first();
      if ((await moreBtn.count()) === 1) {
        await moreBtn.click();
        await page.waitForTimeout(100);
        if ((await page.locator("#ctx-menu.open, .ctx-menu.open, .menu-pop.open").count()) === 0) {
          failures.push(`[${browserName}] clicking .track-more did not open context menu`);
        }
        await page.keyboard.press("Escape");
      }

      // Navigate to seeded album detail page (/albums/local/...) and open/close Edit Album modal
      await page.goto(`${BASE_URL}/library?tab=albums`, { waitUntil: "networkidle" });
      const albLink = page.locator('#library-results a[href^="/albums/local/"]').first();
      if ((await albLink.count()) === 1) {
        await Promise.all([
          page.waitForURL((u) => u.pathname.startsWith("/albums/local/"), { timeout: 10000 }),
          albLink.click(),
        ]);
        await page.locator("#release-hero-card h1").first().waitFor({ state: "visible", timeout: 10000 });
        await assertLayoutClean("seeded album detail");
        if ((await page.locator("#release-hero-card h1").count()) !== 1) {
          failures.push(`[${browserName}] album detail expected single h1 inside #release-hero-card`);
        }
        const heroText = await page.locator("#release-hero-card").innerText();
        if (heroText.includes("Remote MBZ View") || heroText.includes("Local View")) {
          failures.push(`[${browserName}] album detail must not render deprecated Remote MBZ View / Local View split buttons`);
        }
        for (const [act, modalSel] of [
          ["edit-album-modal", "#edit-album-modal.open"],
          ["cover-modal", "#cover-picker-modal.open"],
          ["match-album-modal", "#match-album-modal.open"],
        ]) {
          const btn = page.locator(`[data-ui-action="${act}"]`).first();
          if ((await btn.count()) === 1 && (await btn.isEnabled())) {
            await btn.click();
            await page.locator(modalSel).waitFor({ state: "visible", timeout: 5000 });
            if (act === "cover-modal") {
              const formInfo = await page.evaluate(() => {
                const f = document.getElementById("cover-modal-form");
                return f ? { action: f.getAttribute("action") || "", hasHxBoost: f.hasAttribute("hx-boost") } : null;
              });
              if (!formInfo || !formInfo.action.includes("/cover") || formInfo.hasHxBoost) {
                failures.push(`[${browserName}] #cover-modal-form invalid attributes: ${JSON.stringify(formInfo)}`);
              }
              // Upload a minimal valid 1x1 PNG without hitting htmx:sendError.
              const png1x1 = Buffer.from(
                "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==",
                "base64"
              );
              const sendErrors = [];
              await page.evaluate(() => {
                window.__e2eCoverSendErrors = 0;
                document.body.addEventListener("htmx:sendError", () => { window.__e2eCoverSendErrors++; }, { once: false });
              });
              await page.locator("#cover-file-input").setInputFiles({
                name: "e2e-cover.png",
                mimeType: "image/png",
                buffer: png1x1,
              });
              await page.locator('#cover-modal-form button[type="submit"]').click();
              await page.locator("#cover-picker-modal.open").waitFor({ state: "hidden", timeout: 10000 }).catch(() => {
                failures.push(`[${browserName}] cover upload did not close #cover-picker-modal`);
              });
              await page.waitForLoadState("networkidle").catch(() => {});
              const gotSendErr = await page.evaluate(() => window.__e2eCoverSendErrors || 0);
              if (gotSendErr > 0) {
                failures.push(`[${browserName}] cover upload triggered htmx:sendError (${gotSendErr})`);
              }
              // Re-open and test "Use an image link" submission shows real server error (no htmx:sendError).
              await btn.click();
              await page.locator(modalSel).waitFor({ state: "visible", timeout: 5000 });
              expectBadCoverPost = true;
              await page.locator("#cover-url-input").fill("http://127.0.0.1:9/no-such-cover.jpg");
              await page.locator('#cover-modal-form button[type="submit"]').click();
              const errBanner = page.locator("#cover-modal-form .modal-htmx-error");
              await errBanner.waitFor({ state: "visible", timeout: 10000 }).catch(() => {
                failures.push(`[${browserName}] cover URL error did not render .modal-htmx-error`);
              });
              const errTxt = (await errBanner.textContent().catch(() => "")) || "";
              expectBadCoverPost = false;
              if (!errTxt || errTxt.includes("Network error — request could not be sent")) {
                failures.push(`[${browserName}] cover URL error unexpected text: ${JSON.stringify(errTxt)}`);
              }
              const gotSendErr2 = await page.evaluate(() => window.__e2eCoverSendErrors || 0);
              if (gotSendErr2 > 0) {
                failures.push(`[${browserName}] cover URL submit triggered htmx:sendError (${gotSendErr2})`);
              }
            }
            await page.keyboard.press("Escape");
            await page.waitForTimeout(100);
          }
        }
        const trackMore = page.locator("tr.track-row .track-more").first();
        if ((await trackMore.count()) === 1) {
          await trackMore.click();
          const manageSub = page.locator('#album-ctx-menu .ctx-subwrap > button').first();
          if ((await manageSub.count()) === 1) {
            await manageSub.click();
          }
          const editItem = page.locator('#album-ctx-menu button:has-text("Edit Tags")').first();
          if ((await editItem.count()) === 1) {
            await editItem.click();
            await page.locator("#edit-track-modal.open").waitFor({ state: "visible", timeout: 5000 });
            for (const tab of ["match", "lyrics", "tags"]) {
              await page.locator(`#et-tabs [data-et-tab="${tab}"]`).click();
              await page.waitForTimeout(50);
            }
            await page.keyboard.press("Escape");
          }
        }
      }
    }

    // Chunked upload/import wizard happy path (/import) with a tiny generated WAV fixture
    await page.goto(`${BASE_URL}/import`, { waitUntil: "networkidle" });
    await assertLayoutClean("page /import");
    const fileInput = page.locator("#import-file-input");
    if ((await fileInput.count()) === 1) {
      // Build a minimal valid 44-byte RIFF/WAVE PCM header + 4410 bytes (0.05s silence)
      const pcmBytes = 4410;
      const wavBuf = Buffer.alloc(44 + pcmBytes);
      wavBuf.write("RIFF", 0);
      wavBuf.writeUInt32LE(36 + pcmBytes, 4);
      wavBuf.write("WAVEfmt ", 8);
      wavBuf.writeUInt32LE(16, 16);
      wavBuf.writeUInt16LE(1, 20);
      wavBuf.writeUInt16LE(1, 22);
      wavBuf.writeUInt32LE(44100, 24);
      wavBuf.writeUInt32LE(88200, 28);
      wavBuf.writeUInt16LE(2, 32);
      wavBuf.writeUInt16LE(16, 34);
      wavBuf.write("data", 36);
      wavBuf.writeUInt32LE(pcmBytes, 40);

      await Promise.all([
        page.waitForResponse((r) => r.request().method() === "POST" && r.url().includes("/upload/session"), { timeout: 10000 }),
        fileInput.setInputFiles({
          name: "e2e-upload-test.wav",
          mimeType: "audio/wav",
          buffer: wavBuf,
        }),
      ]);
      await page.waitForFunction(
        () => {
          const b = document.getElementById("wiz-status-badge");
          return b && b.textContent && b.textContent.trim() !== "Idle";
        },
        null,
        { timeout: 10000 }
      );
      await assertLayoutClean("import chunked upload");
      await page.evaluate(() => {
        localStorage.removeItem("md_active_upload");
        if (typeof window.refreshUploadStatusPill === "function") window.refreshUploadStatusPill();
      });
    }

    // Add by MusicBrainz ID duplicate/invalid guard feedback on /activity?tab=queue
    await page.goto(`${BASE_URL}/activity?tab=queue`, { waitUntil: "networkidle" });
    const ensureMbidFormOpen = async () => {
      await page
        .waitForFunction(
          () => !document.querySelector(".htmx-swapping, .htmx-settling, .htmx-request"),
          null,
          { timeout: 10000 }
        )
        .catch(() => {});
      const details = page.locator("details.card", { hasText: "Add by MusicBrainz ID" }).first();
      await details.waitFor({ state: "visible", timeout: 10000 });
      if (!(await details.evaluate((el) => el.hasAttribute("open")))) {
        await details.locator("summary").click();
      }
      const form = details.locator('form[action="/wanted"]');
      await form.locator('input[name="mbid"]').waitFor({ state: "visible", timeout: 10000 });
      return form;
    };
    const mbidDetails = page.locator("details.card", { hasText: "Add by MusicBrainz ID" }).first();
    if ((await mbidDetails.count()) === 1) {
      const mbidForm = await ensureMbidFormOpen();
      await mbidForm.locator('input[name="mbid"]').fill("not-a-valid-uuid");
      expectBadWantedPost = true;
      const [badResp] = await Promise.all([
        page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/wanted"), { timeout: 10000 }),
        mbidForm.locator('button[type="submit"]').click(),
      ]);
      await page.waitForTimeout(150);
      expectBadWantedPost = false;
      if (badResp.status() !== 400) {
        failures.push(`[${browserName}] expected HTTP 400 for invalid MBID in Add by MusicBrainz ID, got ${badResp.status()}`);
      }

      // Valid UUID queued once, then duplicate submit shows guard feedback
      await page.goto(`${BASE_URL}/activity?tab=queue`, { waitUntil: "networkidle" });
      const mbidForm2 = await ensureMbidFormOpen();
      const guardUUID = "99999999-9999-4999-8999-999999999999";
      await mbidForm2.locator('input[name="mbid"]').fill(guardUUID);
      await mbidForm2.locator('input[name="artist_name"]').fill("E2E Guard Artist");
      await mbidForm2.locator('input[name="title"]').fill("E2E Guard Album");
      await Promise.all([
        page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/wanted"), { timeout: 10000 }),
        mbidForm2.locator('button[type="submit"]').click(),
      ]);
      await mbidForm2.waitFor({ state: "detached", timeout: 10000 }).catch(() => {});
      await page.waitForLoadState("networkidle").catch(() => {});

      const mbidForm3 = await ensureMbidFormOpen();
      await mbidForm3.locator('input[name="mbid"]').fill(guardUUID);
      await mbidForm3.locator('input[name="artist_name"]').fill("E2E Guard Artist");
      await mbidForm3.locator('input[name="title"]').fill("E2E Guard Album");
      await Promise.all([
        page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/wanted"), { timeout: 10000 }),
        mbidForm3.locator('button[type="submit"]').click(),
      ]);
      await mbidForm3.waitFor({ state: "detached", timeout: 10000 }).catch(() => {});
      await page.waitForLoadState("networkidle").catch(() => {});
      await assertLayoutClean("add by mbid duplicate guard");
    }

    // Basic user pages: /duplicates, /review, /artists
    for (const p of ["/review?tab=cleanup", "/review", "/artists"]) {
      await page.goto(`${BASE_URL}${p}`, { waitUntil: "networkidle" });
      await assertLayoutClean(`page ${p}`);
    }

    // Activity Queue/History action overflow & MBZ Sync Kind single-line check
    await page.setViewportSize({ width: 1280, height: 844 });
    for (const actTab of ["queue", "history", "mbz_sync"]) {
      await page.goto(`${BASE_URL}/activity?tab=${actTab}`, { waitUntil: "networkidle" });
      const actCheck = await page.evaluate((tab) => {
        const wrap = document.querySelector("#activity-results .table-wrap");
        const overflow = wrap ? wrap.scrollWidth > wrap.clientWidth + 2 : false;
        let kindWraps = false;
        if (tab === "mbz_sync") {
          for (const c of document.querySelectorAll("#activity-results tbody td:first-child code")) {
            if (c.getBoundingClientRect().height > 28) kindWraps = true;
          }
        }
        return { overflow, kindWraps };
      }, actTab);
      if (actCheck.overflow) {
        failures.push(`[${browserName}] /activity?tab=${actTab} table overflows horizontally at desktop width`);
      }
      if (actCheck.kindWraps) {
        failures.push(`[${browserName}] /activity?tab=mbz_sync Kind cell wrapped vertically`);
      }
    }

    // Health Missing Tags Actions visibility & Jobs Job ID single-line check at desktop width
    for (const hTab of ["missing_tags", "jobs"]) {
      await page.goto(`${BASE_URL}/maintenance/health?tab=${hTab}`, { waitUntil: "networkidle" });
      const hCheck = await page.evaluate((tab) => {
        const wrap = document.querySelector(".table-wrap");
        const overflow = wrap ? wrap.scrollWidth > wrap.clientWidth + 2 : false;
        let idWraps = false;
        if (tab === "jobs") {
          for (const c of document.querySelectorAll(".table-wrap tbody td:first-child code")) {
            if (c.getBoundingClientRect().height > 28) idWraps = true;
          }
        }
        return { overflow, idWraps };
      }, hTab);
      if (hCheck.overflow) {
        failures.push(`[${browserName}] /maintenance/health?tab=${hTab} table overflows horizontally at desktop width`);
      }
      if (hCheck.idWraps) {
        failures.push(`[${browserName}] /maintenance/health?tab=jobs Job ID cell wrapped vertically`);
      }
    }

    // Mobile viewport horizontal-overflow + sidebar drawer open/close check
    await page.setViewportSize({ width: 390, height: 844 });
    for (const mobilePath of ["/library", "/settings", "/logs?tab=audit"]) {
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
    const mobileMenuBtn = page.locator("#sidebar-toggle, .sidebar-toggle, button[aria-label*='menu' i], button[aria-label*='sidebar' i]").first();
    if ((await mobileMenuBtn.count()) === 1) {
      await mobileMenuBtn.click();
      await page.waitForTimeout(150);
      const collapsedAfterOpen = await page.evaluate(() => document.body.classList.contains("sidebar-collapsed"));
      if (collapsedAfterOpen) {
        failures.push(`[${browserName}] mobile sidebar toggle did not open drawer`);
      }
      await page.keyboard.press("Escape");
      await page.waitForTimeout(150);
    }

    // Search scope toggle sync check (/search?scope=unified -> topbar MB; switching to local updates topbar)
    await page.goto(`${BASE_URL}/search?scope=unified&q=test`, { waitUntil: "networkidle" });
    const unifiedScopeVal = await page.locator("#global-search-scope").inputValue();
    const unifiedBtnText = (await page.locator("#global-search-mode").innerText()).trim();
    if (unifiedScopeVal !== "remote" || unifiedBtnText !== "All") {
      failures.push(`[${browserName}] /search?scope=unified topbar desync: scope=${unifiedScopeVal} btn=${unifiedBtnText}`);
    }
    const localScopeLink = page.locator('[data-search-scope-btn="local"]').first();
    if ((await localScopeLink.count()) === 1) {
      await Promise.all([
        page.waitForLoadState("networkidle").catch(() => {}),
        localScopeLink.click(),
      ]);
      const localScopeVal = await page.locator("#global-search-scope").inputValue();
      const localBtnText = (await page.locator("#global-search-mode").innerText()).trim();
      if (localScopeVal !== "local" || localBtnText !== "Local") {
        failures.push(`[${browserName}] switching to Local Only did not sync topbar: scope=${localScopeVal} btn=${localBtnText}`);
      }
    }

    // Mobile long-press on album card enters multi-select mode
    await page.goto(`${BASE_URL}/library`, { waitUntil: "networkidle" });
    const firstAlbumCard = page.locator(".album-card[data-track-id]").first();
    if ((await firstAlbumCard.count()) === 1) {
      await firstAlbumCard.evaluate((el) => {
        const r = el.getBoundingClientRect();
        const touch = typeof Touch === "function"
          ? new Touch({ identifier: 1, target: el, clientX: r.left + 20, clientY: r.top + 20 })
          : { identifier: 1, target: el, clientX: r.left + 20, clientY: r.top + 20 };
        const evStart = new Event("touchstart", { bubbles: true, cancelable: true });
        Object.defineProperty(evStart, "touches", { value: [touch] });
        el.dispatchEvent(evStart);
      });
      await page.waitForTimeout(550);
      await firstAlbumCard.evaluate((el) => {
        el.dispatchEvent(new Event("touchend", { bubbles: true, cancelable: true }));
      });
      const longPressState = await page.evaluate(() => ({
        selecting: document.body.classList.contains("selecting-albums"),
        cardSelected: document.querySelector(".album-card[data-track-id]")?.classList.contains("selected") || false,
        barOpen: document.getElementById("album-bulk-bar")?.classList.contains("open") || false,
      }));
      if (!longPressState.selecting || !longPressState.cardSelected || !longPressState.barOpen) {
        failures.push(`[${browserName}] mobile album long-press did not enter multi-select: ${JSON.stringify(longPressState)}`);
      }
      await page.evaluate(() => {
        if (typeof window.clearAlbumSelection === "function") window.clearAlbumSelection();
      });
    }

    // Desktop table-overflow invariant across Activity & Health tabbed views
    await page.setViewportSize({ width: 1440, height: 900 });
    const tableRoutes = [
      "/activity?tab=queue",
      "/activity?tab=history",
      "/activity?tab=missing",
      "/activity?tab=cutoff",
      "/activity?tab=mbz_sync",
      "/maintenance/health?tab=jobs",
      "/maintenance/health?tab=corrupt",
      "/maintenance/health?tab=missing_tags",
      "/maintenance/health?tab=missing_covers",
      "/maintenance/health?tab=missing_mbids",
    ];
    for (const route of tableRoutes) {
      await page.goto(`${BASE_URL}${route}`, { waitUntil: "networkidle" });
      const overflowProblems = await page.evaluate(() => {
        const problems = [];
        for (const wrap of document.querySelectorAll(".table-wrap")) {
          if (wrap.scrollWidth > wrap.clientWidth + 1) {
            problems.push(`table-wrap overflow: scrollWidth=${wrap.scrollWidth} > clientWidth=${wrap.clientWidth}`);
          }
          const wrapRect = wrap.getBoundingClientRect();
          for (const btn of wrap.querySelectorAll("tbody tr td:last-child button, tbody tr td:last-child a.btn")) {
            if (btn.closest("details:not([open])")) continue;
            const br = btn.getBoundingClientRect();
            if (br.width > 0 && br.right > wrapRect.right + 1) {
              problems.push(`action button (${btn.textContent.trim()}) clipped right=${Math.round(br.right)} > wrapRight=${Math.round(wrapRect.right)}`);
              break;
            }
          }
        }
        return problems;
      });
      for (const prob of overflowProblems) {
        failures.push(`[${browserName}] ${route}: ${prob}`);
      }
    }

    // Mobile viewport (390x844) overflow and bottom-bar clearance check
    await page.setViewportSize({ width: 390, height: 844 });
    for (const route of ["/", "/activity?tab=queue", "/maintenance/health?tab=missing_mbids"]) {
      await page.goto(`${BASE_URL}${route}`, { waitUntil: "networkidle" });
      const mobileIssues = await page.evaluate(() => {
        const issues = [];
        if (document.documentElement.scrollWidth > window.innerWidth + 1) {
          issues.push(`horizontal overflow: scrollWidth=${document.documentElement.scrollWidth} > innerWidth=${window.innerWidth}`);
        }
        const tabBar = document.querySelector(".mobile-tab-bar");
        if (!tabBar) {
          issues.push("missing .mobile-tab-bar");
        } else {
          const tbRect = tabBar.getBoundingClientRect();
          if (tbRect.height < 40) {
            issues.push(`mobile-tab-bar height too small: ${tbRect.height}`);
          }
          for (const sel of [".floating-bulk-bar", ".upload-float-pill"]) {
            const el = document.querySelector(sel);
            if (!el) continue;
            const bottomPx = parseFloat(getComputedStyle(el).bottom || "0");
            if (bottomPx < tbRect.height - 1) {
              issues.push(`${sel} bottom=${bottomPx}px overlaps .mobile-tab-bar height=${tbRect.height}px`);
            }
          }
        }
        return issues;
      });
      for (const issue of mobileIssues) {
        failures.push(`[${browserName}] mobile ${route}: ${issue}`);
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