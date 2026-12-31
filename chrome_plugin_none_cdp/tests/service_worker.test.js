// chrome_plugin_none_cdp/tests/service_worker.test.js
// Service Worker 行为测试：把真实的 service_worker.js 载入 vm 沙箱，chrome.* 与 WebSocket 全部用桩替换，
// 不依赖真实 Chrome，也不访问任何网站。
//
//   node --test chrome_plugin_none_cdp/tests/service_worker.test.js
//
// 标签页模型（与真实 Chrome 一致）：新建标签页的文档尚未提交时 url 为空，目标地址只在 pendingUrl 里；
// 每个标签页带一条按时间推进的状态序列（timeline），get / query 时结算到期状态，
// 用来模拟「加载中」「正常提交」「停在 Chrome 错误页」「导航迟迟不开始 / 不提交」等情况。
import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import path from "node:path";
import { webcrypto } from "node:crypto";
import { fileURLToPath } from "node:url";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const read = (name) => readFileSync(path.join(HERE, "..", name), "utf8");
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const UNREACHABLE = "https://unreachable.invalid/path?q=1";
const HEALTHY = "https://healthy.example.org/article?id=7";
const EXTENSION_VERSION = JSON.parse(read("manifest.json")).version;
// Chrome 在错误页上拒绝脚本注入时的报错文案
const errorPageMessage = (url) => `Frame with ID 0 is showing error page in: ${new URL(url).hostname}. Extensions cannot access it.`;
const errorPage = (url, after = 120) => ({
  steps: [{ after, url, status: "complete", errorPage: true, documentId: "error-page", title: "unreachable.invalid" }],
});
const healthyPage = (url, title, documentID, after = 0) => ({
  steps: [{ after, url, status: "complete", errorPage: false, documentId: documentID, title }],
});
// 每个用例一个沙箱；用例结束后清掉 Service Worker 留下的定时器（重连退避、空闲扫描），
// 否则失败用例留下的无限重连会让测试进程无法退出。
const harnesses = [];

test.afterEach(() => {
  while (harnesses.length) harnesses.pop().dispose();
});

class MockWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSING = 2;
  static CLOSED = 3;
  static sockets = [];

  constructor(url) {
    this.url = url;
    this.readyState = MockWebSocket.CONNECTING;
    this.sent = [];
    MockWebSocket.sockets.push(this);
    queueMicrotask(() => {
      this.readyState = MockWebSocket.OPEN;
      if (this.onopen) this.onopen();
    });
  }

  send(data) {
    this.sent.push(JSON.parse(data));
  }

  close() {
    this.readyState = MockWebSocket.CLOSED;
  }
}

// shared = { tabs, store }：模拟 Service Worker 重启时，新上下文沿用同一批标签页与 chrome.storage.local
function createHarness(shared = {}) {
  const tabs = shared.tabs || new Map();
  const store = shared.store || {};
  const sockets = [];
  const timers = new Set();
  const scheduled = [];
  const removed = [];
  const reloads = { count: 0 };
  let nextTabID = 11;
  let nextGroupID = 100;
  let nextCommandID = 0;
  const manifest = JSON.parse(read("manifest.json"));
  // 每种导航之后标签页如何变化，由各测试用例按需改写：
  // { steps: [{ after, url?, status?, errorPage?, documentId?, title?, matched? }], keepStatus? }
  // keepStatus=true 表示导航还没真正开始（旧页面 / 旧错误页原样停留，status 不变）。
  const plans = {
    create: (url) => errorPage(url),
    navigate: (url) => errorPage(url, 150),
    reload: (tab) => healthyPage(tab.url, "Recovered", `doc-${tab.id}-reloaded`, 100),
    back: (tab) => healthyPage(tab.url, "Back", `doc-${tab.id}-back`, 100),
    forward: (tab) => healthyPage(tab.url, "Forward", `doc-${tab.id}-forward`, 100),
  };

  const settle = () => {
    const now = Date.now();
    for (const tab of tabs.values()) {
      while (tab.timeline.length && tab.epoch + tab.timeline[0].after <= now) {
        const step = tab.timeline.shift();
        for (const key of ["url", "status", "errorPage", "documentId", "title", "matched"]) {
          if (key in step) tab[key] = step[key];
        }
        if ("url" in step) tab.pendingUrl = undefined;
      }
    }
  };
  const snapshot = (tab) => {
    settle();
    const { timeline, epoch, ...rest } = tab;
    return { ...rest };
  };
  const begin = (tab, { steps, keepStatus }) => {
    tab.epoch = Date.now();
    tab.timeline = steps.map((step) => ({ ...step }));
    if (!keepStatus) tab.status = "loading";
  };
  const operationResult = (tab, request) => {
    switch (request.op) {
      case "ping":
        return { ok: true, url: tab.url, ready_state: "complete" };
      case "page_meta":
        return { url: tab.url, title: `GoWebDebugTool | ${tab.title}`, ready_state: "complete", text_preview: "" };
      case "badge":
        return { title: `GoWebDebugTool | ${tab.title}`, managed: true, observing: true };
      case "check":
        return {
          matched: tab.matched === true, failures: tab.matched ? [] : ["selector not found"],
          url: tab.url, ready_state: "complete",
        };
      case "click_point":
        return { point: { x: 10, y: 20 } };
      case "click":
        return { clicked: true, point: { x: 10, y: 20 } };
      case "input_text":
        return { value: "hello", tag: "input" };
      default:
        throw new Error(`unexpected page operation in test: ${request.op}`);
    }
  };

  const listener = () => ({ addListener() {} });
  const tabRemovedListeners = [];
  // chrome.runtime.onMessage 监听器：选项页消息（bridge_status / extension_reload / open_extensions_page）经它进入 Service Worker
  const runtimeMessageListeners = [];
  // chrome.action 调用记录：工具栏角标 / 标题
  const actionCalls = [];
  // chrome.alarms.onAlarm 监听器：空闲扫描 + 兜底重连
  const alarmListeners = [];
  const chrome = {
    action: {
      onClicked: listener(),
      setBadgeText(details) { actionCalls.push({ api: "setBadgeText", ...details }); return Promise.resolve(); },
      setBadgeBackgroundColor(details) { actionCalls.push({ api: "setBadgeBackgroundColor", ...details }); return Promise.resolve(); },
      setTitle(details) { actionCalls.push({ api: "setTitle", ...details }); return Promise.resolve(); },
    },
    storage: {
      local: {
        async get(keys) {
          const out = {};
          for (const key of [].concat(keys ?? [])) if (key in store) out[key] = store[key];
          return out;
        },
        async set(values) {
          Object.assign(store, values);
        },
      },
    },
    runtime: {
      id: "testextensionid",
      getManifest: () => manifest,
      getPlatformInfo: (callback) => callback({ os: "test" }),
      reload: () => { reloads.count += 1; },
      onStartup: listener(),
      onInstalled: listener(),
      onMessage: { addListener(fn) { runtimeMessageListeners.push(fn); } },
      async getContexts() { return harness.offscreenDoc ? [{ contextType: "OFFSCREEN_DOCUMENT" }] : []; },
      async sendMessage(message) {
        harness.offscreenMessages = harness.offscreenMessages || [];
        harness.offscreenMessages.push(message);
        if (message.type === "rec_start") return harness.recStartReply || { ok: true, settings: { width: 1280, height: 720 } };
        if (message.type === "rec_stop") return { stopped: true, frames: 3 };
        return { ok: true };
      },
    },
    alarms: {
      get: (name, callback) => callback(undefined),
      create() {},
      onAlarm: { addListener(fn) { alarmListeners.push(fn); } },
    },
    windows: {
      async update() {},
      async get(id) { return { id, state: harness.windowState || "normal" }; },
    },
    offscreen: {
      async createDocument(options) { harness.offscreenDoc = options; },
      async closeDocument() { harness.offscreenClosed = (harness.offscreenClosed || 0) + 1; },
    },
    tabCapture: {
      async getMediaStreamId({ targetTabId }) {
        harness.streamRequests = harness.streamRequests || [];
        harness.streamRequests.push(targetTabId);
        if (!harness.allowStream) {
          throw new Error("Extension has not been invoked for the current page (see activeTab permission). Chrome pages cannot be captured.");
        }
        return "stream-id-123";
      },
      async getCapturedTabs() { return [{ tabId: harness.capturedTabId ?? null, status: "capturing" }]; },
    },
    tabGroups: {
      async update(groupID, properties) {
        return { id: groupID, ...properties };
      },
      async query() {
        return [];
      },
    },
    tabs: {
      async query(query = {}) {
        settle();
        return [...tabs.values()]
          .filter((tab) => query.windowId === undefined || tab.windowId === query.windowId)
          .map(snapshot);
      },
      async get(id) {
        settle();
        const tab = tabs.get(id);
        if (!tab) throw new Error(`No tab with id: ${id}.`);
        return snapshot(tab);
      },
      async create({ url = "about:blank", active = true } = {}) {
        harness.createdURLs = harness.createdURLs || [];
        harness.createdURLs.push(url);
        // 新建标签页的文档尚未提交：url 为空，目标地址只在 pendingUrl 里（与真实 Chrome 一致）
        const tab = {
          id: nextTabID++, url: "", status: "complete", title: "", active, windowId: 1,
          documentId: "blank", errorPage: false, timeline: [], epoch: 0, pendingUrl: undefined, matched: false,
        };
        tabs.set(tab.id, tab);
        if (/^https?:\/\//.test(url)) {
          tab.pendingUrl = url;
          begin(tab, plans.create(url));
        }
        return snapshot(tab);
      },
      async update(id, properties) {
        const tab = tabs.get(id);
        if (!tab) throw new Error(`No tab with id: ${id}.`);
        if (properties.url !== undefined) {
          // 提交之前 tab.url 仍是旧地址，新地址只出现在 pendingUrl
          tab.pendingUrl = properties.url;
          begin(tab, plans.navigate(properties.url));
        }
        if (properties.active !== undefined) tab.active = properties.active;
        return snapshot(tab);
      },
      async reload(id) {
        const tab = tabs.get(id);
        if (!tab) throw new Error(`No tab with id: ${id}.`);
        begin(tab, plans.reload(tab));
        return snapshot(tab);
      },
      async goBack(id) {
        const tab = tabs.get(id);
        if (!tab) throw new Error(`No tab with id: ${id}.`);
        begin(tab, plans.back(tab));
        return snapshot(tab);
      },
      async goForward(id) {
        const tab = tabs.get(id);
        if (!tab) throw new Error(`No tab with id: ${id}.`);
        begin(tab, plans.forward(tab));
        return snapshot(tab);
      },
      async remove(ids) {
        const doomed = [].concat(ids).filter((id) => tabs.has(id));
        for (const id of doomed) tabs.delete(id);
        removed.push(...doomed);
        for (const fn of tabRemovedListeners) for (const id of doomed) fn(id);
      },
      async group({ tabIds }) {
        const groupID = nextGroupID++;
        for (const id of tabIds) tabs.get(id).groupId = groupID;
        return groupID;
      },
      async ungroup(ids) {
        for (const id of [].concat(ids)) { const tab = tabs.get(id); if (tab) tab.groupId = undefined; }
      },
      onUpdated: listener(),
      onRemoved: { addListener(fn) { tabRemovedListeners.push(fn); } },
      onAttached: listener(),
      async captureVisibleTab() {
        harness.captures = (harness.captures || 0) + 1;
        if (harness.captureError) throw new Error(harness.captureError);
        return "data:image/jpeg;base64," + harness.captureData;
      },
    },
    scripting: {
      async executeScript({ target, func, args = [], world = "ISOLATED" }) {
        const tab = tabs.get(target.tabId);
        if (!tab) throw new Error(`No tab with id: ${target.tabId}.`);
        settle();
        tab.lastWorld = world;
        // 错误页（chrome-error://chromewebdata/）拒绝一切脚本注入
        if (tab.errorPage) throw new Error(errorPageMessage(tab.url));
        const request = args[0];
        if (func.name === "pageOperation") {
          tab.injections = (tab.injections || 0) + 1;
          if (request.op === "badge") tab.badgeRequests = [...(tab.badgeRequests || []), request];
          if (typeof request.op === "string" && request.op.startsWith("fetch")) {
            // fetch 系列跑真实的 pageOperation（page_operation.js 已随 Service Worker 载入沙箱），
            // 页面里的 location / fetch 由各用例在 context 上替换
            return [{ result: await func(...args), documentId: tab.documentId }];
          }
          return [{ result: operationResult(tab, request), documentId: tab.documentId }];
        }
        return [{ result: await func(...args), documentId: tab.documentId }];
      },
    },
  };

  const later = (fn, ms) => {
    // 记录每次排定的延时：断言退避节奏（1 秒断线重连 / 15 秒多实例等待）时不必真的等
    scheduled.push(ms);
    const timer = setTimeout(() => {
      timers.delete(timer);
      fn();
    }, ms);
    timers.add(timer);
    return timer;
  };
  const never = (timer) => {
    timers.delete(timer);
    clearTimeout(timer);
  };
  const every = (fn, ms) => {
    const timer = setInterval(fn, ms);
    timers.add(timer);
    return timer;
  };
  harnessDefaults();
  const harness = {
    tabs, store, sockets, plans, removed, reloads, command: null, context: null, scheduled,
    captures: 0, captureData: Buffer.from([1, 2, 3, 4]).toString("base64"), captureError: "",
    offscreenDoc: null, offscreenClosed: 0, offscreenMessages: [], streamRequests: [],
    runtimeMessageListeners, actionCalls, createdURLs: [], alarmListeners,
    dispose: () => {
      for (const timer of timers) {
        clearTimeout(timer);
        clearInterval(timer);
      }
      timers.clear();
    },
  };
  shared.tabs = tabs;
  shared.store = store;
  MockWebSocket.sockets = sockets;
  harnesses.push(harness);
  const context = vm.createContext({
    chrome,
    console,
    WebSocket: MockWebSocket,
    fetch: async () => ({
      ok: true,
      json: async () => ({ code: 0, data: { ws_url: "ws://127.0.0.1:29100/v1/extension/ws", token: "test-token" } }),
    }),
    importScripts: (...names) => {
      for (const name of names) vm.runInContext(read(name), context, { filename: name });
    },
    setTimeout: later,
    clearTimeout: never,
    setInterval: every,
    clearInterval: never,
    AbortController,
    URL,
    btoa,
    crypto: webcrypto,
    // Service Worker 自带的 location；fetch 系列用例把它当作受管页面的地址
    location: { href: HEALTHY, origin: new URL(HEALTHY).origin },
  });
  harness.context = context;
  // 直接走扩展内部的命令入口，等价于桥接经 WebSocket 下发的 command
  harness.command = (action, params = {}, pageID) => context.dispatchCommand({
    type: "command", id: `cmd-${++nextCommandID}`, action, page_id: pageID, params,
  });
  vm.runInContext(read("service_worker.js"), context, { filename: "service_worker.js" });
  return harness;
}

