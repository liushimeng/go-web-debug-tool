package bridge

import (
	"encoding/json"
	"os"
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
	for _, required := range []string{"managedTabs.has", "GoWebDebugTool", "chrome.storage.local", `params.world || "MAIN"`, "captureVisibleTab", "page_geometry", "scroll_page", "CODE_NAV_FAILED", "isErrorPageFailure"} {
		if !strings.Contains(text, required) {
			t.Errorf("service worker missing contract marker %q", required)
		}
	}
	if strings.Contains(text, "chrome.debugger.") {
		t.Fatal("service worker contains a CDP debugger call")
	}
}
