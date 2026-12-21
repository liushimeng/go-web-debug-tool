package main

import (
	"time"

	"github.com/chromedp/cdproto/network"
)

// Network 事件的「请求方法回填」与跨站 iframe 探针的事件入口。
//
// 背景（2026-12-21 修复）：attachListeners 只在 request 阶段（Network.requestWillBeSent）拿到
// HTTP 方法，response 阶段（Network.responseReceived）入队的事件没有 Method。而
// inspectNetwork 只暴露 response / blocked 两个阶段，于是 info=network 返回的每一条
// method 都是空串，文档里的 method 过滤永远匹配不到。这里用 requestID -> method 的小表
// 把方法补到 response 事件上。

const (
	// reqMethodsMaxEntries 是方法表的上限。表只需要跨越「请求发出 → 响应到达」这一小段时间，
	// 满了以后整体重置即可：重置后最早的一批响应会暂时缺 method，后续请求照常回填。
	reqMethodsMaxEntries = 4000
)

// frameProbeMethodKeySep 是方法表键里 targetID 与 requestID 的分隔符：iframe 探针与主框架
// 共用方法表，而 requestID 只在单个渲染进程内唯一，探针的键因此带上 targetID。
const frameProbeMethodKeySep = "|"

// rememberRequestMethod 记录 request 阶段的 HTTP 方法。调用方必须已持有 e.mu。
func (e *PageEntry) rememberRequestMethod(key, method string) {
	if key == "" || method == "" {
		return
	}
	if e.reqMethods == nil || len(e.reqMethods) >= reqMethodsMaxEntries {
		e.reqMethods = make(map[string]string, 64)
	}
	e.reqMethods[key] = method
}

// requestMethod 取回 request 阶段记录的 HTTP 方法；没有记录时返回 ""。调用方必须已持有 e.mu。
func (e *PageEntry) requestMethod(key string) string {
	return e.reqMethods[key]
}

// frameProbeMethodKey 生成 iframe 探针使用的方法表键。
func frameProbeMethodKey(id string, requestID network.RequestID) string {
	return id + frameProbeMethodKeySep + string(requestID)
}

// pushResponse 把一条 response 事件写入页面的 network 环形缓冲（同时刷新采集健康度时间）。
// 调用方必须已持有 e.mu。frameURL 非空表示事件来自跨站 iframe 探针。
func (e *PageEntry) pushResponse(requestID, url, method string, status int64, statusText, mimeType, frameURL string) {
	if e.network == nil {
		return
	}
	e.network.push(NetworkEvent{
		Timestamp:  time.Now().UTC(),
		RequestID:  requestID,
		Phase:      "response",
		URL:        url,
		Method:     method,
		Status:     status,
		StatusText: statusText,
		MimeType:   mimeType,
		FrameURL:   frameURL,
	})
	e.lastNetworkPush = time.Now().UTC()
}
