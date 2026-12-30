// chrome_plugin_none_cdp — 网页操作录制（非 CDP）。
//
// 三种采集源：
//   tab_capture  chrome.tabCapture + offscreen document + Worker（平滑；需要 activeTab 手势）
//   visible_tab  chrome.tabs.captureVisibleTab（无手势；Chrome 配额 MAX_CAPTURE_VISIBLE_TAB_CALLS_PER_SECOND=2）
//   synthetic    Worker 画确定性测试动画（无手势；自检与自动化测试用）
//
// 隐私硬规则：只采集受管 Tab。visible_tab 每次拍摄前检查 active/minimized，
// tab_capture 起流后核对 getCapturedTabs() 的 tab id，绝不把别人的标签页录进视频。
// 本文件由 service_worker.js 通过 importScripts 载入，与其共享全局作用域。

const recordings = new Map();      // tabId -> 在录会话
const armedTabs = new Set();       // 已被人工授权（activeTab）的 tab id
const RECORDING_CONSENT_REQUIRED = "capture_consent_timeout";

function recordingForTab(tabID) {
  return recordings.get(tabID) || null;
}

function recordingError(message, code = 2104, data = null) {
  const error = new Error(message);
  error.code = code;
  if (data) error.data = data;
  return error;
}

function isCaptureConsentError(message) {
  return /Extension has not been invoked|activeTab permission|tab capture.*permission/i.test(message);
}

// ---------------------------------------------------------------------------
// 授权（activeTab）：点扩展图标或按 Alt+Shift+R，一次手势即可。
// ---------------------------------------------------------------------------

function armRecordingForTab(tab) {
  if (!tab || !tab.id || !managedTabs.has(tab.id)) return { armed: false, reason: "tab_not_managed" };
  armedTabs.add(tab.id);
  const rec = recordings.get(tab.id);
  return { armed: true, tab_id: tab.id, recording: !!rec };
}

async function waitForCaptureConsent(tabID, params, commandID) {
  if (armedTabs.has(tabID)) return true;
  const timeout = Number(params.consent_timeout_ms) || 0;
  if (timeout <= 0) return false;
  const deadline = Date.now() + Math.min(timeout, 600000);
  while (Date.now() < deadline) {
    if (armedTabs.has(tabID)) return true;
    if (commandID && cancelledCommands.has(commandID)) return false;
    await sleep(500);
  }
  return false;
}

// ---------------------------------------------------------------------------
// 帧回传
// ---------------------------------------------------------------------------

function sendRecordingMessage(message) {
  if (socket && socket.readyState === WebSocket.OPEN && socketAuthenticated) {
    socket.send(JSON.stringify(message));
    return true;
  }
  return false;
}

function sendRecordingFrame(rec, base64, width = 0, height = 0) {
  if (!base64) return;
  rec.seq += 1;
  const sent = sendRecordingMessage({
    type: "frame",
    recording_id: rec.id,
    seq: rec.seq,
    t: Date.now() - rec.startedAt,
    width,
    height,
    data: base64,
  });
  if (!sent) rec.dropped += 1;
  else rec.frames += 1;
}

function endRecording(rec, reason) {
  if (!rec || rec.ended) return;
  rec.ended = true;
  rec.running = false;
  rec.endReason = reason || "";
  sendRecordingMessage({
    type: "recording_end",
    recording_id: rec.id,
    reason: rec.endReason,
    frames: rec.frames,
    dropped: rec.dropped,
    hidden: rec.hidden || 0,
    capture_errors: rec.captureErrors || 0,
  });
}

// ---------------------------------------------------------------------------
// visible_tab：无授权，≤2 fps（Chrome 配额）
// ---------------------------------------------------------------------------

