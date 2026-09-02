package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/tracing"
	"github.com/chromedp/chromedp"
)

// DispatchInspect routes the info verb to its implementation.
func DispatchInspect(e *PageEntry, info string, params map[string]any) (any, error) {
	if params == nil {
		params = map[string]any{}
	}
	switch info {
	case "console":
		return inspectConsole(e, params)
	case "network":
		return inspectNetwork(e, params)
	case "elements":
		return inspectElements(e, params)
	case "dom":
		return inspectDOM(e, params)
	case "localstorage":
		return inspectStorage(e, "local", params)
	case "sessionstorage":
		return inspectStorage(e, "session", params)
	case "cookies":
		return inspectCookies(e, params)
	case "performance":
		return inspectPerformance(e, params)
	case "lighthouse":
		// stub per spec: plumbing returns code 0 with supported:false note.
		return map[string]any{
			"note":      "lighthouse requires external lighthouse CLI; see MCP_LookChromePageInfo_Def.md",
			"supported": false,
		}, nil
	case "screenshot":
		return inspectScreenshot(e, params)
	case "metrics":
		return inspectMetrics(e)
	case "page_meta":
		return inspectPageMeta(e)
	case "frame_tree":
		return inspectFrameTree(e)
	case "viewport":
		return inspectViewport(e)
	case "url":
		return inspectURL(e)
	case "title":
		return inspectTitle(e)
	case "ping":
		return inspectPing(e, params)
	}
	return nil, fmt.Errorf("%w: unknown info kind %q", ErrInvalidParam, info)
}

// inspectURL 只返回当前页面 URL（轻量便捷接口）。
func inspectURL(e *PageEntry) (any, error) {
	var url string
	if err := runCDP(e.Ctx, chromedp.Location(&url)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"url": url}, nil
}

// inspectTitle 只返回当前页面 title（轻量便捷接口）。
func inspectTitle(e *PageEntry) (any, error) {
	var title string
	if err := runCDP(e.Ctx, chromedp.Title(&title)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"title": title}, nil
}

// inspectElements 现在除了 outerHTML 之外，还能返回属性列表、可见文本、边界框。
//
// params:
//   selector: 必填
//   attrs: 可选 []string，要抽取的属性名子集
//   nth: 可选 int，匹配多个时取第几个（默认 0）
//   include_rect/text/outer_html: 可选 bool，控制返回字段（默认全 true）
func inspectElements(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}
	attrsAny, _ := p["attrs"]
	nth := 0
	if v, ok := pNum(p, "nth"); ok {
		nth = int(v)
	}
	wantRect := boolParam(p, "include_rect", true)
	wantText := boolParam(p, "include_text", true)
	wantHTML := boolParam(p, "include_outer_html", true)

	// 构造一个返回单元素详细信息的 JS 函数
	attrList := []string{}
	if attrsAny != nil {
		switch v := attrsAny.(type) {
		case []any:
			for _, x := range v {
				if s, ok := x.(string); ok {
					attrList = append(attrList, s)
				}
			}
		case []string:
			attrList = append(attrList, v...)
		case string:
			if v != "" {
				attrList = append(attrList, v)
			}
		}
	}
	attrsJSON, _ := json.Marshal(attrList)

	js := fmt.Sprintf(`(()=>{const list=document.querySelectorAll(%q);if(!list.length)return {ok:false,reason:'no match',count:0};const el=list[%d]||list[0];if(!el)return {ok:false,reason:'index out of range',count:list.length};
const rect=el.getBoundingClientRect();
const attrs={};const want=%s;for(const a of el.attributes){if(!want.length||want.includes(a.name)){attrs[a.name]=a.value;}}
const result={ok:true,tag:el.tagName.toLowerCase(),count:list.length,index:%d,attrs:attrs};
%s
%s
return result;})()`,
		sel, nth, string(attrsJSON), nth,
		boolJS(wantHTML, "result.outer_html=el.outerHTML;"),
		boolJS(wantRect, "result.rect={x:Math.round(rect.x),y:Math.round(rect.y),width:Math.round(rect.width),height:Math.round(rect.height)};result.visible=!!(rect.width>0&&rect.height>0);"),
	)
	if wantText {
		// 单独塞，避免和上面两条互相干扰
		js = fmt.Sprintf(`(()=>{const list=document.querySelectorAll(%q);if(!list.length)return {ok:false,reason:'no match',count:0};const el=list[%d]||list[0];if(!el)return {ok:false,reason:'index out of range',count:list.length};
const rect=el.getBoundingClientRect();
const attrs={};const want=%s;for(const a of el.attributes){if(!want.length||want.includes(a.name)){attrs[a.name]=a.value;}}
const result={ok:true,tag:el.tagName.toLowerCase(),count:list.length,index:%d,attrs:attrs,text:el.innerText||''};
%s
%s
return result;})()`,
			sel, nth, string(attrsJSON), nth,
			boolJS(wantHTML, "result.outer_html=el.outerHTML;"),
			boolJS(wantRect, "result.rect={x:Math.round(rect.x),y:Math.round(rect.y),width:Math.round(rect.width),height:Math.round(rect.height)};result.visible=!!(rect.width>0&&rect.height>0);"),
		)
	}
	var out map[string]any
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &out)); err != nil {
		return nil, wrapAction(err)
	}
	if ok, _ := out["ok"].(bool); !ok {
		reason, _ := out["reason"].(string)
		count, _ := out["count"].(float64)
		return nil, fmt.Errorf("%w: %s (matches=%v)", ErrActionFailed, reason, count)
	}
	return out, nil
}

