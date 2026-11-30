// chrome_plugin_none_cdp — 插件选项页：仅配置本机回环桥接地址并显示连接状态。

const input = document.querySelector("#bridge-url");
const status = document.querySelector("#status");

async function refresh() {
  const stored = await chrome.storage.local.get("bridge_url");
  input.value = stored.bridge_url || "http://127.0.0.1:29100";
  chrome.runtime.sendMessage({ type: "bridge_status" }, (state) => {
    status.textContent = JSON.stringify({
      extension_id: chrome.runtime.id,
      connected: !!state?.socket_connected,
      bridge_url: state?.bridge_url || input.value,
      last_error: state?.bridge_last_error || "",
    }, null, 2);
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
refresh();
