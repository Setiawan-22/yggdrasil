import { spawn, execFileSync } from "node:child_process";
import path from "node:path";
import process from "node:process";
import { fileURLToPath } from "node:url";
import { chromium } from "playwright-core";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const webDir = path.resolve(__dirname, "..");
const spikeDir = path.resolve(webDir, "..");

const CHROME_PATH = process.env.CHROME_PATH || "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe";
const API_URL = "http://127.0.0.1:8080/healthz";
const WEB_URL = "http://127.0.0.1:5173";
const EXTRA_FIELD = process.env.EXPECT_EXTRA_FIELD || "";

async function isReachable(url) {
  try {
    const res = await fetch(url);
    return res.ok;
  } catch {
    return false;
  }
}

async function waitForUrl(url, getLogs, timeoutMs = 30000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (await isReachable(url)) {
      return;
    }
    await new Promise((r) => setTimeout(r, 300));
  }
  throw new Error(`Timed out waiting for ${url}\nLogs:\n${getLogs()}`);
}

function killTree(child) {
  if (!child || !child.pid) return;
  try {
    if (process.platform === "win32") {
      execFileSync("taskkill", ["/PID", String(child.pid), "/T", "/F"], { stdio: "ignore" });
    } else {
      child.kill("SIGTERM");
    }
  } catch {
    // Process already exited.
  }
}