// boolParam 读取 bool 参数，带默认值
func boolParam(p map[string]any, key string, def bool) bool {
	if v, ok := p[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}

// boolJS 把 cond 转成一段 JS 代码（空字符串或单行表达式）
func boolJS(cond bool, snippet string) string {
	if cond {
		return snippet
	}
	return ""
}

func inspectDOM(e *PageEntry, p map[string]any) (any, error) {
	// 默认 max_depth=3:大页面 max_depth=5 偶发 context deadline
	// 超时;max_depth=3 稳定。对 #root 等 React 容器节点调用
	// dom 接口在 max_depth=3/5 时仍 60s+ 不返回(整个 React 应用子树极深,
	// 序列化阻塞主线程)。修复:
	//   1) max_depth 硬上限 10(>10 静默截断到 10,避免无止境拉深);
	//   2) 新增 node_count_limit 参数(默认 2000,硬上限 5000),在 flattenNode
	//      序列化阶段计数,超过即返回当前已收集的树 + truncated=true 标记;
	//   3) 调用方对 #root/body 等容器节点请改用 selector + OuterHTML 或
	//      elements 接口。
	const (
		defaultMaxDepth     = int64(3)
		hardMaxDepth        = int64(10)
		defaultNodeCountLim = 2000
		hardNodeCountLim    = 5000
	)
	depth := defaultMaxDepth
	if v, ok := pNum(p, "max_depth"); ok {
		// -1 表示无限(保留旧行为);其他负值回退到默认
		if v >= 0 {
			depth = int64(v)
		} else if v != -1 {
			depth = defaultMaxDepth
		} else {
			depth = -1
		}
	}
	if depth > hardMaxDepth {
		// 硬上限:防止大页面无止境拉深触发 60s+ context deadline
		depth = hardMaxDepth
	}
	nodeLimit := defaultNodeCountLim
	if v, ok := pNum(p, "node_count_limit"); ok && v > 0 {
		nodeLimit = int(v)
	}
	if nodeLimit > hardNodeCountLim {
		nodeLimit = hardNodeCountLim
	}
	sel := "html"
	if s, ok := pStr(p, "selector"); ok && s != "" {
		sel = s
	}

	// 如果指定了 selector，直接拿 outerHTML（避免巨型 DOM 树）
	if sel != "html" {
		// 用单次 Runtime.evaluate 替代 chromedp.OuterHTML:后者内部是
		// "等待节点 ready → 序列化" 的重试轮询,在 headless/后台标签页上
		// 轮询可能长时间不命中;且本路径此前没有任何子超时(e.Ctx 是无
		// deadline 的 page ctx,实测挂到调用方 120s 客户端超时才返回)。
		// 单次 evaluate 不依赖节点就绪轮询,20s 独立预算兜底;元素缺失
		// 立即显式报错,不再静默等待。
		ctx, cancel := context.WithTimeout(e.Ctx, 20*time.Second)
		defer cancel()
		js := fmt.Sprintf(`(()=>{const el=document.querySelector(%q);if(!el)return {found:false};return {found:true,html:el.outerHTML};})()`, sel)
		var res map[string]any
		if err := runCDP(ctx, chromedp.Evaluate(js, &res)); err != nil {
			return nil, wrapAction(err)
		}
		if found, _ := res["found"].(bool); !found {
			return nil, fmt.Errorf("%w: selector not found: %s", ErrActionFailed, sel)
		}
		html, _ := res["html"].(string)
		return map[string]any{"selector": sel, "outer_html": html}, nil
	}

	// 长 DOM 树可能触发 page_timeout;给 max_depth>0 路径加一层独立超时保护
	// (默认 20s,与 actWait 默认保持一致;调用方页面级 page_timeout_seconds
	// 仍为更外层兜底)。无限深度在大型 SPA 上会 context deadline。
	cdpCtx := e.Ctx
	if depth > 0 {
		var cancel context.CancelFunc
		cdpCtx, cancel = context.WithTimeout(e.Ctx, 20*time.Second)
		defer cancel()
	}

	var root *cdp.Node
	err := runCDP(cdpCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		n, err := dom.GetDocument().WithDepth(depth).Do(ctx)
		if err != nil {
			return err
		}
		root = n
		return nil
	}))
	if err != nil {
		return nil, wrapAction(err)
	}
	doc, truncated, collected := flattenNodeWithLimit(root, nodeLimit)
	out := map[string]any{"selector": "html", "document": doc, "max_depth": depth}
	if truncated {
		out["truncated"] = true
		out["node_count_limit"] = nodeLimit
		out["collected_nodes"] = collected
	}
	return out, nil
}

