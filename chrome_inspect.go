package main

import (
	"context"
	"encoding/base64"
	"fmt"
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
		return e.ConsoleSnapshot(), nil
	case "network":
		return e.NetworkSnapshot(), nil
	case "elements":
		return inspectElements(e, params)
	case "dom":
		return inspectDOM(e)
	case "localstorage":
		return inspectStorage(e, "local")
	case "sessionstorage":
		return inspectStorage(e, "session")
	case "cookies":
		return inspectCookies(e)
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
	}
	return nil, fmt.Errorf("%w: unknown info kind %q", ErrInvalidParam, info)
}

func inspectElements(e *PageEntry, p map[string]any) (any, error) {
	sel, hasSel := pStr(p, "selector")
	if !hasSel || sel == "" {
		// outerHTML of the whole document
		var html string
		if err := runCDP(e.Ctx, chromedp.OuterHTML("html", &html, chromedp.ByQuery)); err != nil {
			return nil, wrapAction(err)
		}
		return map[string]any{"selector": "html", "outer_html": html}, nil
	}
	var html string
	if err := runCDP(e.Ctx, chromedp.OuterHTML(sel, &html, chromedp.ByQuery)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"selector": sel, "outer_html": html}, nil
}

func inspectDOM(e *PageEntry) (any, error) {
	var root *cdp.Node
	err := runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		n, err := dom.GetDocument().WithDepth(-1).Do(ctx)
		if err != nil {
			return err
		}
		root = n
		return nil
	}))
	if err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"document": flattenNode(root)}, nil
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

func inspectStorage(e *PageEntry, kind string) (any, error) {
	store := "localStorage"
	if kind == "session" {
		store = "sessionStorage"
	}
	js := fmt.Sprintf(`(()=>{const out={};for(let i=0;i<%s.length;i++){const k=%s.key(i);out[k]=%s.getItem(k);}return out;})()`, store, store, store)
	var data map[string]string
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &data)); err != nil {
		return nil, wrapAction(err)
	}
	return data, nil
}

func inspectCookies(e *PageEntry) (any, error) {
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
	out := make([]map[string]any, 0, len(cookies))
	for _, c := range cookies {
		out = append(out, map[string]any{
			"name":      c.Name,
			"value":     c.Value,
			"domain":    c.Domain,
			"path":      c.Path,
			"expires":   c.Expires,
			"http_only": c.HTTPOnly,
			"secure":    c.Secure,
		})
	}
	return out, nil
}

func inspectScreenshot(e *PageEntry, p map[string]any) (any, error) {
	var buf []byte
	full := true
	if v, ok := p["full_page"]; ok {
		if b, ok2 := v.(bool); ok2 {
			full = b
		}
	}
	sel, hasSel := pStr(p, "selector")

	var task chromedp.Action
	if hasSel && sel != "" {
		task = chromedp.Screenshot(sel, &buf, chromedp.NodeVisible, chromedp.ByQuery)
	} else if full {
		task = chromedp.FullScreenshot(&buf, 90)
	} else {
		task = chromedp.CaptureScreenshot(&buf)
	}
	if err := runCDP(e.Ctx, task); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{
		"format":     "png",
		"base64":     base64.StdEncoding.EncodeToString(buf),
		"byte_size":  len(buf),
		"full_page":  full,
		"selector":   sel,
	}, nil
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

func inspectPageMeta(e *PageEntry) (any, error) {
	var title, url string
	var viewport map[string]any
	err := runCDP(e.Ctx,
		chromedp.Title(&title),
		chromedp.Location(&url),
		chromedp.Evaluate(`({width:window.innerWidth,height:window.innerHeight,devicePixelRatio:window.devicePixelRatio})`, &viewport),
	)
	if err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{
		"title":    title,
		"url":      url,
		"viewport": viewport,
	}, nil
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
