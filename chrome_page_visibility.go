package main

import (
	"context"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// ensurePageVisible 在「需要出帧」的操作（截图、录屏）前把目标 tab 切到前台。
//
// 背景（2026-12-21 实测，chromedp v0.15.1 + Chrome 147 headless）：
//   - headless Chrome 里同一浏览器只有当时被选中的 tab 是 visible；
//     `Target.createTarget` 新开（以及共享锚点 tab）创建的 tab 往往是 hidden。
//   - hidden tab 不产生合成帧，viewport-only 的 `Page.captureScreenshot`
//     （fromSurface=true、不带 captureBeyondViewport）会一直等一帧：
//     实测单次截图从 0.4s 涨到 30~150s，只有下一个截图/重绘请求到达才返回。
//   - `captureBeyondViewport` 的整页截图会强制重绘，所以整页截图不受影响，
//     这正是「full_page 快、viewport 慢」的原因。
//
// `Page.bringToFront` 一条命令（~10ms）即可恢复帧生产，截图稳定在几百毫秒。
// 录屏路径（chrome_recording.go）此前已经这么做了，截图路径之前漏了。
//
// best-effort：失败不改变截图本身的错误语义（页面已死时截图会另行报错）。
func ensurePageVisible(ctx context.Context) {
	_ = runCDP(ctx, chromedp.ActionFunc(func(c context.Context) error {
		return page.BringToFront().Do(c)
	}))
}
