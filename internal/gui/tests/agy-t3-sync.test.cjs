// Antigravity CLI syncs its lead model to T3 Code from Details. The switch
// stands apart from both the subagent picker and the new-session fields.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");
const { reach } = require("./reader.cjs");

const assets = path.resolve(__dirname, "../assets");
const origin = "http://magpie.test/";
const errorText = "Cannot write T3 Code settings.json";
const model = { value: "gemini/gemini-3.8-flash", label: "Gemini 3.8 Flash", ref: "gemini/gemini-3.8-flash" };
const lead = { ...model, value: "magpie/" + model.value };
const sync = '[data-key="t3sync"]';
const words = {
  en: ["Sync to T3 Code", "the same provider's Gemini models", "T3 Code synced to Antigravity CLI", "T3 Code sync turned off for Antigravity CLI"],
  zh: ["同步到 T3 Code", "同一供应商的 Gemini 模型", "T3 Code 已同步到 Antigravity CLI", "已关闭 Antigravity CLI 的 T3 Code 同步"],
  "zh-TW": ["同步到 T3 Code", "同一供應商的 Gemini 模型", "T3 Code 已同步到 Antigravity CLI", "已關閉 Antigravity CLI 的 T3 Code 同步"],
  ja: ["T3 Code に同期", "同じプロバイダーの Gemini モデル", "T3 Code を Antigravity CLI に同期しました", "Antigravity CLI の T3 Code 同期をオフにしました"],
  de: ["Mit T3 Code synchronisieren", "Gemini-Modelle desselben Anbieters", "T3 Code mit Antigravity CLI synchronisiert", "T3 Code-Synchronisierung für Antigravity CLI ausgeschaltet"],
  ko: ["T3 Code에 동기화", "같은 provider의 Gemini 모델", "T3 Code를 Antigravity CLI에 동기화했어요", "Antigravity CLI에서 T3 Code 동기화를 껐어요"],
};