function harnessDefaults() {}

// vm 沙箱里的 Promise / Object 属于另一个 realm：Promise 转成宿主结果对象再断言
async function outcome(promise) {
  try {
    return { ok: true, value: await promise };
  } catch (error) {
    return { ok: false, error };
  }
}
// 对象先经 JSON 转到宿主 realm，deepEqual 才不会因原型不同而失败
const plain = (value) => JSON.parse(JSON.stringify(value));
const tabNumberOf = (pageID) => Number(pageID.slice(4));
const listedPages = async (harness) => plain((await harness.command("list")).pages);

// 版本匹配的 hello_ok：默认按「桥接与扩展同版本」应答，需要测试不匹配的用例自己发带字段的 hello_ok
const matchingHelloOK = (overrides = {}) => JSON.stringify({
  type: "hello_ok", extension_id: "testextensionid", bridge_version: JSON.parse(read("manifest.json")).version,
  protocol_version: 1, min_extension_version: "0.5.0", version_match: "ok", compatible: true, reload_advised: false, hint: "",
  ...overrides,
});

async function bridgeReady(harness) {
  for (let round = 0; round < 200 && !harness.sockets.length; round += 1) await sleep(10);
  const socket = harness.sockets[0];
  assert.ok(socket, "service worker did not connect to the bridge");
  await sleep(0);
  socket.onmessage({ data: matchingHelloOK() });
  return socket;
}

// 选项页经 chrome.runtime.sendMessage 发给 Service Worker 的消息，返回它的应答
const sendTo = (harness, message) => new Promise((resolve) => {
  for (const listener of harness.runtimeMessageListeners) listener(message, {}, resolve);
});

const idleOf = async (harness, pageID) => {
  const listed = await harness.command("list");
  return listed.pages.find((page) => page.page_id === pageID).idle_ms;
};

// 打开一个停在 Chrome 错误页上的受管标签页，返回 page_id。
// new 失败的标签页会被扩展自动关闭，所以这里从一个正常页导航过去。
async function openErrorPage(harness) {
  harness.plans.create = (url) => healthyPage(url, "Healthy", "doc-0");
  const opened = await harness.command("new", { url: HEALTHY });
  const failed = await outcome(harness.command("navigate", { url: UNREACHABLE }, opened.page_id));
  assert.equal(failed.error?.code, 2004);
  return opened.page_id;
}

test("new: navigation that ends on Chrome's error page fails fast with code 2004", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const started = Date.now();
  const failed = await outcome(harness.command("new", { url: UNREACHABLE, timeout_ms: 30000 }));
  assert.equal(failed.ok, false);
  assert.equal(failed.error.code, 2004);
  assert.match(
    failed.error.message,
    /^new failed: the tab is showing Chrome's error page for https:\/\/unreachable\.invalid\/path\?q=1 - the site is unreachable/,
  );
  assert.equal(failed.error.data.reason, "error_page");
  assert.equal(failed.error.data.url, UNREACHABLE);
  assert.match(failed.error.data.page_id, /^ext_\d+$/);
  assert.ok(Date.now() - started < 5000, "must fail long before the 30 s navigation timeout");
  // 调用方拿不到 page_id、无从关闭：失败的标签页由扩展直接关掉
  assert.deepEqual(harness.removed, [tabNumberOf(failed.error.data.page_id)]);
  assert.deepEqual(await listedPages(harness), []);
});

test("new: an error page that is already showing when the first poll runs still reports 2004", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => errorPage(url, 0);
  const failed = await outcome(harness.command("new", { url: UNREACHABLE }));
  assert.equal(failed.error?.code, 2004);
  assert.equal(harness.removed.length, 1);
});

test("new: keep_failed=true leaves the failed tab open for manual inspection", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const failed = await outcome(harness.command("new", { url: UNREACHABLE, keep_failed: true }));
  assert.equal(failed.error?.code, 2004);
  assert.equal(harness.removed.length, 0);
  const listed = await listedPages(harness);
  assert.equal(listed.length, 1);
  assert.equal(listed[0].page_id, failed.error.data.page_id);
  assert.equal(listed[0].url, UNREACHABLE);
  assert.equal(listed[0].committed, true);
});

test("new_tab: waits for the load even though the new tab has no committed URL yet", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Parent", "doc-parent");
  const pageID = await harness.command("new", { url: HEALTHY });
  harness.plans.create = (url) => healthyPage(url, "Spawned", "doc-spawn", 150);
  const spawned = await harness.command("new_tab", { url: "https://spawned.example.com/next" }, pageID);
  assert.equal(spawned.load_timeout, false);
  assert.equal(spawned.final_url, "https://spawned.example.com/next");
  assert.equal(spawned.title, "GoWebDebugTool | Spawned");
  assert.notEqual(spawned.page_id, pageID);
});

test("new: a site that has not committed when the timeout passes reports 2101 with the page_id", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const slow = "https://slow-dns.example.net/report";
  harness.plans.create = () => healthyPage(slow, "Slow", "doc-slow", 600000);
  const started = Date.now();
  const failed = await outcome(harness.command("new", { url: slow, timeout_ms: 1000 }));
  assert.equal(failed.error?.code, 2101);
  assert.equal(
    failed.error.message,
    "new did not commit within 1000 ms: the tab is still loading or the site is unreachable "
    + "(slow DNS, connection timeout): https://slow-dns.example.net/report",
  );
  assert.deepEqual(plain(failed.error.data), {
    reason: "not_committed", page_id: failed.error.data.page_id, timeout_ms: 1000, pending_url: slow,
  });
  assert.ok(Date.now() - started >= 1000);
  // 标签页保持打开，并在列表里按目标地址可见：调用方可以继续等，也可以关闭
  const listed = await listedPages(harness);
  assert.equal(listed.length, 1);
  assert.equal(listed[0].page_id, failed.error.data.page_id);
  assert.equal(listed[0].url, slow);
  assert.equal(listed[0].committed, false);
  assert.equal(listed[0].pending_url, slow);
  assert.equal(listed[0].status, "loading");
  const look = await outcome(harness.command("look", { info: "page_meta" }, listed[0].page_id));
  assert.equal(look.error.code, 2000);
  assert.equal(
    look.error.message,
    "tab has not committed an accessible HTTP/HTTPS page (status=loading, url=, pending_url=https://slow-dns.example.net/report)",
  );
});

test("wait_for keeps waiting while the first navigation is still pending and matches once it commits", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const late = "https://late.example.net/article";
  harness.plans.create = () => healthyPage(late, "Late", "doc-late", 1200);
  const failed = await outcome(harness.command("new", { url: late, timeout_ms: 1000 }));
  assert.equal(failed.error?.code, 2101);
  harness.tabs.get(tabNumberOf(failed.error.data.page_id)).matched = true;
  const waited = await harness.command(
    "wait_for", { timeout_ms: 5000, ready: { ready_state: "complete" } }, failed.error.data.page_id);
  assert.equal(waited.matched, true);
  assert.equal(waited.waited, true);
});

