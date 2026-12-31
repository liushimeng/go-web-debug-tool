// chrome_plugin_none_cdp — GoWebDebugTool 非 CDP Chrome 插件模式
// MV3 Service Worker：受管标签集合 + 红色 GoWebDebugTool 标签组 + 按需脚本注入。
// 不使用 CDP、不使用 chrome.debugger、不启用远程调试端口；非受管页面完全不注入。
// Agent 入口文档：./CLAUDE.md 与 ./AGENTS.md（内容一致）。

importScripts("version.js");
importScripts("page_operation.js");
importScripts("record_capture.js");

const DEFAULT_BRIDGE = "http://127.0.0.1:29100";
let socket = null;
let socketAuthenticated = false;
let reconnectTimer = null;
let reconnectDelay = 1000;
// 本轮连接尝试开始的时刻：用来判定卡在 CONNECTING / 未鉴权 OPEN 的 socket 是否已失效（见 ensureConnected）
let connectingSince = 0;
// 桥接重启期间 Service Worker 可能被回收，setTimeout 的重连定时器随之丢失，之后没有任何事件会再触发
// connect()（每分钟的闹钟原本只清扫受管页）。超过这个时长仍没鉴权成功的 socket 视为失效，关掉重连。
const STALE_CONNECTING_MS = 10000;
let bridgeURL = DEFAULT_BRIDGE;
// 多实例：同一份解压扩展可以加载在多个 Chrome 配置文件里（扩展 ID 相同），每个配置文件的 Service Worker
// 都会来连桥接。instance_id 是本配置文件的随机身份，桥接据此区分实例：同一时刻只让一个实例在线，
// 其余实例收到 hello_busy 后按 retry_after_ms 退避等待，不再互相顶替（否则每秒互换一次，在途命令全部 2100）。
let instanceID = "";
// 选项页「设为首选」：下一次 hello 带 prefer=true，桥接把本实例设为首选并让它顶替当前在线的实例。
let preferRequested = false;
const DEFAULT_BUSY_RETRY_MS = 15000;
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
// Refcount per page_id: with a Set alone, command A finishing on a tab clears the busy flag
// while command B is still running (idle sweep could then close a tab with live work).
const busyCounts = new Map();
function busyAcquire(pid) {
  if (!pid) return;
  busyCounts.set(pid, (busyCounts.get(pid) || 0) + 1);
  busyTabs.add(pid);
}
function busyRelease(pid) {
  if (!pid) return;
  const left = (busyCounts.get(pid) || 0) - 1;
  if (left <= 0) {
    busyCounts.delete(pid);
    busyTabs.delete(pid);
  } else {
    busyCounts.set(pid, left);
  }
}
function clearPageQueueState(pid) {
  if (!pid) return;
  busyCounts.delete(pid);
  busyTabs.delete(pid);
  pageQueues.delete(pid);
}
let groupChain = Promise.resolve();
const managedLoaded = (async () => {
  const stored = await chrome.storage.local.get(["managed_tab_ids", "idle_close_ms"]);
  managedTabs = new Set(stored.managed_tab_ids || []);
  if (Number.isInteger(stored.idle_close_ms) && stored.idle_close_ms >= 0) idleCloseMS = stored.idle_close_ms;
  // lastUsed 只存在内存里，Service Worker 重启（内存回收、扩展自重载）后是空的；不补种的话，
  // 下一次空闲扫描会把所有受管标签页当成「从未被触碰」而立刻全部关掉。把重启时刻当作最后一次
  // 触碰：仍在被管线使用的标签页随后由下一条命令重新计时，真正被遗弃的标签页最晚在一个空闲周期后回收。
  const restartedAt = Date.now();
  for (const id of managedTabs) lastUsed.set(id, restartedAt);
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
    clearPageQueueState(pageID(id));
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
  busyTabs.clear();
  busyCounts.clear();
  pageQueues.clear();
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

// Bound a single await on Chrome extension APIs. chrome.scripting.executeScript can occasionally
// never settle (e.g. injected document is replaced by a client-side redirect); without a per-await
// race an outer while(Date.now() < deadline) loop never regains control and wedges pageQueues.
function withDeadline(promise, ms, makeError) {
  const duration = Math.max(1, Number(ms) || 1);
  return new Promise((resolve, reject) => {
    let settled = false;
    const timer = setTimeout(() => {
      if (settled) return;
      settled = true;
      reject(makeError());
    }, duration);
    Promise.resolve(promise).then((value) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve(value);
    }, (error) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      reject(error);
    });
  });
}

function deadlineError(label, ms) {
  const error = new Error(`${label} did not respond within ${Math.round(ms)} ms`);
  error.code = 2001; // transient for navigation loops: keep waiting within the overall deadline
  return error;
}

function cancelledError() {
  const error = new Error("command canceled");
  error.code = 2002;
  return error;
}

// 单次注入的等待上限（fetch 系列自带 timeout_ms、可能很长，不设上限）。页面弹出 JS 模态框
// （alert / confirm / prompt）时 status 停在 loading、脚本线程被占用，chrome.scripting.executeScript
// 永不 settle：此前裸 await 要等桥接按 command_timeout_ms（默认 60 秒）切断，调用方只拿到
// 「extension command timed out」，分不清是站点慢还是被弹窗卡住（2026-12-31 锐捷 SMP 自助平台实测：
// 未登录页 window.alert 后 look / navigate 全部 2101，只能 close 后换地址重开）。到点按 2002 返回并
// 给出处置提示；迟到的注入结果直接丢弃。
function injectionDeadlineMS() {
  return 15000;
}

const UNBOUNDED_INJECTION_OPS = /^fetch/;

function injectionDeadlineError(op, ms) {
  const error = new Error(
    `${op} injection did not return within ${ms} ms: the page is still loading, or a JavaScript dialog ` +
    "(alert / confirm / prompt) is blocking it; dismiss the dialog in Chrome, or close the tab and reopen " +
    "a page without one");
  error.code = 2002;
  error.data = { reason: "injection_timeout", op, timeout_ms: ms };
  return error;
}

function throwIfCancelled(commandID) {
  if (commandID && cancelledCommands.has(commandID)) throw cancelledError();
}