// flattenNode converts a cdp.Node tree into a JSON-safe map (avoids cycles).
func flattenNode(n *cdp.Node) map[string]any {
	if n == nil {
		return nil
	}
	out := map[string]any{
		"node_id":     int64(n.NodeID),
		"node_type":   n.NodeType,
		"node_name":   n.NodeName,
		"node_value":  n.NodeValue,
		"attributes":  n.Attributes,
		"child_count": n.ChildNodeCount,
	}
	if len(n.Children) > 0 {
		kids := make([]map[string]any, 0, len(n.Children))
		for _, c := range n.Children {
			kids = append(kids, flattenNode(c))
		}
		out["children"] = kids
	}
	return out
}

// flattenNodeWithLimit 与 flattenNode 类似,但在序列化过程中计数,达到上限
// 时停止递归(已收集的子树完整返回)。返回 (result, truncated, collected)。
// truncated=true 表示节点数达到 limit 触发了截断。
//
// 对 #root/body 等 React 容器节点调用 dom 接口,即使 max_depth=3
// 也可能序列化上万节点(整棵 React 组件树)。增加 limit 兜底防止 60s+ 不返回。
func flattenNodeWithLimit(n *cdp.Node, limit int) (map[string]any, bool, int) {
	if n == nil {
		return nil, false, 0
	}
	state := &nodeCountState{limit: limit}
	out := flattenNodeLimited(n, state)
	return out, state.truncated, state.count
}

type nodeCountState struct {
	count     int
	limit     int
	truncated bool
}

// flattenNodeLimited 与 flattenNode 等价的有限递归版本,达到 limit 即停止
// 深入 children 并标记 truncated。
func flattenNodeLimited(n *cdp.Node, st *nodeCountState) map[string]any {
	if n == nil {
		return nil
	}
	st.count++
	out := map[string]any{
		"node_id":     int64(n.NodeID),
		"node_type":   n.NodeType,
		"node_name":   n.NodeName,
		"node_value":  n.NodeValue,
		"attributes":  n.Attributes,
		"child_count": n.ChildNodeCount,
	}
	if len(n.Children) > 0 {
		if st.count >= st.limit {
			st.truncated = true
			out["children_truncated"] = len(n.Children)
			return out
		}
		kids := make([]map[string]any, 0, len(n.Children))
		for _, c := range n.Children {
			if st.count >= st.limit {
				st.truncated = true
				// 记录剩余未访问的孩子数
				remaining := len(n.Children) - len(kids)
				if remaining > 0 {
					out["children_truncated"] = remaining
				}
				break
			}
			kids = append(kids, flattenNodeLimited(c, st))
		}
		if !st.truncated || len(kids) > 0 {
			out["children"] = kids
		}
	}
	return out
}

