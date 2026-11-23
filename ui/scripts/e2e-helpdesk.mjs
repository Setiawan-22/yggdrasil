import { execFileSync } from "node:child_process";
import fs from "node:fs";
import process from "node:process";
import { chromium } from "playwright-core";

const BASE_URL = (process.env.BASE_URL || "http://127.0.0.1:18080").replace(/\/+$/, "");
const MAILPIT_URL = (process.env.MAILPIT_URL || "http://127.0.0.1:8025").replace(/\/+$/, "");

function resolveChromePath() {
  if (process.env.CHROME_PATH) {
    return process.env.CHROME_PATH;
  }
  if (process.platform === "win32") {
    const candidates = [
      "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe",
      "C:\\Program Files (x86)\\Google\\Chrome\\Application\\chrome.exe",
    ];
    for (const candidate of candidates) {
      if (fs.existsSync(candidate)) {
        return candidate;
      }
    }
    return candidates[0];
  }
  for (const bin of ["google-chrome", "chromium", "chromium-browser"]) {
    try {
      const resolved = execFileSync("which", [bin], { encoding: "utf8" }).trim();
      if (resolved) {
        return resolved.split(/\r?\n/)[0];
      }
    } catch {
      // Try next binary name.
    }
  }
  throw new Error("Could not locate Chrome/Chromium binary; set CHROME_PATH");
}

function assert(condition, message) {
  if (!condition) {
    throw new Error(`E2E assertion failed: ${message}`);
  }
}

async function waitForHealthz(url, timeoutMs = 10000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(`${url}/healthz`, { signal: AbortSignal.timeout(2000) });
      if (res.ok) {
        return;
      }
    } catch {
      // Server not up yet.
    }
    await new Promise((r) => setTimeout(r, 250));
  }
  throw new Error(`Helpdesk server is not reachable at ${url}/healthz`);
}

async function verifyMailpitDelivery(mailpitBaseUrl, ticketNo) {
  let listRes;
  try {
    listRes = await fetch(`${mailpitBaseUrl}/api/v1/messages`, {
      signal: AbortSignal.timeout(2000),
    });
  } catch (err) {
    console.log(`[mailpit] unreachable at ${mailpitBaseUrl} (${err?.message || err}); skipping email check`);
    return { checked: false, skipped: true };
  }

  if (!listRes.ok) {
    throw new Error(`Mailpit at ${mailpitBaseUrl} returned HTTP ${listRes.status}`);
  }

  const deadline = Date.now() + 20000;
  while (Date.now() < deadline) {
    const res = await fetch(`${mailpitBaseUrl}/api/v1/messages`, {
      signal: AbortSignal.timeout(3000),
    });
    if (!res.ok) {
      throw new Error(`Mailpit poll failed with HTTP ${res.status}`);
    }
    const data = await res.json();
    const messages = Array.isArray(data?.messages) ? data.messages : [];
    for (const msg of messages) {
      const subject = String(msg?.Subject || "");
      const snippet = String(msg?.Snippet || "");
      if (subject.includes(ticketNo) || snippet.includes(ticketNo)) {
        return { checked: true, skipped: false, messageId: msg.ID };
      }
      if (msg?.ID) {
        try {
          const detailRes = await fetch(`${mailpitBaseUrl}/api/v1/message/${encodeURIComponent(msg.ID)}`, {
            signal: AbortSignal.timeout(2000),
          });
          if (detailRes.ok) {
            const detail = await detailRes.json();
            const text = `${detail?.Subject || ""}\n${detail?.Text || ""}\n${detail?.HTML || ""}`;
            if (text.includes(ticketNo)) {
              return { checked: true, skipped: false, messageId: msg.ID };
            }
          }
        } catch {
          // Ignore transient single-message read failure and keep polling.
        }
      }
    }
    await new Promise((r) => setTimeout(r, 400));
  }

  throw new Error(`Mailpit at ${mailpitBaseUrl} is reachable, but no email containing ${ticketNo} arrived within 20s`);
}