// Race a bounded step against bridge cancellation so a hung Chrome API call aborts within ~100 ms
// of {type:"cancel"} instead of waiting for the full step timeout. Timers are always cleared.
function raceStep(promise, ms, label, commandID) {
  const bounded = withDeadline(promise, ms, () => deadlineError(label, ms));
  if (!commandID) return bounded;
  let iv = null;
  const cancelWatch = new Promise((_, reject) => {
    iv = setInterval(() => {
      if (cancelledCommands.has(commandID)) reject(cancelledError());
    }, 100);
  });
  return Promise.race([bounded, cancelWatch]).finally(() => clearInterval(iv));
}
const pageID = (tabID) => `ext_${tabID}`;
const tabID = (id) => {
  const match = /^ext_(\d+)$/.exec(id || "");
  if (!match) throw new Error("page_id must have the form ext_<tab_id>");
  return Number(match[1]);
};

// 受管且仍存在的标签页；未受管或已被关闭一律 2000，并顺手清理受管集合
async function managedTab(id) {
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
  return { numericID, tab };
}

// 可操作的标签页：受管、仍存在，且已提交到 HTTP/HTTPS 文档
async function getTab(id) {
  const { numericID, tab } = await managedTab(id);
  if (!tab.url || !/^https?:\/\//.test(tab.url)) {
    // 首次导航尚未提交（还在解析 / 连接，或停在 about:blank）：transient，调用方可以继续等
    const error = new Error(
      `tab has not committed an accessible HTTP/HTTPS page (status=${tab.status || ""}, url=${tab.url || ""}` +
      `${tab.pendingUrl ? `, pending_url=${tab.pendingUrl}` : ""})`);
    error.code = 2000;
    error.transient = !tab.url || tab.url === "about:blank";
    error.data = { reason: "not_committed", status: tab.status || "", url: tab.url || "", pending_url: tab.pendingUrl || "" };
    throw error;
  }
  touch(numericID);
  return tab;
}

// 导航失败信号：DNS 解析失败、主机不可达、连接被重置 / 超时、证书错误之后，标签页停在
// chrome-error://chromewebdata/ 错误页。此时 tab.status 是 complete、tab.url 仍是目标地址，
// 看起来「加载完了」，但任何脚本注入都被拒绝（"Frame with ID N is showing error page"）。
// 错误页不会自行恢复，所以给出明确的失败信号 code 2004，而不是等满超时后再当成「加载慢」。
const CODE_NAV_FAILED = 2004;
// 标签页可能停在上一轮失败留下的旧错误页上，而本次导航尚未开始（status 还没变成 loading）；
// 这段宽限期内等到 loading 就按正常导航继续等待，过了宽限期仍是错误页才判定失败。
const ERROR_PAGE_GRACE_MS = 1500;

function isErrorPageFailure(error) {
  return !!error && (error.code === CODE_NAV_FAILED || /showing error page/i.test(String(error.message || "")));
}

function errorPageError(tab, stage) {
  const url = (tab && (tab.url || tab.pendingUrl)) || "";
  const error = new Error(
    `${stage}: the tab is showing Chrome's error page for ${url || "the requested URL"} - the site is unreachable ` +
    `(DNS failure, host unreachable, connection reset or timeout, or TLS error)`);
  error.code = CODE_NAV_FAILED;
  error.data = { reason: "error_page", page_id: tab ? pageID(tab.id) : "", url, title: (tab && tab.title) || "" };
  return error;
}

// 「命令执行途中页面被导航 / 被 Chrome 回收重载」时旧 frame 被销毁，executeScript 报
// "Frame with ID 0 was removed"（执行上下文被销毁同理）。等页面稳定后重新注入一次即可，
// 调用方不必重建受管页。只对只读操作重试：写入类操作重复执行会有副作用。
// 2026-12-28 实测：后台受管页被 Chrome 内存省电回收，下一次取数时旧 frame 已不存在，扩展回 2002。
const FRAME_GONE_RE = /frame with id \d+ (?:is |was )?removed|execution context was destroyed|cannot access dead object/i;
const READ_ONLY_OPS = new Set(["ping", "page_meta", "url", "title", "text", "dom", "elements", "attributes",
  "local_storage", "session_storage", "fetch", "fetch_chunk", "fetch_clear", "page_geometry"]);

function isFrameGoneFailure(error) {
  return !!error && FRAME_GONE_RE.test(String(error.message || ""));
}

// 等标签页重新加载完（status 变回 complete）；标签页已被关闭返回 false。
async function waitForTabSettled(tabID, timeoutMS = 4000) {
  const deadline = Date.now() + Math.max(0, Number(timeoutMS) || 0);
  while (Date.now() < deadline) {
    let tab;
    try {
      tab = await withDeadline(chrome.tabs.get(tabID), 1500, () => deadlineError("tabs.get", 1500));
    } catch {
      return false;
    }
    if (!tab) return false;
    if (tab.status === "complete") return true;
    await sleep(250);
  }
  return false;
}