// inspectStorage 支持按 key 过滤。
// params:
//   keys: 可选 string[]，只返回匹配前缀/精确命中的 key
//   prefix: 可选 string，只返回以前缀开头的 key
//   contains: 可选 string，只返回子串匹配的 key
func inspectStorage(e *PageEntry, kind string, p map[string]any) (any, error) {
	store := "localStorage"
	if kind == "session" {
		store = "sessionStorage"
	}
	js := fmt.Sprintf(`(()=>{const out={};const s=%s;for(let i=0;i<s.length;i++){const k=s.key(i);out[k]=s.getItem(k);}return out;})()`, store)
	var data map[string]string
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &data)); err != nil {
		return nil, wrapAction(err)
	}
	return filterMap(data, p), nil
}

// filterMap 按 keys/prefix/contains 过滤字符串 map
func filterMap(in map[string]string, p map[string]any) map[string]string {
	if len(p) == 0 {
		return in
	}
	var keys []string
	if raw, ok := p["keys"]; ok && raw != nil {
		switch v := raw.(type) {
		case []any:
			for _, x := range v {
				if s, ok := x.(string); ok {
					keys = append(keys, s)
				}
			}
		case []string:
			keys = append(keys, v...)
		case string:
			if v != "" {
				keys = append(keys, v)
			}
		}
	}
	prefix, _ := pStr(p, "prefix")
	contains, _ := pStr(p, "contains")

	out := map[string]string{}
	for k, v := range in {
		if len(keys) > 0 && !stringSliceContains(keys, k) {
			continue
		}
		if prefix != "" && !strings.HasPrefix(k, prefix) {
			continue
		}
		if contains != "" && !strings.Contains(k, contains) {
			continue
		}
		out[k] = v
	}
	return out
}

func stringSliceContains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}

func inspectCookies(e *PageEntry, p map[string]any) (any, error) {
	var cookies []*network.Cookie
	err := runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		c, err := network.GetCookies().Do(ctx)
		if err != nil {
			return err
		}
		cookies = c
		return nil
	}))
	if err != nil {
		return nil, wrapAction(err)
	}
	nameFilter, _ := pStr(p, "name")
	domainFilter, _ := pStr(p, "domain")
	out := make([]map[string]any, 0, len(cookies))
	for _, c := range cookies {
		if nameFilter != "" && c.Name != nameFilter {
			continue
		}
		if domainFilter != "" && !strings.Contains(c.Domain, domainFilter) {
			continue
		}
		out = append(out, map[string]any{
			"name":      c.Name,
			"value":     c.Value,
			"domain":    c.Domain,
			"path":      c.Path,
			"expires":   c.Expires,
			"http_only": c.HTTPOnly,
			"secure":    c.Secure,
			"same_site": c.SameSite.String(),
		})
	}
	return out, nil
}