test("close works on a tab whose navigation has not committed", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = () => healthyPage("https://never.example.org/", "Never", "doc-never", 600000);
  const failed = await outcome(harness.command("new", { url: "https://never.example.org/", timeout_ms: 1000 }));
  const pageID = failed.error.data.page_id;
  assert.deepEqual(plain(await harness.command("close", {}, pageID)), { closed: true, page_id: pageID });
  assert.deepEqual(await listedPages(harness), []);
  const again = await outcome(harness.command("close", {}, pageID));
  assert.equal(again.error.code, 2000);
});

test("commands issued on a tab that sits on an error page return 2004", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openErrorPage(harness);
  const look = await outcome(harness.command("look", { info: "page_meta" }, pageID));
  assert.equal(look.error.code, 2004);
  assert.match(look.error.message, /^page is not accessible: the tab is showing Chrome's error page/);
  const script = await outcome(harness.command("eval_js", { expression: "document.title" }, pageID));
  assert.equal(script.error.code, 2004);
  assert.match(script.error.message, /^eval_js is not available: the tab is showing Chrome's error page/);
  const click = await outcome(harness.command("click", { selector: "#next" }, pageID));
  assert.equal(click.error.code, 2004);
});

test("navigate: leaving a healthy page for an unreachable host fails fast with code 2004 and keeps the tab", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Healthy", "doc-1");
  const opened = await harness.command("new", { url: HEALTHY });
  assert.equal(opened.load_timeout, false);
  assert.equal(opened.final_url, HEALTHY);
  assert.equal(opened.title, "GoWebDebugTool | Healthy");
  const started = Date.now();
  const failed = await outcome(harness.command("navigate", { url: UNREACHABLE, timeout_ms: 30000 }, opened.page_id));
  assert.equal(failed.error.code, 2004);
  assert.match(failed.error.message, /^navigate failed: the tab is showing Chrome's error page for https:\/\/unreachable\.invalid/);
  assert.equal(failed.error.data.page_id, opened.page_id);
  assert.ok(Date.now() - started < 5000, "must fail long before the 30 s navigation timeout");
  // 已有 page_id 的页面交给调用方决定去留，扩展不代为关闭
  assert.equal(harness.removed.length, 0);
  assert.equal((await listedPages(harness))[0].page_id, opened.page_id);
});

test("navigate: leaving a stale error page for a healthy site is not mistaken for a failure", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openErrorPage(harness);
  // 新导航 300 ms 后才开始：这段时间标签页仍停在上一轮的旧错误页上
  harness.plans.navigate = (url) => ({
    keepStatus: true,
    steps: [{ after: 300, status: "loading" }, ...healthyPage(url, "Healthy", "doc-2", 450).steps],
  });
  const navigated = await harness.command("navigate", { url: HEALTHY }, pageID);
  assert.equal(navigated.load_timeout, false);
  assert.equal(navigated.final_url, HEALTHY);
  assert.equal(navigated.title, "GoWebDebugTool | Healthy");
});

test("navigate: a navigation that never starts on a stale error page fails after the grace period", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openErrorPage(harness);
  harness.plans.navigate = () => ({ keepStatus: true, steps: [{ after: 600000, status: "loading" }] });
  const started = Date.now();
  const failed = await outcome(harness.command("navigate", { url: HEALTHY, timeout_ms: 30000 }, pageID));
  assert.equal(failed.error?.code, 2004);
  assert.ok(Date.now() - started >= 1500, "the grace period must be given to a late navigation");
  assert.ok(Date.now() - started < 5000, "must fail long before the 30 s navigation timeout");
});

test("reload: a stale error page that recovers resolves normally", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openErrorPage(harness);
  const reloaded = await harness.command("reload", {}, pageID);
  assert.equal(reloaded.load_timeout, false);
  assert.equal(reloaded.final_url, UNREACHABLE);
  assert.equal(reloaded.title, "GoWebDebugTool | Recovered");
});

test("a page that is still loading when the timeout passes reports load_timeout, not 2004", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Healthy", "doc-1");
  const opened = await harness.command("new", { url: HEALTHY });
  harness.plans.navigate = (url) => healthyPage(url, "Slow", "doc-2", 600000);
  const started = Date.now();
  const slow = await harness.command("navigate", { url: "https://slow.example.net/", timeout_ms: 400 }, opened.page_id);
  // 尚未提交：地址与标题仍是上一页的，committed=false 明确告诉调用方「读到的是旧文档」
  assert.deepEqual(plain(slow), {
    page_id: opened.page_id, title: "Healthy", final_url: HEALTHY,
    load_timeout: true, committed: false, pending_url: "",
  });
  assert.ok(Date.now() - started >= 400);
});

test("wait_for: an error page is reported in the timeout message", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openErrorPage(harness);
  const failed = await outcome(harness.command("wait_for", { timeout_ms: 1000, ready: { selector: "#list" } }, pageID));
  assert.equal(failed.error.code, 2101);
  assert.match(failed.error.message, /showing Chrome's error page/);
  assert.equal(failed.error.data.last_error.includes("error page"), true);
});

test("list does not reset the idle timer; commands on a page do", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Healthy", "doc-1");
  const opened = await harness.command("new", { url: HEALTHY });
  const listed = (await harness.command("list")).pages.find((page) => page.page_id === opened.page_id);
  assert.equal(listed.committed, true);
  assert.equal(listed.pending_url, "");
  await sleep(60);
  const first = await idleOf(harness, opened.page_id);
  await sleep(80);
  const second = await idleOf(harness, opened.page_id);
  assert.ok(first >= 40, `idle_ms should have grown since the page was opened, got ${first}`);
  assert.ok(second >= first + 60, `list must not reset idle_ms, got ${first} then ${second}`);
  await harness.command("look", { info: "page_meta" }, opened.page_id);
  const third = await idleOf(harness, opened.page_id);
  assert.ok(third < second, `a command on the page should reset idle_ms, got ${second} then ${third}`);
});

test("a service worker restart does not make managed tabs look untouchable to the idle sweep", async () => {
  const shared = {};
  const first = createHarness(shared);
  await bridgeReady(first);
  first.plans.create = (url) => healthyPage(url, "Healthy", "doc-1");
  const opened = await first.command("new", { url: HEALTHY });
  // Service Worker 重启：新的 vm 上下文，受管集合（chrome.storage.local）与标签页保留，内存里的 lastUsed 丢失
  const restarted = createHarness(shared);
  await bridgeReady(restarted);
  const idle = await idleOf(restarted, opened.page_id);
  assert.ok(idle < 5000, `a managed tab must not look ancient after a service worker restart, got idle_ms=${idle}`);
  // 紧接着的一次空闲扫描不会把它关掉
  assert.equal(await vm.runInContext("sweepIdleTabs()", restarted.context), 0);
  assert.deepEqual(restarted.removed, []);
});

test("the idle alarm reconnects a service worker whose bridge link was lost with its timers", async () => {
  // 桥接重启期间 Service Worker 被回收：socket 已关闭、socketAuthenticated 复位，setTimeout 的重连定时器不复存在
  const harness = createHarness();
  await bridgeReady(harness);
  assert.equal(harness.alarmListeners.length, 1);
  vm.runInContext("socket.readyState = WebSocket.CLOSED; socketAuthenticated = false;", harness.context);
  const before = harness.sockets.length;
  harness.alarmListeners[0]({ name: "gowebplugin_idle_close" });
  for (let round = 0; round < 100 && harness.sockets.length === before; round += 1) await sleep(10);
  assert.equal(harness.sockets.length, before + 1, "the alarm must trigger a reconnect when the link is down");
  // 其它闹钟不触发重连
  harness.alarmListeners[0]({ name: "something_else" });
  await sleep(30);
  assert.equal(harness.sockets.length, before + 1);
});

test("the idle alarm leaves a healthy or still-connecting link alone and revives a stale one", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const connected = harness.sockets.length;
  harness.alarmListeners[0]({ name: "gowebplugin_idle_close" });
  await sleep(30);
  assert.equal(harness.sockets.length, connected, "an authenticated link must not be reconnected");
  // 正常进行中的连接尝试（刚发起、尚未鉴权）不打断
  vm.runInContext("socketAuthenticated = false; connectingSince = Date.now();", harness.context);
  harness.alarmListeners[0]({ name: "gowebplugin_idle_close" });
  await sleep(30);
  assert.equal(harness.sockets.length, connected, "a fresh connection attempt must not be interrupted");
  // 卡在 CONNECTING 超过阈值的 socket 视为失效：关掉并重连
  vm.runInContext("socket.readyState = WebSocket.CONNECTING; connectingSince = Date.now() - 11000;", harness.context);
  const stale = harness.sockets[harness.sockets.length - 1];
  harness.alarmListeners[0]({ name: "gowebplugin_idle_close" });
  for (let round = 0; round < 100 && harness.sockets.length === connected; round += 1) await sleep(10);
  assert.equal(harness.sockets.length, connected + 1, "a stale connecting socket must be replaced");
  assert.equal(stale.readyState, MockWebSocket.CLOSED);
});

test("healthy pages keep working: navigation result, eval_js expression and awaited script", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  assert.equal(harness.context.pageOperation.name, "pageOperation");
  harness.plans.create = (url) => healthyPage(url, "Healthy", "doc-1", 80);
  const opened = await harness.command("new", { url: HEALTHY });
  assert.equal(opened.load_timeout, false);
  assert.equal(opened.title, "GoWebDebugTool | Healthy");
  assert.deepEqual(plain(await harness.command("eval_js", { expression: "1 + 1" }, opened.page_id)), {
    ok: true, result_type: "number", value_json: "2", truncated: false,
  });
  const awaited = await harness.command("eval_js", { script: "return await Promise.resolve(40 + 2);", await_promise: true }, opened.page_id);
  assert.equal(awaited.value_json, "42");
  const failedScript = await outcome(harness.command("eval_js", { expression: "null.x" }, opened.page_id));
  assert.equal(failedScript.error.code, undefined);
  assert.match(failedScript.error.message, /^TypeError: /);
});

test("extension_reload answers first, then reloads the extension so scripts on disk take effect", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  socket.onmessage({ data: JSON.stringify({ type: "command", id: "ws-reload", action: "extension_reload" }) });
  let reply = null;
  for (let round = 0; round < 300 && !reply; round += 1) {
    await sleep(10);
    reply = socket.sent.find((message) => message.type === "result" && message.id === "ws-reload") || null;
  }
  assert.deepEqual(reply, { type: "result", id: "ws-reload", ok: true, code: 0, data: { reloading: true } });
  assert.equal(harness.reloads.count, 0);
  await sleep(400);
  assert.equal(harness.reloads.count, 1);
});

