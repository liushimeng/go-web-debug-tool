package bridge

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestManifestMatchesNonCDPAndManagedTabContract(t *testing.T) {
	raw, err := os.ReadFile("../manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Version                string   `json:"version"`
		Permissions            []string `json:"permissions"`
		HostPermissions        []string `json:"host_permissions"`
		ContentScripts         []any    `json:"content_scripts"`
		WebAccessibleResources []any    `json:"web_accessible_resources"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Version != ExtensionVersion {
		t.Fatalf("manifest version %q != bridge version %q", manifest.Version, ExtensionVersion)
	}
	for _, permission := range manifest.Permissions {
		if permission == "debugger" {
			t.Fatal("non-CDP extension must not request chrome.debugger")
		}
	}
	for _, required := range []string{"activeTab", "offscreen", "tabCapture"} {
		found := false
		for _, permission := range manifest.Permissions {
			found = found || permission == required
		}
		if !found {
			t.Errorf("recording permission %q is missing from manifest", required)
		}
	}
	if len(manifest.ContentScripts) != 0 || len(manifest.WebAccessibleResources) != 0 {
		t.Fatal("extension must not install persistent content scripts or expose resources")
	}
	if len(manifest.HostPermissions) != 1 || manifest.HostPermissions[0] != "<all_urls>" {
		t.Fatalf("captureVisibleTab requires the documented host permission: %#v", manifest.HostPermissions)
	}
	worker, err := os.ReadFile("../service_worker.js")
	if err != nil {
		t.Fatal(err)
	}
	text := string(worker)
	for _, required := range []string{"managedTabs.has", "GoWebDebugTool", "chrome.storage.local", `params.world || "MAIN"`, "captureVisibleTab", "page_geometry", "scroll_page", "CODE_NAV_FAILED", "isErrorPageFailure",
		// 版本匹配：hello 上报协议版本与能力清单，hello_ok 的匹配结果驱动提示
		"importScripts(\"version.js\")", "protocol_version: EXTENSION_PROTOCOL_VERSION", "capabilities: extensionCapabilities()", "applyVersionStatus(message)"} {
		if !strings.Contains(text, required) {
			t.Errorf("service worker missing contract marker %q", required)
		}
	}
	if strings.Contains(text, "chrome.debugger.") {
		t.Fatal("service worker contains a CDP debugger call")
	}
	// 扩展与桥接各有一份协议常量，必须一致：不一致时桥接会把扩展当成协议不匹配而拒绝协作
	versionJS, err := os.ReadFile("../version.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(versionJS), fmt.Sprintf("const EXTENSION_PROTOCOL_VERSION = %d;", ProtocolVersion)) {
		t.Fatalf("version.js protocol %s does not match bridge ProtocolVersion %d", strings.TrimSpace(string(versionJS)), ProtocolVersion)
	}
}

// 版本门禁表里登记的命令都必须是扩展分派表（或 look info）里真实存在的，否则永远不会被正确门禁。
func TestCommandMinVersionTableCoversRealExtensionCommands(t *testing.T) {
	worker, err := os.ReadFile("../service_worker.js")
	if err != nil {
		t.Fatal(err)
	}
	text := string(worker)
	for key := range commandMinVersion {
		name := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(key, "look:"), ":body"), ":advanced"), ":anti_bot")
		entry := regexp.MustCompile(`(?m)^\s+` + regexp.QuoteMeta(name) + `:`)
		// 分派表里的键（行首 name:）或 LOOK_INFOS 里的字符串（"name"）
		if !strings.Contains(text, `"`+name+`"`) && !entry.MatchString(text) {
			t.Errorf("commandMinVersion entry %q is not an action or look info of the extension", key)
		}
	}
}
