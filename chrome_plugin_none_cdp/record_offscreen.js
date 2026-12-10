// chrome_plugin_none_cdp — offscreen document：持有采集流与 Worker。
// 只处理 Service Worker 经 chrome.runtime.sendMessage 发来的 rec_start / rec_stop。
// 产出的帧通过 rec_frame 回传给 Service Worker，再由它经桥发送给 Go 录制器。

let recorderSession = null;

async function startRecorderSession(options) {
  if (recorderSession && recorderSession.recordingId === options.recordingId) {
    return { ok: true, reused: true, settings: recorderSession.settings };
  }
  if (recorderSession) await stopRecorderSession(recorderSession.recordingId);
  const state = { recordingId: options.recordingId, frames: 0, errors: [], startedAt: Date.now() };
  if (options.kind === "tab_capture") {
    // chromeMediaSource 必须是 "tab"（写 "desktop" 会 AbortError: Error starting tab capture）
    state.stream = await navigator.mediaDevices.getUserMedia({
      audio: false,
      video: {
        mandatory: {
          chromeMediaSource: "tab",
          chromeMediaSourceId: options.streamId,
          maxWidth: Math.max(16, options.width || 1280),
          maxHeight: Math.max(16, options.height || 720),
          maxFrameRate: Math.max(1, Math.min(60, options.fps || 30)),
        },
      },
    });
    state.track = state.stream.getVideoTracks()[0];
    state.settings = state.track.getSettings();
    state.track.onended = () => {
      chrome.runtime.sendMessage({ type: "rec_track_ended", recordingId: state.recordingId }).catch(() => {});
    };
  }

  const emit = (frame) => {
    if (frame.type === "error") {
      state.errors.push(frame.error);
      chrome.runtime.sendMessage({ type: "rec_error", recordingId: state.recordingId, error: frame.error }).catch(() => {});
      return;
    }
    state.frames += 1;
    chrome.runtime.sendMessage({
      type: "rec_frame", recordingId: state.recordingId,
      data: frame.data, width: frame.width, height: frame.height, seq: frame.seq,
    }).catch(() => {});
  };

  // 首选 Worker：后台页面的 setInterval 会被 Chrome 节流到 ~1Hz，Worker 不受这个限制
  let workerStarted = false;
  try {
    state.worker = new Worker(chrome.runtime.getURL("record_worker.js"));
    state.worker.onmessage = (event) => {
      const message = event.data || {};
      if (message.type === "frame") emit(message);
      else if (message.type === "error") emit(message);
      else if (message.type === "started") state.settings = Object.assign(state.settings || {}, message.settings);
    };
    state.worker.onerror = (event) => {
      state.errors.push(String(event.message || event));
    };
    const payload = { type: "start", options };
    if (state.track) {
      // MediaStreamTrack 可跨 Worker 传递（Chrome ≥94）；失败则退回本页泵帧
      state.worker.postMessage({ ...payload, track: state.track }, [state.track]);
    } else {
      state.worker.postMessage(payload);
    }
    workerStarted = true;
  } catch (error) {
    state.errors.push(`worker unavailable: ${error && error.message || error}`);
  }
  if (!workerStarted) {
    const options2 = Object.assign({}, options, state.track ? { track: state.track } : {});
    state.pump = await createFramePump(options2, emit);
    state.settings = Object.assign(state.settings || {}, state.pump.settings);
  }
  recorderSession = state;
  return { ok: true, settings: state.settings || null };
}

async function stopRecorderSession(recordingId) {
  const state = recorderSession;
  if (!state || state.recordingId !== recordingId) return { stopped: false, frames: 0 };
  recorderSession = null;
  if (state.worker) {
    try { state.worker.postMessage({ type: "stop" }); } catch { /* worker 已退出 */ }
    state.worker.terminate();
  }
  if (state.pump) state.pump.stop();
  if (state.stream) state.stream.getTracks().forEach((track) => track.stop());
  return { stopped: true, frames: state.frames, errors: state.errors, duration_ms: Date.now() - state.startedAt };
}

chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
  if (!message || !message.type) return false;
  if (message.type === "rec_start") {
    startRecorderSession(message.options || {})
      .then(sendResponse)
      .catch((error) => sendResponse({ ok: false, error: String(error && error.message || error) }));
    return true;
  }
  if (message.type === "rec_stop") {
    stopRecorderSession(message.recordingId).then(sendResponse);
    return true;
  }
  if (message.type === "rec_stats") {
    sendResponse({ active: !!recorderSession, frames: recorderSession ? recorderSession.frames : 0 });
    return false;
  }
  return false;
});