test("the result envelope sent over the WebSocket carries code 2004 and the manifest version", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  const hello = socket.sent.find((message) => message.type === "hello");
  assert.equal(hello.extension_version, JSON.parse(read("manifest.json")).version);
  socket.onmessage({ data: JSON.stringify({ type: "command", id: "ws-1", action: "new", params: { url: UNREACHABLE } }) });
  let reply = null;
  for (let round = 0; round < 300 && !reply; round += 1) {
    await sleep(10);
    reply = socket.sent.find((message) => message.type === "result" && message.id === "ws-1") || null;
  }
  assert.ok(reply, "no result envelope for the failed navigation");
  assert.equal(reply.ok, false);
  assert.equal(reply.code, 2004);
  assert.match(reply.message, /^new failed: the tab is showing Chrome's error page/);
  assert.deepEqual(reply.data, {
    reason: "error_page", page_id: reply.data.page_id, url: UNREACHABLE, title: "unreachable.invalid",
  });
  assert.equal(harness.store.bridge_last_command_status, "error");
  assert.match(harness.store.bridge_last_error, /^new failed: /);
});

// ---- look info=fetch：隔离世界里的同源取数 / 下载（不依赖 eval，页面 CSP 禁止 unsafe-eval 时也能用）----

async function openHealthy(harness) {
  harness.plans.create = (url) => healthyPage(url, "Healthy", "doc-fetch");
  return (await harness.command("new", { url: HEALTHY })).page_id;
}

test("fetch inspection runs the fixed page function in the isolated world and passes the result through", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  let info = null;
  harness.context.fetch = async (url, init) => {
    info = { url, credentials: init.credentials };
    return { ok: true, status: 200, url, headers: { get: () => "application/json" }, text: async () => "{\"items\":[]}" };
  };
  const result = await harness.command("look", { info: "fetch", url: "/api/list?page=2", credentials: "same-origin", as_text: true }, pageID);
  const tab = harness.tabs.get(tabNumberOf(pageID));
  assert.equal(tab.lastWorld, "ISOLATED", "fetch must not rely on MAIN-world eval");
  assert.deepEqual(info, { url: new URL("/api/list?page=2", HEALTHY).href, credentials: "same-origin" });
  assert.equal(result.ok, true);
  assert.equal(result.status, 200);
  assert.equal(result.text, "{\"items\":[]}");
  assert.equal(result.truncated, false);
});

test("fetch inspection downloads a binary in base64 chunks and clears them afterwards", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  const bytes = Uint8Array.from({ length: 1500 }, (_, index) => (index * 7) % 256);
  harness.context.fetch = async (url) => ({ ok: true, status: 200, url, headers: { get: () => "application/pdf" }, arrayBuffer: async () => bytes.buffer });
  const first = await harness.command("look", { info: "fetch", url: "/paper.pdf", chunk_size: 700 }, pageID);
  assert.equal(first.ok, true);
  assert.equal(first.size, 1500);
  assert.equal(first.chunks, 3);
  assert.equal(first.content_type, "application/pdf");
  const parts = [];
  for (let index = 0; index < first.chunks; index += 1) {
    parts.push((await harness.command("look", { info: "fetch_chunk", token: first.token, index }, pageID)).data);
  }
  assert.equal(Buffer.from(parts.join(""), "base64").equals(Buffer.from(bytes)), true, "chunks must rebuild the original bytes");
  await harness.command("look", { info: "fetch_clear", token: first.token }, pageID);
  const gone = await outcome(harness.command("look", { info: "fetch_chunk", token: first.token, index: 0 }, pageID));
  assert.equal(gone.ok, false);
});

test("fetch inspection rejects cross-origin URLs and reports refusals without throwing", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  let called = 0;
  harness.context.fetch = async (url) => {
    called += 1;
    return { ok: url.endsWith("/ok.pdf"), status: url.endsWith("/ok.pdf") ? 200 : 403, url, headers: { get: () => "" }, arrayBuffer: async () => new ArrayBuffer(0) };
  };
  const cross = await outcome(harness.command("look", { info: "fetch", url: "https://other.example.org/x.json" }, pageID));
  assert.equal(cross.ok, false);
  assert.match(String(cross.error.message), /same-origin/);
  assert.equal(called, 0, "a cross-origin URL must be refused before any request is made");
  const refused = await harness.command("look", { info: "fetch", url: "/denied.pdf" }, pageID);
  assert.deepEqual(plain(refused), { ok: false, status: 403, content_type: "", url: new URL("/denied.pdf", HEALTHY).href, error_text: "" });
});

test("fetch inspection sends a JSON body with the requested method and allow-listed headers", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  let sent = null;
  harness.context.fetch = async (url, init) => {
    sent = { url, method: init.method, body: init.body, headers: init.headers, credentials: init.credentials };
    return {
      ok: true, status: 200, url,
      headers: { get: () => "application/json", entries: () => [["Link", "</api/models?cursor=abc>; rel=\"next\""], ["X-Total-Count", "42"]] },
      text: async () => "{\"Data\":{}}",
    };
  };
  const body = { Query: "", PageSize: 30, PageNumber: 1 };
  const result = await harness.command("look", {
    info: "fetch", url: "/api/v1/dolphin/models", method: "PUT", body, as_text: true,
    headers: { "X-Requested-With": "XMLHttpRequest", Accept: "application/json" }, response_headers: true,
  }, pageID);
  // 魔搭等站点的列表接口是 PUT + JSON：方法、请求体、内容类型都要原样送达，自定义头统一小写
  assert.deepEqual(plain(sent), {
    url: new URL("/api/v1/dolphin/models", HEALTHY).href, method: "PUT", body: JSON.stringify(body),
    headers: { "content-type": "application/json", "x-requested-with": "XMLHttpRequest", accept: "application/json" },
    credentials: "omit",
  });
  assert.equal(result.ok, true);
  // 分页游标与总数只在响应头里
  assert.deepEqual(plain(result.headers), { link: "</api/models?cursor=abc>; rel=\"next\"", "x-total-count": "42" });
});

test("fetch inspection refuses credential headers, unknown methods and GET bodies before any request", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  let called = 0;
  harness.context.fetch = async () => {
    called += 1;
    throw new Error("must not be called");
  };
  const cookie = await outcome(harness.command("look", { info: "fetch", url: "/api/me", headers: { Cookie: "session=1" } }, pageID));
  assert.equal(cookie.ok, false);
  assert.match(String(cookie.error.message), /header "Cookie" is not allowed/);
  const trace = await outcome(harness.command("look", { info: "fetch", url: "/api/models", method: "TRACE" }, pageID));
  assert.equal(trace.ok, false);
  assert.match(String(trace.error.message), /method must be one of/);
  const getBody = await outcome(harness.command("look", { info: "fetch", url: "/api/models", body: "{}" }, pageID));
  assert.equal(getBody.ok, false);
  assert.match(String(getBody.error.message), /GET cannot carry a body/);
  assert.equal(called, 0);
});

test("fetch inspection reports the response head of a refused request and keeps texts above the old 900k cap", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  let status = 429;
  harness.context.fetch = async (url) => ({
    ok: status < 400, status, url,
    headers: { get: () => "application/json", entries: () => [["Retry-After", "20"]] },
    text: async () => (status === 429 ? "{\"Message\":\"too many requests\"}" : "x".repeat(1000000)),
  });
  const refused = await harness.command("look", { info: "fetch", url: "/api/models?limit=100", response_headers: true }, pageID);
  assert.equal(refused.ok, false);
  assert.equal(refused.status, 429);
  assert.equal(refused.error_text, "{\"Message\":\"too many requests\"}");
  assert.deepEqual(plain(refused.headers), { "retry-after": "20" });
  status = 200;
  const big = await harness.command("look", { info: "fetch", url: "/api/models?limit=100", as_text: true, max_chars: 2000000 }, pageID);
  assert.equal(big.truncated, false);
  assert.equal(big.text.length, 1000000);
});

// ---- look info=fetch + challenge_status：挑战预热（导航一次、重发一次，不循环；≥ 0.8.2）----

// 瑞数 / nox 类反爬对直接 fetch 的回应：405 + 只含 JS 挑战的小 HTML
const CHALLENGE_HTML = "<html><script>challenge</script></html>";
const challengeResponse = (url) => ({
  ok: false, status: 405, url,
  headers: { get: () => "text/html", entries: () => [] },
  text: async () => CHALLENGE_HTML,
});
const listResponse = (url) => ({
  ok: true, status: 200, url,
  headers: { get: () => "text/html", entries: () => [] },
  text: async () => "<html>list</html>",
});
// 导航到列表地址后正常落页（50 ms），并记录每次导航的目标
function planHealthyNavigate(harness, navigations) {
  harness.plans.navigate = (url) => {
    navigations.push(url);
    return healthyPage(url, "List", "doc-after-challenge", 50);
  };
}

test("fetch challenge_status: a 405 challenge navigates once and the retried fetch is returned with warmup_navigated", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  const navigations = [];
  planHealthyNavigate(harness, navigations);
  const target = new URL("/explore/all", HEALTHY).href;
  let calls = 0;
  harness.context.fetch = async (url) => {
    calls += 1;
    return calls === 1 ? challengeResponse(url) : listResponse(url);
  };
  const result = await harness.command("look", {
    info: "fetch", url: "/explore/all", as_text: true, credentials: "same-origin", challenge_status: [405],
  }, pageID);
  assert.equal(calls, 2, "the fetch must run exactly twice");
  assert.deepEqual(navigations, [target], "the tab must navigate to the fetch URL exactly once");
  assert.equal(harness.tabs.get(tabNumberOf(pageID)).url, target);
  assert.deepEqual(plain(result), {
    ok: true, status: 200, content_type: "text/html", url: target, text: "<html>list</html>", truncated: false,
    warmup_navigated: true, first_status: 405,
  });
});

test("fetch without challenge_status never navigates and returns the challenge response exactly as before", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  const navigations = [];
  planHealthyNavigate(harness, navigations);
  let calls = 0;
  harness.context.fetch = async (url) => {
    calls += 1;
    return challengeResponse(url);
  };
  const result = await harness.command("look", { info: "fetch", url: "/explore/all", as_text: true }, pageID);
  assert.equal(calls, 1);
  assert.deepEqual(navigations, []);
  assert.deepEqual(plain(result), {
    ok: false, status: 405, content_type: "text/html", url: new URL("/explore/all", HEALTHY).href, error_text: CHALLENGE_HTML,
  });
});

test("fetch challenge_status only triggers on a listed status; empty, non-array or non-integer values are ignored", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  const navigations = [];
  planHealthyNavigate(harness, navigations);
  let status = 405;
  let calls = 0;
  harness.context.fetch = async (url) => {
    calls += 1;
    return status === 405 ? challengeResponse(url) : listResponse(url);
  };
  // 405 但列表里只有 403：不算挑战
  const unlisted = await harness.command("look", { info: "fetch", url: "/explore/all", challenge_status: [403] }, pageID);
  assert.equal(unlisted.status, 405);
  assert.equal("warmup_navigated" in unlisted, false);
  // 200 但列表里有 405：不导航
  status = 200;
  const healthy = await harness.command("look", { info: "fetch", url: "/explore/all", as_text: true, challenge_status: [405] }, pageID);
  assert.equal(healthy.status, 200);
  assert.equal(healthy.text, "<html>list</html>");
  assert.equal("warmup_navigated" in healthy, false);
  // 空数组 / 字符串 / 非整数 / null / 对象：等同没传
  status = 405;
  for (const value of [[], "405", [405.5], null, { code: 405 }]) {
    const ignored = await harness.command("look", { info: "fetch", url: "/explore/all", challenge_status: value }, pageID);
    assert.equal(ignored.status, 405, `challenge_status ${JSON.stringify(value)} must be ignored`);
    assert.equal("warmup_navigated" in ignored, false, `challenge_status ${JSON.stringify(value)} must be ignored`);
  }
  assert.equal(calls, 7);
  assert.deepEqual(navigations, []);
});

