import assert from "node:assert/strict";
import { readFile, readdir } from "node:fs/promises";
import { extname, join } from "node:path";
import { test } from "node:test";

/**
 * Theme tokens the Desktop host pushes to plugin frontends: the keys of `themeVars`
 * in xSecDesktop `go/internal/app/webplugins.go`. Keep this list in step with that
 * function. A `var(--xsec-NAME)` whose NAME is missing here is never set by the host,
 * so the style silently falls back to the plugin's own default.
 */
const HOST_THEME_TOKENS = new Set([
  "window-background", "content-surface", "bg-subtle", "bg-hover",
  "text-primary", "text-secondary", "text-accent", "accent", "on-primary", "on-accent", "focus",
  "border-default", "border-subtle",
  "status-error", "status-success", "status-warning",
  "radius-control", "radius-md", "radius-lg", "radius-panel", "radius-popover",
  "space-1", "space-2", "space-3", "space-4", "space-5", "space-6",
  "control-height", "motion-state", "motion-popover", "motion-panel",
  "font-size-base", "font-scale", "color-mode", "density", "reduced-motion",
  // Legacy names the host still pushes for the asset-discovery surface; this plugin does not read them.
  "ui-density", "ui-font-size", "reduce-motion",
]);

const SOURCE_EXTENSIONS = new Set([".css", ".ts", ".tsx"]);
const HOST_TOKEN_READ = /var\(--xsec-([a-z0-9-]+)/gu;

/** List the source files under a directory, relative to the repository root. */
async function sourceFiles(dir: string): Promise<string[]> {
  return (await readdir(dir, { recursive: true }))
    .filter((entry) => SOURCE_EXTENSIONS.has(extname(entry)))
    .map((entry) => join(dir, entry));
}

test("styles read only theme tokens the Desktop host pushes", async () => {
  const unknown: string[] = [];
  for (const file of await sourceFiles("src")) {
    for (const match of (await readFile(file, "utf8")).matchAll(HOST_TOKEN_READ)) {
      if (!HOST_THEME_TOKENS.has(match[1])) unknown.push(`${file}: --xsec-${match[1]}`);
    }
  }
  assert.deepEqual(unknown, []);
});
