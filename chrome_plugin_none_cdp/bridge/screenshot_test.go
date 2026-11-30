package bridge

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"testing"
	"time"
)

// encodeSolidPNG builds a solid colour PNG used as a fake viewport capture.
func encodeSolidPNG(t *testing.T, width, height int, c color.RGBA) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, c)
		}
	}
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buffer.Bytes())
}

func TestStitchScreenshotComposesSegments(t *testing.T) {
	payload := map[string]any{
		"full_page":          true,
		"page_height":        100.0,
		"viewport_height":    50.0,
		"viewport_width":     100.0,
		"device_pixel_ratio": 2.0,
		"segments": []any{
			map[string]any{"index": 0, "scroll_y": 0.0, "viewport_height": 50.0, "data": encodeSolidPNG(t, 200, 100, color.RGBA{R: 255, A: 255})},
			map[string]any{"index": 1, "scroll_y": 50.0, "viewport_height": 50.0, "data": encodeSolidPNG(t, 200, 100, color.RGBA{B: 255, A: 255})},
		},
	}
	result, err := StitchScreenshot(payload)
	if err != nil {
		t.Fatalf("StitchScreenshot: %v", err)
	}
	stitched, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("unexpected result type %T", result)
	}
	if stitched["image_width"] != 200 || stitched["image_height"] != 200 {
		t.Fatalf("unexpected canvas size %vx%v", stitched["image_width"], stitched["image_height"])
	}
	encoded, _ := stitched["data"].(string)
	if encoded == "" {
		t.Fatal("stitched payload carries no image data")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("stitched payload is not base64: %v", err)
	}
	decoded, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("stitched payload is not a PNG: %v", err)
	}
	if decoded.Bounds().Dx() != 200 || decoded.Bounds().Dy() != 200 {
		t.Fatalf("decoded image size %v", decoded.Bounds())
	}
	top, _, _, _ := decoded.At(10, 10).RGBA()
	_, _, bottom, _ := decoded.At(10, 190).RGBA()
	if top>>8 != 255 {
		t.Errorf("top half should carry the first segment, got %v", top>>8)
	}
	if bottom>>8 != 255 {
		t.Errorf("bottom half should carry the second segment, got %v", bottom>>8)
	}
	segments, _ := stitched["segments"].([]ScreenshotSegment)
	if len(segments) != 2 {
		t.Fatalf("expected 2 segment descriptors, got %d", len(segments))
	}
	if segments[1].OffsetY != 100 {
		t.Errorf("second segment should start at y=100, got %d", segments[1].OffsetY)
	}
}

func TestStitchScreenshotKeepsPlainCapture(t *testing.T) {
	payload := map[string]any{"mime_type": "image/png", "data": "abc", "url": "https://example.com"}
	result, err := StitchScreenshot(payload)
	if err != nil {
		t.Fatalf("StitchScreenshot: %v", err)
	}
	kept, ok := result.(map[string]any)
	if !ok || kept["data"] != "abc" {
		t.Fatalf("plain capture must not be modified: %#v", result)
	}
}

func TestStitchScreenshotRejectsOversizedCanvas(t *testing.T) {
	payload := map[string]any{
		"page_height":     100000.0,
		"viewport_height": 1000.0,
		"viewport_width":  1000.0,
		"segments": []any{
			map[string]any{"index": 0, "scroll_y": 0.0, "data": encodeSolidPNG(t, 1000, 1000, color.RGBA{A: 255})},
		},
	}
	if _, err := StitchScreenshot(payload); err == nil {
		t.Fatal("expected an error for an oversized full-page canvas")
	}
}

func TestStitchScreenshotRejectsBrokenSegment(t *testing.T) {
	payload := map[string]any{
		"page_height":     100.0,
		"viewport_height": 50.0,
		"viewport_width":  100.0,
		"segments": []any{
			map[string]any{"index": 0, "scroll_y": 0.0, "data": "not-base64"},
		},
	}
	if _, err := StitchScreenshot(payload); err == nil {
		t.Fatal("expected an error for a malformed segment")
	}
}

// TestToolTimeoutAllowsFullPageScreenshot verifies that the MCP client waits
// long enough for a stitched full-page screenshot.
func TestToolTimeoutAllowsFullPageScreenshot(t *testing.T) {
	plain := ToolTimeout("plugin_look_page", map[string]any{"info": "screenshot"})
	full := ToolTimeout("plugin_look_page", map[string]any{"info": "screenshot", "params": map[string]any{"full_page": true}})
	if full <= plain {
		t.Fatalf("full page timeout %s must exceed the plain screenshot timeout %s", full, plain)
	}
	if full < 180*time.Second {
		t.Fatalf("full page timeout %s is too short for a stitched capture", full)
	}
}