function server(lang, fixture) {
  let value = "";
  const state = () => ({
    agents: [{
      id: "agy", name: "Antigravity CLI", icon: "antigravity-color", path: "/test/agy", description: "Antigravity CLI", wired: fixture.wired,
      fields: [
        { key: "model", label: "model", value: fixture.wired ? lead.value : "", options: [lead] },
        { key: "effort", label: "effort", value: "", options: fixture.wired ? [{ value: "low" }, { value: "high" }] : [] },
        { key: "subagent", label: "subagent model", value: "", options: fixture.wired && !fixture.syncOnly ? [model] : [] },
        { key: "t3sync", label: "T3 Code", value: fixture.syncOnly ? "on" : value, options: fixture.wired && !fixture.syncOnly ? [{ value: "on" }] : [] },
      ],
    }],
    profiles: [], settings: { lang, theme: "light", guideHidden: true },
  });
  return async (route) => {
    const req = route.request(), { pathname } = new URL(req.url());
    const json = (data) => route.fulfill({ json: data });
    if (pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = {lang:"${lang}",theme:"light",web:true};` });
    if (pathname === "/wails/runtime.js") return route.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (pathname === "/api/state") return json(state());
    if (pathname === "/api/set") {
      const body = req.postDataJSON();
      fixture.sets.push(body);
      if (fixture.fail) return route.fulfill({ status: 500, contentType: "text/plain", body: errorText });
      value = body.value;
      return json(state());
    }
    if (pathname === "/api/usage/quotas") return json([]);
    if (pathname === "/api/groups") return json({ groups: [] });
    if (pathname === "/api/agents/cli") return json({ agents: {}, pending: false });
    if (pathname === "/api/providers") return json({ providers: [], presets: [], excluded: [], gateway: { running: true, window: true } });
    if (pathname === "/api/plugins") return json({ plugins: [] });
    if (pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, pathname === "/" ? "index.html" : pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
    await route.fulfill({ body: await fs.readFile(file), contentType });
  };
}

async function openDetails(page, row) {
  const link = row.locator(".ag-link");
  await reach(page, link);
  assert.equal(await row.locator(sync).count(), 0, "no sync picker or square on the row");
  await link.click();
  await row.locator(".ag-exp").waitFor();
  assert.equal(await row.locator('.fields [data-key="t3sync"], .field[data-key="t3sync"]').count(), 0, "no sync picker in New sessions");
}

async function checkSwitch(page, row, lang) {
  const [label, hint] = words[lang];
  const line = row.locator(".ag-exp .ag-kv").filter({ has: page.locator(sync) });
  const button = line.getByRole("switch", { name: label, exact: true });
  await reach(page, button);
  assert.equal(await row.locator(sync).count(), 1);
  assert.equal(await line.locator(".ag-k").textContent(), "T3 Code");
  assert.equal(await button.getAttribute("aria-checked"), "false");
  const text = await line.locator(".ag-hint").innerText();
  assert.ok(text.includes("magpie · Antigravity") && text.includes(hint), text);
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "no sideways scroll");
  for (const item of [button, line.locator(".ag-k"), line.locator(".ag-hint")]) {
    const box = await item.boundingBox();
    assert.ok(box && box.x >= 0 && box.x + box.width <= page.viewportSize().width, JSON.stringify(box));
  }
  return button;
}

const engines = process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"];
const langs = process.env.LANGS ? process.env.LANGS.split(",") : Object.keys(words);
for (const engine of engines) {
  for (const lang of langs) {
    test(`${engine} ${lang}: Antigravity CLI syncs to T3 Code from Details`, async (t) => {
      const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
      t.after(() => browser.close());
      const page = await browser.newPage({ reducedMotion: "reduce" });
      page.setDefaultTimeout(5000);
      page.setDefaultNavigationTimeout(60000);
      const errors = [], fixture = { wired: true, sets: [] };
      page.on("pageerror", (e) => errors.push(e.message));
      await page.route("**/*", server(lang, fixture));
      const row = page.locator('.row.agent[data-id="agy"]');
      const [, , on, off] = words[lang];
      const set = (value) => ({ agent: "agy", field: "t3sync", value });
      for (const width of [1100, 420]) {
        await page.setViewportSize({ width, height: 760 });
        await page.goto(origin);
        await openDetails(page, row);
        const button = await checkSwitch(page, row, lang);
        await row.locator('.ag-exp [data-key="subagent"]').waitFor();
        for (const [value, message] of [["on", on], ["", off]]) {
          await button.click();
          await page.locator("#status.ok", { hasText: message }).waitFor();
          assert.equal(await button.getAttribute("aria-checked"), String(!!value));
          assert.deepEqual(fixture.sets.splice(0), [set(value)]);
        }
        fixture.fail = true;
        await button.click();
        await page.locator("#status.err", { hasText: errorText }).waitFor();
        assert.deepEqual(fixture.sets.splice(0), [set("on")]);
        assert.equal(await button.getAttribute("aria-checked"), "false");
        assert.ok(await button.isEnabled(), "the failed write can be retried");
        fixture.fail = false;
      }
      await page.goto(origin + "?mode=panel");
      await row.locator(".ag-sum").click();
      await row.locator('.ag-open [data-key="model"]').waitFor();
      assert.equal(await row.locator(sync).count(), 0, "no sync picker in the tray");

      fixture.wired = false;
      await page.goto(origin);
      await openDetails(page, row);
      assert.equal(await row.locator(sync).count(), 0, "no switch while disconnected");

      fixture.wired = true;
      fixture.syncOnly = true;
      await page.goto(origin);
      await openDetails(page, row);
      await row.locator('[data-key="t3sync"][aria-checked="true"]').waitFor();
      assert.equal(await row.locator('[data-key="subagent"]').count(), 0, "the saved switch is independent of subagent options");
      assert.deepEqual(errors, []);
    });
  }
}