test("fetch challenge_status never triggers on a network error (status 0)", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  const navigations = [];
  planHealthyNavigate(harness, navigations);
  harness.context.fetch = async () => {
    throw new TypeError("Failed to fetch");
  };
  const result = await harness.command("look", { info: "fetch", url: "/explore/all", challenge_status: [0, 405] }, pageID);
  assert.equal(result.ok, false);
  assert.equal(result.status, 0);
  assert.match(result.error, /Failed to fetch/);
  assert.equal("warmup_navigated" in result, false);
  assert.deepEqual(navigations, []);
});

test("fetch challenge_status: a failed navigation keeps the first response unchanged and reports warmup_error", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  // 导航落在 Chrome 错误页：navigate 以 2004 失败
  harness.plans.navigate = (url) => errorPage(url, 100);
  let calls = 0;
  harness.context.fetch = async (url) => {
    calls += 1;
    return challengeResponse(url);
  };
  const target = new URL("/explore/all", HEALTHY).href;
  const result = await harness.command("look", { info: "fetch", url: "/explore/all", response_headers: true, challenge_status: [405] }, pageID);
  assert.equal(calls, 1, "no retry after a failed navigation");
  assert.deepEqual(plain(result), {
    ok: false, status: 405, content_type: "text/html", url: target, error_text: CHALLENGE_HTML, headers: {},
    warmup_navigated: false, warmup_error: result.warmup_error,
  });
  assert.match(result.warmup_error, /^2004 navigate failed: the tab is showing Chrome's error page/);
});

test("fetch challenge_status: a navigation that does not commit within the timeout is reported as warmup_error", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  // 导航一直没开始：标签页停在旧文档上直到超时（committed=false）
  harness.plans.navigate = () => ({ keepStatus: true, steps: [{ after: 600000, status: "loading" }] });
  let calls = 0;
  harness.context.fetch = async (url) => {
    calls += 1;
    return challengeResponse(url);
  };
  const result = await harness.command("look", { info: "fetch", url: "/explore/all", timeout_ms: 400, challenge_status: [405] }, pageID);
  assert.equal(calls, 1, "retrying against the old document would only return the challenge again");
  assert.equal(result.status, 405);
  assert.equal(result.error_text, CHALLENGE_HTML);
  assert.equal(result.warmup_navigated, false);
  assert.equal(result.warmup_error, "navigate did not commit within the timeout");
});

test("fetch challenge_status: a retry that answers 405 again is returned as is, after only one navigation", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  const navigations = [];
  planHealthyNavigate(harness, navigations);
  const target = new URL("/explore/all", HEALTHY).href;
  let calls = 0;
  harness.context.fetch = async (url) => {
    calls += 1;
    return challengeResponse(url);
  };
  const result = await harness.command("look", { info: "fetch", url: "/explore/all", challenge_status: [405] }, pageID);
  assert.equal(calls, 2, "exactly one retry, never a loop");
  assert.deepEqual(navigations, [target]);
  assert.deepEqual(plain(result), {
    ok: false, status: 405, content_type: "text/html", url: target, error_text: CHALLENGE_HTML,
    warmup_navigated: true, first_status: 405,
  });
});

test("fetch challenge_status retries the identical request (method, body, headers, credentials preserved)", async () => {
  const harness = createHarness();
  const pageID = await openHealthy(harness);
  const navigations = [];
  planHealthyNavigate(harness, navigations);
  const seen = [];
  harness.context.fetch = async (url, init) => {
    seen.push({ url, method: init.method, body: init.body, headers: init.headers, credentials: init.credentials });
    return seen.length === 1 ? challengeResponse(url) : {
      ok: true, status: 200, url, headers: { get: () => "application/json", entries: () => [] }, text: async () => "{\"items\":[1]}",
    };
  };
  const result = await harness.command("look", {
    info: "fetch", url: "/api/list", method: "POST", body: { page: 2 }, as_text: true,
    headers: { Accept: "application/json" }, credentials: "same-origin", challenge_status: [405, 403],
  }, pageID);
  assert.equal(seen.length, 2);
  assert.deepEqual(plain(seen[0]), plain(seen[1]));
  assert.deepEqual(navigations, [new URL("/api/list", HEALTHY).href]);
  assert.equal(result.text, "{\"items\":[1]}");
  assert.equal(result.warmup_navigated, true);
  assert.equal(result.first_status, 405);
});

// ---- 网页录制：start_recording / stop_recording / recording_status ----

const socketMessages = (socket, type) => socket.sent.filter((message) => message.type === type);

test("recording: visible_tab captures frames without any gesture and stops cleanly", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  const started = await harness.command("start_recording", { source: "visible_tab", fps: 2, recording_id: "rec_v1" }, pageID);
  assert.equal(started.state, "recording");
  assert.equal(started.source, "visible_tab");
  assert.equal(started.degraded, false);
  await sleep(1300);
  const stopped = await harness.command("stop_recording", {}, pageID);
  assert.equal(stopped.recording_id, "rec_v1");
  assert.ok(stopped.frames >= 1, `expected frames, got ${stopped.frames}`);
  const frames = socketMessages(socket, "frame");
  assert.ok(frames.length >= 1);
  assert.equal(frames[0].recording_id, "rec_v1");
  assert.ok(frames[0].data.length > 0);
  assert.equal(socketMessages(socket, "recording_end").length, 1);
  const status = await harness.command("recording_status", {}, pageID);
  assert.equal(status.recording, false);
});

test("recording: visible_tab never captures an inactive or minimized tab", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  harness.tabs.get(tabNumberOf(pageID)).active = false;
  await harness.command("start_recording", { source: "visible_tab" }, pageID);
  await sleep(700);
  const stopped = await harness.command("stop_recording", {}, pageID);
  assert.equal(stopped.frames, 0);
  assert.ok(stopped.hidden >= 1);
  assert.equal(socketMessages(socket, "frame").length, 0);
});

test("recording: tab_capture without the user gesture reports 2102", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  const failed = await outcome(harness.command("start_recording", { source: "tab_capture" }, pageID));
  assert.equal(failed.ok, false);
  assert.equal(failed.error.code, 2102);
  assert.equal(failed.error.data.reason, "capture_consent_timeout");
  assert.equal(failed.error.data.consent, "required");
});

test("recording: the arm gesture ignores tabs that are not managed", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const result = await vm.runInContext(`armRecordingForTab({ id: 999999 })`, harness.context);
  assert.equal(result.armed, false);
  assert.equal(result.reason, "tab_not_managed");
  assert.equal(await vm.runInContext(`armedTabs.has(999999)`, harness.context), false);
});

test("recording: the arm gesture enables tab_capture and starts the offscreen worker", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  const tabID = tabNumberOf(pageID);
  harness.capturedTabId = tabID;
  harness.allowStream = true;
  await vm.runInContext(`armRecordingForTab({ id: ${tabID} })`, harness.context);
  const started = await harness.command("start_recording", { source: "tab_capture", fps: 20 }, pageID);
  assert.equal(started.source, "tab_capture");
  assert.deepEqual(harness.streamRequests, [tabID]);
  const start = harness.offscreenMessages.find((message) => message.type === "rec_start");
  assert.ok(start, "offscreen rec_start was not sent");
  assert.equal(start.options.kind, "tab_capture");
  assert.equal(start.options.streamId, "stream-id-123");
  const stopped = await harness.command("stop_recording", {}, pageID);
  assert.equal(stopped.recording_id, started.recording_id);
  assert.equal(harness.offscreenClosed, 1);
});

test("recording: revoked activeTab consent is reported as 2102 and requires a new gesture", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  const tabID = tabNumberOf(pageID);
  await vm.runInContext(`armRecordingForTab({ id: ${tabID} })`, harness.context);
  harness.allowStream = false;
  const started = await outcome(harness.command("start_recording", { source: "tab_capture" }, pageID));
  assert.equal(started.error.code, 2102);
  assert.equal(started.error.data.reason, "capture_consent_timeout");
  assert.equal(await vm.runInContext(`armedTabs.has(${tabID})`, harness.context), false);
});

test("recording: source=auto degrades to visible_tab when no gesture was given", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  const started = await harness.command("start_recording", { source: "auto" }, pageID);
  assert.equal(started.source, "visible_tab");
  assert.equal(started.degraded, true);
  assert.match(started.reason, /2 fps/);
  await harness.command("stop_recording", {}, pageID);
});

test("recording: synthetic source uses the offscreen worker without tabCapture", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  const started = await harness.command("start_recording", { source: "synthetic" }, pageID);
  assert.equal(started.source, "synthetic");
  const start = harness.offscreenMessages.find((message) => message.type === "rec_start");
  assert.equal(start.options.kind, "synthetic");
  assert.equal(start.options.streamId, undefined);
  assert.deepEqual(harness.streamRequests, []);
  const again = await outcome(harness.command("start_recording", { source: "synthetic" }, pageID));
  assert.equal(again.error.code, 2104);
  await harness.command("stop_recording", {}, pageID);
});

test("recording: offscreen frames are forwarded to the bridge with the recording id", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  const started = await harness.command("start_recording", { source: "synthetic", recording_id: "rec_off" }, pageID);
  harness.context.recordingId = started.recording_id;
  // offscreen → SW 的帧消息（chrome.runtime.onMessage 监听在 service_worker.js 注册）
  const listeners = harness.context;
  await vm.runInContext(`(async () => {
    for (const rec of recordings.values()) {
      if (rec.id === "rec_off") sendRecordingFrame(rec, "QUJD", 1280, 720);
    }
  })()`, listeners);
  const frames = socketMessages(socket, "frame");
  assert.equal(frames.length, 1);
  assert.equal(frames[0].recording_id, "rec_off");
  assert.equal(frames[0].width, 1280);
  await harness.command("stop_recording", {}, pageID);
});

test("recording: click and input emit cursor events instead of injecting a page cursor", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  await harness.command("start_recording", { source: "synthetic", recording_id: "rec_cur" }, pageID);
  await harness.command("click", { selector: "#go" }, pageID);
  await harness.command("input_text", { selector: "#q", text: "hi" }, pageID);
  const cursors = socketMessages(socket, "cursor");
  assert.ok(cursors.some((message) => message.kind === "move"));
  assert.ok(cursors.some((message) => message.kind === "ripple"));
  assert.equal(cursors[0].recording_id, "rec_cur");
  assert.equal(cursors[0].x, 10);
  assert.equal(cursors[0].y, 20);
  await harness.command("stop_recording", {}, pageID);
});

