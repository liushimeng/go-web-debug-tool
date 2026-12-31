package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// wait_for：轮询页面条件直到成立（与插件模式 wait_for / look check 同一套条件词表）。
//
// 背景：录制脚本（record.steps）与流水线都要在「页面真正就绪」后再做下一步，而 CDP 模式此前
// 只有 wait（selector 可见 / 固定时长）。反爬站点导航后先落在挑战页（Cloudflare「Just a
// moment」、瑞数 / 极验滑块、百度安全验证），选择器要等挑战通过才出现；固定时长要么等不够
// 要么白等。本动作每 poll_ms 执行一次与 chrome_plugin_none_cdp/page_operation.js 的 check
// 逐字同源的 JS 谓词，matched 即返回，超时按 2002 报错并带最后一次 failures。
//
// 条件字段可平铺在 params 顶层，也可放进 params.ready（与插件一致）；两者都给时 ready 覆盖顶层。
// 改动任一侧的条件词表必须同步另一侧：chrome_wait_for_test.go 断言两侧的挑战正则 / 选择器
// 常量与条件名一致。

// waitChallengeTitleRE / waitChallengeSelector 必须与 page_operation.js 的
// CHALLENGE_TITLE / CHALLENGE_SELECTOR 逐字一致（测试断言）。
// 0.9.2 补「验证码 / 滑动验证」：猎聘安全中心标题「安全中心-验证码」、51job 滑块页「滑动验证页面」
// 都不含旧词表里的任何词，challenge:true 会在验证页上直接判成立（2026-12-31 实测）。
const (
	waitChallengeTitleRE    = "just a moment|attention required|security check|access denied|verifying|checking your browser|unusual traffic|安全验证|访问验证|请完成验证|输入验证码|验证失败|人机验证|滑块验证|验证码|滑动验证"
	waitChallengeSelector   = "#challenge-form,#cf-challenge-running,.nc_wrapper,#captcha,.geetest_panel,.geetest_holder,#verify-form,.captcha-container"
	waitDefaultTimeoutMS    = 30000
	waitMinPollMS           = 100
	waitDefaultPollMS       = 500
	waitConditionJSONPrefix = "((condition) => {"
)

// waitPredicateJS 是注入页面的谓词；%s 处填条件的 JSON。
const waitPredicateJS = waitConditionJSONPrefix + `
  const failures = [];
  const title = document.title || "";
  const bodyText = (document.body && document.body.innerText) || "";
  const queryAll = (selector) => { try { return Array.from(document.querySelectorAll(selector)); } catch (_) { return []; } };
  const visible = (element) => {
    if (!(element instanceof Element)) return false;
    const style = getComputedStyle(element);
    const rect = element.getBoundingClientRect();
    return style.display !== "none" && style.visibility !== "hidden" && rect.width > 0 && rect.height > 0;
  };
  const CHALLENGE_TITLE = /(?:just a moment|attention required|security check|access denied|verifying|checking your browser|unusual traffic|安全验证|访问验证|请完成验证|输入验证码|验证失败|人机验证|滑块验证)/i;
  const CHALLENGE_SELECTOR = "#challenge-form,#cf-challenge-running,.nc_wrapper,#captcha,.geetest_panel,.geetest_holder,#verify-form,.captcha-container";
  if (condition.ready_state && document.readyState !== condition.ready_state) failures.push("ready_state=" + document.readyState);
  if (condition.url_contains && !location.href.includes(condition.url_contains)) failures.push("url=" + location.href);
  if (condition.text && !bodyText.includes(condition.text)) failures.push("required text is absent");
  if (condition.selector && queryAll(condition.selector).length === 0) failures.push("selector not found: " + condition.selector);
  if (condition.selector_visible && !queryAll(condition.selector_visible).some(visible)) failures.push("visible selector not found: " + condition.selector_visible);
  if (condition.selector_absent && queryAll(condition.selector_absent).length > 0) failures.push("selector still present: " + condition.selector_absent);
  if (condition.title_contains && !title.includes(condition.title_contains)) failures.push("title=" + title);
  if (condition.title_not_match) {
    try { if (new RegExp(condition.title_not_match, "i").test(title)) failures.push("title=" + title); }
    catch (_) { failures.push("title_not_match regex invalid"); }
  }
  if (condition.challenge) {
    if (CHALLENGE_TITLE.test(title)) failures.push("challenge_title=" + title);
    if (queryAll(CHALLENGE_SELECTOR).length > 0) failures.push("challenge_selector present");
    if (!document.body) failures.push("no_body");
  }
  return { matched: failures.length === 0, failures, url: location.href, title, ready_state: document.readyState };
})(%s)`

// waitCondition 是两模式共用的条件词表（JSON 字段名即 API 字段名）。
type waitCondition struct {
	ReadyState      string `json:"ready_state,omitempty"`
	URLContains     string `json:"url_contains,omitempty"`
	Text            string `json:"text,omitempty"`
	Selector        string `json:"selector,omitempty"`
	SelectorVisible string `json:"selector_visible,omitempty"`
	SelectorAbsent  string `json:"selector_absent,omitempty"`
	TitleContains   string `json:"title_contains,omitempty"`
	TitleNotMatch   string `json:"title_not_match,omitempty"`
	Challenge       bool   `json:"challenge,omitempty"`
}

// waitProbe 是一次谓词求值结果（与插件 check 返回结构一致）。
type waitProbe struct {
	Matched    bool     `json:"matched"`
	Failures   []string `json:"failures"`
	URL        string   `json:"url"`
	Title      string   `json:"title"`
	ReadyState string   `json:"ready_state"`
}

