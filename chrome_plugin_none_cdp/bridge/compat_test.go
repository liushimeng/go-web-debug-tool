package bridge

import (
	"encoding/json"
	"strings"
	"testing"
)

// 版本判定的全部组合：扩展 / 桥接 / 协议三方如何落到 match，以及是否可协作、是否建议自动重载。
func TestMatchVersionMatrix(t *testing.T) {
	cases := []struct {
		version    string
		protocol   int
		want       string
		compatible bool
		reload     bool
	}{
		{ExtensionVersion, 0, MatchOK, true, false}, // 早期扩展不上报协议：按协议 1 处理
		{ExtensionVersion, ProtocolVersion, MatchOK, true, false},
		{"0.7.0", 1, MatchExtensionOutdated, true, true},
		{"0.5.0", 1, MatchExtensionOutdated, true, true},
		{"0.4.99", 1, MatchExtensionTooOld, false, false},
		{"", 1, MatchUnknown, false, false},
		{"99.0.0", 1, MatchBridgeOutdated, true, false},
		{"0.7.0", ProtocolVersion + 1, MatchProtocolMismatch, false, false},
		{"99.0.0", ProtocolVersion + 1, MatchProtocolMismatch, false, false},
	}
	for _, tc := range cases {
		m := MatchVersion(tc.version, tc.protocol, nil)
		if m.Match != tc.want || m.Compatible != tc.compatible || m.ReloadAdvised != tc.reload {
			t.Fatalf("MatchVersion(%q, %d) = %s compatible=%v reload=%v, want %s %v %v",
				tc.version, tc.protocol, m.Match, m.Compatible, m.ReloadAdvised, tc.want, tc.compatible, tc.reload)
		}
		if m.BridgeVersion != ExtensionVersion || m.MinExtensionVersion != MinExtensionVersion || m.ProtocolVersion != ProtocolVersion {
			t.Fatalf("MatchVersion(%q) lost the bridge facts: %#v", tc.version, m)
		}
		if (m.Match == MatchOK) != (m.Hint == "") {
			t.Fatalf("hint must be empty exactly when matched: %s -> %q", m.Match, m.Hint)
		}
	}
	if m := MatchVersion("0.7.0", 0, nil); m.ExtensionProtocol != ProtocolVersion {
		t.Fatalf("a missing protocol must be reported as protocol %d, got %d", ProtocolVersion, m.ExtensionProtocol)
	}
	if d := DisconnectedMatch(); d.Match != MatchDisconnected || d.Compatible || !strings.Contains(d.Hint, "未连接") {
		t.Fatalf("disconnected match = %#v", d)
	}
}

