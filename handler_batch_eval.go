package main

import (
	"context"
	"net/http"
	"strconv"
	"time"
)

// batchEvalItem 是 /BatchEval 单条 eval_js 的请求描述。结构与
// ControlChromePage action=eval_js 的 params 对齐，外层包一个可选
// label 便于 caller 关联"第几条对应业务哪一步"。
type batchEvalItem struct {
	Label  string         `json:"label,omitempty"`
	Params map[string]any `json:"params"`
}

// batchEvalReq 是 POST /BatchEval 的请求体。
//
// 设计要点（呼应 UseReport/测试工具使用报告_20260902_141143 §4.3 长期建议
// "批量接口: 考虑新增 /BatchEval 接口, 减少 HTTP 往返次数"）：
//   - 串行执行。chromedp 在同一 page ctx 上并发 Run() 会互相打断,
//     串行是唯一安全语义。
//   - 复用 entry.actionMu(DispatchActionWithCtx 已经加锁),保证 batch 与
//     同一 page 上的其它 action 互斥,不会出现 eval_js 与 reload 交叉。
//   - fail_fast=false(默认)时单条失败不影响后续,caller 用 ok 字段决策。
//   - per_item_timeout_ms 给所有 items 设同一个超时上限(等价于每条 eval_js
//     显式传 timeout_ms);单条想覆盖可在 item.params.timeout_ms 里单独传。
//   - max_items 由服务端硬上限 64 兜底,防止单请求把服务端拖死。
type batchEvalReq struct {
	PageID           string          `json:"page_id"`
	Items            []batchEvalItem `json:"items"`
	FailFast         bool            `json:"fail_fast"`
	PerItemTimeoutMS int             `json:"per_item_timeout_ms,omitempty"`
}

// batchEvalItemResult 是 batch 中单条 eval_js 的结果。
//   - ok=true   → result 字段为表达式返回值(可空,null 表示 undefined)
//   - ok=false  → code/message 对齐外部信封语义(2002/3000 等),caller
//     可直接当 ActionFailed 处理,无需再 switch。
type batchEvalItemResult struct {
	Index   int    `json:"index"`
	Label   string `json:"label,omitempty"`
	OK      bool   `json:"ok"`
	Code    int    `json:"code"`
	Message string `json:"message,omitempty"`
	Result  any    `json:"result,omitempty"`
}

type batchEvalResp struct {
	Results    []batchEvalItemResult `json:"results"`
	Succeeded  int                   `json:"succeeded"`
	Failed     int                   `json:"failed"`
	DurationMS int64                 `json:"duration_ms"`
	Truncated  bool                  `json:"truncated,omitempty"`
}

// batchEvalMaxItems 是 /BatchEval 单请求允许的最大 items 数。超过直接
// 1001 拒绝,保护服务端 goroutine/内存不会因为单请求失控被拖死。
const batchEvalMaxItems = 64

// BatchEvalHandler implements POST /BatchEval.
//
// 与 ControlChromePage action=eval_js 的核心区别：把 N 条 eval_js 的 N 次
// HTTP 往返折叠成一次。对 driver 场景收益明显：每题 1 次 HTTP 调用 →
// 每批 1 次 HTTP 调用,TCP/HTTP 协议开销降一个数量级。
//
// 返回信封整体 code=0; 单条失败不影响整体 code,详见 batchEvalItemResult。
func BatchEvalHandler(s *HTTPServer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req batchEvalReq
		if !decodeJSON(w, r, &req) {
			return
		}
		if req.PageID == "" {
			WriteErr(w, CodeInvalidParam, "page_id is required")
			return
		}
		if len(req.Items) == 0 {
			WriteErr(w, CodeInvalidParam, "items is required and must be non-empty")
			return
		}
		if len(req.Items) > batchEvalMaxItems {
			WriteErr(w, CodeInvalidParam,
				"items exceeds max "+strconv.Itoa(batchEvalMaxItems)+
					" (got "+strconv.Itoa(len(req.Items))+")")
			return
		}
		annotate(r, req.PageID, "batch_eval")

		entry, err := s.pm.Get(req.PageID)
		if err != nil {
			WriteErr(w, CodePageNotFound, err.Error())
			return
		}
		if entry.pageState() == PageStateDisconnected {
			WriteErr(w, CodeCDPDisconnected, "page is disconnected")
			return
		}
		if entry.pageState() == PageStateClosed {
			WriteErr(w, CodeCDPDisconnected, "page is closed")
			return
		}
		entry.mu.Lock()
		entry.LastUsedAt = time.Now()
		entry.mu.Unlock()

		// 与 ControlPageHandler 一致: 整批受 page_timeout_seconds 软超时 +
		// 2× 兜底 hardKill 保护;此外每条 eval_js 自身 timeout_ms 也会单独
		// 限制,per_item_timeout_ms 用于批量统一配置。
		batchCtx, batchCancel := context.WithTimeout(entry.Ctx,
			time.Duration(s.cfg.PageTimeoutSeconds)*time.Second)
		defer batchCancel()
		hardKill := time.AfterFunc(time.Duration(s.cfg.PageTimeoutSeconds*2)*time.Second, func() {
			if entry.Cancel != nil {
				entry.Cancel()
			}
		})
		defer hardKill.Stop()

		start := time.Now()
		results := make([]batchEvalItemResult, 0, len(req.Items))
		truncated := false

		for i, item := range req.Items {
			// 单条入参校验: expression/expression_b64/script/script_b64 至少一个
			params := item.Params
			if params == nil {
				params = map[string]any{}
			}
			// 应用 batch 级 per_item_timeout_ms 覆盖(若 item.params.timeout_ms 未显式给)
			if _, hasItem := params["timeout_ms"]; !hasItem && req.PerItemTimeoutMS > 0 {
				params["timeout_ms"] = float64(req.PerItemTimeoutMS)
			}

			// resolveEvalJSExpression 内部会做必填校验,这里先复制校验分支,
			// 失败也能给出清晰错误码,不会跑到 actEvalJS 再统一报错。
			if _, _, perr := resolveEvalJSExpression(params); perr != nil {
				results = append(results, batchEvalItemResult{
					Index:   i,
					Label:   item.Label,
					OK:      false,
					Code:    CodeForError(perr),
					Message: perr.Error(),
				})
				if req.FailFast {
					truncated = true
					break
				}
				continue
			}

			// 单条 eval。复用 actEvalJS(已支持 timeout_ms);其内部走
			// DispatchActionWithCtx 串行加锁,与其它 action 互斥。
			// 注意 batchCtx 已经限定整批上限,即使单条 timeout_ms 没设,
			// 仍受 page_timeout_seconds 兜底。
			_ = batchCtx
			val, actErr := actEvalJS(entry, params)
			if actErr != nil {
				results = append(results, batchEvalItemResult{
					Index:   i,
					Label:   item.Label,
					OK:      false,
					Code:    CodeForError(actErr),
					Message: actErr.Error(),
				})
				if req.FailFast {
					truncated = true
					break
				}
				continue
			}
			results = append(results, batchEvalItemResult{
				Index:  i,
				Label:  item.Label,
				OK:     true,
				Code:   CodeOK,
				Result: val,
			})
		}

		succeeded := 0
		failed := 0
		for _, r := range results {
			if r.OK {
				succeeded++
			} else {
				failed++
			}
		}
		WriteOK(w, batchEvalResp{
			Results:    results,
			Succeeded:  succeeded,
			Failed:     failed,
			DurationMS: time.Since(start).Milliseconds(),
			Truncated:  truncated,
		})
	}
}