async function main() {
  const spawned = [];
  const goPathPrefix = "C:\\Program Files\\Go\\bin;C:\\Users\\rahmat\\go\\bin;";

  try {
    if (!(await isReachable(API_URL))) {
      let goLogs = "";
      const goProc = spawn("go", ["run", "./cmd/server"], {
        cwd: spikeDir,
        env: { ...process.env, PATH: goPathPrefix + (process.env.PATH || "") },
        stdio: ["ignore", "pipe", "pipe"],
      });
      goProc.stdout.on("data", (d) => (goLogs += d.toString()));
      goProc.stderr.on("data", (d) => (goLogs += d.toString()));
      spawned.push(goProc);
      await waitForUrl(API_URL, () => goLogs, 45000);
    }

    if (!(await isReachable(WEB_URL))) {
      let viteLogs = "";
      const viteBin = path.join(webDir, "node_modules", "vite", "bin", "vite.js");
      const viteProc = spawn(
        process.execPath,
        [viteBin, "--host", "127.0.0.1", "--port", "5173", "--strictPort"],
        {
          cwd: webDir,
          stdio: ["ignore", "pipe", "pipe"],
        },
      );
      viteProc.stdout.on("data", (d) => (viteLogs += d.toString()));
      viteProc.stderr.on("data", (d) => (viteLogs += d.toString()));
      spawned.push(viteProc);
      await waitForUrl(WEB_URL, () => viteLogs, 30000);
    }

    const browser = await chromium.launch({
      executablePath: CHROME_PATH,
      headless: true,
    });

    try {
      const page = await browser.newPage();
      const pageErrors = [];
      const consoleErrors = [];
      let allowExpectedBadRequest = false;

      page.on("pageerror", (err) => pageErrors.push(err.message));
      page.on("console", (msg) => {
        if (msg.type() !== "error") return;
        const text = msg.text();
        if (allowExpectedBadRequest && text.includes("status of 400")) {
          return;
        }
        consoleErrors.push(text);
      });

      await page.goto(WEB_URL, { waitUntil: "networkidle" });
      await page.waitForSelector('[data-field-wrapper="title"]');

      // 1. Verify hidden field `id` is not rendered.
      const hiddenCount = await page.locator('[data-field-wrapper="id"]').count();
      if (hiddenCount !== 0) {
        throw new Error(`Expected hidden field 'id' count 0, got ${hiddenCount}`);
      }

      // 2. Verify groups and ascending order inside each group.
      const expectedGroups = {
        basic: ["title", "description"],
        classification: ["priority", "is_escalated"],
        schedule: ["estimated_hours", "estimated_cost", "due_at"],
      };
      if (EXTRA_FIELD) {
        expectedGroups.basic.push(EXTRA_FIELD);
      }

      for (const [group, expectedFields] of Object.entries(expectedGroups)) {
        const rendered = await page
          .locator(`[data-group="${group}"] [data-field-wrapper]`)
          .evaluateAll((els) => els.map((el) => el.getAttribute("data-field-wrapper")));
        for (const f of expectedFields) {
          if (!rendered.includes(f)) {
            throw new Error(`Missing field '${f}' in group '${group}'; got ${JSON.stringify(rendered)}`);
          }
        }
        const orders = await page
          .locator(`[data-group="${group}"] [data-field-wrapper]`)
          .evaluateAll((els) => els.map((el) => Number(el.getAttribute("data-field-order"))));
        for (let i = 1; i < orders.length; i++) {
          if (orders[i] < orders[i - 1]) {
            throw new Error(`Group '${group}' orders not sorted: ${JSON.stringify(orders)}`);
          }
        }
      }

      // 3. Verify CSS --ygg-* tokens and theme toggle.
      const primaryToken = await page.evaluate(() =>
        getComputedStyle(document.documentElement).getPropertyValue("--ygg-primary").trim(),
      );
      if (!primaryToken) {
        throw new Error("Expected --ygg-primary CSS variable to be defined");
      }
      await page.click('[data-testid="theme-toggle"]');
      const themeAttr = await page.evaluate(() => document.documentElement.dataset.theme);
      if (themeAttr !== "dark") {
        throw new Error(`Expected data-theme="dark" after toggle, got ${themeAttr}`);
      }
      await page.click('[data-testid="theme-toggle"]');

      // 4. Submit invalid form -> assert ErrorDetail banner + per-field errors.
      await page.fill('[data-field-input="estimated_cost"]', "not-a-number");
      allowExpectedBadRequest = true;
      await page.click('button[type="submit"]');
      await page.waitForSelector('[data-testid="rpc-error-banner"]');
      allowExpectedBadRequest = false;

      const traceId = await page.textContent('[data-testid="error-trace-id"]');
      if (!traceId || !traceId.trim()) {
        throw new Error("Expected non-empty trace_id on validation error");
      }

      for (const errField of ["title", "priority", "estimated_hours", "estimated_cost", "due_at"]) {
        const count = await page.locator(`[data-error-for="${errField}"]`).count();
        if (count !== 1) {
          throw new Error(`Expected per-field error beneath '${errField}', got count ${count}`);
        }
      }

      // 5. Fill valid form -> submit -> assert CreateTicket success.
      await page.fill('[data-field-input="title"]', "Server room cooling alert");
      await page.fill('[data-field-input="description"]', "Rack B2 temperature exceeded 32C threshold.");
      await page.click('[data-field-input="priority"]');
      await page.waitForSelector('[data-select-option="TICKET_PRIORITY_HIGH"]');
      await page.click('[data-select-option="TICKET_PRIORITY_HIGH"]');
      await page.click('[data-field-input="is_escalated"]');
      await page.fill('[data-field-input="estimated_hours"]', "6");
      await page.fill('[data-field-input="estimated_cost"]', "250.00");
      await page.fill('[data-field-input="due_at"]', "2026-12-01T10:30");

      if (EXTRA_FIELD) {
        await page.fill(`[data-field-input="${EXTRA_FIELD}"]`, "platform-ops");
      }

      await page.click('button[type="submit"]');
      await page.waitForSelector('[data-testid="create-success"]');
      const successText = await page.textContent('[data-testid="create-success"]');
      if (!successText?.includes("Server room cooling alert")) {
        throw new Error(`Expected created ticket payload in success output, got: ${successText}`);
      }
      if (EXTRA_FIELD && !successText.includes("platform-ops")) {
        throw new Error(`Expected extra field value 'platform-ops' in response, got: ${successText}`);
      }

      if (pageErrors.length > 0 || consoleErrors.length > 0) {
        throw new Error(
          `Unexpected browser errors: pageErrors=${JSON.stringify(pageErrors)}, consoleErrors=${JSON.stringify(consoleErrors)}`,
        );
      }

      console.log(
        JSON.stringify({
          status: "PASS",
          extraFieldVerified: EXTRA_FIELD || null,
          traceId: traceId.trim(),
        }),
      );
    } finally {
      await browser.close();
    }
  } finally {
    for (const child of spawned.reverse()) {
      killTree(child);
    }
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
