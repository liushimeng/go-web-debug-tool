# RECORDING.md — 把网页操作录成视频（CDP / 非 CDP 插件双模式）

> 两种模式共用一套 action 名与返回结构：只换端点形状即可复用同一份客户端。
> 产物默认是 **H.264 MP4（yuv420p、+faststart）**，编码参数与 `html-video` 的
> `adapter-hyperframes` 一致（`libx264 -preset medium -crf 20` 或 `h264_videotoolbox -q:v`），
> 可直接作为出片流水线的分段素材；没有 ffmpeg 时退化为 **MJPEG AVI**（VLC/QuickTime/ffplay 可播）。

## 1. 动作一览

| action | 用途 |
| --- | --- |
| `start_recording` | 启动后台录制，立即返回 `recording_id` |
| `stop_recording` | 停止采集并合成，最多等 `wait_ms`（默认 30000，封顶 55000ms） |
| `recording_status` | 查询状态：`recording / encoding / ready / failed / idle` |
| `record` | 一次性脚本录制：`start` → 顺序执行 `steps` → `stop`，返回同 `stop_recording` |

- CDP 模式：`POST /ControlChromePage`，`{"page_id":"p_xxx","action":"record","params":{...}}`，
  结果在 `data.result` 里。
- 插件模式：`POST /v1/pages/control`，`{"page_id":"ext_123","action":"record","params":{...}}`，
  结果直接在 `data` 里。
- 返回 `state=recording/encoding` 表示还在合成：继续用 `recording_status` 轮询，直到 `ready/failed`。

### 1.1 参数（start_recording / record 共用）

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `fps` | 15 | 目标采集与输出帧率（1–60） |
| `width` / `height` | 首帧尺寸 | 输出尺寸（偶数取整）。CDP 同时用 `Emulation.setDeviceMetricsOverride` 临时改视口，停止时恢复 |
| `max_width` / `max_height` | 0=不限 | 采集限幅（CDP screencast 的 maxWidth/maxHeight；插件 Worker 画布尺寸） |
| `quality` | 80 | JPEG 采集质量 1–100 |
| `cursor` | true | 是否叠加虚拟光标与点击涟漪（只画在帧上，**不注入页面 DOM/JS**） |
| `device_scale_factor` | 1 | 仅 CDP：视口模拟的 DPR |
| `output_path` | 自动 | 输出文件**绝对路径**；缺省 `<recording_dir>/<UTC 时间戳>_<page_id>.mp4` |
| `max_duration_ms` | 600000 | 到时自动停止（1000–3600000） |
| `wait_ms` | 30000 | stop/record 等待合成的上限（封顶 55000ms；CDP 另受 action 余量约束） |
| `discard` | false | stop 时丢弃素材不产出 |
| `keep_frames` | false | 成功后保留帧目录（失败现场总是保留） |
| `encoder` | libx264 | `libx264` 或 `h264_videotoolbox`；失败自动回退 libx264 一次 |
| `crf` / `video_quality` / `threads` | 20 / 80 / 2 | 编码参数 |
| `source` | auto | 仅插件：`auto` / `tab_capture` / `visible_tab` / `synthetic`，见 §3 |
| `consent_timeout_ms` | 0 | 仅插件：等待人工授权手势的时长；0 = 不等待，直接降级或报错 |
| `wait_challenge_ms` | 0 | 双模式（≥0.9.0）：第一步前与每次 `navigate`/`reload`/`back`/`forward` 之后自动 `wait_for {challenge:true}`，最多等该毫秒数；超时只记一条 `action="wait_challenge"` 步骤，不中断录制 |
| `activate_tab` | false | 仅插件（≥0.9.0）：开始录制时把受管 Tab 切到前台并聚焦窗口 |
| `keep_foreground` | false | 仅插件（≥0.9.0）：`visible_tab` 录制中每 5 秒把受管窗口拉回前台，避免遮挡掉帧 |
| `capture_fallback` | true | 仅插件（≥0.9.0）：`tab_capture` 采集失败/授权失效时自动降级 `visible_tab` 继续录（只降级一次） |
| `punctuation_pause_ms` | 0 | 仅插件 `input_text`（≥0.9.0）：中文/英文标点后额外停顿 120–320 ms（人形节奏） |
| `steps` | — | 仅 `record`：步骤数组（见 §4） |
| `continue_on_error` | false | 某步失败后是否继续后续步骤；失败信息记在 `steps[i].error` |

### 1.2 结果字段

`recording_id, state, path, duration_ms, frames, dropped_frames, captured_fps, fps, width, height,
encoder, size_bytes, source, degraded, reason, auto_stopped, interrupted, ffmpeg_missing, warning, steps`

- `degraded=true`：实际用了降级源（插件未授权时 `auto` → `visible_tab`，≤2 fps）。
- `interrupted=true`：采集中断（页面关闭、扩展断连、授权失效、服务退出），**已录部分照常产出**。
- `ffmpeg_missing=true`：`path` 是 `.avi`，`warning` 里给出转 MP4 的命令；帧目录与 `frames.json` 保留。