test("recording: closing the managed tab ends the recording", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  await harness.command("start_recording", { source: "visible_tab" }, pageID);
  await harness.command("close", {}, pageID);
  const ends = socketMessages(socket, "recording_end");
  assert.equal(ends.length, 1);
  assert.equal(ends[0].reason, "tab_closed");
  const failed = await outcome(harness.command("stop_recording", {}, pageID));
  assert.equal(failed.error.code, 2104);
});

// ---- 版本匹配：hello 上报协议与能力；hello_ok 的匹配结果提示到选项页、工具栏角标与受管 Tab 标题 ----

test("version: hello reports the manifest version, the protocol version and a capability list covering every command", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  const hello = socket.sent.find((message) => message.type === "hello");
  assert.equal(hello.extension_version, JSON.parse(read("manifest.json")).version);
  assert.equal(hello.protocol_version, 1);
  const capabilities = new Set(hello.capabilities);
  // 分派表的每个键、每个 look info 都要上报，桥接才不会把扩展认识的命令当成不认识
  const dispatched = await vm.runInContext("Object.keys(pageCommands)", harness.context);
  for (const action of dispatched) assert.ok(capabilities.has(action), `capability list misses action ${action}`);
  const infos = await vm.runInContext("LOOK_INFOS", harness.context);
  for (const info of infos) assert.ok(capabilities.has(`look:${info}`), `capability list misses look:${info}`);
  assert.ok(capabilities.has("look:screenshot") && capabilities.has("record"));
  assert.equal(harness.store.bridge_version_status.match, "ok", "a matching hello_ok must be recorded as ok");
  assert.deepEqual(harness.actionCalls.find((call) => call.api === "setBadgeText"), { api: "setBadgeText", text: "" });
});

test("version: an outdated extension is flagged on the toolbar, in storage and on every managed tab title", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  const tab = harness.tabs.get(tabNumberOf(pageID));
  assert.equal(tab.badgeRequests.at(-1).params.notice, "", "a matching bridge leaves the title prefix unchanged");
  socket.onmessage({ data: matchingHelloOK({
    bridge_version: "9.0.0", version_match: "extension_outdated", compatible: true, reload_advised: true,
    hint: `Chrome 插件版本过旧：扩展 ${EXTENSION_VERSION} 低于桥接 9.0.0。`,
  }) });
  for (let round = 0; round < 100 && tab.badgeRequests.at(-1).params.notice !== "插件过旧"; round += 1) await sleep(10);
  assert.equal(harness.store.bridge_version_status.match, "extension_outdated");
  assert.equal(harness.store.bridge_version_status.bridge_version, "9.0.0");
  assert.equal(harness.store.bridge_version_status.extension_version, EXTENSION_VERSION);
  assert.equal(harness.store.bridge_version_status.reload_advised, true);
  // 受管 Tab 的标题前缀带上提示；之后每次重新打标（标题变化）都带着它
  assert.equal(tab.badgeRequests.at(-1).params.notice, "插件过旧");
  socket.onmessage({ data: JSON.stringify({ type: "command", id: "cmd-badge", action: "list" }) });
  await sleep(50);
  assert.equal(tab.badgeRequests.at(-1).params.notice, "插件过旧");
  // 工具栏红色「!」角标与说明
  assert.deepEqual(harness.actionCalls.filter((call) => call.api === "setBadgeText").at(-1), { api: "setBadgeText", text: "!" });
  const title = harness.actionCalls.filter((call) => call.api === "setTitle").at(-1).title;
  assert.match(title, new RegExp(`插件过旧.*${EXTENSION_VERSION.replace(/\./g, "\\.")}.*9\\.0\\.0`));
  // 扩展自己不重载：重载由桥接发 extension_reload 命令（或选项页按钮）触发
  assert.equal(harness.reloads.count, 0);
  // 恢复匹配后提示清除
  socket.onmessage({ data: matchingHelloOK() });
  for (let round = 0; round < 100 && tab.badgeRequests.at(-1).params.notice !== ""; round += 1) await sleep(10);
  assert.equal(tab.badgeRequests.at(-1).params.notice, "");
  assert.equal(harness.store.bridge_version_status.match, "ok");
  assert.deepEqual(harness.actionCalls.filter((call) => call.api === "setBadgeText").at(-1), { api: "setBadgeText", text: "" });
});

test("version: a bridge without version fields is older than the extension and is reported as bridge_outdated", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  const pageID = await openHealthy(harness);
  const tab = harness.tabs.get(tabNumberOf(pageID));
  socket.onmessage({ data: JSON.stringify({ type: "hello_ok" }) });
  for (let round = 0; round < 100 && tab.badgeRequests.at(-1).params.notice !== "桥接过旧"; round += 1) await sleep(10);
  const status = harness.store.bridge_version_status;
  assert.equal(status.match, "bridge_outdated");
  assert.equal(status.bridge_version, "");
  assert.match(status.hint, /go build/);
  assert.equal(tab.badgeRequests.at(-1).params.notice, "桥接过旧");
  assert.match(harness.actionCalls.filter((call) => call.api === "setTitle").at(-1).title, /桥接过旧/);
  assert.equal(harness.reloads.count, 0);
});

test("version: options page messages reload the extension, open chrome://extensions and expose the version status", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  socket.onmessage({ data: matchingHelloOK({ version_match: "extension_too_old", compatible: false, hint: "请在 chrome://extensions 重新加载。" }) });
  await sleep(20);
  const send = (message) => new Promise((resolve) => {
    for (const listener of harness.runtimeMessageListeners) listener(message, {}, resolve);
  });
  const status = await send({ type: "bridge_status" });
  assert.equal(status.version_status.match, "extension_too_old");
  assert.equal(status.socket_connected, true);
  const reloaded = await send({ type: "extension_reload" });
  assert.deepEqual(plain(reloaded), { reloading: true });
  await sleep(400);
  assert.equal(harness.reloads.count, 1);
  const opened = await send({ type: "open_extensions_page" });
  assert.equal(opened.opened, true);
  assert.deepEqual(harness.createdURLs, ["chrome://extensions/"]);
});

// ---- 多实例：同一份扩展加载在多个 Chrome 配置文件里时，hello 上报 instance_id；被 hello_busy 劝退后退避等待；
// 选项页「设为首选」让本配置文件接管桥接 ----

test("instances: hello reports a stable instance_id that survives a service worker restart", async () => {
  const shared = {};
  const harness = createHarness(shared);
  const socket = await bridgeReady(harness);
  const hello = socket.sent.find((message) => message.type === "hello");
  assert.match(hello.instance_id, /^[0-9a-f]{16}$/);
  assert.equal(hello.prefer, false);
  assert.equal(harness.store.bridge_instance_id, hello.instance_id);
  assert.equal(harness.store.bridge_waiting_for, "");
  harness.dispose();
  // 重启后的新上下文沿用 chrome.storage.local 里的实例 ID
  const restarted = createHarness(shared);
  const again = await bridgeReady(restarted);
  const next = again.sent.find((message) => message.type === "hello");
  assert.equal(next.instance_id, hello.instance_id);
});

test("instances: hello_busy makes the instance back off instead of fighting the active one", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  assert.equal(harness.store.bridge_connected, true);
  socket.onmessage({
    data: JSON.stringify({
      type: "hello_busy", reason: "another_instance_active", retry_after_ms: 15000, active_instance_id: "aaaabbbbccccdddd",
    }),
  });
  assert.equal(harness.store.bridge_connected, false);
  assert.equal(harness.store.bridge_waiting_for, "aaaabbbbccccdddd");
  assert.equal(socket.readyState, MockWebSocket.CLOSED, "the rejected socket must be closed");
  const [delay] = harness.scheduled.slice(-1);
  assert.ok(delay >= 15000 && delay < 16000, `the retry must follow the bridge's retry_after_ms, got ${delay} ms`);
  // close 事件稍后才到：不能再按断线的 1 秒节奏排一次重连
  const scheduled = harness.scheduled.length;
  socket.onclose();
  assert.equal(harness.scheduled.length, scheduled, "a rejected socket must not schedule a second reconnect");
  // 桥接没带 retry_after_ms 时用默认的 15 秒
  const legacy = createHarness();
  const other = await bridgeReady(legacy);
  other.onmessage({ data: JSON.stringify({ type: "hello_busy" }) });
  const [fallback] = legacy.scheduled.slice(-1);
  assert.ok(fallback >= 15000 && fallback < 16000, `the default wait must be 15 s, got ${fallback} ms`);
});

test("instances: an ordinary disconnect still reconnects after about a second", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  const scheduled = harness.scheduled.length;
  socket.onclose();
  assert.equal(harness.scheduled.length, scheduled + 1);
  const [delay] = harness.scheduled.slice(-1);
  assert.ok(delay >= 1000 && delay < 1250, `an ordinary disconnect must reconnect in about a second, got ${delay} ms`);
  assert.equal(harness.store.bridge_waiting_for, "");
});

test("instances: the options page can make this profile the preferred instance, once per request", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const send = (message) => new Promise((resolve) => {
    for (const listener of harness.runtimeMessageListeners) listener(message, {}, resolve);
  });
  const status = await send({ type: "bridge_status" });
  assert.equal(status.instance_id, harness.store.bridge_instance_id);
  assert.equal(status.waiting_for, "");
  assert.deepEqual(plain(await send({ type: "bridge_prefer" })), { ok: true, instance_id: status.instance_id });
  for (let round = 0; round < 200 && harness.sockets.length < 2; round += 1) await sleep(10);
  const hello = harness.sockets[1].sent.find((message) => message.type === "hello");
  assert.equal(hello.prefer, true, "the next hello must ask the bridge to prefer this instance");
  assert.equal(hello.instance_id, status.instance_id);
  // prefer 只随这一次 hello 发出；之后的重连是普通连接
  await send({ type: "bridge_reconnect", bridge_url: "http://127.0.0.1:29100" });
  for (let round = 0; round < 200 && harness.sockets.length < 3; round += 1) await sleep(10);
  const next = harness.sockets[2].sent.find((message) => message.type === "hello");
  assert.equal(next.prefer, false);
});

// ---- 连接单飞与鉴权状态归属：冷启动时脚本顶层的 connect() 与闹钟 / onInstalled 触发的那一次重叠 ----

test("connect is single-flight: an alarm arriving while the first attempt still awaits bootstrap opens one socket", async () => {
  // 冷启动：脚本顶层的 connect() 还在读配置、取引导信息（尚未建 socket）时闹钟就到了，兜底重连也调用 connect()。
  // 两次调用必须共用同一次尝试，否则建出两条连接：桥接只保留最新的一条，被顶替的那条关闭时会动全局鉴权状态，
  // 两条 hello 之间到达的命令还会以 2100 失败（2026-12-27 桥接日志里每次冷启动都是同一秒内两条 extension connected）。
  const harness = createHarness();
  assert.equal(harness.sockets.length, 0, "the first attempt has not opened its socket yet");
  harness.alarmListeners[0]({ name: "gowebplugin_idle_close" });
  await sleep(50);
  assert.equal(harness.sockets.length, 1, "overlapping connect() calls must open exactly one socket");
});

