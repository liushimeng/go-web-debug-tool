// chrome_plugin_none_cdp — GoWebDebugTool 非 CDP Chrome 插件模式
// MV3 Service Worker：受管标签集合 + 红色 GoWebDebugTool 标签组 + 按需脚本注入。
// 不使用 CDP、不使用 chrome.debugger、不启用远程调试端口；非受管页面完全不注入。
// Agent 入口文档：./CLAUDE.md 与 ./AGENTS.md（内容一致）。

importScripts("page_operation.js");

const DEFAULT_BRIDGE = "http://127.0.0.1:29100";
let socket = null;
let socketAuthenticated = false;
let reconnectTimer = null;
let reconnectDelay = 1000;
let bridgeURL = DEFAULT_BRIDGE;
const cancelledCommands = new Set();
const activeCommands = new Set();
const pageQueues = new Map();
let managedTabs = new Set();
// 资源回收：每个受管标签记录最近一次被命令触碰的时间；超过 idleCloseMS 未被触碰且无在途命令的
// 标签由空闲扫描自动关闭，避免采集脚本崩溃 / 提前退出后遗留标签页与内存。
const lastUsed = new Map();
const DEFAULT_IDLE_CLOSE_MS = 15 * 60 * 1000;
let idleCloseMS = DEFAULT_IDLE_CLOSE_MS;
const IDLE_ALARM = "gowebplugin_idle_close";
const busyTabs = new Set();
let groupChain = Promise.resolve();
const managedLoaded = (async () => {
  const stored = await chrome.storage.local.get(["managed_tab_ids", "idle_close_ms"]);
  managedTabs = new Set(stored.managed_tab_ids || []);
  if (Number.isInteger(stored.idle_close_ms) && stored.idle_close_ms >= 0) idleCloseMS = stored.idle_close_ms;
  ensureIdleAlarm();
})();

function touch(id) {
  if (id === undefined || id === null) return;
  const numericID = typeof id === "number" ? id : Number(/^ext_(\d+)$/.exec(String(id))?.[1]);
  if (Number.isInteger(numericID)) lastUsed.set(numericID, Date.now());
}

function ensureIdleAlarm() {
  if (!chrome.alarms) return;
  chrome.alarms.get(IDLE_ALARM, (alarm) => {
    if (!alarm) chrome.alarms.create(IDLE_ALARM, { periodInMinutes: 1 });
  });
}

async function sweepIdleTabs() {
  if (!idleCloseMS) return;
  await managedLoaded;
  const now = Date.now();
  const doomed = [];
  for (const id of managedTabs) {
    if (busyTabs.has(pageID(id))) continue;
    const idle = now - (lastUsed.get(id) || 0);
    if (idle >= idleCloseMS) doomed.push(id);
  }
  if (!doomed.length) return 0;
  // 只关仍存在的受管标签；用户已手动关掉的由 onRemoved 清理
  const tabs = await chrome.tabs.query({});
  const present = new Set(tabs.map((tab) => tab.id));
  const targets = doomed.filter((id) => present.has(id));
  if (targets.length) await chrome.tabs.remove(targets).catch(() => {});
  for (const id of doomed) {
    managedTabs.delete(id);
    lastUsed.delete(id);
  }
  await saveManagedTabs();
  chrome.storage.local.set({ bridge_last_idle_close: JSON.stringify({ at: new Date().toISOString(), closed: doomed.length }) });
  return doomed.length;
}

async function closeAllManaged() {
  await managedLoaded;
  const tabs = await chrome.tabs.query({});
  const present = new Set(tabs.map((tab) => tab.id));
  const targets = [...managedTabs].filter((id) => present.has(id));
  const closed = targets.length;
  if (targets.length) await chrome.tabs.remove(targets).catch(() => {});
  managedTabs = new Set();
  lastUsed.clear();
  await saveManagedTabs();
  return { closed, page_ids: targets.map(pageID) };
}

async function saveManagedTabs() {
  await chrome.storage.local.set({ managed_tab_ids: [...managedTabs] });
}