## 2. CDP 模式细节

- 采集：`Page.startScreencast`（JPEG），帧 ack 一律异步发出（不在事件读循环里同步调 CDP）。
- 开始录制时会 `Page.bringToFront()` + `Emulation.setFocusEmulationEnabled(true)`：
  **后台/新开 Tab 默认不可见，Chrome 不为它们推帧**（实测不加这两步一帧都收不到），停止时恢复。
- 长脚本 `record` 的动作预算按普通动作基准与步骤等待时长累加（封顶 `max_duration_ms + 60s`），
  不会被普通 `page_timeout_seconds` 掐断；每步继承整段任务的取消信号。janitor 不回收在录页面；
  页面关闭/服务退出自动收尾。

```bash
curl -sS -X POST "$BASE/ControlChromePage" -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $TOKEN" -d '{
    "page_id":"p_8f2a3c91","action":"record","params":{
      "fps":15,"width":1280,"height":720,"output_path":"/tmp/demo.mp4","wait_ms":55000,
      "steps":[
        {"action":"input_text","params":{"selector":"#q","text":"Breeze TTS"}},
        {"action":"click","params":{"selector":"#go"}},
        {"action":"wait","params":{"duration_ms":1500}}
      ]}}'
```

## 3. 非 CDP 插件模式细节（重点）

| source | 机制 | 授权 | 帧率 |
| --- | --- | --- | --- |
| `visible_tab` | `captureVisibleTab` 循环 | 无 | **≤2 fps**（Chrome 配额 `MAX_CAPTURE_VISIBLE_TAB_CALLS_PER_SECOND=2`，只有真实用户手势才豁免）；`tab_capture` 采集失败时（`capture_fallback=true`，默认）自动降级到本行 |
| `tab_capture` | `chrome.tabCapture.getMediaStreamId` → offscreen document + Worker（`MediaStreamTrackProcessor`） | **activeTab 手势一次** | 随窗口可见性；被遮挡时约 1 fps |
| `synthetic` | Worker 画确定性测试动画 | 无 | 目标 fps；用于自检与自动化测试 |
| `auto` | 先试 `tab_capture`，未授权则降级 `visible_tab` | 同前 | 结果带 `degraded` 与 `reason` |

- **授权手势**：在受管标签页上**点击 GoWebDebugTool 扩展图标**，或按 **`Alt+Shift+R`**。
  清单已声明 `activeTab` 权限，手势只接受受管 Tab；这是 `chrome.tabCapture` 的硬性前置。
  跨源导航会让授权失效并清掉旧手势，需要重新授权（显式 `tab_capture` 返回 `2102`）。
  `consent_timeout_ms>0` 时 `start_recording` 会等人工完成手势，超时返回 `2102`
  （`data.reason="capture_consent_timeout"`）。测试环境可用 `--allowlisted-extension-id=<扩展 id>` 免除手势。
- **消费端约束（踩过的坑）**：`getUserMedia` 的 `chromeMediaSource` 必须是 **`"tab"`**
  （写 `"desktop"` 会 `AbortError: Error starting tab capture`）；帧泵放 Worker，
  后台页面的 `setInterval` 会被节流到 ~1Hz；捕获分辨率与视口比例不一致时按视口比例居中裁剪去黑边。
- **隐私**：只录受管 Tab。`visible_tab` 每次拍摄前检查 active/minimized；`tab_capture` 起流后用
  `getCapturedTabs()` 核对 tab id，不一致立即停轨失败。切走标签页不会录到别的页面。
  **自动降级只发生在受管 Tab 上**：`rec_track_ended` / `rec_error` 时若 `capture_fallback=true` 且本次
  尚未降级，桥接切到 `visible_tab` 继续收帧并置 `degraded=true`、`reason` 说明原因；不会重试别的 Tab。
- **反爬录制参数（0.9.0）**：`wait_challenge_ms` 只等待挑战页过去（标题/挑战容器判定与 `wait_for
  {challenge:true}` 同一套词表），**不绕过验证码**；`activate_tab` / `keep_foreground` 只在显式开启时
  抢焦点（默认关闭，避免打扰人工使用同一窗口）；`punctuation_pause_ms` 让逐字输入在标点后自然停顿。
  旧扩展收到这些参数会被桥接以 `2105` 拒绝（`record:anti_bot` 门禁），不会静默忽略。
- **macOS 可能需要「屏幕录制」系统权限**（TCC），由系统弹窗请求，只能人工允许。
- `input_text` 支持 `per_char_ms`（逐字输入，打字机效果）；`click` 返回 `point` 供光标叠层使用。

```bash
curl -sS -X POST "$BASE/v1/pages/control" -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $TOKEN" -d '{
    "page_id":"ext_693290908","action":"record","params":{
      "source":"tab_capture","fps":15,"output_path":"/tmp/demo.mp4","wait_ms":55000,
      "consent_timeout_ms":120000,
      "steps":[{"action":"wait","params":{"duration_ms":3000}}]}}'
```

