package main

import (
	"context"
	"fmt"
	"math/rand"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

// actHumanClick simulates human-like click behavior with Bezier curve mouse movement.
// It generates a random starting point near the element, moves along a curved path
// to the target, and then clicks with realistic timing.
func actHumanClick(e *PageEntry, p map[string]any) (any, error) {
	selector, ok := p["selector"].(string)
	if !ok {
		return nil, fmt.Errorf("%w: selector is required", ErrInvalidParam)
	}

	// Get element bounding box using JavaScript
	var box []float64
	err := chromedp.Run(e.Ctx,
		chromedp.Evaluate(`(function() {
			var el = document.querySelector('`+selector+`');
			if (!el) return null;
			var rect = el.getBoundingClientRect();
			return [rect.x, rect.y, rect.width, rect.height];
		})()`, &box),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to get element bounding box: %w", err)
	}
	if box == nil {
		return nil, fmt.Errorf("element not found: %s", selector)
	}

	// box = [x, y, width, height]
	elemCenterX := box[0] + box[2]/2
	elemCenterY := box[1] + box[3]/2

	// Generate random starting point in viewport (20-80% of screen)
	startX := 200 + rand.Float64()*400 // 200-600
	startY := 200 + rand.Float64()*300 // 200-500

	// Generate control points for Bezier curve
	// Control point 1: offset from start
	cp1X := startX + (elemCenterX-startX)*0.3 + (rand.Float64()-0.5)*100
	cp1Y := startY + (elemCenterY-startY)*0.3 + (rand.Float64()-0.5)*100
	// Control point 2: offset from end
	cp2X := elemCenterX - (elemCenterX-startX)*0.3 + (rand.Float64()-0.5)*100
	cp2Y := elemCenterY - (elemCenterY-startY)*0.3 + (rand.Float64()-0.5)*100

	// Generate points along the Bezier curve
	points := cubicBezier(startX, startY, cp1X, cp1Y, cp2X, cp2Y, elemCenterX, elemCenterY, 12)

	// Move mouse along the curve with random delays
	for i, pt := range points {
		if i > 0 {
			// Random delay between 10-30ms for intermediate moves
			time.Sleep(10 + time.Duration(rand.Intn(20))*time.Millisecond)
		}
		err := chromedp.Run(e.Ctx,
			chromedp.ActionFunc(func(ctx context.Context) error {
				return input.DispatchMouseEvent(input.MouseMoved, pt[0], pt[1]).Do(ctx)
			}),
		)
		if err != nil {
			return nil, fmt.Errorf("failed to move mouse: %w", err)
		}
	}

	// Add a small pause before clicking (50-150ms)
	time.Sleep(50 + time.Duration(rand.Intn(100))*time.Millisecond)

	// Click at element center
	err = chromedp.Run(e.Ctx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			return input.DispatchMouseEvent(input.MousePressed, elemCenterX, elemCenterY).
				WithButton(input.Left).
				WithClickCount(1).Do(ctx)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to press mouse button: %w", err)
	}

	// Small delay before release (30-80ms)
	time.Sleep(30 + time.Duration(rand.Intn(50))*time.Millisecond)

	err = chromedp.Run(e.Ctx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			return input.DispatchMouseEvent(input.MouseReleased, elemCenterX, elemCenterY).
				WithButton(input.Left).
				WithClickCount(1).Do(ctx)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to release mouse button: %w", err)
	}

	return map[string]any{
		"action":   "human_click",
		"selector": selector,
		"position": map[string]float64{
			"x": elemCenterX,
			"y": elemCenterY,
		},
	}, nil
}

// actHumanInput simulates human-like typing with random delays between keystrokes.
// It adds occasional word boundaries (longer pauses) every 5-10 characters.
func actHumanInput(e *PageEntry, p map[string]any) (any, error) {
	selector, ok := p["selector"].(string)
	if !ok {
		return nil, fmt.Errorf("%w: selector is required", ErrInvalidParam)
	}

	text, ok := p["text"].(string)
	if !ok {
		return nil, fmt.Errorf("%w: text is required", ErrInvalidParam)
	}

	// Focus the element using JavaScript (more reliable than SendKeys for empty focus)
	err := chromedp.Run(e.Ctx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			return chromedp.Evaluate(fmt.Sprintf(`
				(function() {
					var el = document.querySelector(%q);
					if (!el) return false;
					el.focus();
					return true;
				})()
			`, selector), nil).Do(ctx)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to focus element: %v", ErrActionFailed, err)
	}

	// Small pause before starting to type (100-300ms)
	time.Sleep(100 + time.Duration(rand.Intn(200))*time.Millisecond)

	// Type each character with random delays
	charsSinceLastBoundary := 0
	nextBoundary := 5 + rand.Intn(6) // 5-10 characters before next word boundary

	for _, char := range text {
		// Type the character
		err := chromedp.Run(e.Ctx,
			chromedp.ActionFunc(func(ctx context.Context) error {
				// Key down
				if err := input.DispatchKeyEvent(input.KeyDown).
					WithText(string(char)).Do(ctx); err != nil {
					return err
				}
				return nil
			}),
		)
		if err != nil {
			return nil, fmt.Errorf("failed to type character: %w", err)
		}

		charsSinceLastBoundary++

		// Determine delay
		var delay time.Duration
		if charsSinceLastBoundary >= nextBoundary {
			// Word boundary: longer pause (200-500ms)
			delay = time.Duration(200+rand.Intn(300)) * time.Millisecond
			charsSinceLastBoundary = 0
			nextBoundary = 5 + rand.Intn(6) // Reset for next boundary
		} else {
			// Normal character: random delay (50-200ms)
			delay = time.Duration(50+rand.Intn(150)) * time.Millisecond
		}

		time.Sleep(delay)
	}

	return map[string]any{
		"action":   "human_input",
		"selector": selector,
		"text":     text,
	}, nil
}

// cubicBezier generates n points along a cubic Bezier curve.
// The curve is defined by start point (x0,y0), two control points (cx1,cy1) and (cx2,cy2),
// and end point (x1,y1).
func cubicBezier(x0, y0, cx1, cy1, cx2, cy2, x1, y1 float64, n int) [][2]float64 {
	points := make([][2]float64, n)
	for i := 0; i < n; i++ {
		t := float64(i) / float64(n-1)
		// Cubic Bezier formula: B(t) = (1-t)^3*P0 + 3*(1-t)^2*t*P1 + 3*(1-t)*t^2*P2 + t^3*P3
		u := 1 - t
		u2 := u * u
		u3 := u2 * u
		t2 := t * t
		t3 := t2 * t

		x := u3*x0 + 3*u2*t*cx1 + 3*u*t2*cx2 + t3*x1
		y := u3*y0 + 3*u2*t*cy1 + 3*u*t2*cy2 + t3*y1

		points[i] = [2]float64{x, y}
	}
	return points
}