// 门禁规则：清理类命令永远放行；不兼容时其余全拒；兼容时按命令的最低版本逐条判断。
func TestCheckCommandGate(t *testing.T) {
	tooOld := MatchVersion("0.4.1", 1, nil)
	for _, action := range []string{"list", "close", "close_tab", "close_all"} {
		if err := tooOld.CheckCommand(action, nil); err != nil {
			t.Fatalf("cleanup command %q must always pass: %v", action, err)
		}
	}
	for _, action := range []string{"new", "navigate", "click", "look", "eval_js", "start_recording", "extension_reload"} {
		err := tooOld.CheckCommand(action, nil)
		if err == nil || err.Reason != MatchExtensionTooOld {
			t.Fatalf("too-old extension must refuse %q with %s, got %#v", action, MatchExtensionTooOld, err)
		}
		if !strings.Contains(err.Error(), "chrome://extensions") {
			t.Fatalf("refusal must tell the user where to reload: %v", err)
		}
	}

	v050 := MatchVersion("0.5.0", 1, nil)
	if err := v050.CheckCommand("extension_reload", nil); err != nil {
		t.Fatalf("a compatible extension must be allowed to reload itself: %v", err)
	}
	if err := v050.CheckCommand("click", nil); err != nil {
		t.Fatalf("basic actions exist since the first version: %v", err)
	}
	for _, info := range []string{"fetch", "fetch_chunk", "fetch_clear"} {
		err := v050.CheckCommand("look", map[string]any{"info": info})
		if err == nil || err.Reason != "action_unsupported" || err.RequiredVersion != "0.5.1" {
			t.Fatalf("extension 0.5.0 must refuse look %s with required 0.5.1, got %#v", info, err)
		}
	}

	v051 := MatchVersion("0.5.1", 1, nil)
	if err := v051.CheckCommand("look", map[string]any{"info": "fetch", "url": "/api", "method": "GET"}); err != nil {
		t.Fatalf("plain fetch exists since 0.5.1: %v", err)
	}
	for _, params := range []map[string]any{
		{"info": "fetch", "method": "PUT", "body": map[string]any{"Page": 1}},
		{"info": "fetch", "headers": map[string]any{"Accept": "application/json"}},
		{"info": "fetch", "response_headers": true},
	} {
		err := v051.CheckCommand("look", params)
		if err == nil || err.Reason != "action_unsupported" || err.RequiredVersion != "0.6.0" {
			t.Fatalf("fetch with 0.6.0 params must be refused for extension 0.5.1: %#v", err)
		}
	}
	for _, action := range []string{"start_recording", "stop_recording", "recording_status", "record"} {
		err := v051.CheckCommand(action, nil)
		if err == nil || err.Reason != "action_unsupported" || err.RequiredVersion != "0.7.0" {
			t.Fatalf("recording %s needs extension 0.7.0: %#v", action, err)
		}
	}
	// 0.7.0 认识表里的全部命令（桥接 0.8.0 没有新增需要更高版本的命令）
	v070 := MatchVersion("0.7.0", 1, nil)
	for _, action := range []string{"start_recording", "record", "extension_reload"} {
		if err := v070.CheckCommand(action, nil); err != nil {
			t.Fatalf("extension 0.7.0 supports %q: %v", action, err)
		}
	}
	if err := v070.CheckCommand("look", map[string]any{"info": "fetch", "method": "POST", "body": "x", "response_headers": true}); err != nil {
		t.Fatalf("extension 0.7.0 supports fetch with body: %v", err)
	}

	// 扩展上报了能力清单：以清单为准，比内置表更精确
	reported := MatchVersion("0.7.0", 1, []string{"list", "click", "look:text", "look:fetch"})
	if err := reported.CheckCommand("click", nil); err != nil {
		t.Fatalf("reported capability refused: %v", err)
	}
	if err := reported.CheckCommand("look", map[string]any{"info": "fetch", "method": "POST", "body": "x"}); err != nil {
		t.Fatalf("the reported list is authoritative over the version table: %v", err)
	}
	err := reported.CheckCommand("start_recording", nil)
	if err == nil || err.Reason != "not_in_capabilities" || err.Action != "start_recording" {
		t.Fatalf("an action missing from the reported list must be refused, got %#v", err)
	}

	// 匹配或桥接过旧：桥接认识的命令扩展都认识，不拦截
	for _, m := range []VersionMatch{MatchVersion(ExtensionVersion, 1, nil), MatchVersion("99.0.0", 1, nil)} {
		for _, action := range []string{"start_recording", "new", "extension_reload", "look"} {
			if err := m.CheckCommand(action, map[string]any{"info": "fetch", "body": "x"}); err != nil {
				t.Fatalf("%s must not gate %q: %v", m.Match, action, err)
			}
		}
	}

	// 2105 的 data 带齐处理字段
	result := mismatchResult(reported.CheckCommand("start_recording", nil), "http://127.0.0.1:29100/", "ext_9")
	if result.Code != CodeExtensionVersionMismatch || result.OK {
		t.Fatalf("mismatch result = %#v", result)
	}
	raw, _ := json.Marshal(result.Data)
	var data map[string]any
	_ = json.Unmarshal(raw, &data)
	for _, key := range []string{"reason", "action", "match", "extension_version", "bridge_version", "min_extension_version", "hint", "status_page", "page_id", "bridge_protocol_version"} {
		if _, ok := data[key]; !ok {
			t.Fatalf("2105 data misses %q: %s", key, raw)
		}
	}
}

func TestVersionComparisonAndFetchBodyDetection(t *testing.T) {
	for a, b := range map[string]string{"": "0.5.1", "0.4.9": "0.5.0", "0.5": "0.5.1", "abc": "0.1"} {
		if !versionLess(a, b) {
			t.Fatalf("versionLess(%q, %q) = false", a, b)
		}
	}
	for _, pair := range [][2]string{{"0.5.1", "0.5.1"}, {"0.6.0", "0.5.1"}, {"0.5.1", ""}, {"0.10.0", "0.9.9"}} {
		if versionLess(pair[0], pair[1]) {
			t.Fatalf("versionLess(%q, %q) = true", pair[0], pair[1])
		}
	}
	if !versionAtLeast("0.5.0", MinExtensionVersion) || versionAtLeast("0.4.99", MinExtensionVersion) {
		t.Fatal("versionAtLeast disagrees with the minimum")
	}
	plain := map[string]any{"info": "fetch", "method": "GET", "body": nil, "timeout_ms": 60000}
	if fetchBodyRequested(plain) {
		t.Fatalf("a GET without body is a plain fetch: %#v", plain)
	}
	for _, params := range []map[string]any{
		{"method": "put"}, {"body": "x"}, {"body": map[string]any{"a": 1}}, {"headers": map[string]any{"x-a": "1"}}, {"response_headers": true},
	} {
		if !fetchBodyRequested(params) {
			t.Fatalf("fetch params %#v need a 0.6.0 extension", params)
		}
	}
}