async function main() {
  const chromePath = resolveChromePath();
  await waitForHealthz(BASE_URL);

  const browser = await chromium.launch({
    executablePath: chromePath,
    headless: true,
    args: ["--no-sandbox", "--disable-gpu"],
  });

  try {
    const context = await browser.newContext({
      viewport: { width: 1440, height: 900 },
    });
    const page = await context.newPage();

    const pageErrors = [];
    const consoleErrors = [];
    let allowExpectedBadRequest = false;
    let allowExpectedUnauthProbe = true;

    const assertNoBrowserErrors = (stepLabel) => {
      if (pageErrors.length > 0 || consoleErrors.length > 0) {
        throw new Error(
          `Browser error during ${stepLabel}: pageErrors=${JSON.stringify(pageErrors)}, consoleErrors=${JSON.stringify(consoleErrors)}`,
        );
      }
    };

    page.on("pageerror", (err) => {
      pageErrors.push(err?.stack || err?.message || String(err));
    });
    page.on("console", (msg) => {
      if (msg.type() !== "error") return;
      const text = msg.text();
      const locUrl = msg.location()?.url || "";
      if (locUrl.endsWith("/favicon.ico") && text.includes("status of 404")) {
        return;
      }
      if (
        allowExpectedUnauthProbe &&
        locUrl.includes("/ygg.iam.v1.AuthService/Me") &&
        text.includes("status of 401")
      ) {
        return;
      }
      if (
        allowExpectedBadRequest &&
        (text.includes("status of 400") || text.includes("400 (Bad Request)"))
      ) {
        return;
      }
      consoleErrors.push(`${text}${locUrl ? ` (${locUrl})` : ""}`);
    });

    // 1. Unauthenticated / redirects to /login.
    await page.goto(`${BASE_URL}/`, { waitUntil: "networkidle" });
    await page.waitForURL((url) => url.pathname === "/login", { timeout: 15000 });
    await page.waitForSelector('input[name="email"]', { timeout: 10000 });
    allowExpectedUnauthProbe = false;
    assertNoBrowserErrors("step 1 (unauthenticated redirect)");

    // 2. Login as supervisor@acme.test / YggdrasilDemo!2026 -> lands on / with Acme Corp + Jakarta HQ in Topbar.
    await page.fill('input[name="email"]', "supervisor@acme.test");
    await page.fill('input[name="password"]', "YggdrasilDemo!2026");
    await page.click('button[type="submit"]');
    await page.waitForURL((url) => url.pathname === "/", { timeout: 15000 });
    await page.waitForFunction(
      () => {
        const header = document.querySelector("header");
        const text = header?.textContent || "";
        return text.includes("Acme Corp") && text.includes("Jakarta HQ");
      },
      { timeout: 15000 },
    );
    assertNoBrowserErrors("step 2 (login)");

    // 3. Navigate to /view/helpdesk-tickets (DynamicGrid) -> seeded tickets, filter, sort, pagination controls.
    await page.locator('a[href="/view/helpdesk-tickets"]').first().click();
    await page.waitForURL((url) => url.pathname === "/view/helpdesk-tickets", { timeout: 15000 });
    const grid = page.locator('[data-grid-schema="helpdesk.v1.Ticket"]');
    const gridRows = grid.locator("tbody tr[data-row-index]");
    await gridRows.first().waitFor({ state: "visible", timeout: 15000 });
    const initialRowCount = await gridRows.count();
    assert(initialRowCount >= 1, `expected seeded tickets in grid, got ${initialRowCount}`);
    assertNoBrowserErrors("step 3a (initial grid load)");

    // Test column Filter bar on status.
    await grid.locator('button:has-text("Filters")').click();
    const statusFilterInput = grid.getByLabel("Status", { exact: true });
    await statusFilterInput.waitFor({ state: "visible", timeout: 5000 });
    await statusFilterInput.fill("open");
    await grid.locator('button:has-text("Apply Filters")').click();
    await page.waitForTimeout(300);
    await gridRows.first().waitFor({ state: "visible", timeout: 10000 });
    const filteredTexts = await gridRows.allInnerTexts();
    assert(
      filteredTexts.every((rowText) => rowText.toLowerCase().includes("open")),
      `expected status=open filter results, got ${JSON.stringify(filteredTexts)}`,
    );
    assertNoBrowserErrors("step 3b (grid filter)");
    await grid.locator('button:has-text("Clear")').click();
    await page.waitForTimeout(300);
    assertNoBrowserErrors("step 3c (grid clear filter)");

    // Test sort click on column header.
    const priorityHeaderBtn = grid.locator('thead th button:has-text("Priority")');
    await priorityHeaderBtn.click();
    await grid.locator('thead th[aria-sort="ascending"]').first().waitFor({ state: "visible", timeout: 10000 });
    assertNoBrowserErrors("step 3d (grid sort asc)");
    await priorityHeaderBtn.click();
    await grid.locator('thead th[aria-sort="descending"]').first().waitFor({ state: "visible", timeout: 10000 });
    assertNoBrowserErrors("step 3e (grid sort desc)");

    // Inspect pagination controls and exercise Load Next if available, then Reset.
    const resetBtn = grid.locator('button:has-text("Reset")');
    const loadNextBtn = grid.locator('button:has-text("Load Next")');
    await resetBtn.waitFor({ state: "visible", timeout: 5000 });
    await loadNextBtn.waitFor({ state: "visible", timeout: 5000 });
    if (!(await loadNextBtn.isDisabled())) {
      await loadNextBtn.click();
      await page.waitForTimeout(300);
    }
    await resetBtn.click();
    await gridRows.first().waitFor({ state: "visible", timeout: 10000 });
    assertNoBrowserErrors("step 3 (DynamicGrid filter/sort/pagination)");

    // 4. Create ticket: DynamicForm decimal guard & server per-field field_errors[].
    await page.getByRole("button", { name: /^(Create|Buat)$/i }).click();
    const form = page.locator('form[data-schema-name="helpdesk.v1.Ticket"]');
    await form.waitFor({ state: "visible", timeout: 10000 });

    await form.locator('[data-field-input="title"]').fill("ab");
    await form.locator('[data-field-input="estimated_cost"]').fill("not-decimal");
    await form.locator('button[type="submit"]').click();
    await form.locator('[data-error-for="estimated_cost"]').waitFor({ state: "visible", timeout: 5000 });

    // Fix decimal while leaving title="ab" to trigger server-side protovalidate field error.
    await form.locator('[data-field-input="estimated_cost"]').fill("125000.50");
    allowExpectedBadRequest = true;
    await form.locator('button[type="submit"]').click();
    await form.locator('[data-error-for="title"]').waitFor({ state: "visible", timeout: 10000 });
    allowExpectedBadRequest = false;

    const validTitle = `E2E Urgent Printer Outage ${Date.now()}`;
    await form.locator('[data-field-input="title"]').fill(validTitle);
    await form.locator('[data-field-input="description"]').fill("Automated verification ticket");
    await form.locator('[data-field-input="priority"]').fill("2");
    await form.locator('[data-field-input="status"]').click();
    await page.locator('[data-select-option="TICKET_STATUS_OPEN"]').waitFor({ state: "visible", timeout: 5000 });
    await page.locator('[data-select-option="TICKET_STATUS_OPEN"]').click();
    await form.locator('[data-field-input="currency_code"]').fill("IDR");
    await form.locator('button[type="submit"]').click();

    const createdRow = grid.locator("tbody tr[data-row-index]", { hasText: validTitle }).first();
    await createdRow.waitFor({ state: "visible", timeout: 15000 });
    const createdRowText = await createdRow.innerText();
    const ticketMatch = createdRowText.match(/TKT-\d{4}-\d+/);
    assert(ticketMatch && ticketMatch[0], `expected TKT- number in created row, got: ${createdRowText}`);
    const createdTicketNo = ticketMatch[0];
    assertNoBrowserErrors("step 4 (DynamicForm decimal guard & server validation & create)");

    // 5. Verify email notification in Mailpit (fail if Mailpit reachable and email does not arrive).
    const mailpitStatus = await verifyMailpitDelivery(MAILPIT_URL, createdTicketNo);
    assertNoBrowserErrors("step 5 (Mailpit verification)");

    // 6. Open ticket Detail (DynamicDetail), post comment, upload .txt attachment.
    const rowToOpen = grid.locator("tbody tr[data-row-index]", { hasText: createdTicketNo }).first();
    await rowToOpen.locator('button[aria-label="Row actions"]').click();
    await page.locator('[role="menuitem"]').filter({ hasText: /^\s*(Open Detail|Buka Detail)\s*$/i }).first().click();

    const detail = page.locator('[data-detail-schema="helpdesk.v1.Ticket"]');
    await detail.waitFor({ state: "visible", timeout: 15000 });
    const detailText = await detail.innerText();
    assert(detailText.includes(createdTicketNo), `expected ${createdTicketNo} in detail view`);

    const commentText = `E2E verification comment for ${createdTicketNo}`;
    const commentsBox = page.locator('[data-testid="ticket-comments"]');
    await commentsBox.waitFor({ state: "visible", timeout: 10000 });
    await commentsBox.locator("#ticket-comment-input").fill(commentText);
    await commentsBox.locator('button[type="submit"]').click();
    await commentsBox.getByText(commentText).waitFor({ state: "visible", timeout: 10000 });

    const attachmentsBox = page.locator('[data-testid="ticket-attachments"]');
    await attachmentsBox.waitFor({ state: "visible", timeout: 10000 });
    await attachmentsBox.locator('input[type="file"]').setInputFiles({
      name: "e2e-proof.txt",
      mimeType: "text/plain",
      buffer: Buffer.from(`E2E attachment proof for ${createdTicketNo}\n`, "utf8"),
    });
    await attachmentsBox.getByText("e2e-proof.txt").first().waitFor({ state: "visible", timeout: 15000 });
    assertNoBrowserErrors("step 6 (DynamicDetail comment & attachment)");

    // 7. Return to grid, right-click row to open ContextMenu, click Print -> verify ticket-print-view.
    await page.getByRole("button", { name: /^(Browse|Telusuri)$/i }).click();
    await gridRows.first().waitFor({ state: "visible", timeout: 15000 });

    const targetRow = grid.locator("tbody tr[data-row-index]", { hasText: createdTicketNo }).first();
    await targetRow.waitFor({ state: "visible", timeout: 10000 });
    await targetRow.click({ button: "right" });

    const expectedMenuPatterns = [
      /^\s*(Open Detail|Buka Detail)\s*$/i,
      /^\s*(Edit|Ubah)\s*$/i,
      /^\s*(Copy ID\/Code|Salin ID\/Kode)\s*$/i,
      /^\s*(Print|Cetak)\s*$/i,
      /^\s*(Delete|Hapus)\s*$/i,
    ];
    for (const pattern of expectedMenuPatterns) {
      await page.locator('[role="menuitem"]').filter({ hasText: pattern }).first().waitFor({
        state: "visible",
        timeout: 5000,
      });
    }
    await page.locator('[role="menuitem"]').filter({ hasText: /^\s*(Print|Cetak)\s*$/i }).first().click();

    const printView = page.locator('[data-testid="ticket-print-view"]');
    await printView.waitFor({ state: "visible", timeout: 10000 });
    const printText = await printView.innerText();
    assert(printText.includes(createdTicketNo), `expected ${createdTicketNo} in ticket-print-view`);
    await page.locator('[role="dialog"] button').filter({ hasText: /^\s*(Close|Tutup)\s*$/i }).first().click();
    await printView.waitFor({ state: "detached", timeout: 10000 });
    assertNoBrowserErrors("step 7 (ContextMenu Print preview)");

    // 8. Switch Branch (Jakarta HQ -> Bandung Branch) and Tenant (Acme Corp -> Globex Industries).
    await page.locator('[data-testid="workspace-switcher-trigger"]').click();
    const bandungBtn = page.locator('[data-testid="switch-branch-BDG_01"]');
    await bandungBtn.waitFor({ state: "visible", timeout: 10000 });
    await bandungBtn.click();
    await page.waitForFunction(
      () => (document.querySelector("header")?.textContent || "").includes("Bandung Branch"),
      { timeout: 15000 },
    );

    await page.locator('[data-testid="workspace-switcher-trigger"]').click();
    const globexBtn = page.locator('[data-testid="switch-tenant-globex"]');
    await globexBtn.waitFor({ state: "visible", timeout: 10000 });
    await globexBtn.click();
    await page.waitForFunction(
      () => (document.querySelector("header")?.textContent || "").includes("Globex Industries"),
      { timeout: 15000 },
    );

    await gridRows.first().waitFor({ state: "visible", timeout: 15000 });
    await page.waitForFunction(
      (acmeTicketNo) => {
        const tbody = document.querySelector('[data-grid-schema="helpdesk.v1.Ticket"] tbody');
        const text = tbody?.textContent || "";
        return text.length > 0 && !text.includes(acmeTicketNo);
      },
      createdTicketNo,
      { timeout: 15000 },
    );
    assertNoBrowserErrors("step 8 (Branch & Tenant isolation switch)");

    // 9. Navigate to /view/helpdesk-summary -> verify helpdesk-queue-summary renders KPIs & branch table.
    await page.locator('a[href="/view/helpdesk-summary"]').first().click();
    await page.waitForURL((url) => url.pathname === "/view/helpdesk-summary", { timeout: 15000 });
    const summaryRoot = page.locator('[data-testid="helpdesk-queue-summary"]');
    await summaryRoot.waitFor({ state: "visible", timeout: 15000 });
    await summaryRoot.locator("table tbody tr").first().waitFor({ state: "visible", timeout: 15000 });
    const summaryText = await summaryRoot.innerText();
    assert(summaryText.includes("Total Tickets"), "expected KPI summary cards in helpdesk-queue-summary");
    assertNoBrowserErrors("step 9 (Builtin HelpdeskQueueSummary)");

    // 10. Navigate to /view/helpdesk-fallback -> verify builtin-fallback-banner + DynamicGrid schema fallback.
    await page.locator('a[href="/view/helpdesk-fallback"]').first().click();
    await page.waitForURL((url) => url.pathname === "/view/helpdesk-fallback", { timeout: 15000 });
    await page.locator('[data-testid="builtin-fallback-banner"]').waitFor({ state: "visible", timeout: 15000 });
    await page.locator('[data-grid-schema="helpdesk.v1.Ticket"] tbody tr[data-row-index]').first().waitFor({
      state: "visible",
      timeout: 15000,
    });
    assertNoBrowserErrors("step 10 (Builtin fallback banner & schema mode)");

    console.log(
      JSON.stringify({
        status: "PASS",
        baseUrl: BASE_URL,
        createdTicketNo,
        mailpit: mailpitStatus,
      }),
    );
  } finally {
    await browser.close();
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