// 多个采集器并发建页时，同一窗口的 group/update 会互相拆台（「No group with id」），用 promise 链串行化。
function updateManagedGroup(id) {
  const run = groupChain.catch(() => {}).then(async () => {
    const tab = await chrome.tabs.get(id);
    const siblings = await chrome.tabs.query({ windowId: tab.windowId });
    const tabIds = siblings.filter((item) => managedTabs.has(item.id)).map((item) => item.id);
    if (!tabIds.length) return null;
    const groupId = await chrome.tabs.group({ tabIds });
    const group = await chrome.tabGroups.update(groupId, { title: "GoWebDebugTool", color: "red", collapsed: false });
    return { group_id: groupId, title: group.title, color: group.color, window_id: tab.windowId };
  });
  groupChain = run;
  return run;
}

async function markManaged(id) {
  await managedLoaded;
  managedTabs.add(id);
  touch(id);
  await saveManagedTabs();
  return updateManagedGroup(id);
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const pageID = (tabID) => `ext_${tabID}`;
const tabID = (id) => {
  const match = /^ext_(\d+)$/.exec(id || "");
  if (!match) throw new Error("page_id must have the form ext_<tab_id>");
  return Number(match[1]);
};

async function getTab(id) {
  await managedLoaded;
  const numericID = typeof id === "number" ? id : tabID(id);
  if (!managedTabs.has(numericID)) {
    const error = new Error("tab is not managed by GoWebDebugTool; create or explicitly attach it first");
    error.code = 2000;
    throw error;
  }
  let tab;
  try {
    tab = await chrome.tabs.get(numericID);
  } catch (error) {
    managedTabs.delete(numericID);
    lastUsed.delete(numericID);
    await saveManagedTabs();
    error.code = 2000;
    throw error;
  }
  if (!tab.url || !/^https?:\/\//.test(tab.url)) {
    const error = new Error("tab has not committed an accessible HTTP/HTTPS page");
    error.code = 2000;
    error.transient = !tab.url || tab.url === "about:blank";
    throw error;
  }
  touch(numericID);
  return tab;
}

async function executePageDetailed(id, op, params = {}, world = "ISOLATED") {
  const targetTab = await getTab(id);
  const injected = await chrome.scripting.executeScript({
    target: { tabId: targetTab.id, frameIds: [0] },
    func: pageOperation,
    args: [{ op, params }],
    world,
  });
  if (!injected.length) throw new Error("page injection returned no frame result");
  return { data: injected[0].result, documentID: injected[0].documentId || "" };
}

async function executePage(id, op, params = {}, world = "ISOLATED") {
  return (await executePageDetailed(id, op, params, world)).data;
}

async function evaluate(id, params) {
  const targetTab = await getTab(id);
  const isScript = typeof params.expression !== "string" && typeof params.script === "string";
  const expression = isScript ? params.script : params.expression;
  if (typeof expression !== "string" || !expression.trim()) throw new Error("expression is required");
  const world = params.world || "MAIN";
  if (world !== "MAIN") throw new Error("eval_js supports MAIN world only; fixed DOM actions remain ISOLATED");
  const injected = await chrome.scripting.executeScript({
    target: { tabId: targetTab.id, frameIds: [0] },
    func: async (source, awaitPromise, scriptBody) => {
      try {
        // Explicit one-shot evaluation only; no new-document hook is installed.
        const sourceText = scriptBody ? `(async () => {\n${source}\n})()` : source;
        let value = (0, eval)(sourceText); // eslint-disable-line no-eval
        if (awaitPromise) value = await value;
        const resultType = value === null ? "null" : typeof value;
        if (value === undefined) return { ok: true, result_type: "undefined", undefined: true, value_json: "null" };
        if (!awaitPromise && value && typeof value.then === "function") {
          return { ok: true, result_type: "promise", pending: true, value_json: "null" };
        }
        const seen = new WeakSet();
        let valueJSON = JSON.stringify(value, (_key, item) => {
          if (typeof item === "bigint") return `${item}n`;
          if (typeof item === "function") return `[Function ${item.name || "anonymous"}]`;
          if (typeof item === "symbol") return item.toString();
          if (item && typeof item === "object") {
            if (seen.has(item)) return "[Circular]";
            seen.add(item);
          }
          return item;
        });
        if (valueJSON === undefined) valueJSON = "null";
        const truncated = valueJSON.length > 1048576;
        if (truncated) valueJSON = valueJSON.slice(0, 1048576);
        return { ok: true, result_type: resultType, value_json: valueJSON, truncated };
      } catch (error) {
        return { ok: false, error: { name: error.name || "Error", message: error.message || String(error), stack: error.stack || "" } };
      }
    },
    args: [expression, params.await_promise === true || isScript, isScript],
    world,
  });
  const result = injected[0]?.result;
  if (!result) throw new Error("evaluation returned no result");
  if (!result.ok) {
    const error = new Error(`${result.error.name}: ${result.error.message}`);
    error.data = result.error;
    throw error;
  }
  return result;
}

async function documentMarker(id) {
  try {
    const result = await executePageDetailed(id, "ping");
    return { documentID: result.documentID, url: result.data.url };
  } catch {
    return null;
  }
}

async function applyBadge(id, remove = false) {
  return executePageDetailed(id, "badge", { remove });
}

async function waitForTab(id, timeoutMS = 30000, previous = null) {
  const deadline = Date.now() + Math.max(1000, Math.min(timeoutMS || 30000, 3600000));
  let committed = false;
  let lastError = "";
  while (Date.now() < deadline) {
    try {
      const tab = await getTab(id);
      committed = true;
      if (tab.status === "complete") {
        const result = await executePageDetailed(id, "page_meta");
        const sameDocument = previous && previous.documentID && previous.documentID === result.documentID && previous.url === result.data.url;
        if (!sameDocument) {
          const badge = await applyBadge(id);
          return { page_id: pageID(tab.id), title: badge.data.title, final_url: result.data.url, load_timeout: false };
        }
      }
    } catch (error) {
      if (error.code === 2000 && !error.transient) throw error;
      lastError = error.message;
    }
    await sleep(250);
  }
  const tab = await getTab(id);
  if (!committed) throw new Error(`navigation did not commit: ${lastError}`);
  return { page_id: pageID(tab.id), title: tab.title || "", final_url: tab.url, load_timeout: true };
}

function conditionTimeout(params, fallback) {
  const requested = Number(params.timeout_ms);
  if (!Number.isFinite(requested) || requested <= 0) return fallback;
  return Math.max(1000, Math.min(Math.floor(requested), 3600000));
}

async function waitForCondition(id, params, human, commandID) {
  const timeout = conditionTimeout(params, human ? 600000 : 30000);
  const deadline = Date.now() + timeout;
  const ready = params.ready || params;
  let last = null;
  let lastError = "";
  while (Date.now() < deadline) {
    if (cancelledCommands.has(commandID)) {
      const error = new Error("command canceled");
      error.code = 2002;
      throw error;
    }
    try {
      await getTab(id);
      last = await executePage(id, "check", { ready });
      if (last.matched) return { ...last, manual_wait_completed: human, waited: true };
      lastError = "";
    } catch (error) {
      if (error.code === 2000) throw error;
      lastError = error.message;
    }
    await sleep(1000);
  }
  const error = new Error(human
    ? "human wait timed out; the page is still waiting for manual action"
    : `page condition was not met before timeout${lastError ? `: ${lastError}` : ""}`);
  error.code = human ? 2102 : 2101;
  error.data = { ready: last, last_error: lastError, timeout_ms: timeout };
  throw error;
}

async function listPages() {
  await managedLoaded;
  const tabs = await chrome.tabs.query({});
  const present = new Set(tabs.map((tab) => tab.id));
  const before = managedTabs.size;
  managedTabs = new Set([...managedTabs].filter((id) => present.has(id)));
  if (managedTabs.size !== before) await saveManagedTabs();
  const managed = tabs.filter((tab) => managedTabs.has(tab.id) && tab.url && /^https?:\/\//.test(tab.url));
  const representatives = new Map();
  for (const tab of managed) {
    if (!representatives.has(tab.windowId)) representatives.set(tab.windowId, tab.id);
  }
  const groups = [];
  const groupsByWindow = new Map();
  for (const [windowID, id] of representatives) {
    try {
      const group = await updateManagedGroup(id);
      groups.push(group);
      groupsByWindow.set(windowID, group);
    } catch {
      // DOM title/favicon still provide per-page identification if grouping is unavailable.
    }
  }
  const pages = managed.map((tab) => {
    const group = groupsByWindow.get(tab.windowId);
    return {
      page_id: pageID(tab.id), title: tab.title || "", url: tab.url,
      active: !!tab.active, window_id: tab.windowId, status: tab.status,
      managed: true, group_id: group?.group_id ?? -1,
      idle_ms: Math.max(0, Date.now() - (lastUsed.get(tab.id) || 0)), busy: busyTabs.has(pageID(tab.id)),
      group_title: group?.title || "", group_color: group?.color || "",
    };
  });
  return { pages, managed_groups: groups, idle_close_ms: idleCloseMS };
}

async function activateTab(id) {
  const tab = await getTab(id);
  await chrome.windows.update(tab.windowId, { focused: true });
  await chrome.tabs.update(tab.id, { active: true });
  return { activated: true, page_id: pageID(tab.id) };
}

// ---------------------------------------------------------------------------
// Full-page screenshot (scroll-and-stitch)
//
// MV3 has no captureBeyondViewport, so a full-page image is produced by
// scrolling the managed tab and capturing the visible window repeatedly.
// The Go bridge stitches the segments into a single PNG using the reported
// scroll offsets. No CDP, no chrome.debugger, no persistent content script.
// ---------------------------------------------------------------------------

const FULL_PAGE_MAX_HEIGHT_DEFAULT = 20000;
const FULL_PAGE_MAX_HEIGHT_LIMIT = 200000;
const FULL_PAGE_MIN_HEIGHT = 1000;
const FULL_PAGE_SETTLE_ROUNDS = 8;
const FULL_PAGE_SETTLE_INTERVAL_MS = 120;
const FULL_PAGE_MIN_STEP = 64;
// Full-page segments travel in one websocket message, so the accumulated
// base64 payload is capped well below the bridge read limit.
const FULL_PAGE_MAX_SEGMENT_BYTES = 48 * 1024 * 1024;
const CODE_CAPTURE_FAILED = 2103;

function clampInt(value, fallback, min, max) {
  const parsed = Number(value);
  if (!Number.isFinite(parsed)) return fallback;
  return Math.max(min, Math.min(Math.floor(parsed), max));
}

function fullPageRequested(params) {
  return params.full_page === true || params.full_page === "true" || params.full_page === 1;
}

async function captureVisiblePng(windowId) {
  let dataURL;
  try {
    dataURL = await chrome.tabs.captureVisibleTab(windowId, { format: "png" });
  } catch (error) {
    const wrapped = new Error(`visible tab capture failed: ${error.message || String(error)}`);
    wrapped.code = CODE_CAPTURE_FAILED;
    throw wrapped;
  }
  const base64 = (dataURL || "").split(",", 2)[1] || "";
  if (!base64) {
    const error = new Error("visible tab capture returned an empty image");
    error.code = CODE_CAPTURE_FAILED;
    throw error;
  }
  return base64;
}

// settleFullPageScroll waits until the scrolled page stops growing and the
// images inside the viewport finished loading (lazy-loaded content).
async function settleFullPageScroll(id) {
  let stableHeight = -1;
  for (let round = 0; round < FULL_PAGE_SETTLE_ROUNDS; round += 1) {
    await sleep(FULL_PAGE_SETTLE_INTERVAL_MS);
    let geometry;
    try {
      geometry = await executePage(id, "page_geometry", {});
    } catch {
      return;
    }
    const height = Number(geometry.scroll_height) || 0;
    const pending = Number(geometry.pending_images) || 0;
    if (height === stableHeight && pending === 0) return;
    stableHeight = height;
  }
}

// ensureTabActive keeps the managed tab selected: captureVisibleTab always
// shoots the active tab of the given window.
async function ensureTabActive(id) {
  const tab = await chrome.tabs.get(id);
  if (!tab.active) await chrome.tabs.update(id, { active: true });
}

async function captureFullPage(tab, params) {
  const maxHeight = clampInt(params.max_height, FULL_PAGE_MAX_HEIGHT_DEFAULT, FULL_PAGE_MIN_HEIGHT, FULL_PAGE_MAX_HEIGHT_LIMIT);
  const first = await executePage(tab.id, "page_geometry", {});
  const viewportHeight = Math.max(1, Number(first.viewport_height) || 1);
  const viewportWidth = Math.max(1, Number(first.viewport_width) || 1);
  const devicePixelRatio = Number(first.device_pixel_ratio) || 1;
  const originalScrollY = Math.max(0, Number(first.scroll_y) || 0);
  // Prefer a step of exactly one viewport so consecutive segments do not
  // overlap; a smaller caller supplied step is honoured (overlaps are trimmed
  // by the reported scroll offsets during stitching) but never degenerates
  // into hundreds of tiny captures.
  const requestedStep = clampInt(params.scroll_step, viewportHeight, 1, viewportHeight * 4);
  const step = Math.max(Math.min(viewportHeight, FULL_PAGE_MIN_STEP), Math.min(requestedStep, viewportHeight));

  let contentHeight = Math.max(Number(first.scroll_height) || viewportHeight, viewportHeight);
  let scrollBlocked = false;
  let byteBudgetHit = false;
  let segmentBytes = 0;
  let lastActualY = 0;
  const segments = [];
  let offset = 0;
  try {
    for (;;) {
      const maxScroll = Math.max(0, contentHeight - viewportHeight);
      const capturedLimit = Math.min(maxScroll, Math.max(0, maxHeight - viewportHeight));
      const target = Math.min(offset, capturedLimit);
      const scrolled = await executePage(tab.id, "scroll_page", { y: target });
      const actualY = Math.max(0, Number(scrolled.scroll_y) || 0);
      await settleFullPageScroll(tab.id);
      const geometry = await executePage(tab.id, "page_geometry", {});
      const grown = Math.max(Number(geometry.scroll_height) || 0, viewportHeight);
      if (grown > contentHeight) contentHeight = grown;
      await ensureTabActive(tab.id);
      const data = await captureVisiblePng(tab.windowId);
      segments.push({
        index: segments.length,
        scroll_y: actualY,
        viewport_height: viewportHeight,
        device_pixel_ratio: devicePixelRatio,
        data,
      });
      segmentBytes += data.length;
      lastActualY = actualY;
      const limit = Math.min(Math.max(0, contentHeight - viewportHeight), Math.max(0, maxHeight - viewportHeight));
      if (target >= limit - 1) break;         // bottom of the page or the height cap
      if (actualY < target - 2) {             // the page refused to scroll further
        scrollBlocked = true;
        break;
      }
      if (segmentBytes >= FULL_PAGE_MAX_SEGMENT_BYTES) {
        byteBudgetHit = true;
        break;
      }
      const next = target + step;
      if (next <= target) break;
      offset = next;
    }
  } finally {
    try {
      await executePage(tab.id, "scroll_page", { y: originalScrollY });
    } catch {
      // Restoring the original scroll offset is best effort only.
    }
  }

  // The stitched image covers exactly the captured area: the last segment
  // starts at lastActualY and spans one viewport.
  const capturedHeight = Math.max(viewportHeight, Math.min(lastActualY + viewportHeight, maxHeight));
  let truncatedReason = "";
  if (contentHeight > capturedHeight) {
    truncatedReason = byteBudgetHit ? "byte_budget" : (contentHeight > maxHeight ? "max_height" : "scroll_blocked");
  }
  return {
    mime_type: "image/png",
    encoding: "base64",
    data: "",
    url: tab.url,
    full_page: true,
    page_height: capturedHeight,
    content_height: contentHeight,
    viewport_height: viewportHeight,
    viewport_width: viewportWidth,
    device_pixel_ratio: devicePixelRatio,
    segment_count: segments.length,
    segment_bytes: segmentBytes,
    truncated: truncatedReason !== "",
    truncated_reason: truncatedReason,
    segments,
  };
}

async function lookPage(id, params) {
  const info = params.info;
  if (info === "screenshot") {
    if (params.activate) await activateTab(id);
    const tab = await getTab(id);
    if (!tab.active) throw new Error("screenshot requires an active tab; set params.activate=true to switch focus explicitly");
    if (fullPageRequested(params)) return captureFullPage(tab, params);
    const dataURL = await chrome.tabs.captureVisibleTab(tab.windowId, { format: "png" });
    return { mime_type: "image/png", encoding: "base64", data: dataURL.split(",", 2)[1], url: tab.url, full_page: false };
  }
  const supported = new Set(["page_meta", "url", "title", "ping", "text", "dom", "elements", "attributes", "local_storage", "session_storage"]);
  if (!supported.has(info)) throw new Error(`unsupported non-CDP inspection: ${info}`);
  return executePage(id, info, params);
}

async function handleCommand(command) {
  const { action, page_id: id, params = {} } = command;
  switch (action) {
    case "list":
      return listPages();
    case "new": {
      const tab = await chrome.tabs.create({ url: params.url, active: params.active !== false });
      await markManaged(tab.id);
      return waitForTab(tab.id, Number(params.timeout_ms) || 30000);
    }
    case "close":
    case "close_tab":
      await getTab(id);
      await chrome.tabs.remove(tabID(id));
      managedTabs.delete(tabID(id));
      lastUsed.delete(tabID(id));
      await saveManagedTabs();
      return { closed: true, page_id: id };
    case "close_all":
      return closeAllManaged();
    case "detach": {
      const numericID = tabID(id);
      const result = await applyBadge(numericID, true);
      managedTabs.delete(numericID);
      await saveManagedTabs();
      await chrome.tabs.ungroup(numericID);
      return { detached: true, page_id: id, title: result.data.title };
    }
    case "attach": {
      const numericID = tabID(id);
      const tab = await chrome.tabs.get(numericID);
      if (!tab.url || !/^https?:\/\//.test(tab.url)) throw new Error("only an HTTP/HTTPS tab can be attached");
      await markManaged(numericID);
      const result = await applyBadge(numericID);
      return { attached: true, page_id: id, title: result.data.title, final_url: tab.url };
    }
    case "activate":
      return activateTab(id);
    case "navigate": {
      const previous = await documentMarker(id);
      await chrome.tabs.update(tabID(id), { url: params.url });
      return waitForTab(id, Number(params.timeout_ms) || Number(params.wait_ms) || 30000, previous);
    }
    case "new_tab": {
      const tab = await chrome.tabs.create({ url: params.url || "about:blank", active: params.active !== false });
      await markManaged(tab.id);
      if (/^https?:\/\//.test(tab.url || "")) return waitForTab(tab.id, Number(params.timeout_ms) || 30000);
      return { page_id: pageID(tab.id), title: tab.title || "", final_url: tab.url || "about:blank", load_timeout: false };
    }
    case "back": {
      const previous = await documentMarker(id);
      await chrome.tabs.goBack(tabID(id));
      return waitForTab(id, Number(params.timeout_ms) || 30000, previous);
    }
    case "forward": {
      const previous = await documentMarker(id);
      await chrome.tabs.goForward(tabID(id));
      return waitForTab(id, Number(params.timeout_ms) || 30000, previous);
    }
    case "reload": {
      const previous = await documentMarker(id);
      await chrome.tabs.reload(tabID(id), { bypassCache: !!params.bypass_cache });
      return waitForTab(id, Number(params.timeout_ms) || 30000, previous);
    }
    case "wait_human":
    case "wait_for":
      return waitForCondition(id, params, action === "wait_human", command.id);
    case "wait": {
      if (params.selector || params.text || params.url_contains || params.ready_state || params.selector_visible) {
        return waitForCondition(id, { ...params, ready: params.ready || params, timeout_ms: params.timeout_ms || params.wait_ms }, false, command.id);
      }
      const waitMS = Math.max(0, Math.min(Number(params.wait_ms) || 1000, 3600000));
      await sleep(waitMS);
      return { waited_ms: waitMS };
    }
    case "look":
      return lookPage(id, params);
    case "eval_js":
      return evaluate(id, params);
    case "click":
    case "input_text":
    case "clear_input":
    case "select_option":
    case "key_press":
    case "scroll":
    case "scroll_to":
      return executePage(id, action, params);
    default:
      throw new Error(`unsupported non-CDP action: ${action}`);
  }
}

function dispatchCommand(command) {
  if (["list", "new", "close_all"].includes(command.action)) return handleCommand(command);
  const key = command.page_id || "browser";
  if (command.page_id) busyTabs.add(command.page_id);
  const previous = pageQueues.get(key) || Promise.resolve();
  const run = previous.catch(() => {}).then(() => handleCommand(command));
  const tracked = run.finally(() => {
    if (command.page_id) {
      busyTabs.delete(command.page_id);
      touch(command.page_id);
    }
    if (pageQueues.get(key) === tracked) pageQueues.delete(key);
  });
  pageQueues.set(key, tracked);
  return tracked;
}

async function bridgeSettings() {
  const stored = await chrome.storage.local.get("bridge_url");
  bridgeURL = stored.bridge_url || DEFAULT_BRIDGE;
  return bridgeURL.replace(/\/$/, "");
}

async function connect() {
  if (socket && [WebSocket.CONNECTING, WebSocket.OPEN].includes(socket.readyState)) return;
  clearTimeout(reconnectTimer);
  socketAuthenticated = false;
  try {
    const base = await bridgeSettings();
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), 5000);
    let response;
    try {
      response = await fetch(`${base}/v1/extension/bootstrap`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: "{}",
        cache: "no-store",
        credentials: "omit",
        signal: controller.signal,
      });
    } finally {
      clearTimeout(timeout);
    }
    const envelope = await response.json();
    if (!response.ok || envelope.code !== 0) throw new Error(envelope.message || `bootstrap HTTP ${response.status}`);
    const ws = new WebSocket(envelope.data.ws_url);
    socket = ws;
    ws.onopen = () => {
      ws.send(JSON.stringify({ type: "hello", token: envelope.data.token, extension_id: chrome.runtime.id, extension_version: chrome.runtime.getManifest().version }));
    };
    ws.onmessage = (event) => {
      let message;
      try { message = JSON.parse(event.data); } catch { return; }
      if (message.type === "hello_ok") {
        socketAuthenticated = true;
        reconnectDelay = 1000;
        chrome.storage.local.set({ bridge_connected: true, bridge_last_error: "" });
        return;
      }
      if (message.type === "config") {
        if (Number.isInteger(message.idle_close_ms) && message.idle_close_ms >= 0) {
          idleCloseMS = message.idle_close_ms;
          chrome.storage.local.set({ idle_close_ms: idleCloseMS });
          ensureIdleAlarm();
        }
        return;
      }
      if (message.type === "ping") {
        if (socketAuthenticated) ws.send(JSON.stringify({ type: "pong" }));
        return;
      }
      if (message.type === "cancel" && message.id) {
        if (activeCommands.has(message.id)) cancelledCommands.add(message.id);
        return;
      }
      if (message.type !== "command" || !message.id) return;
      activeCommands.add(message.id);
      chrome.storage.local.set({ bridge_last_command: message.action, bridge_last_command_id: message.id });
      dispatchCommand(message).then((data) => {
        chrome.storage.local.set({ bridge_last_command_status: "ok", bridge_last_error: "" });
        sendResult({ type: "result", id: message.id, ok: true, code: 0, data });
      }).catch((error) => {
        chrome.storage.local.set({ bridge_last_command_status: "error", bridge_last_error: error.message || String(error) });
        sendResult({ type: "result", id: message.id, ok: false, code: error.code || 2002, message: error.message || String(error), data: error.data });
      }).finally(() => {
        activeCommands.delete(message.id);
        cancelledCommands.delete(message.id);
      });
    };
    ws.onerror = () => chrome.storage.local.set({ bridge_last_error: "WebSocket connection error" });
    ws.onclose = () => {
      if (socket === ws) socket = null;
      socketAuthenticated = false;
      chrome.storage.local.set({ bridge_connected: false });
      scheduleReconnect();
    };
  } catch (error) {
    socket = null;
    socketAuthenticated = false;
    chrome.storage.local.set({ bridge_connected: false, bridge_last_error: error.message || String(error) });
    scheduleReconnect();
  }
}

function sendResult(result) {
  if (socket && socket.readyState === WebSocket.OPEN && socketAuthenticated) socket.send(JSON.stringify(result));
}

function scheduleReconnect() {
  clearTimeout(reconnectTimer);
  reconnectTimer = setTimeout(() => {
    reconnectDelay = Math.min(reconnectDelay * 2, 30000);
    connect();
  }, reconnectDelay + Math.floor(Math.random() * 250));
}

chrome.tabs.onUpdated.addListener((id, changeInfo) => {
  if (!changeInfo.title && !changeInfo.url && changeInfo.status !== "complete") return;
  managedLoaded.then(() => {
    if (managedTabs.has(id)) applyBadge(id).catch(() => {});
  });
});
chrome.tabs.onRemoved.addListener((id) => {
  managedLoaded.then(() => {
    lastUsed.delete(id);
    if (managedTabs.delete(id)) return saveManagedTabs();
    return undefined;
  });
});

if (chrome.alarms) {
  chrome.alarms.onAlarm.addListener((alarm) => {
    if (alarm.name === IDLE_ALARM) sweepIdleTabs().catch(() => {});
  });
}

chrome.tabs.onAttached.addListener((id) => {
  managedLoaded.then(() => {
    if (managedTabs.has(id)) return updateManagedGroup(id);
    return undefined;
  });
});

chrome.runtime.onStartup.addListener(() => {
  managedLoaded.then(async () => {
    // Chrome tab IDs are session-local; remove our groups and never attach stale IDs.
    const groups = await chrome.tabGroups.query({ title: "GoWebDebugTool" });
    for (const group of groups) {
      const tabs = await chrome.tabs.query({ groupId: group.id });
      if (tabs.length) await chrome.tabs.ungroup(tabs.map((tab) => tab.id));
    }
    managedTabs = new Set();
    await saveManagedTabs();
    connect();
  });
});
chrome.runtime.onInstalled.addListener(connect);
chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
  if (message.type === "bridge_status") {
    chrome.storage.local.get(["bridge_url", "bridge_connected", "bridge_last_error"]).then((stored) => {
      sendResponse({ ...stored, socket_connected: !!(socket && socket.readyState === WebSocket.OPEN && socketAuthenticated) });
    });
    return true;
  }
  if (message.type === "bridge_reconnect") {
    if (socket) socket.close();
    bridgeURL = message.bridge_url || DEFAULT_BRIDGE;
    connect();
    sendResponse({ ok: true });
  }
  return false;
});

setInterval(() => {
  if (socket && socket.readyState === WebSocket.OPEN) chrome.runtime.getPlatformInfo(() => {});
}, 20000);

connect();