test("connect: the late close of a displaced socket leaves the surviving link authenticated", async () => {
  // 桥接只保留每个实例最新的连接：旧连接被顶替后关闭，它的 close 事件可能晚于新连接的 hello_ok 到达。
  const harness = createHarness();
  const first = await bridgeReady(harness);
  await sendTo(harness, { type: "bridge_reconnect", bridge_url: "http://127.0.0.1:29100" });
  for (let round = 0; round < 200 && harness.sockets.length < 2; round += 1) await sleep(10);
  const second = harness.sockets[1];
  second.onmessage({ data: matchingHelloOK() });
  const scheduled = harness.scheduled.length;
  first.onclose();
  assert.equal(harness.store.bridge_connected, true, "the surviving link is still authenticated");
  assert.equal(harness.scheduled.length, scheduled, "a displaced socket must not schedule a reconnect");
  // 鉴权状态还在：命令结果与 pong 都经新连接回传，选项页看到的也是已连接
  assert.equal((await sendTo(harness, { type: "bridge_status" })).socket_connected, true);
  second.onmessage({ data: JSON.stringify({ type: "command", id: "cmd-surviving", action: "list", params: {} }) });
  for (let round = 0; round < 100 && !second.sent.some((message) => message.type === "result"); round += 1) await sleep(10);
  assert.ok(second.sent.some((message) => message.type === "result" && message.id === "cmd-surviving"),
    "command results must go out on the surviving link");
  second.onmessage({ data: JSON.stringify({ type: "ping" }) });
  assert.ok(second.sent.some((message) => message.type === "pong"), "an authenticated link answers pings");
  // 反过来：晚到的旧连接 hello_ok 不会把尚未鉴权的新连接标成已鉴权
  const third = createHarness();
  const stale = await bridgeReady(third);
  await sendTo(third, { type: "bridge_reconnect", bridge_url: "http://127.0.0.1:29100" });
  for (let round = 0; round < 200 && third.sockets.length < 2; round += 1) await sleep(10);
  stale.onmessage({ data: matchingHelloOK() });
  assert.equal(vm.runInContext("socketAuthenticated", third.context), false, "a hello_ok on a displaced socket authenticates nothing");
});

// ---- wait_for 新条件（≥ 0.8.3）：title_contains / title_not_match / selector_absent / challenge ----

// 给沙箱装一个最小 document：counts 是「选择器 → 元素个数」，title/readyState/body 由用例给。
function installDocument(harness, { title, readyState = "complete", counts = {} }) {
  harness.context.Element = class Element {};
  harness.context.getComputedStyle = () => ({ display: "block", visibility: "visible" });
  harness.context.document = {
    title,
    readyState,
    body: { innerText: "搜索结果 共 33 条" },
    querySelectorAll: (selector) => {
      // 真实 querySelectorAll 对逗号列表取并集；这里按逗号拆开求和即可覆盖挑战选择器列表
      const total = selector.split(",").reduce((sum, part) => sum + (counts[part.trim()] || 0), 0);
      return Array.from({ length: total }, () => ({
        getBoundingClientRect: () => ({ width: 10, height: 10 }),
      }));
    },
  };
}

test("wait_for challenge: a Cloudflare-style title or a challenge container keeps the condition unmet", async () => {
  const harness = createHarness();
  const check = (ready) => harness.context.pageOperation({ op: "check", params: { ready } });
  installDocument(harness, { title: "Just a moment...", counts: { "#challenge-form": 1 } });
  const challenged = await check({ challenge: true });
  assert.equal(challenged.matched, false);
  assert.ok(challenged.failures.some((item) => item.startsWith("challenge_title=")), challenged.failures.join("; "));
  assert.ok(challenged.failures.includes("challenge_selector present"), challenged.failures.join("; "));

  installDocument(harness, { title: "百度安全验证", counts: {} });
  const baiduVerify = await check({ challenge: true });
  assert.equal(baiduVerify.matched, false);
  assert.ok(baiduVerify.failures[0].startsWith("challenge_title="), baiduVerify.failures.join("; "));

  installDocument(harness, { title: "上海陆家嘴天际线 - 搜索 图片", counts: { "a.iusc": 33 } });
  const ready = await check({ challenge: true, selector: "a.iusc" });
  assert.equal(ready.matched, true);
  assert.deepEqual([...ready.failures], []);
  assert.equal(ready.title, "上海陆家嘴天际线 - 搜索 图片");
});

test("wait_for title_contains / title_not_match / selector_absent truth table", async () => {
  const harness = createHarness();
  const check = (ready) => harness.context.pageOperation({ op: "check", params: { ready } });
  installDocument(harness, { title: "陆家嘴 - 搜索 图片", counts: { "#loading": 1 } });
  assert.equal((await check({ title_contains: "搜索" })).matched, true);
  assert.equal((await check({ title_contains: "验证" })).matched, false);
  assert.equal((await check({ title_not_match: "just a moment|安全验证" })).matched, true);
  installDocument(harness, { title: "安全验证", counts: {} });
  const blocked = await check({ title_not_match: "just a moment|安全验证" });
  assert.equal(blocked.matched, false);
  assert.deepEqual([...blocked.failures], ["title=安全验证"]);
  assert.deepEqual([...(await check({ title_not_match: "(" })).failures], ["title_not_match regex invalid"]);
  installDocument(harness, { title: "ok", counts: { "#loading": 1 } });
  assert.deepEqual([...(await check({ selector_absent: "#loading" })).failures], ["selector still present: #loading"]);
  assert.equal((await check({ selector_absent: "#challenge-form" })).matched, true);
  // 旧条件不受影响；没有 body 时 challenge 条件不成立
  installDocument(harness, { title: "ok", counts: {} });
  harness.context.document.body = null;
  assert.deepEqual([...(await check({ challenge: true })).failures], ["no_body"]);
});

// ---- Queue / busy / cancellation deadlock regressions (found in live Anjuke long-running collection) ----

test("queue deadlock: close bypasses a hung navigate on the same page and clears busy/queue state", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Healthy", `doc-${url}`);
  const opened = await harness.command("new", { url: HEALTHY });
  const pageID = opened.page_id;
  const numID = tabNumberOf(pageID);

  const origExec = harness.context.chrome.scripting.executeScript;
  harness.context.chrome.scripting.executeScript = async function (opts) {
    if (opts && opts.args && opts.args[0] && opts.args[0].op === "page_meta") {
      return new Promise(() => {}); // Chrome never invokes callback after a client-side redirect
    }
    return origExec.call(this, opts);
  };

  const hungNav = outcome(harness.command("navigate", { url: HEALTHY + "&next=1", timeout_ms: 60000 }, pageID));
  await sleep(120);
  let listed = await listedPages(harness);
  assert.equal(listed.length, 1);
  assert.equal(listed[0].busy, true, "in-flight navigate must mark page busy");

  const closed = await Promise.race([
    harness.command("close", {}, pageID),
    sleep(1500).then(() => { throw new Error("close was blocked by hung navigate queue"); }),
  ]);
  assert.equal(closed.closed, true);
  assert.equal(harness.tabs.has(numID), false, "tab must actually be removed from Chrome");
  listed = await listedPages(harness);
  assert.equal(listed.length, 0);
  assert.equal(await vm.runInContext(`busyTabs.has(${JSON.stringify(pageID)})`, harness.context), false);
  assert.equal(await vm.runInContext(`pageQueues.has(${JSON.stringify(pageID)})`, harness.context), false);
  void hungNav;
});

test("queue guard: a never-settling handler releases pageQueues and busy flag so next command runs", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Healthy", `doc-${url}`);
  const opened = await harness.command("new", { url: HEALTHY });
  const pageID = opened.page_id;

  const origExec = harness.context.chrome.scripting.executeScript;
  harness.context.chrome.scripting.executeScript = async function (opts) {
    if (opts && opts.args && typeof opts.args[0] === "string" && opts.args[0].includes("__hang_forever")) {
      return new Promise(() => {});
    }
    return origExec.call(this, opts);
  };
  vm.runInContext("commandQueueGuardMS = () => 120;", harness.context);

  const first = outcome(harness.command("eval_js", { expression: "__hang_forever()" }, pageID));
  await sleep(20);
  const second = outcome(harness.command("look", { info: "page_meta" }, pageID));

  const r1 = await Promise.race([first, sleep(1500).then(() => ({ timeout: true }))]);
  assert.notEqual(r1.timeout, true, "first command should be rejected by extension queue guard");
  assert.equal(r1.ok, false);
  assert.equal(r1.error.code, 2101);

  const r2 = await Promise.race([second, sleep(1500).then(() => ({ timeout: true }))]);
  assert.notEqual(r2.timeout, true, "second queued command must run after guard releases slot");
  assert.equal(r2.ok, true);
  await sleep(50);
  assert.equal(await vm.runInContext(`busyTabs.has(${JSON.stringify(pageID)})`, harness.context), false);
  assert.equal(await vm.runInContext(`pageQueues.has(${JSON.stringify(pageID)})`, harness.context), false);
});

// ---- JS 模态框（alert / confirm / prompt）卡住受管页：注入按上限失败并给出处置提示 ----

// 2026-12-31 锐捷 SMP 自助平台实测：未登录页 window.alert 后 status 停在 loading，任何注入都不再
// 返回；此前裸 await 要等桥接按 command_timeout_ms 切断，调用方只拿到「extension command timed out」。
test("JS dialog: a blocked page injection fails within the deadline with a dialog hint; fetch stays unbounded", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openHealthy(harness);

  const origExec = harness.context.chrome.scripting.executeScript;
  let fetchDelayMS = 0;
  harness.context.chrome.scripting.executeScript = function (opts) {
    const request = opts && opts.args && opts.args[0];
    const op = request && typeof request === "object" && request.op;
    if (typeof op === "string" && /^fetch/.test(op) && fetchDelayMS) {
      return new Promise((resolve) => setTimeout(() => resolve(origExec.call(this, opts)), fetchDelayMS));
    }
    if (typeof op === "string") return new Promise(() => {}); // 页面线程被 alert 占用，注入永不返回
    return origExec.call(this, opts);
  };
  vm.runInContext("injectionDeadlineMS = () => 40;", harness.context);

  const started = Date.now();
  const blocked = await Promise.race([
    outcome(harness.command("look", { info: "page_meta" }, pageID)),
    sleep(2000).then(() => ({ timeout: true })),
  ]);
  assert.notEqual(blocked.timeout, true, "a blocked injection must fail within the deadline instead of hanging");
  assert.equal(blocked.ok, false);
  assert.equal(blocked.error.code, 2002);
  assert.match(String(blocked.error.message), /JavaScript dialog/);
  assert.equal(blocked.error.data.reason, "injection_timeout");
  assert.equal(blocked.error.data.op, "page_meta");
  assert.ok(Date.now() - started < 1000, "the deadline must be honoured promptly");
  assert.equal(await vm.runInContext(`pageQueues.has(${JSON.stringify(pageID)})`, harness.context), false, "queue slot released");
  assert.equal(await vm.runInContext(`busyTabs.has(${JSON.stringify(pageID)})`, harness.context), false, "busy flag released");

  // 同一页上后续的写入类动作同样按上限失败，而不是排在一个永不结束的命令后面
  const click = await Promise.race([
    outcome(harness.command("click", { selector: "#go" }, pageID)),
    sleep(2000).then(() => ({ timeout: true })),
  ]);
  assert.notEqual(click.timeout, true);
  assert.equal(click.ok, false);
  assert.equal(click.error.data && click.error.data.op, "click");

  // fetch 系列自带 timeout_ms：注入超过注入上限也必须照常返回
  harness.context.fetch = async (url) => ({
    ok: true, status: 200, url, headers: { get: () => "application/json", entries: () => [] }, text: async () => "{\"ok\":true}",
  });
  fetchDelayMS = 150;
  const slowFetch = await outcome(harness.command("look", { info: "fetch", url: "/api/me", as_text: true }, pageID));
  assert.equal(slowFetch.ok, true, `fetch must stay unbounded: ${slowFetch.ok ? "" : slowFetch.error.message}`);
  assert.equal(slowFetch.value.text, "{\"ok\":true}");
});

