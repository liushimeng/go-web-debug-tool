package recorder

import (
	"image"
	"image/color"
	"math"
	"sync"
	"time"
)

// overlay 在帧上绘制虚拟光标与点击涟漪。
//
// 光标只画在视频帧上，绝不注入页面 DOM/JS：对站点不可见、不改动布局，
// 这也是非 CDP 插件模式可以保持低可观测性的原因之一。
// 坐标输入是页面 CSS 像素，按 ViewportWidth/Height 映射到帧像素。
type overlay struct {
	enabled bool
	vw      float64
	vh      float64

	mu        sync.Mutex
	visible   bool
	fromX     float64
	fromY     float64
	toX       float64
	toY       float64
	moveStart time.Time
	moveDur   time.Duration
	ripples   []ripple
	closed    bool
}

type ripple struct {
	x  float64
	y  float64
	at time.Time
}

const (
	cursorMoveDefault = 350 * time.Millisecond
	rippleDuration    = 450 * time.Millisecond
)

func newOverlay(enabled bool, viewportWidth, viewportHeight float64) *overlay {
	return &overlay{enabled: enabled, vw: viewportWidth, vh: viewportHeight}
}

func (o *overlay) moveTo(x, y float64, d time.Duration) {
	if !o.enabled {
		return
	}
	if d <= 0 {
		d = cursorMoveDefault
	}
	now := time.Now()
	o.mu.Lock()
	curX, curY, visible := o.positionLocked(now)
	if !visible {
		curX, curY = x, y
	}
	o.fromX, o.fromY = curX, curY
	o.toX, o.toY = x, y
	o.moveStart = now
	o.moveDur = d
	o.visible = true
	o.mu.Unlock()
}

func (o *overlay) set(x, y float64) {
	if !o.enabled {
		return
	}
	o.mu.Lock()
	o.fromX, o.fromY = x, y
	o.toX, o.toY = x, y
	o.moveStart = time.Now()
	o.moveDur = time.Millisecond
	o.visible = true
	o.mu.Unlock()
}

func (o *overlay) ripple(x, y float64) {
	if !o.enabled {
		return
	}
	o.mu.Lock()
	o.visible = true
	o.ripples = append(o.ripples, ripple{x: x, y: y, at: time.Now()})
	if len(o.ripples) > 16 {
		o.ripples = o.ripples[len(o.ripples)-16:]
	}
	o.mu.Unlock()
}

func (o *overlay) close() {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
}

func (o *overlay) positionLocked(t time.Time) (float64, float64, bool) {
	if !o.visible {
		return 0, 0, false
	}
	elapsed := t.Sub(o.moveStart)
	if o.moveDur <= 0 || elapsed >= o.moveDur {
		return o.toX, o.toY, true
	}
	if elapsed < 0 {
		elapsed = 0
	}
	// ease-out cubic：光标先快后慢地停到目标上，接近人手移动。
	p := float64(elapsed) / float64(o.moveDur)
	ease := 1 - math.Pow(1-p, 3)
	return o.fromX + (o.toX-o.fromX)*ease, o.fromY + (o.toY-o.fromY)*ease, true
}

func (o *overlay) position(t time.Time) (float64, float64, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.positionLocked(t)
}

// active 报告 t 时刻是否有叠层内容需要绘制（没有时调用方可以省掉整帧解码）。
func (o *overlay) active(t time.Time) bool {
	if !o.enabled {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return false
	}
	if o.visible {
		return true
	}
	return len(o.liveRipplesLocked(t)) > 0
}

func (o *overlay) liveRipplesLocked(t time.Time) []ripple {
	live := o.ripples[:0]
	for _, r := range o.ripples {
		if t.Sub(r.at) < rippleDuration && t.Sub(r.at) >= 0 {
			live = append(live, r)
		}
	}
	o.ripples = live
	return live
}

// draw 把叠层画到帧上。img 由调用方解码得到。
func (o *overlay) draw(img *image.RGBA, t time.Time) {
	if !o.enabled {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return
	}
	bounds := img.Bounds()
	frameW := float64(bounds.Dx())
	frameH := float64(bounds.Dy())
	sx, sy := 1.0, 1.0
	if o.vw > 0 {
		sx = frameW / o.vw
	}
	if o.vh > 0 {
		sy = frameH / o.vh
	}
	scale := math.Max(0.75, math.Min(3, frameH/720))
	for _, r := range o.liveRipplesLocked(t) {
		progress := float64(t.Sub(r.at)) / float64(rippleDuration)
		radius := (6 + 34*progress) * scale
		alpha := uint8(200 * (1 - progress))
		ring := color.RGBA{R: 255, G: 190, B: 40, A: alpha}
		drawRing(img, r.x*sx, r.y*sy, radius, math.Max(1.2, 2*scale), ring)
		if progress < 0.25 {
			stamp(img, r.x*sx, r.y*sy, 4*scale, color.RGBA{R: 255, G: 200, B: 60, A: 220})
		}
	}
	x, y, visible := o.positionLocked(t)
	if !visible {
		return
	}
	drawCursor(img, x*sx, y*sy, scale)
}

