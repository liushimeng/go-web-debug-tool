package main

import (
	"context"
	"fmt"
	"time"

	"github.com/chromedp/chromedp"
)

// navigateProbeTimeout 是导航超时后，回退探测「文档是否已提交」的窗口。
const navigateProbeTimeout = 5 * time.Second

// navExecutor 抽象导航相关的 CDP 执行，便于单测替换（不依赖真实 Chrome）。
type navExecutor struct {
	// navigate 执行导航并等待页面的 load 事件。
	navigate func(ctx context.Context) error
	// probe 探测文档当前状态。
	probe func(ctx context.Context) (readyState, currentURL string, hasRoot bool, err error)
}

// navigateResilient 打开 URL，并取回标题与最终地址。
//
// chromedp.Navigate 内部等的是页面的 load / FrameStoppedLoading 事件。真实
// 网络里只要有一个第三方资源「连接挂起」而不是快速失败（CDN、字体、埋点、
// 被墙的域名），load 事件就可能永远不来。旧实现把这种情况直接判成「导航
// 失败」，把已经打开的页面丢掉——主文档其实早已提交，白白浪费一个
// page_timeout，调用方还拿不到任何内容。
//
// 这里把「load 事件超时」和「页面真的打不开」分开：
//   - 超时后回落到「文档是否已提交」的探测；
//   - 文档已提交（documentElement 已存在）即按成功返回，并置 loadTimeout，
//     调用方据此决定要不要继续等资源；
//   - 文档根本没提交，才按导航失败处理。
//
// 返回值 loadTimeout 为 true 表示：主文档已提交，但 load 事件没等到。
func (pm *PageManager) navigateResilient(ctx context.Context, id, url string, timeout time.Duration, title, finalURL *string) (bool, error) {
	ex := navExecutor{
		navigate: func(runCtx context.Context) error {
			return chromedp.Run(runCtx,
				chromedp.Navigate(url),
				chromedp.Title(title),
				chromedp.Location(finalURL),
			)
		},
		probe: func(probeCtx context.Context) (string, string, bool, error) {
			return probeDocumentState(probeCtx, title, finalURL)
		},
	}
	return navigateWithFallback(ctx, id, timeout, ex, func(format string, args ...any) {
		if pm.logger != nil {
			pm.logger.Warnf(format, args...)
		}
	})
}

// navigateWithFallback 是导航的容错主逻辑（不直接依赖 Chrome，便于单测）。
func navigateWithFallback(ctx context.Context, id string, timeout time.Duration, ex navExecutor, warnf func(string, ...any)) (bool, error) {
	runCtx, cancelRun := context.WithTimeout(ctx, timeout)
	defer cancelRun()

	err := ex.navigate(runCtx)
	if err == nil {
		return false, nil
	}
	// 只有「等 load 事件超时」才值得回落探测：DNS 失败、连接被拒等错误，
	// 回落探测必然同样失败，直接上抛。
	if !isCtxExpiry(err) {
		return false, err
	}

	probeCtx, cancelProbe := context.WithTimeout(ctx, navigateProbeTimeout)
	defer cancelProbe()

	readyState, currentURL, hasRoot, probeErr := ex.probe(probeCtx)
	if probeErr != nil {
		return false, fmt.Errorf("%w (探测文档是否提交失败: %v)", err, probeErr)
	}
	if !navCommitted(readyState, hasRoot, currentURL) {
		return false, err
	}
	if warnf != nil {
		warnf("page %s load 事件超时但文档已提交，按可用处理 (readyState=%s, url=%s)", id, readyState, currentURL)
	}
	return true, nil
}

// probeDocumentState 读取文档当前的 readyState / 地址 / 根节点状态。
func probeDocumentState(ctx context.Context, title, finalURL *string) (string, string, bool, error) {
	var readyState string
	var hasRoot bool
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`document.readyState`, &readyState),
		chromedp.Evaluate(`!!document.documentElement`, &hasRoot),
		chromedp.Title(title),
		chromedp.Location(finalURL),
	); err != nil {
		return "", "", false, err
	}
	return readyState, *finalURL, hasRoot, nil
}

// navCommitted 判断文档是否已经提交（Agent 可以继续操作这个页面）。
//
// 注意 about:blank 也有 documentElement，不能只看根节点存在——必须同时确认
// 地址已经不是空白页，否则「DNS 解析挂起」会被误判成「导航成功」。
func navCommitted(readyState string, hasRoot bool, currentURL string) bool {
	if currentURL == "" || currentURL == "about:blank" {
		return false
	}
	if hasRoot {
		return true
	}
	return readyState == "interactive" || readyState == "complete"
}