async function visibleTabLoop(rec) {
  // MAX_CAPTURE_VISIBLE_TAB_CALLS_PER_SECOND = 2（只有真实用户手势才豁免），
  // 所以周期不得小于 520ms；fps 参数再大也只能按这个节奏拍。
  const interval = Math.max(520, 1000 / Math.max(1, rec.fps || 2));
  let consecutiveErrors = 0;
  while (rec.running) {
    const begin = Date.now();
    try {
      if (rec.keepForeground && Date.now() - (rec.lastForegroundAt || 0) > 5000) {
        rec.lastForegroundAt = Date.now();
        await activateManagedTab(rec.tabID);
      }
      const tab = await chrome.tabs.get(rec.tabID);
      if (!tab.active) {
        rec.hidden += 1;
      } else {
        const win = await chrome.windows.get(tab.windowId);
        if (win.state === "minimized") {
          rec.hidden += 1;
        } else {
          const dataURL = await chrome.tabs.captureVisibleTab(tab.windowId, {
            format: "jpeg", quality: rec.quality,
          });
          const base64 = (dataURL || "").split(",", 2)[1];
          if (base64) sendRecordingFrame(rec, base64);
          consecutiveErrors = 0;
        }
      }
      touch(rec.tabID);
    } catch (error) {
      const message = String(error && error.message || error);
      if (/No tab with id/.test(message)) {
        endRecording(rec, "tab_closed");
        return;
      }
      if (!/MAX_CAPTURE_VISIBLE_TAB_CALLS_PER_SECOND/.test(message)) {
        rec.captureErrors += 1;
        consecutiveErrors += 1;
      }
      if (consecutiveErrors >= 20) {
        endRecording(rec, `capture_failed: ${message}`);
        return;
      }
    }
    await sleep(Math.max(0, interval - (Date.now() - begin)));
  }
}

// ---------------------------------------------------------------------------
// offscreen document + Worker（tab_capture / synthetic）
// ---------------------------------------------------------------------------

async function ensureRecorderOffscreen() {
  if (chrome.runtime.getContexts) {
    const contexts = await chrome.runtime.getContexts({ contextTypes: ["OFFSCREEN_DOCUMENT"] });
    if (contexts.length) return;
  } else if (chrome.offscreen.hasDocument && await chrome.offscreen.hasDocument()) {
    return;
  }
  await chrome.offscreen.createDocument({
    url: "record_offscreen.html",
    reasons: ["USER_MEDIA"],
    justification: "Record the managed tab into a video file (tab capture / self-test frames)",
  });
}

async function tryTabCaptureStream(tabID) {
  // 先直接问一次：已有的 activeTab 授权、或测试用的 --allowlisted-extension-id 都会直接成功；
  // 未授权时 Chrome 立刻报 "Extension has not been invoked ..."，再按 consent_timeout_ms 等人工手势。
  try {
    return { ok: true, streamId: await chrome.tabCapture.getMediaStreamId({ targetTabId: tabID }) };
  } catch (error) {
    return { ok: false, error: String(error && error.message || error) };
  }
}

async function startOffscreenPump(rec, params, kind) {
  await ensureRecorderOffscreen();
  const options = {
    recordingId: rec.id,
    kind,
    fps: rec.fps,
    quality: rec.quality,
    width: Number(params.max_width) || Number(params.width) || 1280,
    height: Number(params.max_height) || Number(params.height) || 720,
    aspect: Number(params.viewport_width) > 0 && Number(params.viewport_height) > 0
      ? Number(params.viewport_width) / Number(params.viewport_height) : 0,
    cursor: rec.cursor,
  };
  if (kind === "tab_capture") {
    // 必须是 chromeMediaSource:"tab"；写成 "desktop" 会 AbortError: Error starting tab capture。
    options.streamId = rec.streamId || await chrome.tabCapture.getMediaStreamId({ targetTabId: rec.tabID });
  }
  const reply = await chrome.runtime.sendMessage({ type: "rec_start", options });
  if (!reply || !reply.ok) {
    throw recordingError(`offscreen recorder failed to start: ${(reply && reply.error) || "no response from offscreen document"}`);
  }
  rec.offscreen = true;
  rec.settings = reply.settings || null;
  if (kind === "tab_capture" && chrome.tabCapture.getCapturedTabs) {
    try {
      const captured = await chrome.tabCapture.getCapturedTabs();
      const mine = captured.find((item) => item.tabId === rec.tabID);
      if (!mine) {
        await stopOffscreenPump(rec);
        throw recordingError("tab capture did not bind to the managed tab; refusing to record another tab");
      }
    } catch (error) {
      if (error.code) throw error;
      // getCapturedTabs 不可用时只依赖 targetTabId 语义，不额外拦截
    }
  }
}

async function stopOffscreenPump(rec) {
  try {
    const reply = await chrome.runtime.sendMessage({ type: "rec_stop", recordingId: rec.id });
    return reply || {};
  } catch (error) {
    return { error: String(error && error.message || error) };
  }
}