test("JS dialog: detach still releases the page when the badge injection never settles", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  const pageID = await openHealthy(harness);

  const origExec = harness.context.chrome.scripting.executeScript;
  harness.context.chrome.scripting.executeScript = function (opts) {
    const request = opts && opts.args && opts.args[0];
    if (request && typeof request === "object" && request.op === "badge") return new Promise(() => {});
    return origExec.call(this, opts);
  };
  const started = Date.now();
  const detached = await Promise.race([
    outcome(harness.command("detach", {}, pageID)),
    sleep(4000).then(() => ({ timeout: true })),
  ]);
  assert.notEqual(detached.timeout, true, "detach must not wait for a blocked badge injection");
  assert.equal(detached.ok, true, detached.ok ? "" : detached.error.message);
  assert.equal(detached.value.detached, true);
  assert.equal(detached.value.title, "");
  assert.equal(await vm.runInContext(`managedTabs.has(${tabNumberOf(pageID)})`, harness.context), false);
  assert.ok(Date.now() - started < 3600, "badge removal is bounded by its own 3 s deadline instead of the injection deadline");
});

test("cancel: bridge cancel message promptly aborts a hung navigate and frees its queue slot", async () => {
  const harness = createHarness();
  const socket = await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Healthy", `doc-${url}`);
  harness.plans.navigate = (url) => healthyPage(url, "Healthy", `doc-${url}`);
  const opened = await harness.command("new", { url: HEALTHY });
  const pageID = opened.page_id;

  let blockMeta = true;
  const origExec = harness.context.chrome.scripting.executeScript;
  harness.context.chrome.scripting.executeScript = async function (opts) {
    if (blockMeta && opts && opts.args && opts.args[0] && opts.args[0].op === "page_meta") {
      return new Promise(() => {});
    }
    return origExec.call(this, opts);
  };

  socket.onmessage({ data: JSON.stringify({
    type: "command", id: "cmd-hang-nav-1", action: "navigate", page_id: pageID,
    params: { url: HEALTHY + "&slow=1", timeout_ms: 60000 },
  }) });
  await sleep(80);
  socket.onmessage({ data: JSON.stringify({ type: "cancel", id: "cmd-hang-nav-1" }) });

  const deadline = Date.now() + 2500;
  let reply = null;
  while (Date.now() < deadline) {
    reply = socket.sent.find((m) => m.type === "result" && m.id === "cmd-hang-nav-1") || null;
    if (reply) break;
    await sleep(50);
  }
  assert.ok(reply, "extension must send a result after cancel rather than hanging forever");
  assert.equal(reply.ok, false);
  assert.equal(reply.code, 2002);
  assert.match(reply.message, /canceled/);
  blockMeta = false;

  const next = await Promise.race([
    harness.command("look", { info: "page_meta" }, pageID),
    sleep(1000).then(() => { throw new Error("page queue was not released after cancel"); }),
  ]);
  assert.ok(next.url.includes("healthy.example.org"));
  assert.equal(await vm.runInContext(`busyTabs.has(${JSON.stringify(pageID)})`, harness.context), false);
});

test("busy refcount: command A finishing does not clear busy while B is queued/running (idle sweep safe)", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Healthy", `doc-${url}`);
  const opened = await harness.command("new", { url: HEALTHY });
  const pageID = opened.page_id;
  const numID = tabNumberOf(pageID);

  const deferreds = [];
  const origExec = harness.context.chrome.scripting.executeScript;
  harness.context.chrome.scripting.executeScript = async function (opts) {
    if (opts && opts.args && typeof opts.args[0] === "string" && opts.args[0].includes("__deferred")) {
      return new Promise((resolve) => {
        deferreds.push(() => resolve([{ result: { ok: true, result_type: "number", value_json: "1" }, documentId: "d-" + deferreds.length }]));
      });
    }
    return origExec.call(this, opts);
  };

  const aP = harness.command("eval_js", { expression: "__deferred_A" }, pageID);
  const bP = harness.command("eval_js", { expression: "__deferred_B" }, pageID);
  await sleep(60);
  assert.equal(deferreds.length, 1, "B must still be queued behind A on the per-page serial queue");
  assert.equal(await vm.runInContext(`busyCounts.get(${JSON.stringify(pageID)})`, harness.context), 2);

  // A finishes; B then starts running
  deferreds[0]();
  await aP;
  await sleep(80);
  assert.equal(deferreds.length, 2, "B must now be running after A completed");
  const listed = await listedPages(harness);
  assert.equal(listed[0].busy, true, "busy must stay true while B is still running after A finished");
  assert.equal(await vm.runInContext(`busyCounts.get(${JSON.stringify(pageID)})`, harness.context), 1);

  // Even with an already-expired idle clock, sweep must not close a tab with B in flight
  vm.runInContext(`idleCloseMS = 1; lastUsed.set(${numID}, Date.now() - 60000);`, harness.context);
  const swept = await vm.runInContext("sweepIdleTabs()", harness.context);
  assert.equal(swept, 0);
  assert.equal(harness.tabs.has(numID), true);

  deferreds[1]();
  await bP;
  await sleep(40);
  assert.equal(await vm.runInContext(`busyTabs.has(${JSON.stringify(pageID)})`, harness.context), false);
  assert.equal(await vm.runInContext(`busyCounts.has(${JSON.stringify(pageID)})`, harness.context), false);
});

test("manual external tab close clears busy and pageQueues state", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Healthy", `doc-${url}`);
  const opened = await harness.command("new", { url: HEALTHY });
  const pageID = opened.page_id;
  const numID = tabNumberOf(pageID);

  const origExec = harness.context.chrome.scripting.executeScript;
  harness.context.chrome.scripting.executeScript = async function (opts) {
    if (opts && opts.args && typeof opts.args[0] === "string" && opts.args[0].includes("__hang_forever")) return new Promise(() => {});
    return origExec.call(this, opts);
  };
  const hung = outcome(harness.command("eval_js", { expression: "__hang_forever" }, pageID));
  await sleep(60);
  assert.equal(await vm.runInContext(`busyTabs.has(${JSON.stringify(pageID)})`, harness.context), true);

  await harness.context.chrome.tabs.remove(numID);
  await sleep(30);
  assert.equal(await vm.runInContext(`busyTabs.has(${JSON.stringify(pageID)})`, harness.context), false);
  assert.equal(await vm.runInContext(`pageQueues.has(${JSON.stringify(pageID)})`, harness.context), false);
  void hung;
});

// ---------------------------------------------------------------- 页面在命令途中被导航（frame gone）
test("frame gone: a read-only injection is retried once after the page settles", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Healthy", `doc-${url}`);
  const opened = await harness.command("new", { url: HEALTHY });
  const pageID = opened.page_id;
  // 模拟 Chrome 回收后台标签页后重载：第一次注入时旧 frame 已被销毁，等页面稳定后重注入即可
  let calls = 0;
  const origExec = harness.context.chrome.scripting.executeScript;
  harness.context.chrome.scripting.executeScript = async function (opts) {
    if (opts && opts.args && opts.args[0] && opts.args[0].op === "page_meta" && calls++ === 0) {
      throw new Error("Frame with ID 0 was removed.");
    }
    return origExec.call(this, opts);
  };
  const meta = await outcome(harness.command("look", { info: "page_meta" }, pageID));
  assert.equal(meta.ok, true, "读操作应当在页面稳定后重注入一次并成功");
  assert.equal(calls, 2, "只重注入一次");
  assert.equal(plain(meta.value).ready_state, "complete");
});

test("frame gone: a mutating operation is not retried (no duplicate side effects)", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Healthy", `doc-${url}`);
  const opened = await harness.command("new", { url: HEALTHY });
  const pageID = opened.page_id;
  let calls = 0;
  const origExec = harness.context.chrome.scripting.executeScript;
  harness.context.chrome.scripting.executeScript = async function (opts) {
    if (opts && opts.args && opts.args[0] && opts.args[0].op === "click" && calls++ === 0) {
      throw new Error("Frame with ID 0 was removed.");
    }
    return origExec.call(this, opts);
  };
  const clicked = await outcome(harness.command("click", { selector: "#go" }, pageID));
  assert.equal(clicked.ok, false, "写入类操作不自动重发");
  assert.match(String(clicked.error.message || ""), /Frame with ID 0 was removed/);
  assert.equal(calls, 1);
});

test("frame gone: execution context destroyed during a fetch is retried once", async () => {
  const harness = createHarness();
  await bridgeReady(harness);
  harness.plans.create = (url) => healthyPage(url, "Healthy", `doc-${url}`);
  const opened = await harness.command("new", { url: HEALTHY });
  const pageID = opened.page_id;
  harness.context.location = new URL(HEALTHY);
  harness.context.fetch = async () => new Response(JSON.stringify({ ok: 1 }), { status: 200, headers: { "content-type": "application/json" } });
  let calls = 0;
  const origExec = harness.context.chrome.scripting.executeScript;
  harness.context.chrome.scripting.executeScript = async function (opts) {
    if (opts && opts.args && opts.args[0] && String(opts.args[0].op || "").startsWith("fetch") && calls++ === 0) {
      throw new Error("Execution context was destroyed.");
    }
    return origExec.call(this, opts);
  };
  const result = await outcome(harness.command("look", { info: "fetch", url: "/api/x", as_text: true }, pageID));
  assert.equal(result.ok, true, "同源取数应当在页面稳定后重注入一次");
  assert.equal(calls, 2);
  assert.match(plain(result.value).text, /"ok":1/);
});
