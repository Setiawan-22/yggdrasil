import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { translate } from "./locale/i18n";

function collectSourceFiles(dir: string): string[] {
  const results: string[] = [];
  for (const entry of readdirSync(dir)) {
    const full = join(dir, entry);
    const st = statSync(full);
    if (st.isDirectory()) {
      results.push(...collectSourceFiles(full));
    } else if (
      (full.endsWith(".svelte") || full.endsWith(".ts")) &&
      !full.endsWith(".test.ts")
    ) {
      results.push(full);
    }
  }
  return results;
}

describe("Admin Console UI Terminology & Compliance", () => {
  it("never exposes internal policy engine branding in routes or components", () => {
    const root = resolve(process.cwd(), "src");
    const files = [
      ...collectSourceFiles(join(root, "routes")),
      ...collectSourceFiles(join(root, "lib", "components")),
    ];

    expect(files.length).toBeGreaterThan(5);

    const offenders: string[] = [];
    for (const file of files) {
      const content = readFileSync(file, "utf8");
      if (/cedar/i.test(content)) {
        offenders.push(file);
      }
    }
    expect(offenders).toEqual([]);
  });

  it("uses user-friendly role & permission terminology in both locales", () => {
    for (const locale of ["en-US", "id-ID"]) {
      for (const key of [
        "shell.access_protection",
        "admin.nav.roles",
        "admin.roles.title",
        "admin.roles.test_title",
        "err.cedar_policy.policy_id_exists",
      ]) {
        const text = translate(key, {}, "", locale);
        expect(text).not.toBe("");
        expect(text).not.toMatch(/cedar/i);
      }
    }
  });
});