async function executePageDetailed(id, op, params = {}, world = "ISOLATED") {
  const targetTab = await getTab(id);
  let injected;
  for (let attempt = 0; ; attempt += 1) {
    try {
      const injection = chrome.scripting.executeScript({
        target: { tabId: targetTab.id, frameIds: [0] },
        func: pageOperation,
        args: [{ op, params }],
        world,
      });
      injected = UNBOUNDED_INJECTION_OPS.test(op)
        ? await injection
        : await withDeadline(injection, injectionDeadlineMS(), () => injectionDeadlineError(op, injectionDeadlineMS()));
      break;
    } catch (error) {
      if (isErrorPageFailure(error)) throw errorPageError(targetTab, "page is not accessible");
      if (attempt === 0 && READ_ONLY_OPS.has(op) && isFrameGoneFailure(error)
        && await waitForTabSettled(targetTab.id)) continue;
      throw error;
    }
  }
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
  let injected;
  try {
    injected = await chrome.scripting.executeScript({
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
  } catch (error) {
    if (isErrorPageFailure(error)) throw errorPageError(targetTab, "eval_js is not available");
    throw error;
  }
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
    const result = await withDeadline(executePageDetailed(id, "ping"), 4000, () => deadlineError("documentMarker ping", 4000));
    return { documentID: result.documentID, url: result.data.url };
  } catch {
    return null;
  }
}

// 版本匹配提示：桥接在 hello_ok 里带回匹配结果，不匹配时写入 versionNotice，随 badge 操作带到每个受管 Tab
// 的标题（GoWebDebugTool ⚠插件过旧 | 原标题）与图标上；工具栏角标与选项页同步提示。见 docs/EXTENSION_VERSION_MATCH.md。
let versionNotice = "";
const NOTICE_BY_MATCH = {
  extension_outdated: "插件过旧", extension_too_old: "插件过旧",
  bridge_outdated: "桥接过旧", protocol_mismatch: "版本不匹配", unknown: "版本不匹配",
};

async function applyBadge(id, remove = false) {
  return executePageDetailed(id, "badge", { remove, notice: remove ? "" : versionNotice });
}

// 旧桥接（< 0.8.0）的 hello_ok 不带 bridge_version：扩展比桥接新，同样要提示重建桥接。
function normalizeVersionStatus(message) {
  const extensionVersion = chrome.runtime.getManifest().version;
  if (!message || typeof message.bridge_version !== "string") {
    return {
      match: "bridge_outdated", bridge_version: "", extension_version: extensionVersion, protocol_version: 0,
      min_extension_version: "", compatible: true, reload_advised: false,
      hint: "桥接版本过旧：运行中的桥接低于 0.8.0，不支持版本匹配。请重新编译并重启桥接："
        + "go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin。",
    };
  }
  return {
    match: message.version_match || "ok", bridge_version: message.bridge_version,
    protocol_version: message.protocol_version, min_extension_version: message.min_extension_version,
    extension_version: extensionVersion, compatible: message.compatible !== false,
    reload_advised: message.reload_advised === true, hint: message.hint || "",
  };
}

async function applyVersionStatus(message) {
  const status = normalizeVersionStatus(message);
  status.checked_at = new Date().toISOString();
  await chrome.storage.local.set({ bridge_version_status: status });
  const notice = status.match === "ok" ? "" : (NOTICE_BY_MATCH[status.match] || "版本不匹配");
  const changed = notice !== versionNotice;
  versionNotice = notice;
  updateToolbarBadge(status);
  // 匹配状态变了才重新打标，避免每次重连都向全部受管 Tab 注入一遍
  if (changed) {
    await managedLoaded;
    for (const id of managedTabs) applyBadge(id).catch(() => {});
  }
}

// 工具栏图标：不匹配时红色「!」角标 + 悬停说明；恢复后清掉。API 不可用时只靠选项页与受管 Tab 标题。
function updateToolbarBadge(status) {
  if (!chrome.action) return;
  const bad = status.match !== "ok";
  const tooltip = bad
    ? `GoWebDebugTool：${NOTICE_BY_MATCH[status.match] || "版本不匹配"}（扩展 ${status.extension_version}，桥接 ${status.bridge_version || "过旧"}）——点「选项」查看处理步骤`
    : "GoWebDebugTool：授权录制当前受管标签页（activeTab）";
  const settled = (promise) => Promise.resolve(promise).catch(() => {});
  try {
    settled(chrome.action.setBadgeText({ text: bad ? "!" : "" }));
    settled(chrome.action.setBadgeBackgroundColor({ color: "#d93025" }));
    settled(chrome.action.setTitle({ title: tooltip }));
  } catch {
    // 工具栏 API 不可用：选项页与受管 Tab 标题仍然给出提示
  }
}

// 等待导航结束：文档代次变化且 status=complete 才算新页面加载完。
// stage 用于错误页信号（"new failed" / "navigate failed" ...）。
async function waitForTab(id, timeoutMS = 30000, previous = null, navigating = false, stage = "navigation", commandID = "") {
  const duration = Math.max(1000, Math.min(timeoutMS || 30000, 3600000));
  const deadline = Date.now() + duration;
  const remainingBudget = () => Math.max(300, deadline - Date.now());
  let lastError = "";
  let lastPendingURL = "";
  let sawLoading = !!previous || !!navigating;
  let errorSince = 0;
  while (Date.now() < deadline) {
    throwIfCancelled(commandID);
    try {
      const getBudget = Math.min(5000, remainingBudget());
      const tab = await raceStep(getTab(id), getBudget, "tabs.get", commandID);
      if (tab.status === "loading") {
        sawLoading = true;
        errorSince = 0;
      }
      if (tab.status === "complete") {
        throwIfCancelled(commandID);
        let result;
        try {
          result = await raceStep(executePageDetailed(id, "page_meta"), Math.min(8000, remainingBudget()), "page_meta injection", commandID);
        } catch (error) {
          if (!isErrorPageFailure(error)) throw error;
          if (sawLoading) throw errorPageError(tab, `${stage} failed`);
          if (!errorSince) errorSince = Date.now();
          if (Date.now() - errorSince >= ERROR_PAGE_GRACE_MS) throw errorPageError(tab, `${stage} failed`);
          lastError = error.message;
          await sleep(250);
          continue;
        }
        throwIfCancelled(commandID);
        const sameDocument = previous && previous.documentID && previous.documentID === result.documentID && previous.url === result.data.url;
        if (!sameDocument) {
          // Badging is cosmetic: never fail or hang a loaded navigation just because badge injection stalls.
          let badge = null;
          try {
            badge = await withDeadline(applyBadge(id), Math.min(3000, remainingBudget()), () => deadlineError("applyBadge", 3000));
          } catch { badge = null; }
          return { page_id: pageID(tab.id), title: (badge && badge.data && badge.data.title) || tab.title || "", final_url: result.data.url, load_timeout: false };
        }
      }
    } catch (error) {
      if (error.code === 2002 && commandID && cancelledCommands.has(commandID)) throw error;
      if (error.code === CODE_NAV_FAILED) throw error;
      if (error.code === 2000 && !error.transient) throw error;
      lastError = error.message;
      lastPendingURL = (error.data && error.data.pending_url) || lastPendingURL;
    }
    await sleep(250);
  }
  throwIfCancelled(commandID);
  try {
    const tab = await withDeadline(getTab(id), 3000, () => deadlineError("tabs.get at timeout", 3000));
    const committed = !(previous && previous.url && previous.documentID && previous.url === (tab.url || ""));
    return { page_id: pageID(tab.id), title: tab.title || "", final_url: tab.url,
             load_timeout: true, committed, pending_url: lastPendingURL };
  } catch (error) {
    if (error.code !== 2000 || !error.transient) throw error;
    lastPendingURL = (error.data && error.data.pending_url) || lastPendingURL;
  }
  const failure = new Error(
    `${stage} did not commit within ${duration} ms: the tab is still loading or the site is unreachable ` +
    `(slow DNS, connection timeout): ${lastPendingURL || "unknown URL"}`);
  failure.code = 2101;
  failure.data = {
    reason: "not_committed", page_id: pageID(typeof id === "number" ? id : tabID(id)),
    timeout_ms: duration, pending_url: lastPendingURL,
  };
  throw failure;
}

// 新建标签页的导航落在错误页上时，调用方拿不到 page_id、无从关闭：由扩展直接关掉，
// 避免每失败一次就遗留一个占内存的标签页；keep_failed=true 时保留，便于人工在浏览器里查看错误页。
async function settleNewTab(id, timeoutMS, stage, keepFailed = false, commandID = "") {
  try {
    return await waitForTab(id, timeoutMS, null, true, stage, commandID);
  } catch (error) {
    if (error.code === CODE_NAV_FAILED && !keepFailed) {
      managedTabs.delete(id);
      lastUsed.delete(id);
      await chrome.tabs.remove(id).catch(() => {});
      await saveManagedTabs();
    }
    throw error;
  }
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
      // 页面尚未提交（首次导航还在解析 / 连接）属于「继续等」，不算失败
      if (error.code === 2000 && !error.transient) throw error;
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
  // 已提交的 HTTP/HTTPS 地址；首次导航尚未提交时列出目标地址（pendingUrl）。
  // 否则「还在解析 / 连接」的受管标签页在列表里不可见，调用方既无法按地址对账复用，也无从关闭
  const listedURL = (tab) => (/^https?:\/\//.test(tab.url || "") ? tab.url
    : (/^https?:\/\//.test(tab.pendingUrl || "") ? tab.pendingUrl : ""));
  const managed = tabs.filter((tab) => managedTabs.has(tab.id) && listedURL(tab));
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
      page_id: pageID(tab.id), title: tab.title || "", url: listedURL(tab),
      active: !!tab.active, window_id: tab.windowId, status: tab.status,
      managed: true, group_id: group?.group_id ?? -1,
      idle_ms: Math.max(0, Date.now() - (lastUsed.get(tab.id) || 0)), busy: busyTabs.has(pageID(tab.id)),
      group_title: group?.title || "", group_color: group?.color || "",
      // committed=false：目标地址已列出但文档尚未提交（还在加载），此时除 close 外的命令会返回 2000
      committed: /^https?:\/\//.test(tab.url || ""), pending_url: tab.pendingUrl || "",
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
// chrome.tabs.captureVisibleTab is quota-limited to 2 calls per second. A page
// that settles within one round (static content) used to fire the next segment
// capture ~150 ms after the previous one and fail the whole capture with
// "exceeds the MAX_CAPTURE_VISIBLE_TAB_CALLS_PER_SECOND quota" (2026-12-29,
// Axure prototype pages). Keep every capture at least this far apart.
const MIN_CAPTURE_INTERVAL_MS = 600;
let lastCaptureAt = 0;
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
  // Stay under captureVisibleTab's 2 calls/second quota across segments and
  // consecutive screenshots (the settle loop can return within ~120 ms).
  const wait = lastCaptureAt + MIN_CAPTURE_INTERVAL_MS - Date.now();
  if (wait > 0) await sleep(wait);
  lastCaptureAt = Date.now();
  let dataURL;
  try {
    dataURL = await chrome.tabs.captureVisibleTab(windowId, { format: "png" });
  } catch (error) {
    // Quota errors are transient: one more try after a full interval.
    if (/quota|MAX_CAPTURE_VISIBLE_TAB_CALLS_PER_SECOND/i.test(error.message || String(error))) {
      await sleep(MIN_CAPTURE_INTERVAL_MS);
      lastCaptureAt = Date.now();
      try {
        dataURL = await chrome.tabs.captureVisibleTab(windowId, { format: "png" });
      } catch (error2) {
        const wrapped = new Error(`visible tab capture failed: ${error2.message || String(error2)}`);
        wrapped.code = CODE_CAPTURE_FAILED;
        throw wrapped;
      }
    } else {
      const wrapped = new Error(`visible tab capture failed: ${error.message || String(error)}`);
      wrapped.code = CODE_CAPTURE_FAILED;
      throw wrapped;
    }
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

// look 支持的 info 清单；hello 上报给桥接做能力门禁（look:<info>），screenshot 单独判定。
const LOOK_INFOS = ["page_meta", "url", "title", "ping", "text", "dom", "elements", "attributes", "local_storage", "session_storage",
  "fetch", "fetch_chunk", "fetch_clear"];
const LOOK_INFO_SET = new Set(LOOK_INFOS);

// fetch 挑战预热（challenge_status，≥ 0.8.2）。瑞数 / nox 这类反爬对直接 fetch 返回只含 JS 挑战的小页面
// （例如 405），受管 Tab 真实导航一次才会跑挑战脚本、种下动态 cookie，之后同一 fetch 立即 200。
// 调用方用 challenge_status 列出「算挑战」的状态码：首次 fetch 拿到 HTTP 响应且状态码命中时，受管 Tab
// 导航到该地址一次（复用 navigate 的等待与超时规则），再原样重发一次 fetch。最多导航一次、重试一次，不循环。
// 导航失败不抛错：原样返回首次响应，附 warmup_navigated=false 与 warmup_error。
// status=0 是网络中断 / 超时 / 超过 max_bytes：没有 HTTP 响应，不算挑战，也不触发导航。
const WARMUP_ERROR_MAX_CHARS = 200;

function challengeStatuses(value) {
  if (!Array.isArray(value)) return null;
  const statuses = new Set(value.filter((item) => Number.isInteger(item) && item > 0));
  return statuses.size ? statuses : null;
}

function warmupErrorText(error) {
  const code = error && error.code ? `${error.code} ` : "";
  return (code + (error && error.message ? error.message : String(error))).slice(0, WARMUP_ERROR_MAX_CHARS);
}

async function fetchWithChallengeWarmup(id, params) {
  const first = await executePage(id, "fetch", params);
  const statuses = challengeStatuses(params && params.challenge_status);
  if (!statuses || !first || !Number.isInteger(first.status) || first.status <= 0 || !statuses.has(first.status)) return first;
  // 导航目标就是首次响应的地址；拿不到时按受管页当前地址解析 fetch 的相对路径
  let target = typeof first.url === "string" && /^https?:\/\//.test(first.url) ? first.url : "";
  if (!target) {
    try {
      target = new URL(String(params.url || ""), (await getTab(id)).url).href;
    } catch {
      target = "";
    }
  }
  if (!/^https?:\/\//.test(target)) {
    return { ...first, warmup_navigated: false, warmup_error: "the fetch response has no navigable HTTP/HTTPS URL" };
  }
  let navigated;
  try {
    navigated = await historyCommand({ page_id: id, params: { url: target, timeout_ms: params.timeout_ms, wait_ms: params.wait_ms } }, "navigate");
  } catch (error) {
    return { ...first, warmup_navigated: false, warmup_error: warmupErrorText(error) };
  }
  // 超时仍未提交：页面还是旧文档，重发 fetch 只会再拿到同样的挑战响应
  if (navigated && navigated.load_timeout === true && navigated.committed === false) {
    return { ...first, warmup_navigated: false, warmup_error: "navigate did not commit within the timeout" };
  }
  try {
    const second = await executePage(id, "fetch", params);
    return { ...second, warmup_navigated: true, first_status: first.status };
  } catch (error) {
    return { ...first, warmup_navigated: true, first_status: first.status, warmup_error: warmupErrorText(error) };
  }
}

async function lookPage(id, params) {
  const info = params.info;
  if (info === "screenshot") {
    if (params.activate) await activateTab(id);
    const tab = await getTab(id);
    if (!tab.active) throw new Error("screenshot requires an active tab; set params.activate=true to switch focus explicitly");
    if (fullPageRequested(params)) return captureFullPage(tab, params);
    // 与全页截图共用节流封装：连续两张可见窗口截图同样受 captureVisibleTab 2 次/秒配额限制
    const data = await captureVisiblePng(tab.windowId);
    return { mime_type: "image/png", encoding: "base64", data, url: tab.url, full_page: false };
  }
  // fetch / fetch_chunk / fetch_clear：隔离世界里的同源取数与附件下载（固定函数，不受页面 CSP 的 unsafe-eval 限制）
  if (!LOOK_INFO_SET.has(info)) throw new Error(`unsupported non-CDP inspection: ${info}`);
  // fetch 带 challenge_status 时先取一次，命中挑战状态码才导航一次并重发一次；不带时行为与之前完全一致
  if (info === "fetch") return fetchWithChallengeWarmup(id, params);
  return executePage(id, info, params);
}

// 关闭只要求「受管且仍存在」：首次导航尚未提交、停在 about:blank 或错误页的标签页同样要能关闭
async function closeManagedTab({ page_id: id }) {
  const { numericID } = await managedTab(id);
  // Drop stale pageQueues / busy markers before closing so a hung navigate cannot block or poison this tab id.
  clearPageQueueState(pageID(numericID));
  await chrome.tabs.remove(numericID);
  managedTabs.delete(numericID);
  lastUsed.delete(numericID);
  await saveManagedTabs();
  return { closed: true, page_id: id };
}

// 重载扩展本身：重新读取磁盘上的 manifest 与 Service Worker 脚本，让新版代码生效，
// 免去人工到 chrome://extensions 点「重新加载」。先把结果发回去，再执行重载。
async function reloadExtension() {
  setTimeout(() => chrome.runtime.reload(), 250);
  return { reloading: true };
}

async function detachTab({ page_id: id }) {
  const numericID = tabID(id);
  // 去标是装饰性的：页面被 JS 模态框卡住时注入不返回，不能因此拒绝 detach（把受管页交人工时正需要它）；
  // 失败只是标题前缀暂时留在页面上，下一次成功去标或关页即消失。
  let title = "";
  try {
    const result = await withDeadline(applyBadge(numericID, true), 3000, () => deadlineError("applyBadge", 3000));
    title = (result.data && result.data.title) || "";
  } catch { title = ""; }
  managedTabs.delete(numericID);
  await saveManagedTabs();
  await chrome.tabs.ungroup(numericID);
  return { detached: true, page_id: id, title };
}

async function attachTab({ page_id: id }) {
  const numericID = tabID(id);
  const tab = await chrome.tabs.get(numericID);
  if (!tab.url || !/^https?:\/\//.test(tab.url)) throw new Error("only an HTTP/HTTPS tab can be attached");
  await markManaged(numericID);
  const result = await applyBadge(numericID);
  return { attached: true, page_id: id, title: result.data.title, final_url: tab.url };
}

async function createTab({ params = {}, id: commandID }, stage) {
  const tab = await chrome.tabs.create({ url: params.url, active: params.active !== false });
  await markManaged(tab.id);
  const timeoutMS = Number(params.timeout_ms) || 30000;
  if (stage === "new") return settleNewTab(tab.id, timeoutMS, "new", params.keep_failed === true, commandID);
  // 刚创建的标签页文档尚未提交，url 可能为空，目标地址在 pendingUrl 里
  const target = tab.pendingUrl || tab.url || "";
  if (/^https?:\/\//.test(target)) return settleNewTab(tab.id, timeoutMS, "new_tab", params.keep_failed === true, commandID);
  return { page_id: pageID(tab.id), title: tab.title || "", final_url: tab.url || "about:blank", load_timeout: false };
}

async function historyCommand(command, stage) {
  const { page_id: id, params = {}, id: commandID } = command;
  throwIfCancelled(commandID);
  const timeoutBudget = Number(params.timeout_ms) || Number(params.wait_ms) || 30000;
  const previous = await documentMarker(id);
  throwIfCancelled(commandID);
  const apiBudget = Math.max(1000, Math.min(timeoutBudget, 10000));
  if (stage === "navigate") {
    await withDeadline(chrome.tabs.update(tabID(id), { url: params.url }), apiBudget, () => deadlineError("tabs.update navigate", apiBudget));
    return waitForTab(id, timeoutBudget, previous, false, "navigate", commandID);
  }
  if (stage === "back") await withDeadline(chrome.tabs.goBack(tabID(id)), apiBudget, () => deadlineError("goBack", apiBudget));
  else if (stage === "forward") await withDeadline(chrome.tabs.goForward(tabID(id)), apiBudget, () => deadlineError("goForward", apiBudget));
  else await withDeadline(chrome.tabs.reload(tabID(id), { bypassCache: !!params.bypass_cache }), apiBudget, () => deadlineError("reload", apiBudget));
  return waitForTab(id, timeoutBudget, previous, false, stage, commandID);
}

async function waitFor({ page_id: id, params = {}, id: commandID }) {
  if (params.selector || params.text || params.url_contains || params.ready_state || params.selector_visible) {
    return waitForCondition(id, { ...params, ready: params.ready || params, timeout_ms: params.timeout_ms || params.wait_ms }, false, commandID);
  }
  const waitMS = Math.max(0, Math.min(Number(params.wait_ms) || 1000, 3600000));
  await sleep(waitMS);
  return { waited_ms: waitMS };
}

// 命令分派表。键就是扩展支持的全部 action：hello 把 Object.keys(pageCommands) 作为 capabilities 上报，
// 桥接据此拒绝当前扩展不认识的命令（2105），不再把命令发过来撞「unsupported non-CDP action」。
const pageCommands = {
  list: () => listPages(),
  new: (command) => createTab(command, "new"),
  close: closeManagedTab,
  close_tab: closeManagedTab,
  close_all: () => closeAllManaged(),
  extension_reload: reloadExtension,
  detach: detachTab,
  attach: attachTab,
  activate: ({ page_id: id }) => activateTab(id),
  navigate: (command) => historyCommand(command, "navigate"),
  new_tab: (command) => createTab(command, "new_tab"),
  back: (command) => historyCommand(command, "back"),
  forward: (command) => historyCommand(command, "forward"),
  reload: (command) => historyCommand(command, "reload"),
  wait_human: ({ page_id: id, params = {}, id: commandID }) => waitForCondition(id, params, true, commandID),
  wait_for: ({ page_id: id, params = {}, id: commandID }) => waitForCondition(id, params, false, commandID),
  wait: waitFor,
  start_recording: ({ page_id: id, params = {}, id: commandID }) => startRecording(id, params, commandID),
  stop_recording: ({ page_id: id, params = {} }) => stopRecording(id, params),
  recording_status: ({ page_id: id }) => recordingStatus(id),
  look: ({ page_id: id, params = {} }) => lookPage(id, params),
  eval_js: ({ page_id: id, params = {} }) => evaluate(id, params),
  click: ({ page_id: id, params = {} }) => recordingPacedClick(id, params),
  input_text: ({ page_id: id, params = {} }) => recordingPacedInput(id, params),
  clear_input: ({ page_id: id, params = {} }) => executePage(id, "clear_input", params),
  select_option: ({ page_id: id, params = {} }) => executePage(id, "select_option", params),
  key_press: ({ page_id: id, params = {} }) => executePage(id, "key_press", params),
  scroll: ({ page_id: id, params = {} }) => executePage(id, "scroll", params),
  scroll_to: ({ page_id: id, params = {} }) => executePage(id, "scroll_to", params),
};

// 不进入页面队列的命令：全局命令（list/new/close_all/extension_reload）与单页清理命令（close/close_tab）。
// close/close_tab 必须绕过 pageQueues：前一个 navigate/eval 卡死时，清理命令若排在它后面会永远执行不到，
// 同时它们不占 busy 计数，避免排队中的 close 自己把 busy 标记一直续上导致空闲扫描永久跳过。
const GLOBAL_COMMANDS = new Set(["list", "new", "close", "close_tab", "close_all", "extension_reload"]);

// 上报给桥接的能力清单：分派表的键 + 每个 look info。record 由桥接用 start/stop_recording 组合而成，
// 依赖扩展的录制能力，所以一并上报。
function extensionCapabilities() {
  return [...Object.keys(pageCommands), "record", ...LOOK_INFOS.map((info) => `look:${info}`), "look:screenshot"];
}

async function handleCommand(command) {
  const handler = pageCommands[command.action];
  if (!handler) throw new Error(`unsupported non-CDP action: ${command.action}`);
  return handler(command);
}

// Backstop timeout for a queued page command: only used to guarantee pageQueues and busy refcounts
// are released if a handler promise never settles. Explicit-timeout commands fire after the bridge's
// own deadline (+2s) so the guard never cuts off work the bridge is still waiting for; commands whose
// budget comes from server config get a generous 5-minute backstop (close/close_tab already bypass).
// 桥接对 navigate / new / wait_for / wait_human 的预算是 timeout_ms + 18 秒（桥接 commandTimeout），
// 覆盖扩展在 timeout_ms 之外的最坏开销：navigate 的 documentMarker 4 秒 + tabs.update 最多 10 秒 +
// 收尾 tabs.get 3 秒；wait_for 被弹窗卡住时每轮 check 注入最多 15 秒。两边必须一起改。
function commandQueueGuardMS(action, params = {}) {
  const MAX_HUMAN_WAIT_MS = 3600000;
  let ms = null;
  if (action === "wait_human" || action === "wait_for" || action === "new" || action === "navigate") {
    const v = Number(params.timeout_ms);
    if (Number.isFinite(v) && v > 0) ms = v;
  } else if (action === "wait") {
    const v = Number(params.wait_ms);
    if (Number.isFinite(v) && v > 0) ms = v;
  } else if (action === "look" && params.info === "fetch") {
    const v = Number(params.timeout_ms);
    ms = Number.isFinite(v) && v > 60000 ? v : 60000;
    if (Array.isArray(params.challenge_status) && params.challenge_status.length) {
      const navV = Number(params.timeout_ms) || Number(params.wait_ms) || 30000;
      ms += Number.isFinite(navV) && navV > 0 ? navV : 30000;
    }
  }
  if (ms === null) return 300000;
  if (ms > MAX_HUMAN_WAIT_MS) ms = MAX_HUMAN_WAIT_MS;
  if (action === "wait_human" || action === "wait_for" || action === "wait" || action === "new" || action === "navigate") ms += 18000;
  return ms + 2000;
}

function dispatchCommand(command) {
  if (GLOBAL_COMMANDS.has(command.action)) return handleCommand(command);
  const key = command.page_id || "browser";
  const pid = command.page_id || "";
  const previous = pageQueues.get(key) || Promise.resolve();
  const budgetMS = commandQueueGuardMS(command.action, command.params || {});
  const run = previous.catch(() => {}).then(() => {
    throwIfCancelled(command.id);
    return handleCommand(command);
  });
  const guarded = withDeadline(run, budgetMS, () => {
    const error = new Error(`extension queue guard timed out after ${budgetMS} ms (${command.action}); releasing page queue slot`);
    error.code = 2101;
    error.data = { reason: "extension_guard_timeout", action: command.action, guard_ms: budgetMS };
    return error;
  });
  const tracked = guarded.finally(() => {
    busyRelease(pid);
    if (pageQueues.get(key) === tracked) pageQueues.delete(key);
  });
  // Prevent unhandled rejection on the internal chain when tracked is already handled by callers.
  tracked.catch(() => {});
  busyAcquire(pid);
  pageQueues.set(key, tracked);
  return tracked;
}

async function bridgeSettings() {
  const stored = await chrome.storage.local.get("bridge_url");
  bridgeURL = stored.bridge_url || DEFAULT_BRIDGE;
  return bridgeURL.replace(/\/$/, "");
}

// 每个浏览器配置文件生成一次并存在 chrome.storage.local 里；Service Worker 重启、扩展重载后保持不变。
async function loadInstanceID() {
  if (instanceID) return instanceID;
  const stored = await chrome.storage.local.get("bridge_instance_id");
  if (stored.bridge_instance_id) {
    instanceID = stored.bridge_instance_id;
    return instanceID;
  }
  const bytes = new Uint8Array(8);
  if (globalThis.crypto && globalThis.crypto.getRandomValues) {
    globalThis.crypto.getRandomValues(bytes);
  } else {
    for (let i = 0; i < bytes.length; i += 1) bytes[i] = Math.floor(Math.random() * 256);
  }
  instanceID = Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  await chrome.storage.local.set({ bridge_instance_id: instanceID });
  return instanceID;
}

// 进行中的连接尝试。connect() 在建 socket 之前要先读配置、取引导信息（两段 await），这期间 socket 还是空的：
// 冷启动时脚本顶层的 connect() 与闹钟 / onInstalled 触发的那一次重叠，各自再建一条连接。桥接只保留每个实例
// 最新的连接，被顶替的那条随即关闭——两条 hello 之间到达的命令以 2100 失败。所以同一段时刻只允许一次尝试。
let connecting = null;

async function connect() {
  if (socket && [WebSocket.CONNECTING, WebSocket.OPEN].includes(socket.readyState)) return;
  if (connecting) return connecting;
  clearTimeout(reconnectTimer);
  socketAuthenticated = false;
  connecting = openSocket();
  try {
    await connecting;
  } finally {
    connecting = null;
  }
}

async function openSocket() {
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
    const instance = await loadInstanceID();
    const ws = new WebSocket(envelope.data.ws_url);
    socket = ws;
    connectingSince = Date.now();
    // 这条连接被桥接以 hello_busy 劝退时要等多久再试；0 表示没有被劝退
    let busyRetryMS = 0;
    // 这条连接自己是否已通过桥接鉴权。全局的 socketAuthenticated 只跟着「当前连接」走：被更新的连接顶替的
    // 旧连接（桥接只保留最新的一条）晚到的 hello_ok / close 都不能改它，否则新连接会被当成未鉴权——命令结果
    // 不再回传，下一次闹钟还会把健康的连接当成失效的重连。
    let authenticated = false;
    ws.onopen = () => {
      // 版本匹配：hello 上报扩展版本、协议版本与能力清单，桥接据此判定并做命令门禁（不匹配 → 2105）
      ws.send(JSON.stringify({
        type: "hello", token: envelope.data.token, extension_id: chrome.runtime.id,
        extension_version: chrome.runtime.getManifest().version,
        protocol_version: EXTENSION_PROTOCOL_VERSION,
        capabilities: extensionCapabilities(),
        instance_id: instance, prefer: preferRequested,
      }));
      preferRequested = false;
    };
    ws.onmessage = (event) => {
      let message;
      try { message = JSON.parse(event.data); } catch { return; }
      if (message.type === "hello_busy") {
        // 另一个配置文件里的扩展实例在线：本实例退避等待，不去顶替它（在线实例消失后桥接自然放行）
        busyRetryMS = Number.isFinite(message.retry_after_ms) && message.retry_after_ms > 0
          ? message.retry_after_ms : DEFAULT_BUSY_RETRY_MS;
        if (socket === ws) {
          socket = null;
          socketAuthenticated = false;
          connectingSince = 0;
        }
        chrome.storage.local.set({
          bridge_connected: false, bridge_waiting_for: String(message.active_instance_id || ""),
        });
        scheduleReconnect(busyRetryMS);
        try { ws.close(); } catch { /* 已经关闭 */ }
        return;
      }
      if (message.type === "hello_ok") {
        authenticated = true;
        reconnectDelay = 1000;
        if (socket === ws) {
          socketAuthenticated = true;
          connectingSince = 0;
        }
        chrome.storage.local.set({ bridge_connected: true, bridge_last_error: "", bridge_waiting_for: "" });
        // 桥接带回版本匹配结果：不匹配时提示到选项页、工具栏角标与每个受管 Tab 的标题
        applyVersionStatus(message).catch(() => {});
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
        if (authenticated) ws.send(JSON.stringify({ type: "pong" }));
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
      // 只有当前连接的断开才算断线。被更新的连接顶替的旧连接随后关闭，它的 close 事件可能晚于新连接的
      // hello_ok 到达：不能在这里清掉新连接的鉴权状态，也不能再排一次重连。
      if (socket !== ws) return;
      socket = null;
      connectingSince = 0;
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

// delayMS > 0：等待这么久再试（桥接以 hello_busy 给出的 retry_after_ms），不改断线重连的退避节奏；
// 否则按断线退避（1 秒起、逐次加倍到 30 秒，连上后回到 1 秒）。
function scheduleReconnect(delayMS = 0) {
  clearTimeout(reconnectTimer);
  if (delayMS > 0) {
    reconnectTimer = setTimeout(() => connect(), delayMS + Math.floor(Math.random() * 1000));
    return;
  }
  reconnectTimer = setTimeout(() => {
    reconnectDelay = Math.min(reconnectDelay * 2, 30000);
    connect();
  }, reconnectDelay + Math.floor(Math.random() * 250));
}

// 闹钟兜底重连（每分钟一次）：连接已鉴权成功就什么都不做；socket 空或已关闭直接重连；
// 仍在 CONNECTING / 未鉴权 OPEN 的连接只有超过 STALE_CONNECTING_MS 才视为失效（关掉后重连），
// 避免把一次正常的连接尝试打断成两次。
function ensureConnected() {
  if (socket) {
    const { readyState } = socket;
    if (readyState === WebSocket.OPEN && socketAuthenticated) return;
    if ((readyState === WebSocket.OPEN || readyState === WebSocket.CONNECTING)
      && Date.now() - connectingSince < STALE_CONNECTING_MS) return;
    const dead = socket;
    socket = null;
    connectingSince = 0;
    try { dead.close(); } catch { /* 已关闭 */ }
  }
  reconnectDelay = 1000;
  connect();
}

chrome.tabs.onUpdated.addListener((id, changeInfo) => {
  if (!changeInfo.title && !changeInfo.url && changeInfo.status !== "complete") return;
  managedLoaded.then(() => {
    if (managedTabs.has(id)) applyBadge(id).catch(() => {});
  });
});
chrome.tabs.onRemoved.addListener((id) => {
  recordingTabRemoved(id);
  clearPageQueueState(pageID(id));
  managedLoaded.then(() => {
    lastUsed.delete(id);
    if (managedTabs.delete(id)) return saveManagedTabs();
    return undefined;
  });
});

if (chrome.alarms) {
  chrome.alarms.onAlarm.addListener((alarm) => {
    if (alarm.name !== IDLE_ALARM) return;
    sweepIdleTabs().catch(() => {});
    // 桥接重启 / 断线期间 Service Worker 被回收后，重连定时器已丢失，这里是唯一的兜底入口
    ensureConnected();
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

// offscreen document / Worker 回传的帧与采集状态
chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
  if (!message || !message.type) return false;
  if (message.type === "rec_frame") {
    for (const rec of recordings.values()) {
      if (rec.id === message.recordingId) {
        sendRecordingFrame(rec, message.data, message.width, message.height);
        break;
      }
    }
    return false;
  }
  if (message.type === "rec_track_ended" || message.type === "rec_error") {
    for (const rec of recordings.values()) {
      if (rec.id === message.recordingId) {
        const reason = message.type === "rec_error"
          ? `capture_error: ${message.error}`
          : "capture_ended";
        // 反爬站点常见的「挑战页跳转 / 授权失效」只应降级，不应把整段素材掐断。
        if (tryRecordingFallback(rec, reason)) break;
        endRecording(rec, reason);
        recordings.delete(rec.tabID);
        break;
      }
    }
    return false;
  }
  return false;
});

// 人工授权入口：点击扩展图标，或按快捷键（manifest.commands.arm_record，默认 Alt+Shift+R）。
// activeTab 手势是 chrome.tabCapture 的硬性前置条件；授权只对当前受管 Tab 生效。
if (chrome.action && chrome.action.onClicked) {
  chrome.action.onClicked.addListener((tab) => { armRecordingForTab(tab); });
}
if (chrome.commands && chrome.commands.onCommand) {
  chrome.commands.onCommand.addListener((command) => {
    if (command !== "arm_record") return;
    chrome.tabs.query({ active: true, currentWindow: true }).then((tabs) => {
      if (tabs.length) armRecordingForTab(tabs[0]);
    });
  });
}
chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
  if (!message || !message.type) return false;
  if (message.type === "bridge_status") {
    chrome.storage.local.get(["bridge_url", "bridge_connected", "bridge_last_error", "bridge_version_status", "bridge_waiting_for"]).then((stored) => {
      sendResponse({
        ...stored, version_status: stored.bridge_version_status || null,
        instance_id: instanceID, waiting_for: stored.bridge_waiting_for || "",
        socket_connected: !!(socket && socket.readyState === WebSocket.OPEN && socketAuthenticated),
      });
    });
    return true;
  }
  // 选项页「设为首选」：重新连接并在 hello 里带 prefer=true，桥接把本配置文件设为首选、顶替当前在线的实例
  if (message.type === "bridge_prefer") {
    preferRequested = true;
    clearTimeout(reconnectTimer);
    if (socket) socket.close();
    connect();
    sendResponse({ ok: true, instance_id: instanceID });
    return false;
  }
  if (message.type === "bridge_reconnect") {
    if (socket) socket.close();
    bridgeURL = message.bridge_url || DEFAULT_BRIDGE;
    connect();
    sendResponse({ ok: true });
    return false;
  }
  // 选项页「重新加载扩展」按钮：重新读取磁盘上的脚本后以新版本重连桥接
  if (message.type === "extension_reload") {
    reloadExtension();
    sendResponse({ reloading: true });
    return false;
  }
  // 选项页「打开 chrome://extensions」按钮：扩展页允许用 tabs API 打开 chrome:// 地址，失败时由页面提示手动输入
  if (message.type === "open_extensions_page") {
    chrome.tabs.create({ url: "chrome://extensions/" })
      .then(() => sendResponse({ opened: true }))
      .catch((error) => sendResponse({ opened: false, error: error.message || String(error) }));
    return true;
  }
  return false;
});

setInterval(() => {
  if (socket && socket.readyState === WebSocket.OPEN) chrome.runtime.getPlatformInfo(() => {});
}, 20000);

connect();
