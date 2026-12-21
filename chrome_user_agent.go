package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// 浏览器级 User-Agent。
//
// 背景（2026-12-21 修复）：headless 模式下 Chrome 的 UA 带 "HeadlessChrome" 标记。页面级的
// Emulation.setUserAgentOverride 只作用于主框架：跨站 iframe（OOPIF）里的脚本看到的
// navigator.userAgent 以及它发起的 XHR / fetch 仍然是 "HeadlessChrome"（实测：iframe 的
// 导航请求带覆盖后的 UA，iframe 内的 fetch 不带）。WAF（如 Tencent EdgeOne）按 UA 拦截时，
// 表现就是主框架正常、iframe 里的数据接口全部失败，页面显示「暂无数据」。
//
// 修复：把 UA 放到 Chrome 启动参数 --user-agent 上，进程内所有框架、所有请求统一生效。
//   - 配置了 default_user_agent：原样作为浏览器级 UA；
//   - 未配置且 anti_detect=true、headless：用真实 Chrome 主版本号拼一个不含 "Headless" 的 UA；
//   - 请求参数 user_agent 仍是页面级覆盖（不同页面可以不同），只作用于主框架。
//
// 接入外部浏览器（auto_connect）时改不了启动参数，退回页面级覆盖，只保证主框架不含 "Headless"。

const (
	chromeVersionTimeout = 3 * time.Second
	chromeUAProduct      = "Mozilla/5.0 (%s) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%s.0.0.0 Safari/537.36"
)

var (
	stealthUAOnce  sync.Once
	stealthUACache string

	chromeVersionRe = regexp.MustCompile(`(\d+)\.\d+\.\d+\.\d+`)
	chromeMajorRe   = regexp.MustCompile(`^[1-9]\d*$`)

	// chromeMajorVersion 返回本机 Chrome 的主版本号（如 "147"），取不到返回 ""。
	// 包级 var 便于单测替换，不依赖真实 Chrome。
	chromeMajorVersion = detectChromeMajorVersion
)

// chromeExecCandidates 是 Unix 类平台上按顺序查找 Chrome 可执行文件的位置（与 chromedp
// 自带的查找顺序一致）。darwin 由下面的 app 包路径打头。
var chromeExecCandidates = []string{
	"headless_shell", "headless-shell", "chromium", "chromium-browser",
	"google-chrome", "google-chrome-stable",
	"/usr/bin/google-chrome", "/usr/local/bin/chrome", "/snap/bin/chromium", "chrome",
}

// chromeMacExecCandidates 是 macOS 上 Chrome / Chromium 的可执行文件路径。
var chromeMacExecCandidates = []string{
	"/Applications/Chromium.app/Contents/MacOS/Chromium",
	"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
}

// findChromeExecPath 返回 Chrome 可执行文件路径；找不到返回 ""。
func findChromeExecPath() string {
	if runtime.GOOS == "darwin" {
		for _, path := range chromeMacExecCandidates {
			if _, err := os.Stat(path); err == nil {
				return path
			}
		}
	}
	for _, name := range chromeExecCandidates {
		if found, err := exec.LookPath(name); err == nil {
			return found
		}
	}
	return ""
}

// detectChromeMajorVersion 执行 `<chrome> --version` 解析主版本号。Windows 版 Chrome 的
// --version 不向 stdout 输出，直接返回 ""（此时不加启动参数，保持原行为）。
func detectChromeMajorVersion() string {
	if runtime.GOOS == "windows" {
		return ""
	}
	path := findChromeExecPath()
	if path == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), chromeVersionTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return ""
	}
	m := chromeVersionRe.FindSubmatch(out)
	if len(m) < 2 {
		return ""
	}
	return string(m[1])
}

// stealthUserAgentFor 按平台拼出与真实 Chrome 一致的 UA（UA 缩减格式：主版本号 + 0.0.0）。
// major 为空时返回 ""，表示版本未知、不生成。
func stealthUserAgentFor(goos, goarch, major string) string {
	major = strings.TrimSpace(major)
	if !chromeMajorRe.MatchString(major) {
		return "" // 版本号未知或不合法时不生成，宁可保持 Chrome 原生 UA
	}
	var platform string
	switch goos {
	case "darwin":
		platform = "Macintosh; Intel Mac OS X 10_15_7"
	case "windows":
		platform = "Windows NT 10.0; Win64; x64"
	case "linux":
		if goarch == "arm64" {
			platform = "X11; Linux aarch64"
		} else {
			platform = "X11; Linux x86_64"
		}
	default:
		return ""
	}
	return fmt.Sprintf(chromeUAProduct, platform, major)
}

// headlessStealthUserAgent 返回反检测用的默认 UA（进程内只探测一次 Chrome 版本）。
func headlessStealthUserAgent() string {
	stealthUAOnce.Do(func() {
		stealthUACache = stealthUserAgentFor(runtime.GOOS, runtime.GOARCH, chromeMajorVersion())
	})
	return stealthUACache
}

// browserLevelUserAgent 返回应写入 Chrome 启动参数 --user-agent 的 UA；返回 "" 表示用 Chrome 原生 UA。
func browserLevelUserAgent(opts CreatePageOpts) string {
	if opts.LaunchUserAgent != "" {
		return opts.LaunchUserAgent
	}
	if opts.AntiDetect && opts.Headless {
		return headlessStealthUserAgent()
	}
	return ""
}

// pageUserAgentOverride 返回页面级 Emulation.setUserAgentOverride 应使用的 UA；返回 "" 表示不覆盖。
//
// 优先用请求 / 配置的 UA；没有任何显式 UA 时，anti_detect 下把原生 UA 里的 "HeadlessChrome"
// 换成 "Chrome"（主要给改不了启动参数的外部浏览器兜底，本地启动时启动参数已经覆盖了它）。
func pageUserAgentOverride(opts CreatePageOpts, nativeUA string) string {
	if opts.UserAgent != "" {
		return opts.UserAgent
	}
	if !opts.AntiDetect {
		return ""
	}
	cleaned := strings.Replace(nativeUA, "HeadlessChrome", "Chrome", 1)
	if cleaned == nativeUA {
		return "" // 原生 UA 已经不含 "Headless"（非 headless，或启动参数已覆盖）
	}
	return cleaned
}

// applyPageUserAgentOverride 在页面会话上应用页面级 UA 覆盖。best-effort：失败只记日志。
func applyPageUserAgentOverride(ctx context.Context, opts CreatePageOpts, logger *Logger) {
	native := ""
	if opts.UserAgent == "" {
		// 读取原生 UA（about:blank 上的求值不会触发网络请求）
		probeCtx, cancel := context.WithTimeout(ctx, chromeVersionTimeout)
		err := chromedp.Run(probeCtx, chromedp.Evaluate(`navigator.userAgent`, &native))
		cancel()
		if err != nil {
			return
		}
	}
	ua := pageUserAgentOverride(opts, native)
	if ua == "" {
		return
	}
	err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return emulation.SetUserAgentOverride(ua).Do(ctx)
	}))
	if err != nil && logger != nil {
		logger.Debugf("user agent override skipped: %v", err)
	}
}