// challenge_status 是 fetch 的可选参数（0.8.2），按设计不做参数级门禁：落后一版的扩展照旧收到命令、
// 忽略该参数（返回不带 warmup_* 字段的原始响应），桥接的自动重载随后让它对齐。0.6.0 的参数级门禁不受影响。
func TestChallengeStatusIsNotGatedPerParam(t *testing.T) {
	params := map[string]any{"info": "fetch", "url": "/explore/all", "challenge_status": []any{float64(405)}}
	for _, m := range []VersionMatch{
		MatchVersion("0.8.1", ProtocolVersion, []string{"list", "look:fetch"}), // 上报能力清单的旧扩展
		MatchVersion("0.8.1", ProtocolVersion, nil),                            // 不上报能力清单：查内置表（look:fetch 自 0.5.1）
		MatchVersion(ExtensionVersion, ProtocolVersion, nil),
	} {
		if m.Match != MatchExtensionOutdated && m.Match != MatchOK {
			t.Fatalf("unexpected match %s", m.Match)
		}
		if err := m.CheckCommand("look", params); err != nil {
			t.Fatalf("a %s extension must still receive a fetch with challenge_status (it ignores the param): %v", m.Match, err)
		}
	}
	if err := MatchVersion("0.5.1", 1, nil).CheckCommand("look", params); err != nil {
		t.Fatalf("challenge_status alone must not raise the fetch requirement: %v", err)
	}
	// 与 0.6.0 参数同时出现时仍按原规则要求 0.6.0
	err := MatchVersion("0.5.1", 1, nil).CheckCommand("look", map[string]any{"info": "fetch", "method": "POST", "challenge_status": []any{float64(405)}})
	if err == nil || err.RequiredVersion != "0.6.0" {
		t.Fatalf("fetch with body params must still require 0.6.0, got %#v", err)
	}
}

// wait_for 的挑战页就绪等新条件是 0.8.3 才有的：旧扩展即使上报了 wait_for 能力，也会忽略未知条件
// 立即返回 matched——把「等挑战过去」静默变成「不等」。所以按参数门禁（2105），而且优先于能力清单。
func TestWaitAdvancedConditionsAreGated(t *testing.T) {
	advanced := []map[string]any{
		{"challenge": true},
		{"ready": map[string]any{"challenge": true}},
		{"ready": map[string]any{"title_not_match": "just a moment"}},
		{"selector_absent": "#challenge-form"},
		{"title_contains": "搜索"},
	}
	plain := []map[string]any{
		{"selector": "#results"}, {"ready": map[string]any{"text": "完成"}}, {"timeout_ms": 5000.0},
		{"challenge": false}, {"ready": map[string]any{"challenge": false, "selector": "#x"}},
	}
	oldWithCaps := MatchVersion("0.8.2", ProtocolVersion, []string{"list", "wait_for", "wait_human", "record"})
	if oldWithCaps.Match != MatchExtensionOutdated {
		t.Fatalf("expected extension_outdated, got %s", oldWithCaps.Match)
	}
	for _, params := range advanced {
		for _, action := range []string{"wait_for", "wait_human"} {
			err := oldWithCaps.CheckCommand(action, params)
			if err == nil || err.Reason != "action_unsupported" || err.RequiredVersion != "0.8.3" {
				t.Fatalf("0.8.2 extension must be rejected (2105) for %s %v, got %#v", action, params, err)
			}
			if !strings.Contains(err.Hint, "wait_for") {
				t.Fatalf("hint should explain the wait_for conditions: %q", err.Hint)
			}
		}
	}
	for _, params := range plain {
		if err := oldWithCaps.CheckCommand("wait_for", params); err != nil {
			t.Fatalf("plain wait_for must pass for a 0.8.2 extension that reports the capability: %v", err)
		}
	}
	current := MatchVersion(ExtensionVersion, ProtocolVersion, nil)
	for _, params := range advanced {
		if err := current.CheckCommand("wait_for", params); err != nil {
			t.Fatalf("current extension must accept advanced wait_for: %v", err)
		}
	}
	if waitAdvancedRequested(map[string]any{"ready": map[string]any{"challenge": "true"}}) != true {
		t.Fatal("non-bool challenge value should count as advanced (and be rejected by the page)")
	}
}