// ---------------------------------------------------------------------------
// start / stop / status
// ---------------------------------------------------------------------------

async function activateManagedTab(tabID) {
  // 录制要求页面可见：可见窗口采集在非 active 标签页上不拍，tab_capture 被遮挡时约 1 fps。
  // 受管 Tab 本来就是「录制用」的页面，开始时主动带到前台。
  try {
    const tab = await chrome.tabs.get(tabID);
    await chrome.tabs.update(tabID, { active: true });
    await chrome.windows.update(tab.windowId, { focused: true });
    return true;
  } catch {
    return false;
  }
}

async function startRecording(id, params, commandID) {
  const tab = await getTab(id);
  // 默认不抢焦点：插件模式也可能在人工正在使用的窗口里录制；由调用方显式打开。
  if (params.activate_tab === true) await activateManagedTab(tab.id);
  if (recordings.has(tab.id)) {
    throw recordingError("a recording is already running for this tab");
  }
  const requested = params.source || "auto";
  if (!["auto", "tab_capture", "visible_tab", "synthetic"].includes(requested)) {
    throw recordingError(`unknown recording source: ${requested}`, 1001);
  }
  const rec = {
    id: params.recording_id || `rec_${Date.now().toString(36)}_${tab.id}`,
    tabID: tab.id,
    fps: Number(params.fps) || 15,
    quality: Math.max(1, Math.min(100, Number(params.quality) || 80)),
    cursor: params.cursor !== false,
    startedAt: Date.now(),
    running: true,
    seq: 0, frames: 0, dropped: 0, hidden: 0, captureErrors: 0,
    degraded: false, reason: "",
    // 反爬友好参数：采集链路失效时自动降级；窗口被切走后按 keep_foreground 拉回前台。
    captureFallback: params.capture_fallback !== false,
    keepForeground: params.keep_foreground === true,
    fallbackUsed: false,
    lastForegroundAt: 0,
  };
  let source = requested;
  if (requested === "auto" || requested === "tab_capture") {
    let armed = armedTabs.has(tab.id);
    if (!armed) {
      const probe = await tryTabCaptureStream(tab.id);
      if (probe.ok) {
        armed = true;
        rec.streamId = probe.streamId;
      }
    }
    if (!armed) armed = await waitForCaptureConsent(tab.id, params, commandID);
    if (armed) {
      source = "tab_capture";
    } else if (requested === "tab_capture") {
      throw recordingError(
        "tab capture needs a one-time user gesture on the managed tab: click the GoWebDebugTool extension icon "
        + "or press Alt+Shift+R, then start recording again (set consent_timeout_ms to wait for the gesture)",
        2102, { reason: RECORDING_CONSENT_REQUIRED, consent: "required" });
    } else {
      source = "visible_tab";
      rec.degraded = true;
      rec.reason = "no activeTab grant: falling back to captureVisibleTab at <=2 fps";
    }
  }
  rec.source = source;
  try {
    const geometry = await executePage(tab.id, "page_geometry", {});
    rec.viewportWidth = Number(geometry.viewport_width) || 0;
    rec.viewportHeight = Number(geometry.viewport_height) || 0;
  } catch { /* 视口缺失时坐标按帧像素解释 */ }
  recordings.set(tab.id, rec);
  try {
    if (source === "visible_tab") {
      visibleTabLoop(rec);
    } else {
      await startOffscreenPump(rec, params, source);
    }
  } catch (error) {
    // 跨源导航会让 activeTab 授权失效：清掉旧手势，下一次必须重新授权。
    const consentFailed = isCaptureConsentError(String(error && error.message || error));
    if (consentFailed) armedTabs.delete(tab.id);
    if (requested === "auto") {
      // 起流失败（未授权、系统权限缺失、平台不支持）→ 降级，不阻断调用方
      rec.source = "visible_tab";
      rec.degraded = true;
      rec.reason = `${error.message || error}; falling back to captureVisibleTab at <=2 fps`;
      visibleTabLoop(rec);
    } else if (consentFailed) {
      recordings.delete(tab.id);
      throw recordingError(
        "tab capture consent is no longer valid for this tab: click the GoWebDebugTool extension icon "
        + "or press Alt+Shift+R again, then retry",
        2102, { reason: RECORDING_CONSENT_REQUIRED, consent: "required" });
    } else {
      recordings.delete(tab.id);
      throw error;
    }
  }
  return {
    recording_id: rec.id, state: "recording", source: rec.source,
    degraded: rec.degraded, reason: rec.reason, fps: rec.fps, settings: rec.settings,
    viewport_width: rec.viewportWidth || 0, viewport_height: rec.viewportHeight || 0,
  };
}

