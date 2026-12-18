// chrome_plugin_none_cdp — 插件选项页：配置本机回环桥接地址、显示连接状态，并在桥接 / 扩展版本不匹配时
// 给出醒目提示与处理步骤（数据来自 Service Worker 写入 chrome.storage.local 的 bridge_version_status）。

const input = document.querySelector("#bridge-url");
const status = document.querySelector("#status");
const banner = document.querySelector("#version-banner");
const headline = document.querySelector("#version-headline");
const hint = document.querySelector("#version-hint");
const steps = document.querySelector("#version-steps");
const extensionVersion = chrome.runtime.getManifest().version;
// EXTENSION_PROTOCOL_VERSION 来自 version.js（与 Service Worker 共用同一份协议常量）
const EXTENSION_PROTOCOL = typeof EXTENSION_PROTOCOL_VERSION === "number" ? EXTENSION_PROTOCOL_VERSION : "（未知）";

// 按匹配结果给出人工处理步骤（与桥接诊断页一致）
const STEPS = {
  extension_outdated: [
    "桥接会自动让扩展重载一次（重新读取磁盘上的脚本），稍等几秒后点「刷新状态」。",
    "仍不一致：点下方「打开 chrome://extensions」，开启开发者模式，找到「GoWebDebugTool Non-CDP Bridge」点「重新加载」。",
    "磁盘源码还没有更新：git pull 后重复上一步。",
  ],
  extension_too_old: [
    "点下方「打开 chrome://extensions」，开启开发者模式。",
    "找到「GoWebDebugTool Non-CDP Bridge」点「重新加载」。",
    "仍提示过旧：先「移除」，再「加载已解压的扩展程序」，选择仓库里的 chrome_plugin_none_cdp 目录。",
  ],
  bridge_outdated: [
    "重新编译桥接：go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin。",
    "重启桥接进程；共享桥接重启前先查 /v1/pages/list，确认没有别的会话在用。",
    "MCP 二进制（gowebplugin -mcp）也要替换，并重启 Agent / MCP 客户端。",
  ],
  protocol_mismatch: [
    "把扩展与桥接更新到同一版本：git pull。",
    "重载扩展（chrome://extensions），重建并重启桥接。",
  ],
  unknown: ["在 chrome://extensions 重新加载扩展；仍不行就移除后重新「加载已解压的扩展程序」。"],
};
const HEADLINES = {
  extension_outdated: `⚠️ Chrome 插件版本过旧：扩展 ${extensionVersion} 低于桥接`,
  extension_too_old: `⛔ Chrome 插件版本过旧：扩展 ${extensionVersion} 低于桥接要求的最低版本`,
  bridge_outdated: `⚠️ 桥接版本过旧：扩展 ${extensionVersion} 比桥接新`,
  protocol_mismatch: "⛔ 协议版本不一致：扩展与桥接的协议版本不同",
  unknown: "⛔ 扩展未上报版本（过旧）",
};
const LEVELS = { extension_outdated: "warn", extension_too_old: "err", bridge_outdated: "warn", protocol_mismatch: "err", unknown: "err" };

function renderVersion(versionStatus) {
  const match = versionStatus && versionStatus.match ? versionStatus.match : "";
  banner.className = LEVELS[match] || "ok";
  if (!LEVELS[match]) {
    banner.style.display = "none";
  } else {
    banner.style.display = "block";
  }
  headline.textContent = HEADLINES[match] || "";
  hint.textContent = (versionStatus && versionStatus.hint) || "";
  steps.replaceChildren(...(STEPS[match] || []).map((text) => {
    const item = document.createElement("li");
    item.textContent = text;
    return item;
  }));
  document.querySelector("#v-extension").textContent = extensionVersion;
  document.querySelector("#v-bridge").textContent = (versionStatus && versionStatus.bridge_version) || "（桥接未上报，低于 0.8.0）";
  const protocol = versionStatus && versionStatus.protocol_version ? versionStatus.protocol_version : "（未上报）";
  document.querySelector("#v-protocol").textContent = `${EXTENSION_PROTOCOL} / ${protocol}`;
  document.querySelector("#v-min").textContent = (versionStatus && versionStatus.min_extension_version) || "—";
  document.querySelector("#v-match").textContent = match ? `${match}（compatible=${versionStatus.compatible !== false}）` : "尚未连接桥接，无法判定";
  const page = document.querySelector("#v-status-page");
  const statusPage = `${input.value.replace(/\/$/, "")}/`;
  page.textContent = statusPage;
  page.href = statusPage;
}

async function refresh() {
  const stored = await chrome.storage.local.get("bridge_url");
  input.value = stored.bridge_url || "http://127.0.0.1:29100";
  chrome.runtime.sendMessage({ type: "bridge_status" }, (state) => {
    status.textContent = JSON.stringify({
      extension_id: chrome.runtime.id,
      extension_version: extensionVersion,
      connected: !!state?.socket_connected,
      bridge_url: state?.bridge_url || input.value,
      version_match: state?.version_status?.match || "",
      last_error: state?.bridge_last_error || "",
      instance_id: state?.instance_id || "",
      waiting_for: state?.waiting_for ? `等待中：另一配置文件的实例 ${state.waiting_for} 正在使用桥接` : "",
    }, null, 2);
    renderVersion(state?.version_status || (state && state.bridge_version_status) || null);
  });
}

document.querySelector("#save").addEventListener("click", async () => {
  let parsed;
  try {
    parsed = new URL(input.value);
    if (parsed.protocol !== "http:" || !["127.0.0.1", "localhost", "[::1]"].includes(parsed.hostname)) {
      throw new Error("only a local HTTP bridge is allowed");
    }
  } catch (error) {
    status.textContent = `地址无效：${error.message}`;
    return;
  }
  const bridgeURL = parsed.origin;
  await chrome.storage.local.set({ bridge_url: bridgeURL });
  chrome.runtime.sendMessage({ type: "bridge_reconnect", bridge_url: bridgeURL }, refresh);
});

document.querySelector("#refresh").addEventListener("click", refresh);
// 多实例：让本配置文件成为桥接的首选实例，顶替当前在线的其它配置文件
document.querySelector("#prefer").addEventListener("click", () => {
  chrome.runtime.sendMessage({ type: "bridge_prefer" }, refresh);
});
document.querySelector("#reload-extension").addEventListener("click", () => {
  if (!confirm("重新加载扩展会中断在途命令（2100），受管标签页保留。继续？")) return;
  chrome.runtime.sendMessage({ type: "extension_reload" }, (reply) => {
    status.textContent = reply && reply.reloading ? "正在重新加载扩展…" : (reply ? JSON.stringify(reply) : "Service Worker 未响应");
  });
});
document.querySelector("#open-extensions").addEventListener("click", () => {
  chrome.runtime.sendMessage({ type: "open_extensions_page" }, (reply) => {
    if (!reply || !reply.opened) {
      status.textContent = `无法自动打开，请在地址栏输入 chrome://extensions${reply && reply.error ? `（${reply.error}）` : ""}`;
    }
  });
});

// Service Worker 在每次连上桥接后写入 bridge_version_status；监听变化让横幅实时更新
if (chrome.storage.onChanged) {
  chrome.storage.onChanged.addListener((changes, area) => {
    if (area !== "local") return;
    if (changes.bridge_version_status) renderVersion(changes.bridge_version_status.newValue);
    // 上线或被劝退等待：连接状态随之刷新
    if (changes.bridge_connected || changes.bridge_waiting_for) refresh();
  });
}
refresh();