自检（无需任何授权，验证「Worker → SW → 桥 → MP4」全链路）：

```bash
curl -sS -X POST "$BASE/v1/pages/control" -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $TOKEN" -d '{
    "page_id":"ext_693290908","action":"record","params":{
      "source":"synthetic","fps":15,"output_path":"/tmp/selftest.mp4",
      "steps":[{"action":"wait","params":{"duration_ms":2000}}]}}'
```

## 4. steps 写法

```json
{"action":"wait","params":{"duration_ms":800}}
{"action":"input_text","params":{"selector":"#q","text":"关键词","per_char_ms":80}}
{"action":"click","params":{"selector":"#go"}}
{"action":"key_press","params":{"key":"Enter"}}
{"action":"scroll","params":{"delta_y":600}}
{"action":"wait_for","params":{"ready":{"selector":"#b_results"},"timeout_ms":8000}}
{"action":"navigate","params":{"url":"https://example.com"}}
```

- `wait` 的时长字段两模式归一：`duration_ms` / `wait_ms` / `ms` 都接受；也支持把字段平铺在 step 上。
- **`wait_for`（两模式同一套条件，≥ 0.8.3）**：`{"action":"wait_for","params":{"selector":"#b_results","timeout_ms":15000}}`；
  条件可平铺或放 `ready` 子对象：`ready_state` / `url_contains` / `text` / `selector` / `selector_visible` /
  `selector_absent` / `title_contains` / `title_not_match`（正则）/ `challenge`。**`challenge:true` = 等人机挑战页过去**
  （标题不再是「Just a moment / 安全验证…」且没有 `#challenge-form`、`.geetest_panel` 等挑战容器）——反爬站点导航后
  先写一步 `{"action":"wait_for","params":{"challenge":true,"timeout_ms":15000}}`，再等业务选择器。只等待、不绕过；
  超时该步失败（`continue_on_error` 可改），画面上停在挑战页时按登录 / 验证码处理等人工。CDP 模式 0.8.3 前没有
  `wait_for`（只有 `wait`）；插件旧扩展收到新条件会被桥接以 `2105` 拒绝而不是静默跳过等待。
- 未列出的 action 原样透传到该模式既有实现（`eval_js`、`back`、`reload`、`hover`、`set_viewport`…）。
- 每步结果写入 `steps`：`{action, ok, ms, error?}`。

## 5. 生命周期与排错

| 现象 | 处理 |
| --- | --- |
| `state=recording` 一直不结束 | 用 `recording_status` 轮询；合成在后台进行，长视频要等 ffmpeg |
| 插件报 `2102` | 没完成 activeTab 手势：点扩展图标或 `Alt+Shift+R` 后重试，或改用 `source=visible_tab` |
| `AbortError: Error starting tab capture` | 采集起流失败（未授权/系统权限/平台限制）；`auto` 会自动降级 `visible_tab` |
| 帧率只有 ~1 fps | 受管窗口被遮挡或最小化；把窗口带到前台再录 |
| `2104` | 会话不存在/重复 start/合成失败/输出目录不可写；看 `reason` 与 `warning` |
| 没有 ffmpeg | 仍能拿到 `.avi`（MJPEG）；装 ffmpeg 后按 `warning` 里的命令转 MP4 |
| 页面被关/扩展断连 | 不丢素材：`interrupted=true`，已录部分照常产出 |

## 6. 安全边界

- 录制只在受管页面进行；绝不录制非受管 Tab、其它窗口或整个屏幕。
- 光标与涟漪只画在视频帧上，不注入页面 DOM、不改页面 JS 环境，对站点不可见。
- 输出只写本地磁盘（`recording_dir` 或显式 `output_path`），不上传、不联网。
- 登录、验证码、人工核验照旧等待人工，**不绕过**；授权手势只能由人完成。

## 7. 与出片流水线的关系

父仓库 `Lsm-Breeze-TTS-2` 的 `web-recording` 围栏（`docs/web-record.md`）调用本能力：
文章 JSON spec → `scripts/web_record.py` → 本接口 → MP4 → 分镜帧内嵌 `<video>` →
html-video 渲染进成片。`source=cdp_screencast` 与 `source=tab_capture` 的 MP4 参数与分镜段一致。

## 8. 测试

```bash
go test -race ./...                                        # 含 recorder 包与双模式录制用例
node --test chrome_plugin_none_cdp/tests/service_worker.test.js
GWDT_RECORD_E2E=1 go test -run TestRecordingRealChrome -v .  # 真实 Chrome（CDP 模式）
BREEZE_WEB_RECORD_E2E=1 PYTHONPATH=../src:../vendor/breeze-tts \
  ../.venv/bin/pytest -q ../tests/test_plugin_recording_e2e.py -v   # 插件真实浏览器（父仓库）
```