// inspectScreenshot 支持 png / jpeg、quality、format、full_page、selector、clip。
// 新增 save_path 参数:非空时直接把截图字节写到该路径(自动创建父目录),
// 响应里不再回传 image_base64,只返回 saved_path + byte_size。
// Agent 自动化测试中反复抓 5~10 张大尺寸截图的场景,base64 字符串动辄
// 数 MB 进出 HTTP 响应,既拖慢速度又占内存;落盘后 caller 直接通过
// 文件路径引用即可。save_path 与 image_base64 二选一,显式指定 save_path 时
// 优先落盘。
func inspectScreenshot(e *PageEntry, p map[string]any) (any, error) {
	format := "png"
	if v, ok := pStr(p, "format"); ok && v != "" {
		format = strings.ToLower(v)
	}
	quality := 90
	if v, ok := pNum(p, "quality"); ok && v > 0 && v <= 100 {
		quality = int(v)
	}
	full := boolParam(p, "full_page", true)
	sel, hasSel := pStr(p, "selector")
	savePath, _ := pStr(p, "save_path")

	// save_path 入参校验前置:相对路径 / 不存在的父目录无法在调用前判
	// 断,但绝对路径校验可在 CDP 调用前完成,避免浪费一次截图再失败。
	// 父目录是否可写留到落盘阶段一并处理(mkdir -p + WriteFile)。
	if savePath != "" && !filepath.IsAbs(savePath) {
		return nil, fmt.Errorf("%w: save_path must be absolute path, got %q", ErrInvalidParam, savePath)
	}

	var buf []byte
	var err error
	switch {
	case hasSel && sel != "":
		err = runCDP(e.Ctx, chromedp.Screenshot(sel, &buf, chromedp.NodeVisible, chromedp.ByQuery))
	case full:
		if format == "jpeg" {
			err = runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
				var innerErr error
				buf, innerErr = page.CaptureScreenshot().
					WithFormat("jpeg").
					WithQuality(int64(quality)).
					WithCaptureBeyondViewport(true).
					Do(ctx)
				return innerErr
			}))
		} else {
			err = runCDP(e.Ctx, chromedp.FullScreenshot(&buf, quality))
		}
	default:
		if format == "jpeg" {
			err = runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
				var innerErr error
				buf, innerErr = page.CaptureScreenshot().
					WithFormat("jpeg").
					WithQuality(int64(quality)).
					Do(ctx)
				return innerErr
			}))
		} else {
			err = runCDP(e.Ctx, chromedp.CaptureScreenshot(&buf))
		}
	}
	if err != nil {
		return nil, wrapAction(err)
	}

	out := map[string]any{
		"format":    format,
		"byte_size": len(buf),
		"full_page": full,
		"selector":  sel,
	}

	if savePath != "" {
		// 落盘模式:避免大 base64 字符串来回传递。
		// 强制绝对路径校验已在函数入口完成,此处直接落盘。
		// 自动创建父目录(常见场景:sub-agent 临时目录 /tmp/auto_screenshots/20260831_xxx/)
		dir := filepath.Dir(savePath)
		if dir != "" {
			if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return nil, fmt.Errorf("%w: save_path mkdir %s: %v", ErrActionFailed, dir, mkErr)
			}
		}
		if writeErr := os.WriteFile(savePath, buf, 0o644); writeErr != nil {
			return nil, fmt.Errorf("%w: save_path write %s: %v", ErrActionFailed, savePath, writeErr)
		}
		out["saved_path"] = savePath
		// 显式标记 image_base64 为空串,避免 caller 误以为缺失字段=存在大图
		out["image_base64"] = ""
		return out, nil
	}

	out["image_base64"] = base64.StdEncoding.EncodeToString(buf)
	return out, nil
}

func inspectMetrics(e *PageEntry) (any, error) {
	js := `(()=>{
		const nav = performance.getEntriesByType('navigation').map(n=>n.toJSON?n.toJSON():n);
		const paint = performance.getEntriesByType('paint').map(p=>p.toJSON?p.toJSON():p);
		return { navigation: nav, paint: paint };
	})()`
	var out map[string]any
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &out)); err != nil {
		return nil, wrapAction(err)
	}
	return out, nil
}

