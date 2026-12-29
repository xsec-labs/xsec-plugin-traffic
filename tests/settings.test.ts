import assert from "node:assert/strict";
import { test } from "node:test";
import { loadSettings, saveSettings } from "../src/api/settings";
import { defaultFilterSettings } from "../src/filter";
import type { PluginHost } from "../src/types";

const SAVED_DOMAIN_FILTER = {
  onlyInScope: true,
  hideWithoutResponse: true,
  onlyParameterized: false,
  mimeCategories: ["html", "script"],
  statusClasses: ["success", "clientError"],
  sources: ["proxy"],
  search: null,
  extensions: {
    showOnlyEnabled: true,
    showOnly: ["php", "jsp"],
    hideEnabled: false,
    hide: ["png"],
  },
};

const hostWith = (
  handler: (method: string, params: unknown) => Promise<unknown> | unknown,
) => ({ request: async (method: string, params: unknown) => handler(method, params) }) as unknown as PluginHost;

test("loadSettings returns default filter when host.config.get reports found: false", async () => {
  const calls: Array<{ method: string; params: unknown }> = [];
  const host = hostWith((method, params) => {
    calls.push({ method, params });
    return { key: "settings", found: false };
  });
  const settings = await loadSettings(host);
  assert.deepEqual(calls, [{ method: "host.config.get", params: { key: "settings" } }]);
  assert.deepEqual(settings, defaultFilterSettings());
});

test("loadSettings upgrades legacy stored filter to include agent and plugin sources", async () => {
  const host = hostWith(() => ({
    key: "settings",
    found: true,
    value: { filter: SAVED_DOMAIN_FILTER },
  }));
  const settings = await loadSettings(host);
  assert.equal(settings.onlyInScope, true);
  assert.equal(settings.hideWithoutResponse, true);
  assert.deepEqual(settings.mimeCategories, ["html", "script"]);
  assert.deepEqual(settings.statusClasses, ["success", "clientError"]);
  assert.deepEqual(settings.sources, ["proxy", "agent", "plugin"]);
  assert.equal(settings.showOnlyExtensionsEnabled, true);
  assert.equal(settings.showOnlyExtensionsText, "php,jsp");
  assert.equal(settings.hideExtensionsEnabled, false);
  assert.equal(settings.hideExtensionsText, "png");
});

test("loadSettings preserves explicit opt-out when sourcesVersion >= 2", async () => {
  const host = hostWith(() => ({
    key: "settings",
    found: true,
    value: { sourcesVersion: 2, filter: SAVED_DOMAIN_FILTER },
  }));
  const settings = await loadSettings(host);
  assert.deepEqual(settings.sources, ["proxy"]);
});

test("loadSettings fails fast when stored config is malformed or found flag is invalid", async () => {
  await assert.rejects(
    loadSettings(hostWith(() => ({ key: "settings", found: true, value: null }))),
    /流量设置格式无效/,
  );
  await assert.rejects(
    loadSettings(hostWith(() => ({ key: "settings", found: true, value: {} }))),
    /默认筛选格式无效/,
  );
  await assert.rejects(
    loadSettings(hostWith(() => ({ key: "settings" }))),
    /流量设置状态格式无效/,
  );
});

test("saveSettings writes domain payload via host.config.set and returns normalized settings", async () => {
  const calls: Array<{ method: string; params: unknown }> = [];
  const host = hostWith((method, params) => {
    calls.push({ method, params });
    return { ok: true };
  });
  const input = {
    ...defaultFilterSettings(),
    onlyInScope: true,
    searchTerm: "temporary-search",
    searchRegex: true,
    showOnlyExtensionsEnabled: true,
    showOnlyExtensionsText: " .PHP , jsp ; php ",
  };
  const saved = await saveSettings(host, input);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].method, "host.config.set");
  assert.deepEqual(calls[0].params, {
    key: "settings",
    value: {
      sourcesVersion: 2,
      filter: {
        onlyInScope: true,
        hideWithoutResponse: false,
        onlyParameterized: false,
        mimeCategories: ["html", "script", "xml", "otherText", "unknown"],
        statusClasses: ["informational", "success", "redirection", "clientError", "serverError"],
        sources: ["proxy", "agent", "plugin", "replay"],
        search: null,
        extensions: {
          showOnlyEnabled: true,
          showOnly: ["php", "jsp"],
          hideEnabled: false,
          hide: ["gif", "jpg", "png", "ico", "css", "woff", "woff2", "ttf", "svg"],
        },
      },
    },
  });
  assert.equal(saved.searchTerm, "");
  assert.equal(saved.searchRegex, false);
  assert.equal(saved.showOnlyExtensionsText, "php,jsp");
});

test("saveSettings fails fast when host.config.set reports ok: false or invalid response", async () => {
  const input = defaultFilterSettings();
  await assert.rejects(
    saveSettings(hostWith(() => ({ ok: false })), input),
    /保存默认筛选未生效/,
  );
  await assert.rejects(
    saveSettings(hostWith(() => ({})), input),
    /流量设置保存结果格式无效/,
  );
});
