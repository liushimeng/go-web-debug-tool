// chrome_plugin_none_cdp — 由 Service Worker 通过 chrome.scripting.executeScript 序列化注入。
// 本函数必须保持自包含：无法引用 Service Worker 的导入或闭包变量。
// badge 操作负责 GoWebDebugTool 标题前缀、favicon 与受管文档内的标题监听。
// This function is serialized by chrome.scripting.executeScript. It must remain
// self-contained: imports and variables from the Service Worker are unavailable.
async function pageOperation(request) {
  const { op, params = {} } = request;
  const maxInt = (value, fallback, maximum) => {
    const parsed = Number(value);
    return Number.isFinite(parsed) && parsed >= 0 ? Math.min(Math.floor(parsed), maximum) : fallback;
  };
  const visible = (element) => {
    if (!(element instanceof Element)) return false;
    const style = getComputedStyle(element);
    const rect = element.getBoundingClientRect();
    return style.display !== "none" && style.visibility !== "hidden" && rect.width > 0 && rect.height > 0;
  };
  const queryAll = (selector, limit = 10000) => {
    if (!selector || typeof selector !== "string") throw new Error("selector is required");
    const results = [];
    const roots = [document];
    const visited = new Set();
    while (roots.length && results.length < limit) {
      const root = roots.shift();
      if (!root || visited.has(root)) continue;
      visited.add(root);
      for (const element of root.querySelectorAll(selector)) {
        results.push(element);
        if (results.length >= limit) break;
      }
      for (const element of root.querySelectorAll("*")) {
        if (element.shadowRoot && !visited.has(element.shadowRoot)) roots.push(element.shadowRoot);
      }
    }
    return results;
  };
  const locate = (options = {}) => {
    const matches = queryAll(options.selector);
    const index = options.index === undefined ? 0 : Number(options.index);
    if (!Number.isInteger(index) || index < 0 || index >= matches.length) {
      throw new Error(`element index ${options.index ?? 0} is out of range for ${options.selector}; matches=${matches.length}`);
    }
    return matches[index];
  };
  const event = (type, options = {}) => new Event(type, { bubbles: true, cancelable: true, ...options });
  const inputEvent = (type, value, inputType) => new InputEvent(type, { bubbles: true, cancelable: type === "beforeinput", data: value, inputType });
  const setValue = (element, value) => {
    element.scrollIntoView({ block: "center", inline: "center", behavior: "instant" });
    element.focus();
    const inputType = value ? "insertText" : "deleteContentBackward";
    element.dispatchEvent(inputEvent("beforeinput", value, inputType));
    if (element.isContentEditable) {
      element.textContent = value;
    } else if (element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement) {
      const prototype = element instanceof HTMLInputElement ? HTMLInputElement.prototype : HTMLTextAreaElement.prototype;
      const descriptor = Object.getOwnPropertyDescriptor(prototype, "value");
      if (descriptor && descriptor.set) descriptor.set.call(element, value);
      else element.value = value;
    } else {
      throw new Error("input_text requires an input, textarea or contenteditable element");
    }
    element.dispatchEvent(inputEvent("input", value, inputType));
    element.dispatchEvent(event("change"));
  };
  const elementData = (element, options) => {
    const maxChars = maxInt(options.max_chars, 20000, 200000);
    const attributes = {};
    for (const attribute of element.attributes || []) attributes[attribute.name] = attribute.value;
    const rect = element.getBoundingClientRect();
    const text = element.innerText ?? element.textContent ?? "";
    const html = element.outerHTML || "";
    const data = {
      tag: element.tagName.toLowerCase(),
      text: text.slice(0, maxChars),
      text_truncated: text.length > maxChars,
      attributes,
      value: "value" in element ? element.value : undefined,
      href: element.href || undefined,
      visible: visible(element),
      rect: { x: rect.x, y: rect.y, width: rect.width, height: rect.height },
    };
    if (options.outer_html) {
      data.outer_html = html.slice(0, maxChars);
      data.html_truncated = html.length > maxChars;
    }
    return data;
  };
  // CHALLENGE_TITLE / CHALLENGE_SELECTOR 与根工程 chrome_wait_for.go 的 waitChallengeTitleRE /
  // waitChallengeSelector 逐字一致（两侧测试断言）：challenge:true = 标题不像人机挑战页、
  // 页面里没有挑战容器、且已有 body。反爬站导航后先落在挑战页，等它过去再找业务选择器。
  const CHALLENGE_TITLE = /(?:just a moment|attention required|security check|access denied|verifying|checking your browser|unusual traffic|安全验证|访问验证|请完成验证|输入验证码|验证失败|人机验证|滑块验证|验证码|滑动验证)/i;
  const CHALLENGE_SELECTOR = "#challenge-form,#cf-challenge-running,.nc_wrapper,#captcha,.geetest_panel,.geetest_holder,#verify-form,.captcha-container";
  const check = (condition = {}) => {
    const failures = [];
    const title = document.title || "";
    if (condition.ready_state && document.readyState !== condition.ready_state) {
      failures.push(`ready_state=${document.readyState}`);
    }
    if (condition.url_contains && !location.href.includes(condition.url_contains)) {
      failures.push(`url=${location.href}`);
    }
    if (condition.text && !(document.body?.innerText || "").includes(condition.text)) {
      failures.push("required text is absent");
    }
    if (condition.selector && queryAll(condition.selector).length === 0) {
      failures.push(`selector not found: ${condition.selector}`);
    }
    if (condition.selector_visible && !queryAll(condition.selector_visible).some(visible)) {
      failures.push(`visible selector not found: ${condition.selector_visible}`);
    }
    if (condition.selector_absent && queryAll(condition.selector_absent).length > 0) {
      failures.push(`selector still present: ${condition.selector_absent}`);
    }
    if (condition.title_contains && !title.includes(condition.title_contains)) {
      failures.push(`title=${title}`);
    }
    if (condition.title_not_match) {
      try {
        if (new RegExp(condition.title_not_match, "i").test(title)) failures.push(`title=${title}`);
      } catch (_) {
        failures.push("title_not_match regex invalid");
      }
    }
    if (condition.challenge) {
      if (CHALLENGE_TITLE.test(title)) failures.push(`challenge_title=${title}`);
      if (queryAll(CHALLENGE_SELECTOR).length > 0) failures.push("challenge_selector present");
      if (!document.body) failures.push("no_body");
    }
    return { matched: failures.length === 0, failures, url: location.href, title, ready_state: document.readyState };
  };

  switch (op) {
    case "badge": {
      // 受管标识：标题前缀 + favicon。params.notice 非空时（桥接与扩展版本不匹配）前缀变成
      // 「GoWebDebugTool ⚠<notice> | 」、图标换成橙色「!」，让每个受管 Tab 都能看到提示。
      const basePrefix = "GoWebDebugTool";
      const separator = " | ";
      const notice = typeof params.notice === "string" ? params.notice.replace(/[|\r\n]/g, " ").trim().slice(0, 40) : "";
      const prefix = notice ? `${basePrefix} ⚠${notice}${separator}` : `${basePrefix}${separator}`;
      // 兼容历史前缀（无提示）与带提示的前缀，detach / 恢复时都能把前缀整体剥掉
      const prefixPattern = new RegExp(`^${basePrefix}(?: ⚠[^|]*)? \\| `);
      const iconSelector = 'link[data-gowebdebugtool-icon="1"]';
      const iconSVG = (fill, glyph) => "data:image/svg+xml," + encodeURIComponent(
        `<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64" viewBox="0 0 64 64"><rect width="64" height="64" rx="14" fill="${fill}"/>`
        + `<text x="32" y="45" text-anchor="middle" font-family="Arial,sans-serif" font-size="42" font-weight="700" fill="#fff">${glyph}</text></svg>`);
      const iconHref = notice ? iconSVG("#d46b08", "!") : iconSVG("#d4380d", "G");
      if (params.remove) {
        const controller = window.__gwdtBadgeController;
        if (controller) controller.disconnect();
        delete window.__gwdtBadgeController;
        document.title = document.title.replace(prefixPattern, "");
        document.querySelector(iconSelector)?.remove();
        return { title: document.title, managed: false, observing: false };
      }
      const apply = () => {
        let titleElement = document.querySelector("title");
        if (!titleElement) {
          titleElement = document.createElement("title");
          (document.head || document.documentElement).appendChild(titleElement);
        }
        const current = titleElement.textContent || "";
        const bare = current.replace(prefixPattern, "");
        // 只在内容真的变化时写回，避免 MutationObserver 自激
        if (current !== prefix + bare) titleElement.textContent = prefix + bare;
        let icon = document.querySelector(iconSelector);
        if (!icon) {
          icon = document.createElement("link");
          icon.setAttribute("data-gowebdebugtool-icon", "1");
          icon.rel = "icon";
          (document.head || document.documentElement).appendChild(icon);
        }
        if (icon.href !== iconHref) icon.href = iconHref;
      };
      apply();
      if (!window.__gwdtBadgeController) {
        const observer = new MutationObserver(apply);
        observer.observe(document.head || document.documentElement, { childList: true, subtree: true, characterData: true });
        window.__gwdtBadgeController = observer;
      }
      return { title: document.title, managed: true, observing: true, icon: document.querySelector(iconSelector).href };
    }
    case "check":
      return check(params.ready || params);
    case "page_meta":
      return {
        url: location.href,
        title: document.title,
        ready_state: document.readyState,
        user_agent: navigator.userAgent,
        webdriver: navigator.webdriver,
        viewport: { width: innerWidth, height: innerHeight, scroll_x: scrollX, scroll_y: scrollY },
        text_preview: (document.body?.innerText || "").slice(0, maxInt(params.max_chars, 1000, 10000)),
      };
    case "page_geometry": {
      // Layout facts used by the full-page screenshot stitcher: total content
      // height, viewport size, scroll offset and device pixel ratio.
      const root = document.documentElement;
      const bodyHeight = document.body ? document.body.scrollHeight : 0;
      const scrollHeight = Math.max(root ? root.scrollHeight : 0, bodyHeight);
      let pendingImages = 0;
      const images = document.images ? Array.from(document.images) : [];
      for (const image of images) {
        if (image.complete) continue;
        const rect = image.getBoundingClientRect();
        // Only images inside the viewport matter: lazy images far below the fold
        // are expected to stay incomplete until the page is scrolled to them.
        if (rect.bottom > 0 && rect.top < innerHeight) pendingImages += 1;
      }
      return {
        scroll_height: scrollHeight,
        viewport_height: innerHeight,
        viewport_width: innerWidth,
        scroll_x: scrollX,
        scroll_y: scrollY,
        device_pixel_ratio: devicePixelRatio,
        pending_images: pendingImages,
      };
    }
    case "scroll_page": {
      // Absolute scroll used by the full-page screenshot stitcher. The instant
      // scrollTo is primary; the scrolling element assignment is only a
      // fallback for pages that neutralise scrollTo.
      const requested = Math.max(0, Number(params.y) || 0);
      try {
        window.scrollTo({ left: 0, top: requested, behavior: "instant" });
      } catch {
        // A page may forbid programmatic scrolling; the caller detects the
        // unchanged scroll offset and degrades to a single visible capture.
      }
      if (Math.abs(scrollY - requested) > 1) {
        const scroller = document.scrollingElement || document.documentElement;
        try {
          if (scroller) scroller.scrollTop = requested;
        } catch {
          // Ignored on purpose: the caller degrades to a single capture.
        }
      }
      const root = document.documentElement;
      const bodyHeight = document.body ? document.body.scrollHeight : 0;
      return {
        requested_y: requested,
        scroll_x: scrollX,
        scroll_y: scrollY,
        scroll_height: Math.max(root ? root.scrollHeight : 0, bodyHeight),
        viewport_height: innerHeight,
        device_pixel_ratio: devicePixelRatio,
      };
    }
    case "url":
      return { url: location.href };
    case "title":
      return { title: document.title };
    case "ping":
      return { ok: true, url: location.href, ready_state: document.readyState };
    case "text": {
      const element = params.selector ? locate(params) : document.body;
      if (!element) throw new Error("document body is not available");
      const text = element.innerText ?? element.textContent ?? "";
      const maxChars = maxInt(params.max_chars, 100000, 1000000);
      return { text: text.slice(0, maxChars), truncated: text.length > maxChars, url: location.href };
    }
    case "dom": {
      const element = params.selector ? locate(params) : document.documentElement;
      const html = element?.outerHTML || "";
      const maxChars = maxInt(params.max_chars, 200000, 2000000);
      return { html: html.slice(0, maxChars), truncated: html.length > maxChars, url: location.href };
    }
    case "elements": {
      const limit = Math.max(1, maxInt(params.max_items, 50, 500));
      const matches = queryAll(params.selector, limit + 1);
      const truncated = matches.length > limit;
      const returned = matches.slice(0, limit);
      const result = { count: returned.length, returned_count: returned.length, truncated, elements: returned.map((element) => elementData(element, params)), url: location.href };
      if (!truncated) result.total_count = returned.length;
      return result;
    }
    case "attributes": {
      const element = locate(params);
      const names = Array.isArray(params.names) ? params.names : null;
      const attributes = {};
      for (const attribute of element.attributes || []) {
        if (!names || names.includes(attribute.name)) attributes[attribute.name] = attribute.value;
      }
      return { attributes, tag: element.tagName.toLowerCase() };
    }
    case "local_storage":
    case "session_storage": {
      const storage = op === "local_storage" ? localStorage : sessionStorage;
      const keys = Array.isArray(params.keys) ? new Set(params.keys) : null;
      const prefix = params.prefix || "";
      const values = {};
      let count = 0;
      for (let index = 0; index < storage.length && count < 1000; index += 1) {
        const key = storage.key(index);
        if (key && (!keys || keys.has(key)) && key.startsWith(prefix)) {
          values[key] = storage.getItem(key);
          count += 1;
        }
      }
      return { values, count };
    }
    case "click_point": {
      // 录制光标定位：只滚动并回报元素中心（CSS 视口坐标），不触发任何事件
      const element = locate(params);
      element.scrollIntoView({ block: "center", inline: "center", behavior: "instant" });
      const rect = element.getBoundingClientRect();
      return { point: { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 } };
    }
    case "click": {
      const element = locate(params);
      element.scrollIntoView({ block: "center", inline: "center", behavior: "instant" });
      if (element instanceof HTMLElement) element.focus({ preventScroll: true });
      const rect = element.getBoundingClientRect();
      const point = { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 };
      for (const type of ["pointerover", "mouseover", "pointermove", "mousemove", "pointerdown", "mousedown", "pointerup", "mouseup"]) {
        const EventClass = type.startsWith("pointer") ? PointerEvent : MouseEvent;
        element.dispatchEvent(new EventClass(type, { bubbles: true, cancelable: true, view: window, button: 0 }));
      }
      element.click();
      return { clicked: true, tag: element.tagName.toLowerCase(), text: (element.innerText || element.value || "").slice(0, 500), point };
    }
    case "input_text":
    case "clear_input": {
      const element = locate(params);
      const value = op === "clear_input" ? "" : String(params.text ?? "");
      const perCharMS = op === "input_text" ? Math.max(0, Math.min(2000, Number(params.per_char_ms) || 0)) : 0;
      if (perCharMS > 0 && value) {
        // 逐字输入：既有真人击键节奏（风控友好），也让录屏观众看得清输入过程。
        // 只有第一次定位用完整的 setValue（滚动 + 聚焦），之后逐字只改值与事件，避免重复跳动。
        setValue(element, "");
        const writeChar = (text) => {
          if (element.isContentEditable) {
            element.textContent = text;
          } else if (element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement) {
            const proto = element instanceof HTMLInputElement ? HTMLInputElement.prototype : HTMLTextAreaElement.prototype;
            const descriptor = Object.getOwnPropertyDescriptor(proto, "value");
            if (descriptor && descriptor.set) descriptor.set.call(element, text);
            else element.value = text;
          }
          element.dispatchEvent(inputEvent("input", text, "insertText"));
        };
        let typed = "";
        const punctuationPause = Math.max(0, Math.min(1200, Number(params.punctuation_pause_ms) || 0));
        for (const ch of value) {
          typed += ch;
          writeChar(typed);
          // 标点后额外停顿：既不改变最终文本，也更接近真人阅读节奏（反爬友好）。
          const extra = /[，。！？、；：,.!?;:]/.test(ch)
            ? punctuationPause * (0.6 + Math.random() * 0.8)
            : 0;
          await new Promise((resolve) => setTimeout(resolve, perCharMS * (0.6 + Math.random() * 0.8) + extra));
        }
        element.dispatchEvent(event("change"));
        return { value: typed, tag: element.tagName.toLowerCase(), per_char: true, chars: [...value].length };
      }
      setValue(element, value);
      return { value, tag: element.tagName.toLowerCase() };
    }
    case "select_option": {
      const element = locate(params);
      if (!(element instanceof HTMLSelectElement)) throw new Error("select_option requires a select element");
      const wanted = params.values || [params.value ?? params.text ?? params.index];
      const values = new Set(wanted.map(String));
      for (const [index, option] of [...element.options].entries()) {
        option.selected = values.has(option.value) || values.has(option.text) || values.has(String(index));
      }
      element.dispatchEvent(event("input"));
      element.dispatchEvent(event("change"));
      return { selected: [...element.selectedOptions].map((option) => option.value) };
    }
    case "key_press": {
      const element = params.selector ? locate(params) : document.activeElement || document.body;
      const key = String(params.key || "");
      if (!key) throw new Error("key is required");
      const init = { key, code: params.code || key, bubbles: true, cancelable: true, ctrlKey: !!params.ctrl, altKey: !!params.alt, shiftKey: !!params.shift, metaKey: !!params.meta };
      element.dispatchEvent(new KeyboardEvent("keydown", init));
      if (key.length === 1) element.dispatchEvent(new KeyboardEvent("keypress", init));
      element.dispatchEvent(new KeyboardEvent("keyup", init));
      if (key === "Enter" && params.submit && element.form) element.form.requestSubmit();
      return { pressed: key };
    }
    case "scroll": {
      if (params.selector) {
        locate(params).scrollIntoView({ block: params.block || "center", inline: "center", behavior: "instant" });
      } else {
        window.scrollBy({ left: Number(params.x || 0), top: Number(params.y ?? params.delta_y ?? 500), behavior: "instant" });
      }
      return { scroll_x: scrollX, scroll_y: scrollY };
    }
    case "scroll_to": {
      locate(params).scrollIntoView({ block: params.block || "center", inline: "center", behavior: "instant" });
      return { scrolled: true };
    }
    case "fetch": {
      // 同源请求 / 下载（固定函数，运行在隔离世界）。页面 CSP 不允许 unsafe-eval 时 eval_js 用不了
      // （达拉斯联储、魔搭社区等站点的页面脚本策略很严），这条通道不依赖字符串求值，仍然可以取接口数据和附件。
      // 只允许同源地址：跨源请求请走 eval_js，让页面的 CORS / CSP 规则自行裁决。
      // 默认 GET；带 body 时按 method 发送（不少站点的列表接口是 POST / PUT + JSON，例如魔搭 /api/v1/dolphin/models）。
      // 文本直接返回；二进制转 base64 后按片暂存在隔离世界里，由 fetch_chunk 逐片取回、fetch_clear 清除。
      const target = new URL(String(params.url || ""), location.href);
      if (target.origin !== location.origin) throw new Error(`fetch only allows same-origin URLs: ${target.href}`);
      const method = String(params.method || "GET").toUpperCase();
      if (!["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"].includes(method)) {
        throw new Error(`fetch method must be one of GET, POST, PUT, PATCH, DELETE, HEAD (got ${method})`);
      }
      const hasBody = params.body !== undefined && params.body !== null;
      if (hasBody && (method === "GET" || method === "HEAD")) throw new Error(`fetch ${method} cannot carry a body`);
      const headers = {};
      if (hasBody) headers["content-type"] = String(params.content_type || "application/json");
      if (params.headers !== undefined && params.headers !== null) {
        if (typeof params.headers !== "object" || Array.isArray(params.headers)) {
          throw new Error("fetch headers must be an object of name/value pairs");
        }
        for (const [name, value] of Object.entries(params.headers)) {
          const key = String(name).toLowerCase();
          // 只放行内容协商类与站点自定义的 x-* 头。Cookie / Authorization 等凭据头不放行：
          // 登录态数据必须由人工在页面上操作，不经这条通道读取。
          const allowed = ["accept", "accept-language", "content-type", "cache-control", "pragma", "x-requested-with"].includes(key) || key.startsWith("x-");
          if (!allowed) throw new Error(`fetch header "${name}" is not allowed; use accept, accept-language, content-type, cache-control, pragma or x-* headers`);
          headers[key] = String(value);
        }
      }
      const controller = new AbortController();
      const timer = setTimeout(() => controller.abort(), Math.max(1000, maxInt(params.timeout_ms, 60000, 600000)));
      try {
        const response = await fetch(target.href, {
          method,
          headers,
          credentials: params.credentials === "same-origin" ? "same-origin" : "omit",
          signal: controller.signal,
          ...(hasBody ? { body: typeof params.body === "string" ? params.body : JSON.stringify(params.body) } : {}),
        });
        const contentType = response.headers.get("content-type") || "";
        // response_headers：分页游标（Link）与限流信号（Retry-After / X-RateLimit-*）只在响应头里
        const responseHeaders = {};
        if (params.response_headers) {
          for (const [name, value] of response.headers.entries()) responseHeaders[name.toLowerCase()] = value;
        }
        if (!response.ok) {
          // 带上响应开头：站点的限流说明与参数错误（429 / 400 的 JSON）就在里面；读不到不影响失败信号
          let head = "";
          try {
            head = await response.text();
          } catch {
            // The body is optional diagnostics only.
          }
          return {
            ok: false, status: response.status, content_type: contentType, url: response.url,
            error_text: head.slice(0, 1000), ...(params.response_headers ? { headers: responseHeaders } : {}),
          };
        }
        if (params.as_text) {
          const text = await response.text();
          const maxChars = maxInt(params.max_chars, 900000, 8000000);
          return {
            ok: true, status: response.status, content_type: contentType, url: response.url,
            text: text.slice(0, maxChars), truncated: text.length > maxChars,
            ...(params.response_headers ? { headers: responseHeaders } : {}),
          };
        }
        const bytes = new Uint8Array(await response.arrayBuffer());
        const maxBytes = maxInt(params.max_bytes, 60 * 1024 * 1024, 256 * 1024 * 1024);
        if (bytes.length > maxBytes) return { ok: false, status: 0, error: "too_large", size: bytes.length, max_bytes: maxBytes };
        let binary = "";
        for (let index = 0; index < bytes.length; index += 0x8000) binary += String.fromCharCode.apply(null, bytes.subarray(index, index + 0x8000));
        const base64 = btoa(binary);
        const chunkSize = maxInt(params.chunk_size, 900000, 900000);
        const chunks = [];
        for (let index = 0; index < base64.length; index += chunkSize) chunks.push(base64.slice(index, index + chunkSize));
        const store = (globalThis.__gwdtFetchChunks = globalThis.__gwdtFetchChunks || new Map());
        // 最多同时保留两份下载，丢弃最旧的，避免大附件在页面里越积越多
        while (store.size >= 2) store.delete(store.keys().next().value);
        const token = `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`;
        store.set(token, chunks);
        return { ok: true, status: response.status, content_type: contentType, url: response.url, size: bytes.length, token, chunks: chunks.length };
      } catch (error) {
        return { ok: false, status: 0, error: String(error).slice(0, 200) };
      } finally {
        clearTimeout(timer);
      }
    }
    case "fetch_chunk": {
      const chunks = (globalThis.__gwdtFetchChunks || new Map()).get(String(params.token || ""));
      const index = Number(params.index);
      if (!chunks || !Number.isInteger(index) || index < 0 || index >= chunks.length) {
        throw new Error("fetch chunk is not available (page navigated or an older extension is running)");
      }
      return { index, data: chunks[index] };
    }
    case "fetch_clear": {
      if (globalThis.__gwdtFetchChunks) globalThis.__gwdtFetchChunks.delete(String(params.token || ""));
      return { cleared: true };
    }
    default:
      throw new Error(`unsupported page operation: ${op}`);
  }
}