// inspectPing 轻量级 CDP+页面健康度探活。
//
// 报告（2026-09-02 UseReport/测试工具使用报告）中期策略："驱动在批次开始前
// 先调用 ListChromePages + 一次 eval_js 探活"。原方案每次走 eval_js 表达
// 式（如 "document.title"）有两个问题：(1) 30s 默认超时让探活本身成
// 为单点失败源，(2) eval_js 抛 JS 异常（如 React 受控组件挂载期间
// document.title 未就绪）会让 2002 误报"页面崩溃"。info=ping 走独立
// 短超时（默认 5s，timeout_ms 可覆盖）+ 单次只读 Runtime.evaluate，
// 失败也返回 ok=false 而非错误码，让 caller 区分"CDP 通道死了"和
// "页面 JS 一时报错"。
//
// 返回结构：
//   {
//     "ok":          bool,    // CDP+JS 都成功为 true
//     "latency_ms":  int,     // 本次探活总耗时（含独立 timeout 计时）
//     "ready_state": string,  // document.readyState ("loading"/"interactive"/"complete")
//     "title":       string,  // 当前 title
//     "error":       string,  // 失败原因（ok=false 时有值）
//     "timed_out":   bool,    // 是否命中独立超时
//   }
//
// 注意：本接口即使"不健康"也不会返回 2001/2002，由 caller 自己读 ok/error
// 字段决策后续动作；handler 入口处的 LastUsedAt 刷新仍生效，探活成功也
// 等于一次轻量心跳。
func inspectPing(e *PageEntry, p map[string]any) (any, error) {
	// 默认 5s 独立预算；显式 timeout_ms 可覆盖（如 1000=1s 快速失败）。
	timeout := 5 * time.Second
	if v, ok := pNum(p, "timeout_ms"); ok && v > 0 {
		timeout = time.Duration(v) * time.Millisecond
	}

	start := time.Now()
	ctx, cancel := context.WithTimeout(e.Ctx, timeout)
	defer cancel()

	var probe map[string]any
	err := chromedp.Run(ctx, chromedp.Evaluate(
		`(()=>({readyState:document.readyState,title:document.title}))()`,
		&probe,
	))
	latencyMs := time.Since(start).Milliseconds()

	result := map[string]any{
		"ok":         false,
		"latency_ms": latencyMs,
	}
	if err != nil {
		result["error"] = err.Error()
		result["timed_out"] = isCtxExpiry(err)
		return result, nil
	}
	if probe == nil {
		result["error"] = "empty probe result"
		return result, nil
	}
	rs, _ := probe["readyState"].(string)
	title, _ := probe["title"].(string)
	result["ready_state"] = rs
	result["title"] = title
	result["ok"] = true
	return result, nil
}

// wsStateSnapshotJS 读取 wsHookScript 维护的 window.__gwdt_ws 注册表。
// hook 未安装(页面在 hook 部署前打开/外部接管)时返回空数组,不报错。
const wsStateSnapshotJS = `(()=>{const l=window.__gwdt_ws;return Array.isArray(l)?l:[];})()`

func inspectPageMeta(e *PageEntry) (any, error) {
	var title, url string
	var viewport map[string]any
	var readyState string
	var ua string
	var langs []any
	err := runCDP(e.Ctx,
		chromedp.Title(&title),
		chromedp.Location(&url),
		chromedp.Evaluate(`({width:window.innerWidth,height:window.innerHeight,devicePixelRatio:window.devicePixelRatio,scrollX:window.scrollX,scrollY:window.scrollY,readyState:document.readyState,userAgent:navigator.userAgent,languages:navigator.languages||[navigator.language]})`, &viewport),
	)
	if err != nil {
		return nil, wrapAction(err)
	}
	readyState, _ = viewport["readyState"].(string)
	ua, _ = viewport["userAgent"].(string)
	if l, ok := viewport["languages"].([]any); ok {
		langs = l
	}
	return map[string]any{
		"page_id":    e.ID,
		"title":      title,
		"url":        url,
		"ready_state": readyState,
		"viewport":   viewport,
		"user_agent": ua,
		"languages":  langs,
		"created_at": e.CreatedAt.Format(time.RFC3339),
		"ws_state":   inspectWSState(e),
	}, nil
}

// inspectWSState 通过 Runtime.evaluate 读取页面内的 WebSocket 注册表
// (window.__gwdt_ws,由 page_manager 常驻注入的 wsHookScript 维护)。
// Best-effort: 页面尚未加载 hook(老页面/外部接管的 tab)时返回空数组,不报错。
func inspectWSState(e *PageEntry) []any {
	var out []any
	ctx, cancel := context.WithTimeout(e.Ctx, 3*time.Second)
	defer cancel()
	if err := chromedp.Run(ctx, chromedp.Evaluate(wsStateSnapshotJS, &out)); err != nil {
		return []any{}
	}
	if out == nil {
		return []any{}
	}
	return out
}

// inspectViewport 只返回视口信息，便捷接口
func inspectViewport(e *PageEntry) (any, error) {
	var viewport map[string]any
	err := runCDP(e.Ctx, chromedp.Evaluate(
		`({width:window.innerWidth,height:window.innerHeight,devicePixelRatio:window.devicePixelRatio,scrollX:window.scrollX,scrollY:window.scrollY,scrollWidth:document.documentElement.scrollWidth,scrollHeight:document.documentElement.scrollHeight})`,
		&viewport))
	if err != nil {
		return nil, wrapAction(err)
	}
	return viewport, nil
}