// TestLookEndpointStitchesFullPageScreenshot drives the whole REST path with a
// fake extension that answers a full-page screenshot request with segments.
func TestLookEndpointStitchesFullPageScreenshot(t *testing.T) {
	s, ts := testHTTPServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)

	body, _ := json.Marshal(map[string]any{
		"page_id": "ext_1",
		"info":    "screenshot",
		"params":  map[string]any{"full_page": true},
	})
	type outcome struct {
		envelope Envelope
		err      error
	}
	results := make(chan outcome, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/pages/look", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+s.cfg.AuthToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			results <- outcome{err: err}
			return
		}
		defer resp.Body.Close()
		var envelope Envelope
		if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
			results <- outcome{err: err}
			return
		}
		results <- outcome{envelope: envelope}
	}()

	var command Command
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := conn.ReadJSON(&command); err != nil {
		t.Fatalf("read command: %v", err)
	}
	if command.Action != "look" {
		t.Fatalf("unexpected action %q", command.Action)
	}
	if full, _ := command.Params["full_page"].(bool); !full {
		t.Fatalf("full_page flag did not reach the extension: %#v", command.Params)
	}
	_ = conn.WriteJSON(CommandResult{
		Type: "result",
		ID:   command.ID,
		OK:   true,
		Data: map[string]any{
			"full_page":          true,
			"page_height":        50.0,
			"viewport_height":    50.0,
			"viewport_width":     100.0,
			"device_pixel_ratio": 1.0,
			"segments": []any{
				map[string]any{"index": 0, "scroll_y": 0.0, "viewport_height": 50.0, "data": encodeSolidPNG(t, 100, 50, color.RGBA{G: 200, A: 255})},
			},
		},
	})

	select {
	case result := <-results:
		if result.err != nil {
			t.Fatalf("request failed: %v", result.err)
		}
		if result.envelope.Code != CodeOK {
			t.Fatalf("code = %d, message = %s", result.envelope.Code, result.envelope.Message)
		}
		data, ok := result.envelope.Data.(map[string]any)
		if !ok {
			t.Fatalf("unexpected data type %T", result.envelope.Data)
		}
		encoded, _ := data["data"].(string)
		if encoded == "" {
			t.Fatal("stitched screenshot is missing")
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatalf("stitched screenshot is not base64: %v", err)
		}
		decoded, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("stitched screenshot is not a PNG: %v", err)
		}
		if decoded.Bounds().Dx() != 100 || decoded.Bounds().Dy() != 50 {
			t.Fatalf("unexpected stitched size %v", decoded.Bounds())
		}
		if data["full_page"] != true {
			t.Errorf("full_page flag missing in the response: %#v", data)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the stitched screenshot")
	}
}

// TestLookEndpointReportsCaptureFailure verifies that a capture failure is
// reported with the dedicated capture error code instead of a generic one.
func TestLookEndpointReportsCaptureFailure(t *testing.T) {
	s, ts := testHTTPServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)

	body, _ := json.Marshal(map[string]any{
		"page_id": "ext_1",
		"info":    "screenshot",
		"params":  map[string]any{"full_page": true},
	})
	type outcome struct {
		envelope Envelope
		err      error
	}
	results := make(chan outcome, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/pages/look", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+s.cfg.AuthToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			results <- outcome{err: err}
			return
		}
		defer resp.Body.Close()
		var envelope Envelope
		if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
			results <- outcome{err: err}
			return
		}
		results <- outcome{envelope: envelope}
	}()

	var command Command
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := conn.ReadJSON(&command); err != nil {
		t.Fatalf("read command: %v", err)
	}
	_ = conn.WriteJSON(CommandResult{
		Type:    "result",
		ID:      command.ID,
		OK:      false,
		Code:    CodeCaptureFailed,
		Message: "visible tab capture failed: the window is minimized",
	})

	select {
	case result := <-results:
		if result.err != nil {
			t.Fatalf("request failed: %v", result.err)
		}
		if result.envelope.Code != CodeCaptureFailed {
			t.Fatalf("code = %d, want %d", result.envelope.Code, CodeCaptureFailed)
		}
		if !strings.Contains(result.envelope.Message, "capture failed") {
			t.Errorf("unexpected message %q", result.envelope.Message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the capture failure")
	}
}
