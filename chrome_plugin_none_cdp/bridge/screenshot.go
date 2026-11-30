package bridge

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
)

// MaxStitchedPixels caps the pixel count of one composed full-page image.
// A 4K retina viewport (3840 device px wide) already needs ~10 000 device px
// of height to stay below the cap, which covers realistic article pages while
// keeping the worst case allocation bounded.
const MaxStitchedPixels = 40_000_000

// ScreenshotSegment is the geometry of one captured viewport slice.
type ScreenshotSegment struct {
	Index          int     `json:"index"`
	ScrollY        float64 `json:"scroll_y"`
	ViewportHeight float64 `json:"viewport_height"`
	Width          int     `json:"width"`
	Height         int     `json:"height"`
	OffsetY        int     `json:"offset_y"`
}

// StitchScreenshot composes the scroll-and-stitch segments reported by the
// extension into a single PNG. A payload without segments (a plain visible
// window capture) is returned unchanged.
func StitchScreenshot(data any) (any, error) {
	payload, ok := data.(map[string]any)
	if !ok {
		return data, nil
	}
	rawSegments, hasSegments := payload["segments"]
	if !hasSegments {
		return data, nil
	}
	list, ok := rawSegments.([]any)
	if !ok || len(list) == 0 {
		return nil, fmt.Errorf("full-page screenshot reported no segments")
	}

	viewportHeight := numberValue(payload["viewport_height"])
	viewportWidth := numberValue(payload["viewport_width"])
	pageHeight := numberValue(payload["page_height"])
	if pageHeight <= 0 {
		return nil, fmt.Errorf("full-page screenshot reported an invalid page height")
	}

	segments := make([]ScreenshotSegment, 0, len(list))
	images := make([]image.Image, 0, len(list))
	scaleX := 0.0
	scaleY := 0.0
	for index, item := range list {
		segment, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("full-page screenshot segment %d is malformed", index)
		}
		encoded, _ := segment["data"].(string)
		if encoded == "" {
			return nil, fmt.Errorf("full-page screenshot segment %d carries no image data", index)
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("full-page screenshot segment %d is not valid base64: %w", index, err)
		}
		decoded, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("full-page screenshot segment %d is not a valid PNG: %w", index, err)
		}
		bounds := decoded.Bounds()
		if scaleX == 0 && scaleY == 0 {
			scaleX, scaleY = segmentScale(bounds.Dx(), bounds.Dy(), viewportWidth, viewportHeight)
		}
		segments = append(segments, ScreenshotSegment{
			Index:          index,
			ScrollY:        numberValue(segment["scroll_y"]),
			ViewportHeight: numberValue(segment["viewport_height"]),
			Width:          bounds.Dx(),
			Height:         bounds.Dy(),
		})
		images = append(images, decoded)
	}
	if scaleX == 0 || scaleY == 0 {
		return nil, fmt.Errorf("full-page screenshot geometry is unusable")
	}

	totalWidth := int(math.Round(viewportWidth * scaleX))
	totalHeight := int(math.Round(pageHeight * scaleY))
	if totalWidth <= 0 {
		totalWidth = segments[0].Width
	}
	if totalHeight <= 0 {
		totalHeight = segments[0].Height
	}
	if int64(totalWidth)*int64(totalHeight) > int64(MaxStitchedPixels) {
		return nil, fmt.Errorf("full-page screenshot would be %dx%d pixels which exceeds the %d pixel limit; lower max_height", totalWidth, totalHeight, MaxStitchedPixels)
	}

	canvas := image.NewRGBA(image.Rect(0, 0, totalWidth, totalHeight))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	for index, decoded := range images {
		bounds := decoded.Bounds()
		offsetY := int(math.Round(segments[index].ScrollY * scaleY))
		if offsetY < 0 {
			offsetY = 0
		}
		segments[index].OffsetY = offsetY
		draw.Draw(canvas,
			image.Rect(0, offsetY, bounds.Dx(), offsetY+bounds.Dy()),
			decoded, bounds.Min, draw.Over)
	}

	var buffer bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.DefaultCompression}
	if err := encoder.Encode(&buffer, canvas); err != nil {
		return nil, fmt.Errorf("encode stitched full-page screenshot: %w", err)
	}

	payload["data"] = base64.StdEncoding.EncodeToString(buffer.Bytes())
	payload["mime_type"] = "image/png"
	payload["encoding"] = "base64"
	payload["full_page"] = true
	payload["image_width"] = totalWidth
	payload["image_height"] = totalHeight
	payload["segment_count"] = len(segments)
	payload["segments"] = segments
	return payload, nil
}

// segmentScale derives the device pixel ratio from the captured PNG and the
// CSS viewport reported by the page.
func segmentScale(pixelWidth, pixelHeight int, viewportWidth, viewportHeight float64) (float64, float64) {
	scaleX := 1.0
	scaleY := 1.0
	if viewportWidth > 0 && pixelWidth > 0 {
		scaleX = float64(pixelWidth) / viewportWidth
	}
	if viewportHeight > 0 && pixelHeight > 0 {
		scaleY = float64(pixelHeight) / viewportHeight
	}
	return scaleX, scaleY
}

func numberValue(value any) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case json.Number:
		parsed, err := v.Float64()
		if err == nil {
			return parsed
		}
	}
	return 0
}