async function stopRecording(id, params) {
  const tabID = tabIDFromPageID(id);
  const rec = recordings.get(tabID);
  if (!rec) throw recordingError("no recording for this tab");
  rec.running = false;
  let stats = {};
  if (rec.offscreen) stats = await stopOffscreenPump(rec);
  rec.lastStats = stats;
  endRecording(rec, params.discard ? "discarded" : "");
  recordings.delete(tabID);
  if (![...recordings.values()].some((item) => item.offscreen)) {
    // 没有别的在录会话时关掉 offscreen 文档，释放相机/采集资源
    try { await chrome.offscreen.closeDocument(); } catch { /* 文档不存在时忽略 */ }
  }
  return {
    recording_id: rec.id, source: rec.source, degraded: rec.degraded, reason: rec.reason,
    frames: rec.frames, dropped: rec.dropped, hidden: rec.hidden,
    capture_errors: rec.captureErrors, duration_ms: Date.now() - rec.startedAt,
    offscreen: stats,
  };
}

// tab_capture 失效（跨源导航后 activeTab 授权丢失、offscreen/Worker 异常、轨道结束）时，
// 自动切到 captureVisibleTab 继续录；只降级一次，视频不中断。
async function tryRecordingFallback(rec, reason) {
  if (!rec || !rec.running || rec.fallbackUsed) return false;
  if (rec.source !== "tab_capture" || rec.captureFallback === false) return false;
  rec.fallbackUsed = true;
  try {
    await stopOffscreenPump(rec);
  } catch { /* 停止失败也要继续降级 */ }
  rec.offscreen = false;
  rec.source = "visible_tab";
  rec.degraded = true;
  rec.reason = `${reason}; switched to captureVisibleTab at <=2 fps`;
  rec.lastForegroundAt = 0;
  visibleTabLoop(rec);
  return true;
}

async function recordingStatus(id) {
  const tabID = tabIDFromPageID(id);
  const rec = recordings.get(tabID);
  return {
    recording: !!rec,
    recording_id: rec ? rec.id : "",
    source: rec ? rec.source : "",
    degraded: rec ? rec.degraded : false,
    frames: rec ? rec.frames : 0,
    dropped: rec ? rec.dropped : 0,
    armed: armedTabs.has(tabID),
    consent: armedTabs.has(tabID) ? "granted" : "required",
    duration_ms: rec ? Date.now() - rec.startedAt : 0,
  };
}

function tabIDFromPageID(id) {
  return Number(/^ext_(\d+)$/.exec(id || "")?.[1]);
}

// 受管 Tab 被关闭时，录制必须收尾（桥会据 recording_end 合成已收帧）
function recordingTabRemoved(tabID) {
  const rec = recordings.get(tabID);
  if (rec) {
    endRecording(rec, "tab_closed");
    recordings.delete(tabID);
  }
  armedTabs.delete(tabID);
}

// 光标事件：动作坐标经桥转给 Go 录制器，叠层画在帧上，不注入页面
function sendCursor(rec, kind, point) {
  if (!rec || !rec.cursor || !point) return;
  sendRecordingMessage({ type: "cursor", recording_id: rec.id, kind, x: point.x, y: point.y });
}

async function recordingPacedClick(id, params) {
  const tabID = tabIDFromPageID(id);
  const rec = recordings.get(tabID);
  if (!rec || !rec.cursor) return executePage(id, "click", params);
  const located = await executePage(id, "click_point", params);
  if (located && located.point) {
    sendCursor(rec, "move", located.point);
    await sleep(350);
  }
  const result = await executePage(id, "click", params);
  sendCursor(rec, "ripple", (result && result.point) || (located && located.point));
  return result;
}

async function recordingPacedInput(id, params) {
  const tabID = tabIDFromPageID(id);
  const rec = recordings.get(tabID);
  if (rec && rec.cursor) {
    const located = await executePage(id, "click_point", params).catch(() => null);
    if (located && located.point) {
      sendCursor(rec, "move", located.point);
      await sleep(350);
    }
  }
  return executePage(id, "input_text", params);
}