// inspectFrameTree 返回当前页面的 frame 树结构，便于 Agent 跨 iframe 操作
func inspectFrameTree(e *PageEntry) (any, error) {
	var tree *page.FrameTree
	err := runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var innerErr error
		tree, innerErr = page.GetFrameTree().Do(ctx)
		return innerErr
	}))
	if err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{
		"frame_tree": flattenFrameTree(tree),
	}, nil
}

func flattenFrameTree(t *page.FrameTree) map[string]any {
	if t == nil {
		return nil
	}
	out := map[string]any{
		"frame": flattenFrame(t.Frame),
	}
	if t.ChildFrames != nil {
		kids := make([]map[string]any, 0, len(t.ChildFrames))
		for _, c := range t.ChildFrames {
			kids = append(kids, flattenFrameTree(c))
		}
		out["children"] = kids
	}
	return out
}

func flattenFrame(f *cdp.Frame) map[string]any {
	if f == nil {
		return nil
	}
	out := map[string]any{
		"id":                             string(f.ID),
		"loader_id":                      string(f.LoaderID),
		"name":                           f.Name,
		"url":                            f.URL,
		"url_fragment":                   f.URLFragment,
		"domain_and_registry":            f.DomainAndRegistry,
		"security_origin":                f.SecurityOrigin,
		"mime_type":                      f.MimeType,
		"unreachable_url":                f.UnreachableURL,
		"secure_context_type":            string(f.SecureContextType),
		"cross_origin_isolated_context_type": string(f.CrossOriginIsolatedContextType),
		"state":                          fmt.Sprintf("%d", f.State),
	}
	if f.ParentID != "" {
		out["parent_id"] = string(f.ParentID)
	}
	return out
}

// inspectConsole 对 e.console 环形缓冲做 level / since / limit / contains 过滤。
// 返回值带 collection_healthy 字段: 当 console 采集
// 最近 60s 内无新事件入队时 healthy=false,提示 caller 采集可能停滞,改用
// UI 断言 + 服务端日志 + 页内 fetch 探针。
func inspectConsole(e *PageEntry, p map[string]any) (any, error) {
	events := e.ConsoleSnapshot()
	healthy, lastPush := e.ConsoleHealth()
	out := filterAndLimitEvents(events, p, func(ev ConsoleEvent) map[string]any {
		return map[string]any{
			"timestamp": ev.Timestamp.Format(time.RFC3339Nano),
			"type":      ev.Type,
			"text":      ev.Text,
		}
	})
	return map[string]any{
		"events":              out,
		"count":               len(out),
		"collection_healthy":  healthy,
		"last_event_at":       lastPush.Format(time.RFC3339),
	}, nil
}

// inspectNetwork 对 e.network 环形缓冲做 method / status / url_contains / since / limit 过滤。
// 返回值带 collection_healthy 字段: 当 network 采集
// 最近 60s 内无新事件入队时 healthy=false,提示 caller 采集可能停滞(CDP
// Network domain 失连等),改用 UI 断言 + 服务端日志 + 页内 fetch 探针。
func inspectNetwork(e *PageEntry, p map[string]any) (any, error) {
	events := e.NetworkSnapshot()
	healthy, lastPush := e.NetworkHealth()
	methods := stringSetFromParam(p["method"])
	statusMin, hasMin := pNum(p, "status_min")
	statusMax, hasMax := pNum(p, "status_max")
	urlContains, _ := pStr(p, "url_contains")
	filtered := make([]NetworkEvent, 0, len(events))
	for _, ev := range events {
		if ev.Phase != "response" && ev.Phase != "blocked" {
			continue // 暴露响应事件和被拦截的 blocked 事件
		}
		if len(methods) > 0 {
			if _, ok := methods[strings.ToUpper(ev.Method)]; !ok {
				continue
			}
		}
		if urlContains != "" && !strings.Contains(ev.URL, urlContains) {
			continue
		}
		if hasMin && ev.Status < int64(statusMin) {
			continue
		}
		if hasMax && ev.Status > int64(statusMax) {
			continue
		}
		filtered = append(filtered, ev)
	}
	out := filterAndLimitEvents(filtered, p, func(ev NetworkEvent) map[string]any {
		return map[string]any{
			"timestamp":   ev.Timestamp.Format(time.RFC3339Nano),
			"request_id":  ev.RequestID,
			"method":      ev.Method,
			"url":         ev.URL,
			"status":      ev.Status,
			"status_text": ev.StatusText,
			"mime_type":   ev.MimeType,
		}
	})
	return map[string]any{
		"events":              out,
		"count":               len(out),
		"collection_healthy":  healthy,
		"last_event_at":       lastPush.Format(time.RFC3339),
	}, nil
}