// waitForProbe 是单测缝：默认走真实 CDP Runtime.evaluate。
var waitForProbe = func(ctx context.Context, e *PageEntry, conditionJSON string) (waitProbe, error) {
	var probe waitProbe
	expression := fmt.Sprintf(waitPredicateJS, conditionJSON)
	var remote *runtime.RemoteObject
	var exc *runtime.ExceptionDetails
	err := runCDP(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var inner error
		remote, exc, inner = runtime.Evaluate(expression).WithReturnByValue(true).Do(ctx)
		return inner
	}))
	if err != nil {
		return probe, err
	}
	if exc != nil {
		return probe, fmt.Errorf("%s", exc.Exception.Description)
	}
	if remote == nil {
		return probe, fmt.Errorf("empty remote object")
	}
	raw, err := json.Marshal(convertRemoteObject(remote))
	if err != nil {
		return probe, err
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return probe, fmt.Errorf("decode wait probe: %w", err)
	}
	return probe, nil
}

// parseWaitCondition 从 params（顶层 + ready 子对象）提取并校验条件。
func parseWaitCondition(p map[string]any) (waitCondition, error) {
	var cond waitCondition
	apply := func(src map[string]any) error {
		for key, target := range map[string]*string{
			"ready_state": &cond.ReadyState, "url_contains": &cond.URLContains, "text": &cond.Text,
			"selector": &cond.Selector, "selector_visible": &cond.SelectorVisible,
			"selector_absent": &cond.SelectorAbsent, "title_contains": &cond.TitleContains,
			"title_not_match": &cond.TitleNotMatch,
		} {
			raw, exists := src[key]
			if !exists {
				continue
			}
			value, isString := raw.(string)
			if !isString {
				return fmt.Errorf("%w: params.%s must be string", ErrInvalidParam, key)
			}
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				*target = trimmed
			}
		}
		if raw, exists := src["challenge"]; exists {
			flag, ok := raw.(bool)
			if !ok {
				return fmt.Errorf("%w: params.challenge must be boolean", ErrInvalidParam)
			}
			cond.Challenge = flag
		}
		return nil
	}
	if err := apply(p); err != nil {
		return cond, err
	}
	if nested, ok := p["ready"].(map[string]any); ok {
		if err := apply(nested); err != nil {
			return cond, err
		}
	}
	if cond.Empty() {
		return cond, fmt.Errorf("%w: wait_for requires at least one condition (ready_state/url_contains/text/selector/selector_visible/selector_absent/title_contains/title_not_match/challenge)", ErrInvalidParam)
	}
	if cond.ReadyState != "" && cond.ReadyState != "interactive" && cond.ReadyState != "complete" {
		return cond, fmt.Errorf("%w: params.ready_state must be interactive or complete", ErrInvalidParam)
	}
	if cond.TitleNotMatch != "" {
		if _, err := regexp.Compile(cond.TitleNotMatch); err != nil {
			return cond, fmt.Errorf("%w: params.title_not_match is not a valid regex: %v", ErrInvalidParam, err)
		}
	}
	return cond, nil
}

// Empty 报告是否没有任何条件。
func (c waitCondition) Empty() bool {
	return c.ReadyState == "" && c.URLContains == "" && c.Text == "" && c.Selector == "" &&
		c.SelectorVisible == "" && c.SelectorAbsent == "" && c.TitleContains == "" &&
		c.TitleNotMatch == "" && !c.Challenge
}

func (c waitCondition) json() (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// actWaitFor 轮询直到条件成立。
func actWaitFor(ctx context.Context, e *PageEntry, p map[string]any) (any, error) {
	cond, err := parseWaitCondition(p)
	if err != nil {
		return nil, err
	}
	timeoutMS := float64(waitDefaultTimeoutMS)
	if v, ok := pNum(p, "timeout_ms"); ok && v > 0 {
		timeoutMS = v
	}
	pollMS := float64(waitDefaultPollMS)
	if v, ok := pNum(p, "poll_ms"); ok && v > 0 {
		pollMS = v
	}
	if pollMS < waitMinPollMS {
		pollMS = waitMinPollMS
	}
	conditionJSON, err := cond.json()
	if err != nil {
		return nil, fmt.Errorf("%w: encode condition: %v", ErrInternal, err)
	}
	deadline := time.Now().Add(time.Duration(timeoutMS) * time.Millisecond)
	started := time.Now()
	last := waitProbe{Failures: []string{"not probed"}}
	for {
		probe, err := waitForProbe(ctx, e, conditionJSON)
		if err == nil {
			last = probe
			if probe.Matched {
				return map[string]any{
					"matched":     true,
					"url":         probe.URL,
					"title":       probe.Title,
					"ready_state": probe.ReadyState,
					"waited_ms":   time.Since(started).Milliseconds(),
					"failures":    []string{},
				}, nil
			}
		} else {
			last.Failures = []string{err.Error()}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		sleep := time.Duration(pollMS) * time.Millisecond
		if sleep > remaining {
			sleep = remaining
		}
		timer := time.NewTimer(sleep)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, wrapAction(ctx.Err())
		case <-timer.C:
		}
	}
	return nil, fmt.Errorf("%w: wait_for timed out after %.0f ms; last: %s",
		ErrActionFailed, timeoutMS, strings.Join(last.Failures, "; "))
}
