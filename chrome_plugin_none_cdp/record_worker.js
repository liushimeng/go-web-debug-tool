// chrome_plugin_none_cdp — 帧泵：VideoFrame / 合成画面 → JPEG（base64）。
//
// 放在 Worker 里跑，避免后台页面的定时器被节流到 ~1Hz（实测）。
// 同一个文件也被 offscreen document 直接当普通脚本加载（Track 不能跨 Worker 传递时的回退路径）。

function recorderBase64(buffer) {
  const bytes = new Uint8Array(buffer);
  let text = "";
  for (let i = 0; i < bytes.length; i += 0x8000) {
    text += String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000));
  }
  return btoa(text);
}

// createFramePump 返回 {settings, stats(), stop()}；每帧通过 emit({data,width,height,seq}) 送出。
async function createFramePump(options, emit) {
  const fps = Math.max(1, Math.min(60, Number(options.fps) || 15));
  const quality = Math.max(0.1, Math.min(1, (Number(options.quality) || 80) / 100));
  const width = Math.max(16, Number(options.width) || 1280);
  const height = Math.max(16, Number(options.height) || 720);
  const interval = 1000 / fps;
  const aspect = Number(options.aspect) > 0 ? Number(options.aspect) : width / height;
  const canvas = new OffscreenCanvas(width, height);
  const ctx = canvas.getContext("2d");
  const state = { frames: 0, dropped: 0, errors: 0, running: true, startedAt: Date.now(), error: "" };

  // 居中裁剪：捕获分辨率与页面视口比例不一致（例如 6400x3600 里居中的窄页面）时去掉黑边
  const drawCover = (source, sourceWidth, sourceHeight) => {
    const sourceAspect = sourceWidth / Math.max(1, sourceHeight);
    let sx = 0, sy = 0, sw = sourceWidth, sh = sourceHeight;
    if (Math.abs(sourceAspect - aspect) > 0.005) {
      if (sourceAspect > aspect) {
        sw = Math.round(sourceHeight * aspect);
        sx = Math.round((sourceWidth - sw) / 2);
      } else {
        sh = Math.round(sourceWidth / aspect);
        sy = Math.round((sourceHeight - sh) / 2);
      }
    }
    ctx.drawImage(source, sx, sy, sw, sh, 0, 0, width, height);
  };

  const emitFrame = async () => {
    const blob = await canvas.convertToBlob({ type: "image/jpeg", quality });
    const buffer = await blob.arrayBuffer();
    state.frames += 1;
    emit({ data: recorderBase64(buffer), width, height, seq: state.frames });
  };

  if (options.kind === "tab_capture" && options.track) {
    const processor = new MediaStreamTrackProcessor({ track: options.track });
    const reader = processor.readable.getReader();
    state.pump = (async () => {
      let lastSent = 0;
      try {
        while (state.running) {
          const { value: frame, done } = await reader.read();
          if (done || !frame) break;
          const now = Date.now();
          if (now - lastSent >= interval - 2) {
            lastSent = now;
            drawCover(frame, frame.displayWidth, frame.displayHeight);
            await emitFrame();
          }
          frame.close();
        }
      } catch (error) {
        state.errors += 1;
        state.error = String(error && error.message || error);
        emit({ type: "error", error: state.error });
      }
    })();
  } else {
    // synthetic：确定性测试动画（无授权也能验证「帧→桥→MP4」全链路）
    state.pump = (async () => {
      while (state.running) {
        const began = Date.now();
        const elapsed = began - state.startedAt;
        const hue = (state.frames * 7) % 360;
        ctx.fillStyle = `hsl(${(hue + 200) % 360},45%,16%)`;
        ctx.fillRect(0, 0, width, height);
        ctx.fillStyle = `hsl(${hue},85%,55%)`;
        const size = Math.round(height / 6);
        const travel = Math.max(1, width - size);
        ctx.fillRect((state.frames * 23) % travel, Math.round(height * 0.32), size, size);
        ctx.fillStyle = "rgba(255,255,255,0.85)";
        ctx.fillRect(0, height - 26, Math.round(width * ((state.frames % 60) / 60)), 8);
        ctx.fillStyle = "#ffffff";
        ctx.font = `${Math.round(height / 12)}px sans-serif`;
        ctx.fillText(`REC ${state.frames}`, Math.round(width * 0.06), Math.round(height * 0.2));
        ctx.font = `${Math.round(height / 20)}px monospace`;
        ctx.fillText(`${elapsed} ms`, Math.round(width * 0.06), Math.round(height * 0.3));
        await emitFrame();
        const spent = Date.now() - began;
        await new Promise((resolve) => setTimeout(resolve, Math.max(0, interval - spent)));
      }
    })();
  }

  return {
    settings: { width, height, fps, kind: options.kind || "synthetic" },
    stats: () => ({
      frames: state.frames, dropped: state.dropped, errors: state.errors,
      error: state.error, duration_ms: Date.now() - state.startedAt,
    }),
    stop: () => {
      state.running = false;
      if (options.track) {
        try { options.track.stop(); } catch { /* 已停止 */ }
      }
    },
  };
}

// Worker 入口（offscreen document 也可以选择直接调用 createFramePump）
if (typeof WorkerGlobalScope !== "undefined" && self instanceof WorkerGlobalScope) {
  let pump = null;
  self.onmessage = async (event) => {
    const message = event.data || {};
    if (message.type === "start") {
      if (pump) pump.stop();
      const options = message.options || {};
      if (message.track) options.track = message.track;
      try {
        pump = await createFramePump(options, (frame) => {
          if (frame.type === "error") self.postMessage({ type: "error", error: frame.error });
          else self.postMessage({ type: "frame", data: frame.data, width: frame.width, height: frame.height, seq: frame.seq });
        });
        self.postMessage({ type: "started", settings: pump.settings });
      } catch (error) {
        self.postMessage({ type: "error", error: String(error && error.message || error) });
      }
      return;
    }
    if (message.type === "stop" && pump) {
      pump.stop();
      self.postMessage({ type: "stopped", stats: pump.stats() });
    }
  };
}