var cursorShape = [][2]float64{
	{0, 0}, {0, 22}, {6, 17}, {10, 26}, {13, 24}, {9, 15}, {17, 15},
}

func drawCursor(img *image.RGBA, x, y, scale float64) {
	points := make([][2]float64, len(cursorShape))
	for i, p := range cursorShape {
		points[i] = [2]float64{x + p[0]*scale, y + p[1]*scale}
	}
	fillPolygon(img, points, color.RGBA{R: 20, G: 20, B: 20, A: 255})
	inner := make([][2]float64, len(cursorShape))
	for i, p := range cursorShape {
		inner[i] = [2]float64{x + (p[0]+1.2)*scale, y + (p[1]+1.2)*scale}
	}
	// 白色主体 + 深色描边：亮暗背景上都读得出光标。
	for i := 0; i < len(points); i++ {
		a := points[i]
		b := points[(i+1)%len(points)]
		drawLine(img, a[0], a[1], b[0], b[1], math.Max(1, 1.6*scale), color.RGBA{R: 20, G: 20, B: 20, A: 255})
	}
	fillPolygon(img, inner, color.RGBA{R: 255, G: 255, B: 255, A: 255})
}

func stamp(img *image.RGBA, cx, cy, radius float64, c color.RGBA) {
	if radius <= 0 {
		return
	}
	minX := int(math.Floor(cx - radius))
	maxX := int(math.Ceil(cx + radius))
	minY := int(math.Floor(cy - radius))
	maxY := int(math.Ceil(cy + radius))
	for py := minY; py <= maxY; py++ {
		for px := minX; px <= maxX; px++ {
			dx := float64(px) + 0.5 - cx
			dy := float64(py) + 0.5 - cy
			if dx*dx+dy*dy <= radius*radius {
				blend(img, px, py, c)
			}
		}
	}
}

func drawLine(img *image.RGBA, x0, y0, x1, y1, thickness float64, c color.RGBA) {
	distance := math.Hypot(x1-x0, y1-y0)
	steps := int(math.Ceil(distance))
	if steps < 1 {
		steps = 1
	}
	for i := 0; i <= steps; i++ {
		p := float64(i) / float64(steps)
		stamp(img, x0+(x1-x0)*p, y0+(y1-y0)*p, thickness/2, c)
	}
}

func drawRing(img *image.RGBA, cx, cy, radius, thickness float64, c color.RGBA) {
	if radius <= 0 {
		return
	}
	steps := int(math.Max(24, radius))
	for i := 0; i < steps; i++ {
		angle := 2 * math.Pi * float64(i) / float64(steps)
		stamp(img, cx+radius*math.Cos(angle), cy+radius*math.Sin(angle), thickness/2, c)
	}
}

func fillPolygon(img *image.RGBA, points [][2]float64, c color.RGBA) {
	if len(points) < 3 {
		return
	}
	minY, maxY := points[0][1], points[0][1]
	for _, p := range points {
		minY = math.Min(minY, p[1])
		maxY = math.Max(maxY, p[1])
	}
	for py := int(math.Floor(minY)); py <= int(math.Ceil(maxY)); py++ {
		center := float64(py) + 0.5
		var crossings []float64
		for i := 0; i < len(points); i++ {
			a := points[i]
			b := points[(i+1)%len(points)]
			if (a[1] <= center && b[1] > center) || (b[1] <= center && a[1] > center) {
				crossings = append(crossings, a[0]+(center-a[1])/(b[1]-a[1])*(b[0]-a[0]))
			}
		}
		for i := 0; i+1 < len(crossings); i += 2 {
			left, right := crossings[i], crossings[i+1]
			if left > right {
				left, right = right, left
			}
			for px := int(math.Ceil(left - 0.5)); px <= int(math.Floor(right-0.5)); px++ {
				blend(img, px, py, c)
			}
		}
	}
}

func blend(img *image.RGBA, x, y int, c color.RGBA) {
	if !image.Pt(x, y).In(img.Bounds()) {
		return
	}
	if c.A == 255 {
		img.SetRGBA(x, y, c)
		return
	}
	dst := img.RGBAAt(x, y)
	alpha := float64(c.A) / 255
	out := color.RGBA{
		R: uint8(float64(c.R)*alpha + float64(dst.R)*(1-alpha)),
		G: uint8(float64(c.G)*alpha + float64(dst.G)*(1-alpha)),
		B: uint8(float64(c.B)*alpha + float64(dst.B)*(1-alpha)),
		A: 255,
	}
	img.SetRGBA(x, y, out)
}