func stringSetFromParam(v any) map[string]struct{} {
	out := map[string]struct{}{}
	if v == nil {
		return out
	}
	switch x := v.(type) {
	case string:
		for _, s := range strings.Split(x, ",") {
			s = strings.TrimSpace(strings.ToUpper(s))
			if s != "" {
				out[s] = struct{}{}
			}
		}
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				out[strings.ToUpper(strings.TrimSpace(s))] = struct{}{}
			}
		}
	case []string:
		for _, s := range x {
			out[strings.ToUpper(strings.TrimSpace(s))] = struct{}{}
		}
	}
	return out
}

// filterAndLimitEvents 通用过滤 + 限流 + 时间窗
func filterAndLimitEvents[T any](events []T, p map[string]any, toMap func(T) map[string]any) []map[string]any {
	levels := lowerSetFromParam(p["level"])
	contains, _ := pStr(p, "contains")
	limit := 100
	if v, ok := pNum(p, "limit"); ok && v > 0 {
		limit = int(v)
	}
	if limit > 500 {
		limit = 500
	}
	since, hasSince := parseSince(p["since"])

	out := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		m := toMap(ev)
		if len(levels) > 0 {
			if t, ok := m["type"].(string); ok {
				if _, hit := levels[strings.ToLower(t)]; !hit {
					continue
				}
			}
		}
		if contains != "" {
			text, _ := m["text"].(string)
			url, _ := m["url"].(string)
			if !strings.Contains(text, contains) && !strings.Contains(url, contains) {
				continue
			}
		}
		if hasSince {
			ts, _ := m["timestamp"].(string)
			if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				if t.Before(since) {
					continue
				}
			}
		}
		out = append(out, m)
	}
	// 倒序后取 limit
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func lowerSetFromParam(v any) map[string]struct{} {
	out := map[string]struct{}{}
	if v == nil {
		return out
	}
	switch x := v.(type) {
	case string:
		for _, s := range strings.Split(x, ",") {
			s = strings.TrimSpace(strings.ToLower(s))
			if s != "" {
				out[s] = struct{}{}
			}
		}
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				out[strings.ToLower(strings.TrimSpace(s))] = struct{}{}
			}
		}
	case []string:
		for _, s := range x {
			out[strings.ToLower(strings.TrimSpace(s))] = struct{}{}
		}
	}
	return out
}

func parseSince(v any) (time.Time, bool) {
	if v == nil {
		return time.Time{}, false
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return time.Time{}, false
	}
	// 尝试 RFC3339 / RFC3339Nano
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// inspectPerformance accepts params.action == "start" | "stop". start kicks off
// a tracing session (best-effort) and stop returns the (possibly empty) trace
// event count. This is intentionally minimal — the heavy lifting belongs in a
// future iteration.
func inspectPerformance(e *PageEntry, p map[string]any) (any, error) {
	action, _ := pStr(p, "action")
	switch action {
	case "", "snapshot":
		// quick perf snapshot via the same metrics call
		return inspectMetrics(e)
	case "start":
		err := runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
			return tracing.Start().Do(ctx)
		}))
		if err != nil {
			return nil, wrapAction(err)
		}
		return map[string]any{"tracing": "started", "started_at": time.Now().UTC().Format(time.RFC3339)}, nil
	case "stop":
		err := runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
			return tracing.End().Do(ctx)
		}))
		if err != nil {
			return nil, wrapAction(err)
		}
		return map[string]any{
			"tracing":      "stopped",
			"trace_events": []any{},
			"note":         "trace events are streamed asynchronously; capture not implemented in this build",
		}, nil
	}
	return nil, fmt.Errorf("%w: performance.action must be start|stop|snapshot", ErrInvalidParam)
}

// keep imports honest
var _ = page.Reload
