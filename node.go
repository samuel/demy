package demy

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"reflect"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/qr"
)

type layoutDir int

const (
	dirVertical layoutDir = iota
	dirHorizontal
)

// nodeSize holds a measured width and height in pixels, and the distance from
// the top to the first line of text's baseline (0 if there is none).
type nodeSize struct{ w, h, baseline float64 }

// nodeRect holds a node's assigned bounds in pixels.
type nodeRect struct{ x, y, w, h float64 }

// renderState is shared by every pass of one render.
type renderState struct {
	ctx context.Context
	err error // the context's error once it's done
}

// stopped reports whether the render's context is done. A nil renderState
// never stops.
func (s *renderState) stopped() bool {
	if s == nil {
		return false
	}
	if s.err == nil {
		s.err = s.ctx.Err()
	}
	return s.err != nil
}

// stoppedAtRow is stopped for loops over pixel rows. It checks the context only
// every few rows.
func (s *renderState) stoppedAtRow(y int) bool { return y%16 == 0 && s.stopped() }

// stopErr returns the error for a stopped render.
func (s *renderState) stopErr() error {
	return fmt.Errorf("demy: render stopped: %w", s.err)
}

// measureCtx carries context for the measure pass.
type measureCtx struct {
	rs     *renderState
	fonts  map[string]*FontFamily
	dpmm   float64
	scale  float64
	availW float64
	availH float64
}

// unbounded is the available size on an axis with no constraint.
const unbounded = math.MaxFloat32

// isUnbounded reports whether an available size is effectively unconstrained.
func isUnbounded(v float64) bool { return v > 1e9 }

// with returns a copy of mctx with the given available size. Unbounded sizes
// are normalized so they compare equal in measureMemo.
func (mctx *measureCtx) with(availW, availH float64) *measureCtx {
	if isUnbounded(availW) {
		availW = unbounded
	}
	if isUnbounded(availH) {
		availH = unbounded
	}
	c := *mctx
	c.availW = availW
	c.availH = availH
	return &c
}

// drawCtx carries context for the draw pass.
type drawCtx struct {
	rs        *renderState
	p         *painter
	dpmm      float64 // logical DPMM (physical DPMM / scale)
	scale     float64
	roles     Roles
	fonts     map[string]*FontFamily
	quant     *quantizer // output palette for per-image dithering; nil when not quantizing
	textBlits []textBlit
	clip      image.Rectangle // physical-pixel clip for bitmap text and clipped sub-canvases
	err       error           // first error encountered while drawing
}

// setErr records err if no earlier draw error has been recorded.
func (dctx *drawCtx) setErr(err error) {
	if dctx.err == nil {
		dctx.err = err
	}
}

// memoSize is the number of measurements measureMemo keeps per node.
const memoSize = 4

// measureMemo remembers a node's recent measurements along with the
// measure-time state its layout reads (S). Measuring again at a remembered
// available size returns the remembered result and restores that state.
// Restoring a node doesn't restore its descendants, so containers re-measure
// each child at its recorded size before laying it out (childSizes.layout).
type measureMemo[S any] struct {
	entries [memoSize]memoEntry[S]
	n       int // valid entries
	next    int // entry to replace next
}

type memoEntry[S any] struct {
	availW, availH float64
	size           nodeSize
	state          S
}

// do returns the node's size at mctx's available size, calling measure on a
// miss. measure must store fresh values in *state rather than modifying the
// remembered ones in place.
func (m *measureMemo[S]) do(mctx *measureCtx, state *S, measure func(*measureCtx) nodeSize) nodeSize {
	for i := range m.n {
		if e := &m.entries[i]; e.availW == mctx.availW && e.availH == mctx.availH {
			*state = e.state
			return e.size
		}
	}
	size := measure(mctx)
	m.entries[m.next] = memoEntry[S]{availW: mctx.availW, availH: mctx.availH, size: size, state: *state}
	m.next = (m.next + 1) % memoSize
	m.n = min(m.n+1, memoSize)
	return size
}

// childSizes records how a container measured its children: the available
// size each child was last measured with and the result.
type childSizes struct {
	mctx  *measureCtx
	avail []nodeSize
	sizes []nodeSize
}

func newChildSizes(mctx *measureCtx, n int) childSizes {
	return childSizes{mctx: mctx, avail: make([]nodeSize, n), sizes: make([]nodeSize, n)}
}

// measure measures child i at the given available size and records the
// result. Once the render is stopped, children are no longer measured.
func (c *childSizes) measure(i int, child node, availW, availH float64) nodeSize {
	if c.mctx.rs.stopped() {
		return nodeSize{}
	}
	mctx := c.mctx.with(availW, availH)
	c.avail[i] = nodeSize{w: mctx.availW, h: mctx.availH}
	c.sizes[i] = child.measure(mctx)
	return c.sizes[i]
}

// layout lays out child i. It first re-measures the child at its recorded size,
// which hits the child's memo and restores the state from that measurement.
// The child may have been measured at other sizes since.
func (c *childSizes) layout(i int, child node, bounds nodeRect) {
	if c.mctx.rs.stopped() {
		return
	}
	child.measure(c.mctx.with(c.avail[i].w, c.avail[i].h))
	child.layout(bounds)
}

// firstBaseline returns the baseline of the first child that has one, or 0.
func (c *childSizes) firstBaseline() float64 {
	for _, s := range c.sizes {
		if s.baseline > 0 {
			return s.baseline
		}
	}
	return 0
}

// clone returns a copy that can be modified without changing remembered state.
func (c childSizes) clone() childSizes {
	return childSizes{mctx: c.mctx, avail: slices.Clone(c.avail), sizes: slices.Clone(c.sizes)}
}

// stackWeight returns the weight of a stack child that shares the space left
// by the other children, and whether n is one.
func stackWeight(n node) (weight float64, ok bool) {
	switch v := n.(type) {
	case *spacerNode:
		return v.weight, true
	case *weightedNode:
		return v.weight, true
	}
	return 0, false
}

func hasWeights(children []node) bool {
	return slices.ContainsFunc(children, func(n node) bool {
		_, ok := stackWeight(n)
		return ok
	})
}

// fillsWidth reports whether n spans its container's width, even when it was
// measured without a width limit and so reported a smaller size.
func fillsWidth(n node) bool {
	switch v := n.(type) {
	case *dividerNode:
		return v.isHorizontal
	case *hstackNode:
		return hasWeights(v.children)
	}
	return false
}

// fillsHeight is fillsWidth for height.
func fillsHeight(n node) bool {
	switch v := n.(type) {
	case *dividerNode:
		return !v.isHorizontal
	case *vstackNode:
		return hasWeights(v.children)
	}
	return false
}

// stackLength returns the main-axis size of a stack's content, given each
// child's. Weighted children and spacers fill the available size. If that is
// unbounded, the result is the smallest size at which every weighted child's
// share holds its natural size.
func stackLength(children []node, avail, gap float64, size func(i int) float64) float64 {
	var fixed, totalWeight, unit float64
	for i, child := range children {
		if i > 0 {
			fixed += gap
		}
		if w, ok := stackWeight(child); !ok {
			fixed += size(i)
		} else if w > 0 {
			totalWeight += w
			unit = math.Max(unit, size(i)/w)
		}
	}
	switch {
	case totalWeight == 0:
		return fixed
	case isUnbounded(avail):
		return math.Min(fixed+unit*totalWeight, unbounded)
	default:
		return math.Max(fixed, avail)
	}
}

// stackUnit returns the main-axis size a stack of the given length gives each
// unit of weight.
func stackUnit(children []node, length, gap float64, size func(i int) float64) float64 {
	var fixed, totalWeight float64
	for i, child := range children {
		if i > 0 {
			fixed += gap
		}
		if w, ok := stackWeight(child); ok {
			totalWeight += w
		} else {
			fixed += size(i)
		}
	}
	if totalWeight == 0 {
		return 0
	}
	return math.Max(0, length-fixed) / totalWeight
}

// widthCap returns the largest width limit at which widths, each reduced to
// the limit, fit in avail. Widths under the limit are unaffected, so only the
// widest shrink. It returns unbounded if they already fit.
func widthCap(widths []float64, avail float64) float64 {
	var total float64
	for _, w := range widths {
		total += w
	}
	if total <= avail {
		return unbounded
	}
	sorted := slices.Sorted(slices.Values(widths))
	for i, w := range sorted {
		share := math.Max(0, avail) / float64(len(sorted)-i)
		if w >= share {
			return share
		}
		avail -= w
	}
	return unbounded
}

// node is the interface all layout and widget nodes implement.
type node interface {
	measure(mctx *measureCtx) nodeSize
	layout(bounds nodeRect)
	draw(dctx *drawCtx)
}

// --- vstackNode ---

type vstackNode struct {
	memo     measureMemo[childSizes]
	m        childSizes
	gap      float64
	padding  float64
	align    Alignment
	children []node
	bounds   nodeRect
}

func (n *vstackNode) measure(mctx *measureCtx) nodeSize {
	return n.memo.do(mctx, &n.m, n.measureUncached)
}

func (n *vstackNode) measureUncached(mctx *measureCtx) nodeSize {
	innerW := math.Max(0, mctx.availW-2*n.padding)
	n.m = newChildSizes(mctx, len(n.children))
	var maxW float64
	for i, child := range n.children {
		maxW = math.Max(maxW, n.m.measure(i, child, innerW, unbounded).w)
	}
	innerH := stackLength(n.children, math.Max(0, mctx.availH-2*n.padding), n.gap, n.childH)
	return nodeSize{w: maxW + 2*n.padding, h: innerH + 2*n.padding, baseline: n.baseline(innerH)}
}

func (n *vstackNode) childH(i int) float64 { return n.m.sizes[i].h }

// baseline returns the baseline of the first child that has one, for a stack
// whose content is innerH tall.
func (n *vstackNode) baseline(innerH float64) float64 {
	unitH := stackUnit(n.children, innerH, n.gap, n.childH)
	y := n.padding
	for i, child := range n.children {
		if b := n.m.sizes[i].baseline; b > 0 {
			return y + b
		}
		if w, ok := stackWeight(child); ok {
			y += unitH * w
		} else {
			y += n.childH(i)
		}
		y += n.gap
	}
	return 0
}

func (n *vstackNode) layout(bounds nodeRect) {
	n.bounds = bounds
	innerX := bounds.x + n.padding
	innerY := bounds.y + n.padding
	innerW := math.Max(0, bounds.w-2*n.padding)
	innerH := math.Max(0, bounds.h-2*n.padding)

	unitH := stackUnit(n.children, innerH, n.gap, n.childH)

	y := innerY
	for i, child := range n.children {
		if i > 0 {
			y += n.gap
		}
		childW, childH := n.m.sizes[i].w, n.childH(i)
		weight, weighted := stackWeight(child)
		if weighted {
			childH = unitH * weight
		}
		childX := innerX
		childLayoutW := innerW
		if !weighted && !fillsWidth(child) && childW < innerW {
			switch n.align {
			case AlignCenter:
				childX = innerX + (innerW-childW)/2
				childLayoutW = childW
			case AlignEnd:
				childX = innerX + innerW - childW
				childLayoutW = childW
			case AlignStart, AlignBaseline:
			}
		}
		n.m.layout(i, child, nodeRect{x: childX, y: y, w: childLayoutW, h: childH})
		y += childH
	}
}

func (n *vstackNode) draw(dctx *drawCtx) {
	drawChildren(dctx, n.children)
}

// --- hstackNode ---

type hstackNode struct {
	memo     measureMemo[childSizes]
	m        childSizes
	gap      float64
	padding  float64
	align    Alignment
	children []node
	bounds   nodeRect
}

func (n *hstackNode) measure(mctx *measureCtx) nodeSize {
	return n.memo.do(mctx, &n.m, n.measureUncached)
}

// measureUncached measures children at their natural width first. That
// measurement doesn't depend on the stack's own size, so it is shared by every
// size the stack is measured at, which keeps nested stacks from measuring their
// descendants at exponentially many sizes.
func (n *hstackNode) measureUncached(mctx *measureCtx) nodeSize {
	innerH := math.Max(0, mctx.availH-2*n.padding)
	innerW := math.Max(0, mctx.availW-2*n.padding)
	n.m = newChildSizes(mctx, len(n.children))

	// Pass 1: measure children other than weighted ones at their natural width.
	for i, child := range n.children {
		if _, ok := child.(*weightedNode); !ok {
			n.m.measure(i, child, unbounded, innerH)
		}
	}

	// Pass 2: if the children don't fit, limit the widest ones, other than
	// frames, and re-measure them so their heights are correct.
	if !isUnbounded(innerW) {
		avail := innerW - math.Max(0, float64(len(n.children)-1))*n.gap
		var widths []float64
		for i, child := range n.children {
			switch child.(type) {
			case *spacerNode, *weightedNode:
			case *frameNode:
				avail -= n.childW(i)
			default:
				widths = append(widths, n.childW(i))
			}
		}
		limit := widthCap(widths, avail)
		for i, child := range n.children {
			switch child.(type) {
			case *spacerNode, *weightedNode, *frameNode:
			default:
				if n.childW(i) > limit {
					n.m.measure(i, child, limit, innerH)
				}
			}
		}
	}

	// Pass 3: measure weighted children at their share of the remaining width so
	// their heights count toward the stack's height.
	unitW := stackUnit(n.children, innerW, n.gap, n.childW)
	for i, child := range n.children {
		if v, ok := child.(*weightedNode); ok {
			w := unitW * v.weight
			if isUnbounded(innerW) {
				w = unbounded
			}
			n.m.measure(i, child, w, innerH)
		}
	}

	size := n.crossSize()
	size.w = stackLength(n.children, innerW, n.gap, n.childW) + 2*n.padding
	return size
}

func (n *hstackNode) childW(i int) float64 { return n.m.sizes[i].w }

// alignsBaseline reports whether child is placed by its baseline. Children
// that fill the stack's height are not.
func (n *hstackNode) alignsBaseline(child node) bool {
	if n.align != AlignBaseline {
		return false
	}
	if v, ok := child.(*weightedNode); ok {
		child = v.child
	}
	_, spacer := child.(*spacerNode)
	return !spacer && !fillsHeight(child)
}

// ascent returns the distance from the top of a child to the stack's shared
// baseline: the child's own baseline, or its bottom edge if it has none.
func ascent(s nodeSize) float64 {
	if s.baseline > 0 {
		return s.baseline
	}
	return s.h
}

// maxAscent returns the position of the shared baseline from the top of the
// stack's content.
func (n *hstackNode) maxAscent() float64 {
	var a float64
	for i, child := range n.children {
		if n.alignsBaseline(child) {
			a = math.Max(a, ascent(n.m.sizes[i]))
		}
	}
	return a
}

// crossSize returns the stack's height and baseline.
func (n *hstackNode) crossSize() nodeSize {
	base := n.maxAscent()
	var maxH float64
	for i, child := range n.children {
		s := n.m.sizes[i]
		if n.alignsBaseline(child) {
			s.h += base - ascent(s)
		}
		maxH = math.Max(maxH, s.h)
	}
	size := nodeSize{h: maxH + 2*n.padding}
	for i, child := range n.children {
		s := n.m.sizes[i]
		if s.baseline <= 0 {
			continue
		}
		y, _ := n.placeY(child, s, maxH, base)
		size.baseline = n.padding + y + s.baseline
		break
	}
	return size
}

// placeY returns the position and height of a child of the given size in a
// stack whose content is innerH tall, with the shared baseline at base.
func (n *hstackNode) placeY(child node, s nodeSize, innerH, base float64) (y, h float64) {
	h = math.Min(s.h, innerH)
	if n.alignsBaseline(child) {
		return base - ascent(s), h
	}
	if _, ok := stackWeight(child); ok || fillsHeight(child) {
		return 0, innerH
	}
	switch n.align {
	case AlignCenter:
		y = (innerH - h) / 2
	case AlignEnd:
		y = innerH - h
	case AlignStart, AlignBaseline:
	}
	return y, h
}

func (n *hstackNode) layout(bounds nodeRect) {
	n.bounds = bounds
	innerX := bounds.x + n.padding
	innerY := bounds.y + n.padding
	innerW := math.Max(0, bounds.w-2*n.padding)
	innerH := math.Max(0, bounds.h-2*n.padding)

	unitW := stackUnit(n.children, innerW, n.gap, n.childW)
	base := n.maxAscent()

	x := innerX
	for i, child := range n.children {
		if i > 0 {
			x += n.gap
		}
		w := n.childW(i)
		if weight, ok := stackWeight(child); ok {
			w = unitW * weight
		}
		y, h := n.placeY(child, n.m.sizes[i], innerH, base)
		n.m.layout(i, child, nodeRect{x: x, y: innerY + y, w: w, h: h})
		x += w
	}
}

func (n *hstackNode) draw(dctx *drawCtx) {
	drawChildren(dctx, n.children)
}

// --- zstackNode ---

type zstackNode struct {
	memo     measureMemo[childSizes]
	m        childSizes
	align    ZAlignment
	children []node
	bounds   nodeRect
}

func (n *zstackNode) measure(mctx *measureCtx) nodeSize {
	return n.memo.do(mctx, &n.m, n.measureUncached)
}

func (n *zstackNode) measureUncached(mctx *measureCtx) nodeSize {
	n.m = newChildSizes(mctx, len(n.children))
	var size nodeSize
	for i, child := range n.children {
		s := n.m.measure(i, child, mctx.availW, mctx.availH)
		size.w = math.Max(size.w, s.w)
		size.h = math.Max(size.h, s.h)
	}
	for i, child := range n.children {
		if s := n.m.sizes[i]; s.baseline > 0 {
			size.baseline = s.baseline + n.place(child, s, nodeRect{w: size.w, h: size.h}).y
			break
		}
	}
	return size
}

// place returns the bounds of a child of the given size.
func (n *zstackNode) place(child node, s nodeSize, bounds nodeRect) nodeRect {
	r := nodeRect{x: bounds.x, y: bounds.y, w: s.w, h: s.h}
	if fillsWidth(child) {
		r.w = bounds.w
	}
	if fillsHeight(child) {
		r.h = bounds.h
	}
	// Horizontal: align%3 → 0=leading, 1=center, 2=trailing
	switch int(n.align) % 3 {
	case 1:
		r.x += (bounds.w - r.w) / 2
	case 2:
		r.x += bounds.w - r.w
	}
	// Vertical: align/3 → 0=top, 1=middle, 2=bottom
	switch int(n.align) / 3 {
	case 1:
		r.y += (bounds.h - r.h) / 2
	case 2:
		r.y += bounds.h - r.h
	}
	return r
}

func (n *zstackNode) layout(bounds nodeRect) {
	n.bounds = bounds
	for i, child := range n.children {
		n.m.layout(i, child, n.place(child, n.m.sizes[i], bounds))
	}
}

func (n *zstackNode) draw(dctx *drawCtx) {
	drawChildren(dctx, n.children)
}

// --- boxNode ---

type boxNode struct {
	memo         measureMemo[childSizes]
	m            childSizes
	padding      float64
	borderWidth  float64
	borderColor  color.Color
	background   color.Color
	cornerRadius float64
	clip         bool
	children     []node
	bounds       nodeRect
}

// inset returns the distance from the box edge to its content.
func (n *boxNode) inset() float64 {
	if n.borderColor == nil {
		return n.padding
	}
	return n.padding + n.borderWidth
}

func (n *boxNode) measure(mctx *measureCtx) nodeSize {
	return n.memo.do(mctx, &n.m, n.measureUncached)
}

func (n *boxNode) measureUncached(mctx *measureCtx) nodeSize {
	innerW := math.Max(0, mctx.availW-2*n.inset())
	innerH := math.Max(0, mctx.availH-2*n.inset())
	n.m = newChildSizes(mctx, len(n.children))
	var size nodeSize
	for i, child := range n.children {
		s := n.m.measure(i, child, innerW, innerH)
		size.w = math.Max(size.w, s.w)
		size.h = math.Max(size.h, s.h)
	}
	size.w += 2 * n.inset()
	size.h += 2 * n.inset()
	if b := n.m.firstBaseline(); b > 0 {
		size.baseline = n.inset() + b
	}
	return size
}

func (n *boxNode) layout(bounds nodeRect) {
	n.bounds = bounds
	innerX := bounds.x + n.inset()
	innerY := bounds.y + n.inset()
	innerW := math.Max(0, bounds.w-2*n.inset())
	innerH := math.Max(0, bounds.h-2*n.inset())
	for i, child := range n.children {
		n.m.layout(i, child, nodeRect{x: innerX, y: innerY, w: innerW, h: innerH})
	}
}

func (n *boxNode) draw(dctx *drawCtx) {
	s := dctx.scale
	x, y, w, h, r := n.bounds.x*s, n.bounds.y*s, n.bounds.w*s, n.bounds.h*s, n.cornerRadius*s
	if n.background != nil {
		dctx.p.fillRect(x, y, w, h, r, n.background)
	}
	if n.borderWidth > 0 && n.borderColor != nil {
		dctx.p.strokeRect(x, y, w, h, r, n.borderWidth*s, n.borderColor)
	}

	if n.clip {
		drawClipped(dctx, n.bounds, n.children)
		return
	}
	drawChildren(dctx, n.children)
}

// --- frameNode ---

type frameNode struct {
	w, h     float64
	m        childSizes
	children []node
	bounds   nodeRect
}

func (n *frameNode) measure(mctx *measureCtx) nodeSize {
	n.m = newChildSizes(mctx, len(n.children))
	for i, child := range n.children {
		n.m.measure(i, child, n.w, n.h)
	}
	size := nodeSize{w: n.w, h: n.h}
	if b := n.m.firstBaseline(); b <= n.h { // otherwise the text is clipped
		size.baseline = b
	}
	return size
}

func (n *frameNode) layout(bounds nodeRect) {
	n.bounds = bounds
	for i, child := range n.children {
		n.m.layout(i, child, nodeRect{x: bounds.x, y: bounds.y, w: n.w, h: n.h})
	}
}

func (n *frameNode) draw(dctx *drawCtx) {
	drawClipped(dctx, nodeRect{x: n.bounds.x, y: n.bounds.y, w: n.w, h: n.h}, n.children)
}

// drawChildren draws each child until the render is stopped.
func drawChildren(dctx *drawCtx, children []node) {
	for _, child := range children {
		if dctx.rs.stopped() {
			return
		}
		child.draw(dctx)
	}
}

// drawClipped draws children with a painter limited to r, rounded to whole
// physical pixels, confining their content to r.
func drawClipped(dctx *drawCtx, r nodeRect, children []node) {
	// Bitmap glyphs apply to the root image after quantization, so they are
	// clipped to the same physical-pixel bounds.
	clip := image.Rect(
		int(math.Round(r.x*dctx.scale)),
		int(math.Round(r.y*dctx.scale)),
		int(math.Round((r.x+r.w)*dctx.scale)),
		int(math.Round((r.y+r.h)*dctx.scale)),
	).Intersect(dctx.clip)
	if clip.Empty() {
		return
	}

	subDctx := &drawCtx{
		rs:    dctx.rs,
		p:     dctx.p.sub(clip),
		dpmm:  dctx.dpmm,
		scale: dctx.scale,
		roles: dctx.roles,
		fonts: dctx.fonts,
		quant: dctx.quant,
		clip:  clip,
	}
	drawChildren(subDctx, children)
	if subDctx.err != nil {
		dctx.setErr(subDctx.err)
	}
	dctx.textBlits = append(dctx.textBlits, subDctx.textBlits...)
}

// --- spacerNode ---

type spacerNode struct {
	weight float64
	bounds nodeRect
}

func (n *spacerNode) measure(_ *measureCtx) nodeSize { return nodeSize{} }

func (n *spacerNode) layout(bounds nodeRect) { n.bounds = bounds }

func (n *spacerNode) draw(_ *drawCtx) {}

// --- weightedNode ---

type weightedNode struct {
	weight float64
	child  node
	mctx   *measureCtx // retained from measure to re-measure the child with its allocated bounds
	bounds nodeRect
}

// measure returns the child's size. Stacks ignore the main-axis component and
// use the cross-axis one.
func (n *weightedNode) measure(mctx *measureCtx) nodeSize {
	n.mctx = mctx
	return n.child.measure(mctx)
}

func (n *weightedNode) layout(bounds nodeRect) {
	n.bounds = bounds
	n.child.measure(n.mctx.with(bounds.w, bounds.h))
	n.child.layout(bounds)
}

func (n *weightedNode) draw(dctx *drawCtx) { n.child.draw(dctx) }

// --- dividerNode ---

type dividerNode struct {
	isHorizontal bool
	color        color.Color
	size         float64
	bounds       nodeRect
}

// thickness returns the rule's thickness in logical pixels.
func (n *dividerNode) thickness() float64 {
	if n.size == 0 {
		return 1
	}
	return n.size
}

// measure returns the length on a bounded axis only: a divider spans its
// container but doesn't make the container larger.
func (n *dividerNode) measure(mctx *measureCtx) nodeSize {
	if !n.isHorizontal {
		// A vertical divider stretches to the stack's height in layout.
		return nodeSize{w: n.thickness()}
	}
	if isUnbounded(mctx.availW) {
		return nodeSize{h: n.thickness()}
	}
	return nodeSize{w: mctx.availW, h: n.thickness()}
}

func (n *dividerNode) layout(bounds nodeRect) { n.bounds = bounds }

func (n *dividerNode) draw(dctx *drawCtx) {
	col := n.color
	if col == nil {
		col = dctx.roles.Muted
	}
	// Containers other than stacks assign their whole area.
	x, y, w, h := n.bounds.x, n.bounds.y, n.bounds.w, n.bounds.h
	if n.isHorizontal {
		y, h = math.Round(y), min(h, n.thickness())
	} else {
		x, w = math.Round(x), min(w, n.thickness())
	}
	s := dctx.scale
	dctx.p.fillRect(x*s, y*s, w*s, h*s, 0, col)
}

// --- textNode ---

type textNode struct {
	memo   measureMemo[textLayout]
	lay    textLayout
	text   string
	style  Style // Color is always set
	bounds nodeRect
}

func (n *textNode) measure(mctx *measureCtx) nodeSize {
	return n.memo.do(mctx, &n.lay, n.measureUncached)
}

// measureUncached measures the text. buildNode guarantees a loaded font and,
// for vector fonts, a non-zero size.
func (n *textNode) measureUncached(mctx *measureCtx) nodeSize {
	ff := mctx.fonts[n.style.Font]
	if ff.isBitmap() {
		return n.measureBitmap(mctx, ff)
	}
	// Points to logical pixels.
	size := n.style.Size * mctx.dpmm * 25.4 / 72
	n.lay = ff.layoutText(n.text, n.style, size, mctx.availW)
	s := nodeSize{w: n.lay.width, h: n.lay.height}
	if len(n.lay.lines) > 0 {
		s.baseline = n.lay.lines[0].baseline
	}
	return s
}

func (n *textNode) layout(bounds nodeRect) { n.bounds = bounds }

func (n *textNode) draw(dctx *drawCtx) {
	ff := dctx.fonts[n.style.Font]
	if ff.isBitmap() {
		n.drawBitmap(dctx, ff)
		return
	}
	ff.drawText(dctx.p, &n.lay, n.style, n.bounds.x, n.bounds.y, n.bounds.w, dctx.scale)
}

// --- bitmap text ---

// bitmapIntScale returns the whole-number upscale applied to bitmap glyphs.
func bitmapIntScale(scale float64) int { return max(int(math.Round(scale)), 1) }

// bitmapUnit returns the logical size of one font pixel. Glyphs are drawn at a
// whole-number physical scale, so with a fractional display scale a font pixel
// is not exactly one logical pixel.
func bitmapUnit(scale float64) float64 {
	if scale <= 0 {
		return 1
	}
	return float64(bitmapIntScale(scale)) / scale
}

// measureBitmap lays out text in a bitmap font, keeping the lines in n.lay for
// draw.
func (n *textNode) measureBitmap(mctx *measureCtx, ff *FontFamily) nodeSize {
	bf := ff.bitmapVariant(n.style.Weight)
	unit := bitmapUnit(mctx.scale)
	maxW := mctx.availW
	if !isUnbounded(maxW) {
		maxW /= unit
	}
	lines := layoutBitmapText(bf, n.text, maxW, n.style)
	widest := 0
	for _, runes := range lines {
		if w := bmpLineWidth(bf, runes); w > widest {
			widest = w
		}
	}
	n.lay = textLayout{
		bitmapLines: lines,
		width:       float64(widest) * unit,
		height:      float64(len(lines)) * bitmapLineHeight(bf, n.style) * unit,
	}
	return nodeSize{w: n.lay.width, h: n.lay.height, baseline: float64(bf.ascent) * unit}
}

// drawBitmap collects glyph blits for text in a bitmap font. Blits are applied
// after quantization so the text is never antialiased or dithered.
func (n *textNode) drawBitmap(dctx *drawCtx, ff *FontFamily) {
	bf := ff.bitmapVariant(n.style.Weight)
	col := opaqueRGBA(n.style.Color)

	iscale := bitmapIntScale(dctx.scale)

	baseXp := n.bounds.x * dctx.scale
	baseYp := n.bounds.y * dctx.scale
	boundsWp := n.bounds.w * dctx.scale
	lineStepP := bitmapLineHeight(bf, n.style) * float64(iscale)

	for li, runes := range n.lay.bitmapLines {
		lineWp := float64(bmpLineWidth(bf, runes) * iscale)
		var startXp float64
		switch n.style.Align.physical(false) {
		case TextAlignCenter:
			startXp = baseXp + (boundsWp-lineWp)/2
		case TextAlignRight:
			startXp = baseXp + (boundsWp - lineWp)
		default:
			startXp = baseXp
		}
		penX := int(math.Round(startXp))
		lineTop := int(math.Round(baseYp + float64(li)*lineStepP))
		for _, r := range runes {
			if g, ok := bf.glyph(r); ok && len(g.bits) > 0 {
				dctx.textBlits = append(dctx.textBlits, textBlit{
					glyph: g,
					destX: penX + g.xOffset*iscale,
					destY: lineTop + (bf.ascent-g.height-g.yOffset)*iscale,
					scale: iscale,
					color: col,
					clip:  dctx.clip,
				})
			}
			penX += bmpRuneAdvance(bf, r) * iscale
		}
	}
}

// bitmapLineHeight returns the line height in font pixels, applying the
// style's line-height multiplier (default 1.0).
func bitmapLineHeight(bf *bitmapFont, s Style) float64 {
	stretch := s.LineHeight
	if stretch == 0 {
		stretch = 1.0
	}
	return float64(bf.lineHeight) * stretch
}

// layoutBitmapText splits text into lines, honoring line breaks, MaxLines, and
// ellipsis overflow. When maxW (in font pixels) is a finite positive width,
// words wrap greedily and words wider than maxW are broken between runes. Tabs
// are laid out as spaces.
func layoutBitmapText(bf *bitmapFont, text string, maxW float64, style Style) [][]rune {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.ReplaceAll(text, "\t", " ")
	wrap := maxW > 0 && !isUnbounded(maxW)
	// The tolerance absorbs rounding from converting a measured width to
	// logical pixels and back.
	limit := int(math.Floor(maxW + 1e-6))
	var lines [][]rune
	for para := range strings.SplitSeq(text, "\n") {
		if !wrap {
			lines = append(lines, []rune(para))
			continue
		}
		var cur []rune
		curW := 0
		space := bf.spaceAdvance
		firstLine, firstWord := true, true
		for word := range strings.SplitSeq(para, " ") {
			wr := []rune(word)
			ww := bmpLineWidth(bf, wr)
			if len(cur) > 0 && curW+space+ww > limit {
				lines = append(lines, cur)
				cur = nil
				curW = 0
				firstLine = false
			}
			// A space at a wrap is dropped; leading spaces are kept.
			if len(cur) > 0 || firstLine && !firstWord {
				cur = append(cur, ' ')
				curW += space
			}
			firstWord = false
			for _, r := range wr {
				adv := bmpRuneAdvance(bf, r)
				if len(cur) > 0 && curW+adv > limit {
					lines = append(lines, cur)
					cur = nil
					curW = 0
					firstLine = false
				}
				cur = append(cur, r)
				curW += adv
			}
		}
		lines = append(lines, cur)
	}
	if style.MaxLines > 0 && len(lines) > style.MaxLines {
		lines = lines[:style.MaxLines]
		if style.Overflow == TextOverflowEllipsis {
			i := len(lines) - 1
			lines[i] = appendEllipsis(bf, lines[i], limit, wrap)
		}
	}
	return lines
}

// appendEllipsis appends an ellipsis marker to a line, using '…' when the font
// has that glyph and "..." otherwise. When fit is set, runes are removed from
// the end of the line until the marker fits within maxW font pixels.
func appendEllipsis(bf *bitmapFont, line []rune, maxW int, fit bool) []rune {
	marker := []rune("...")
	if _, ok := bf.lookup('…'); ok {
		marker = []rune{'…'}
	}
	if fit {
		mw := bmpLineWidth(bf, marker)
		for len(line) > 0 && bmpLineWidth(bf, line)+mw > maxW {
			line = line[:len(line)-1]
		}
	}
	return append(line, marker...)
}

// bmpRuneAdvance returns the x-advance for a rune, or the space advance when
// the font has no glyph for it.
func bmpRuneAdvance(bf *bitmapFont, r rune) int {
	if g, ok := bf.glyph(r); ok {
		return g.advance
	}
	return bf.spaceAdvance
}

// bmpLineWidth returns the total advance width of a line of runes, in font pixels.
func bmpLineWidth(bf *bitmapFont, runes []rune) int {
	w := 0
	for _, r := range runes {
		w += bmpRuneAdvance(bf, r)
	}
	return w
}

// opaqueRGBA returns c without its alpha. Bitmap text is drawn without
// blending, and Render snaps it to the palette when quantizing.
func opaqueRGBA(c color.Color) color.RGBA {
	n := color.NRGBAModel.Convert(c).(color.NRGBA) //nolint:forcetypeassert // NRGBAModel returns color.NRGBA
	return color.RGBA{R: n.R, G: n.G, B: n.B, A: 0xff}
}

// --- imageNode ---

type imageNode struct {
	img    image.Image
	scale  ImageScale
	dither Dither
	bounds nodeRect
}

// measure sizes the image. buildNode guarantees a non-empty image.
func (n *imageNode) measure(mctx *measureCtx) nodeSize {
	iw := float64(n.img.Bounds().Dx())
	ih := float64(n.img.Bounds().Dy())
	availW := mctx.availW
	availH := mctx.availH
	switch n.scale {
	case ImageFill, ImageStretch:
		w := availW
		h := availH
		if isUnbounded(h) {
			h = ih
		}
		if isUnbounded(w) {
			w = iw
		}
		return nodeSize{w: w, h: h}
	default: // ImageFit
		// An unbounded axis doesn't constrain the fit, so the image scales to
		// the other axis, as it does when both are bounded.
		var scale float64
		switch {
		case isUnbounded(availW) && isUnbounded(availH):
			scale = 1
		case isUnbounded(availH):
			scale = availW / iw
		case isUnbounded(availW):
			scale = availH / ih
		default:
			scale = math.Min(availW/iw, availH/ih)
		}
		return nodeSize{w: iw * scale, h: ih * scale}
	}
}

func (n *imageNode) layout(bounds nodeRect) { n.bounds = bounds }

func (n *imageNode) draw(dctx *drawCtx) {
	if n.bounds.w == 0 || n.bounds.h == 0 {
		return
	}
	sc := dctx.scale
	x, y, w, h := n.bounds.x*sc, n.bounds.y*sc, n.bounds.w*sc, n.bounds.h*sc
	iw, ih := float64(n.img.Bounds().Dx()), float64(n.img.Bounds().Dy())
	switch n.scale {
	case ImageFill:
		// Cover the bounds, centered, and clip the excess.
		clip := image.Rect(
			int(math.Round(x)),
			int(math.Round(y)),
			int(math.Round(x+w)),
			int(math.Round(y+h)),
		).Intersect(dctx.clip)
		if clip.Empty() {
			return
		}
		scale := math.Max(w/iw, h/ih)
		dx, dy := (iw*scale-w)/2, (ih*scale-h)/2
		if scale == 1 {
			// Whole-pixel offsets let an unscaled image be copied exactly.
			dx, dy = math.Floor(dx), math.Floor(dy)
		}
		n.drawTo(dctx, dctx.p.sub(clip), clip, x-dx, y-dy, iw*scale, ih*scale)
		return
	case ImageStretch:
	default: // ImageFit
		// Letterbox within the bounds, centered.
		scale := math.Min(w/iw, h/ih)
		x += (w - iw*scale) / 2
		y += (h - ih*scale) / 2
		w, h = iw*scale, ih*scale
	}
	n.drawTo(dctx, dctx.p, dctx.clip, x, y, w, h)
}

// drawTo draws the whole image scaled to (x, y, w, h) with p, whose bounds are
// clip, dithering it if requested.
func (n *imageNode) drawTo(dctx *drawCtx, p *painter, clip image.Rectangle, x, y, w, h float64) {
	if n.dither == NoDithering || dctx.quant == nil {
		p.drawImage(n.img, x, y, w, h)
		return
	}
	n.drawDithered(dctx, p, clip, x, y, w, h)
}

// drawDithered draws the image alone onto a scratch image on whole physical
// pixels, dithers it to the output palette, and draws the result 1:1.
// Dithering in the draw pass leaves content drawn over the image untouched.
func (n *imageNode) drawDithered(dctx *drawCtx, p *painter, clip image.Rectangle, x, y, w, h float64) {
	// Limiting the scratch image to the visible region bounds its allocation
	// by the root canvas regardless of the node's own size.
	px := image.Rect(
		int(math.Floor(x)),
		int(math.Floor(y)),
		int(math.Ceil(x+w)),
		int(math.Ceil(y+h)),
	).Intersect(clip)
	if px.Empty() {
		return
	}
	scratch := image.NewRGBA(px)
	newPainter(scratch, dctx.rs).drawImage(n.img, x, y, w, h)

	// Dither only the area the image covers, not letterboxing around it.
	area := image.Rect(
		int(math.Round(x)),
		int(math.Round(y)),
		int(math.Round(x+w)),
		int(math.Round(y+h)),
	).Intersect(px)
	dctx.quant.ditherRGBA(dctx.rs, scratch, area, n.dither)
	p.drawImage(scratch, float64(px.Min.X), float64(px.Min.Y), float64(px.Dx()), float64(px.Dy()))
}

// --- barcodeNode ---

type barcodeNode struct {
	code   barcode.Barcode // encoded at build time
	bounds nodeRect
}

func encodeBarcode(v *BarcodeNode) (barcode.Barcode, error) {
	if v.Type != BarcodeTypeQR {
		return nil, fmt.Errorf("demy: unknown barcode type %d", int(v.Type))
	}
	var level qr.ErrorCorrectionLevel
	switch v.ECLevel {
	case ECLevelLow:
		level = qr.L
	case ECLevelMedium:
		level = qr.M
	case ECLevelQuartile:
		level = qr.Q
	case ECLevelHigh:
		level = qr.H
	default:
		return nil, fmt.Errorf("demy: unknown error correction level %d", int(v.ECLevel))
	}
	bc, err := qr.Encode(v.Content, level, qr.Auto)
	if err != nil {
		return nil, fmt.Errorf("demy: encoding QR code: %w", err)
	}
	return quietBarcode{bc}, nil
}

// quietZone is the light margin a QR code needs on each side for scanners to
// find it, in modules.
const quietZone = 4

// quietBarcode is a barcode with its quiet zone. Its bounds start at (0,0),
// which barcode.Scale requires.
type quietBarcode struct{ barcode.Barcode }

func (b quietBarcode) Bounds() image.Rectangle {
	r := b.Barcode.Bounds()
	return image.Rect(0, 0, r.Dx()+2*quietZone, r.Dy()+2*quietZone)
}

func (b quietBarcode) At(x, y int) color.Color {
	r := b.Barcode.Bounds()
	p := image.Pt(x-quietZone, y-quietZone).Add(r.Min)
	if !p.In(r) {
		return color.White
	}
	return b.Barcode.At(p.X, p.Y)
}

func (n *barcodeNode) measure(mctx *measureCtx) nodeSize {
	w := mctx.availW
	h := mctx.availH
	if isUnbounded(h) {
		h = w
	}
	if isUnbounded(w) {
		w = h
	}
	return nodeSize{w: w, h: h}
}

func (n *barcodeNode) layout(bounds nodeRect) { n.bounds = bounds }

// draw scales the code by a whole number of physical pixels per module and
// places it on whole physical pixels, so modules stay sharp at any display scale.
func (n *barcodeNode) draw(dctx *drawCtx) {
	px := image.Rect(
		int(math.Round(n.bounds.x*dctx.scale)),
		int(math.Round(n.bounds.y*dctx.scale)),
		int(math.Round((n.bounds.x+n.bounds.w)*dctx.scale)),
		int(math.Round((n.bounds.y+n.bounds.h)*dctx.scale)),
	)
	// A barcode that can't be drawn fails the render rather than being
	// skipped, since a missing code breaks the display as much as a bad one.
	if px.Empty() {
		dctx.setErr(fmt.Errorf("demy: barcode has no space (%dx%d pixels)", px.Dx(), px.Dy()))
		return
	}
	scaled, err := barcode.Scale(n.code, px.Dx(), px.Dy())
	if err != nil {
		dctx.setErr(fmt.Errorf("demy: barcode does not fit %dx%d pixels: %w", px.Dx(), px.Dy(), err))
		return
	}
	sb := scaled.Bounds()
	dctx.p.drawImage(scaled, float64(px.Min.X), float64(px.Min.Y), float64(sb.Dx()), float64(sb.Dy()))
}

// --- gridNode ---

type gridNode struct {
	memo     measureMemo[gridMeasure]
	m        gridMeasure
	columns  []GridTrack
	rows     []GridTrack
	rowGap   float64
	colGap   float64
	padding  float64
	children []node

	numCols    int
	numRows    int
	colWidths  []float64 // computed in layout
	rowHeights []float64 // computed in layout
	bounds     nodeRect
}

// gridMeasure is the measure-time state a grid's layout reads.
type gridMeasure struct {
	cells childSizes // len == numRows*numCols; zero for empty slots
	// frRowsAuto is set when measured with unbounded height; Fr rows then size
	// to content like Auto rows.
	frRowsAuto bool
}

func (n *gridNode) measure(mctx *measureCtx) nodeSize {
	return n.memo.do(mctx, &n.m, n.measureUncached)
}

// measureUncached measures children in Auto columns at their natural width
// first, which, as in hstackNode, keeps the measurement shared by every size
// the grid is measured at.
func (n *gridNode) measureUncached(mctx *measureCtx) nodeSize {
	n.numCols = len(n.columns)
	// Explicit row definitions fix the row count; buildNode drops children
	// beyond the last cell.
	n.numRows = (len(n.children) + n.numCols - 1) / n.numCols
	if len(n.rows) > 0 {
		n.numRows = len(n.rows)
	}
	n.m = gridMeasure{cells: newChildSizes(mctx, n.numRows*n.numCols), frRowsAuto: isUnbounded(mctx.availH)}
	if n.numRows == 0 {
		return nodeSize{}
	}
	cells := &n.m.cells

	innerW := math.Max(0, mctx.availW-2*n.padding)
	innerH := math.Max(0, mctx.availH-2*n.padding)
	totalColGaps := math.Max(0, float64(n.numCols-1)) * n.colGap
	availForCols := math.Max(0, innerW-totalColGaps)

	// Step 1: measure children in Auto columns at their natural width.
	for i, child := range n.children {
		if n.columns[i%n.numCols].kind == gridTrackAuto {
			cells.measure(i, child, unbounded, unbounded)
		}
	}

	// Step 2: if the columns don't fit, limit the widest Auto columns and
	// re-measure the children wider than that. Fr columns count as wider than
	// any Auto column, so they keep a share.
	limit := n.autoColLimit(availForCols, cells.sizes)
	for i, child := range n.children {
		if n.columns[i%n.numCols].kind == gridTrackAuto && cells.sizes[i].w > limit {
			cells.measure(i, child, limit, unbounded)
		}
	}

	// Step 3: size Auto columns to their content and measure the other
	// children at their column's width.
	colWidths := n.computeColWidths(availForCols, cells.sizes)
	for i, child := range n.children {
		col := i % n.numCols
		if n.columns[col].kind != gridTrackAuto {
			cells.measure(i, child, colWidths[col], unbounded)
		}
	}

	// Step 4: compute row heights. Fr rows are recomputed in layout with the
	// actual bounds.
	totalRowGaps := math.Max(0, float64(n.numRows-1)) * n.rowGap
	availForRows := math.Max(0, innerH-totalRowGaps)
	rowHeights := n.computeRowHeights(availForRows, cells.sizes)

	totalW := totalColGaps
	for _, w := range colWidths {
		totalW += w
	}
	totalH := totalRowGaps
	for _, h := range rowHeights {
		totalH += h
	}
	size := nodeSize{w: totalW + 2*n.padding, h: totalH + 2*n.padding}
	y := n.padding
	for row, h := range rowHeights {
		start := min(row*n.numCols, len(n.children))
		for _, s := range cells.sizes[start:min(start+n.numCols, len(n.children))] {
			if s.baseline > 0 {
				size.baseline = y + s.baseline
				return size
			}
		}
		y += h + n.rowGap
	}
	return size
}

func (n *gridNode) layout(bounds nodeRect) {
	n.bounds = bounds
	innerW := math.Max(0, bounds.w-2*n.padding)
	innerH := math.Max(0, bounds.h-2*n.padding)
	totalColGaps := math.Max(0, float64(n.numCols-1)) * n.colGap
	totalRowGaps := math.Max(0, float64(n.numRows-1)) * n.rowGap
	availForCols := math.Max(0, innerW-totalColGaps)
	availForRows := math.Max(0, innerH-totalRowGaps)

	// The parent may assign a different width than measure was given.
	n.colWidths = n.computeColWidths(availForCols, n.m.cells.sizes)

	// Distribute Fr rows using the actual available height.
	n.rowHeights = n.computeRowHeights(availForRows, n.m.cells.sizes)

	// Re-measure children in Fr rows with their definite height. The cells are
	// copied first since the memo shares them.
	n.m.cells = n.m.cells.clone()
	for row := range n.numRows {
		if n.rowTrack(row).kind != gridTrackFr {
			continue
		}
		for col := range n.numCols {
			idx := row*n.numCols + col
			if idx >= len(n.children) {
				break
			}
			n.m.cells.measure(idx, n.children[idx], n.colWidths[col], n.rowHeights[row])
		}
	}

	colOffsets := make([]float64, n.numCols)
	x := 0.0
	for col := range n.numCols {
		colOffsets[col] = x
		x += n.colWidths[col] + n.colGap
	}
	rowOffsets := make([]float64, n.numRows)
	y := 0.0
	for row := range n.numRows {
		rowOffsets[row] = y
		y += n.rowHeights[row] + n.rowGap
	}

	originX := bounds.x + n.padding
	originY := bounds.y + n.padding
	for i, child := range n.children {
		col := i % n.numCols
		row := i / n.numCols
		n.m.cells.layout(i, child, nodeRect{
			x: originX + colOffsets[col],
			y: originY + rowOffsets[row],
			w: n.colWidths[col],
			h: n.rowHeights[row],
		})
	}
}

func (n *gridNode) draw(dctx *drawCtx) {
	drawChildren(dctx, n.children)
}

// rowTrack returns the GridTrack for the given row, defaulting to gridTrackAuto.
// Fr rows are reported as Auto when the grid's height is unbounded.
func (n *gridNode) rowTrack(row int) GridTrack {
	if row < len(n.rows) && (n.rows[row].kind != gridTrackFr || !n.m.frRowsAuto) {
		return n.rows[row]
	}
	return GridTrack{kind: gridTrackAuto}
}

// colContentWidth returns the width of the widest cell in column c.
func (n *gridNode) colContentWidth(c int, cellSizes []nodeSize) float64 {
	var w float64
	for i := c; i < len(cellSizes); i += n.numCols {
		w = math.Max(w, cellSizes[i].w)
	}
	return w
}

// autoColLimit returns the widest an Auto column can be for the columns to fit
// in availForCols, given the cells' natural sizes.
func (n *gridNode) autoColLimit(availForCols float64, cellSizes []nodeSize) float64 {
	widths := make([]float64, 0, n.numCols)
	for c, col := range n.columns {
		switch col.kind {
		case gridTrackFixed:
			availForCols -= col.size
		case gridTrackAuto:
			widths = append(widths, n.colContentWidth(c, cellSizes))
		case gridTrackFr:
			widths = append(widths, unbounded)
		}
	}
	return widthCap(widths, availForCols)
}

// computeColWidths calculates column widths for the given available width.
// Auto columns are as wide as their widest cell, and Fr columns share the rest.
func (n *gridNode) computeColWidths(availForCols float64, cellSizes []nodeSize) []float64 {
	widths := make([]float64, n.numCols)
	var usedW, totalFrWeight float64
	for c, col := range n.columns {
		switch col.kind {
		case gridTrackFixed:
			widths[c] = col.size
		case gridTrackAuto:
			widths[c] = n.colContentWidth(c, cellSizes)
		case gridTrackFr:
			totalFrWeight += col.weight
		}
		usedW += widths[c]
	}
	if totalFrWeight > 0 {
		remaining := math.Max(0, availForCols-usedW)
		for c, col := range n.columns {
			if col.kind == gridTrackFr {
				widths[c] = remaining * col.weight / totalFrWeight
			}
		}
	}
	return widths
}

// computeRowHeights calculates row heights from measured cell sizes. Fr rows
// share the height left after fixed and auto rows.
func (n *gridNode) computeRowHeights(availForRows float64, cellSizes []nodeSize) []float64 {
	heights := make([]float64, n.numRows)
	var fixedAutoH float64
	var totalFrWeight float64
	for row := range n.numRows {
		track := n.rowTrack(row)
		switch track.kind {
		case gridTrackFixed:
			heights[row] = track.size
			fixedAutoH += track.size
		case gridTrackAuto:
			var maxH float64
			for col := range n.numCols {
				idx := row*n.numCols + col
				if idx < len(cellSizes) {
					if h := cellSizes[idx].h; h > maxH {
						maxH = h
					}
				}
			}
			heights[row] = maxH
			fixedAutoH += maxH
		case gridTrackFr:
			totalFrWeight += track.weight
		}
	}
	if totalFrWeight > 0 {
		remaining := math.Max(0, availForRows-fixedAutoH)
		for row := range n.numRows {
			if n.rowTrack(row).kind == gridTrackFr {
				heights[row] = remaining * n.rowTrack(row).weight / totalFrWeight
			}
		}
	}
	return heights
}

// --- Build bridge: exported Node tree → internal node tree ---

// buildNode converts an exported Node tree into the internal nodes used by
// the measure/layout/draw pipeline.
func buildNode(n Node, cfg *Config, rs *renderState) (node, error) {
	b := &builder{cfg: cfg, rs: rs}
	return b.build(n, dirVertical, 0)
}

// builder converts a Node tree and counts what it builds. A Node used in
// several places is built, and counted, once per use.
type builder struct {
	cfg       *Config
	rs        *renderState
	nodes     int // all nodes, bounded by maxNodes
	clipped   int // Frames and Boxes with Clip, bounded by maxClippedNodes
	barcodes  int // bounded by maxBarcodes
	gridCells int // Grid tracks and cells, bounded by maxGridCells
	textBytes int // bounded by maxTreeTextBytes
}

// count adds one to *counter and reports an error past limit.
func count(counter *int, limit int, what string) error {
	*counter++
	if *counter > limit {
		return fmt.Errorf("demy: node tree has more than %d %s, counting each use of a shared node", limit, what)
	}
	return nil
}

// countGrid adds rows and cols tracks, and the cells they form, to the grid
// budget. Cells are allocated for every track pair, whether or not they have a
// child.
func (b *builder) countGrid(rows, cols int) error {
	// Checking the track counts first keeps the product from overflowing.
	if rows <= maxGridCells && cols <= maxGridCells {
		b.gridCells += rows + cols + rows*cols
		if b.gridCells <= maxGridCells {
			return nil
		}
	}
	return fmt.Errorf("demy: Grids have more than %d tracks and cells in total, counting each use of a shared node", maxGridCells)
}

// build converts n. parentDir is the layout direction of the enclosing
// container, used to infer DividerNode orientation. depth is the nesting depth
// of n, bounded by maxNodeDepth.
func (b *builder) build(n Node, parentDir layoutDir, depth int) (node, error) {
	if depth > maxNodeDepth {
		return nil, fmt.Errorf("demy: node tree nested deeper than %d", maxNodeDepth)
	}
	if err := count(&b.nodes, maxNodes, "nodes"); err != nil {
		return nil, err
	}
	if b.rs.stopped() {
		return nil, b.rs.stopErr()
	}
	if isNilNode(n) {
		return &spacerNode{weight: 0}, nil
	}
	cfg := b.cfg
	switch v := n.(type) {
	case *VStackNode:
		if err := checkDims("VStack", dim{"gap", v.Gap}, dim{"padding", v.Padding}); err != nil {
			return nil, err
		}
		if err := checkEnum("alignment", v.Align, AlignBaseline); err != nil {
			return nil, err
		}
		children, err := b.buildChildren(v.Children, dirVertical, depth+1)
		if err != nil {
			return nil, err
		}
		return &vstackNode{
			gap:      v.Gap,
			padding:  v.Padding,
			align:    v.Align,
			children: children,
		}, nil
	case *HStackNode:
		if err := checkDims("HStack", dim{"gap", v.Gap}, dim{"padding", v.Padding}); err != nil {
			return nil, err
		}
		if err := checkEnum("alignment", v.Align, AlignBaseline); err != nil {
			return nil, err
		}
		children, err := b.buildChildren(v.Children, dirHorizontal, depth+1)
		if err != nil {
			return nil, err
		}
		return &hstackNode{
			gap:      v.Gap,
			padding:  v.Padding,
			align:    v.Align,
			children: children,
		}, nil
	case *ZStackNode:
		if err := checkEnum("ZStack alignment", v.Align, ZAlignBottomTrailing); err != nil {
			return nil, err
		}
		children, err := b.buildChildren(v.Children, dirVertical, depth+1)
		if err != nil {
			return nil, err
		}
		return &zstackNode{align: v.Align, children: children}, nil
	case *BoxNode:
		if err := checkDims("Box",
			dim{"padding", v.Padding},
			dim{"border width", v.BorderWidth},
			dim{"corner radius", v.CornerRadius},
		); err != nil {
			return nil, err
		}
		if v.Clip {
			if err := count(&b.clipped, maxClippedNodes, "clipped Frames and Boxes"); err != nil {
				return nil, err
			}
		}
		children, err := b.buildChildren(v.Children, dirVertical, depth+1)
		if err != nil {
			return nil, err
		}
		bc, err := resolveColor(v.BorderColor, cfg.Roles)
		if err != nil {
			return nil, err
		}
		if bc == nil && v.BorderWidth > 0 {
			bc = cfg.Roles.Foreground
		}
		bg, err := resolveColor(v.Background, cfg.Roles)
		if err != nil {
			return nil, err
		}
		return &boxNode{
			padding:      v.Padding,
			borderWidth:  v.BorderWidth,
			borderColor:  bc,
			background:   bg,
			cornerRadius: v.CornerRadius,
			clip:         v.Clip,
			children:     children,
		}, nil
	case *FrameNode:
		if err := checkDims("Frame", dim{"width", v.Width}, dim{"height", v.Height}); err != nil {
			return nil, err
		}
		if err := count(&b.clipped, maxClippedNodes, "clipped Frames and Boxes"); err != nil {
			return nil, err
		}
		children, err := b.buildChildren(v.Children, dirVertical, depth+1)
		if err != nil {
			return nil, err
		}
		return &frameNode{w: v.Width, h: v.Height, children: children}, nil
	case *SpacerNode:
		if err := checkDims("Spacer", dim{"weight", v.Weight}); err != nil {
			return nil, err
		}
		w := v.Weight
		if w == 0 {
			w = 1
		}
		return &spacerNode{weight: w}, nil
	case *WeightedNode:
		if err := checkDims("Weighted", dim{"weight", v.Weight}); err != nil {
			return nil, err
		}
		w := v.Weight
		if w == 0 {
			w = 1
		}
		var child node
		if v.Child != nil {
			var err error
			child, err = b.build(v.Child, parentDir, depth+1)
			if err != nil {
				return nil, err
			}
		} else {
			child = &spacerNode{}
		}
		return &weightedNode{weight: w, child: child}, nil
	case *DividerNode:
		if err := checkDims("Divider", dim{"size", v.Size}); err != nil {
			return nil, err
		}
		clr, err := resolveColor(v.Color, cfg.Roles)
		if err != nil {
			return nil, err
		}
		return &dividerNode{isHorizontal: parentDir == dirVertical, color: clr, size: v.Size}, nil
	case *TextNode:
		var style Style
		if cfg != nil {
			style = cfg.DefaultTextStyle
		}
		if v.Class != "" && cfg != nil {
			classStyle, ok := cfg.Styles[string(v.Class)]
			if !ok {
				return nil, fmt.Errorf("demy: style class %q not found in Config.Styles", v.Class)
			}
			style = mergeStyle(style, classStyle)
		}
		style = mergeStyle(style, v.Style)
		if err := checkDims("Text", dim{"size", style.Size}, dim{"line height", style.LineHeight}); err != nil {
			return nil, err
		}
		switch {
		case style.MaxLines == MaxLinesUnlimited:
			style.MaxLines = 0
		case style.MaxLines < 0:
			return nil, fmt.Errorf("demy: Text max lines %d must not be negative", style.MaxLines)
		}
		if err := errors.Join(
			style.Weight.check(),
			checkEnum("text alignment", style.Align, TextAlignEnd),
			checkEnum("text direction", style.Direction, TextDirectionRTL),
			checkEnum("text overflow", style.Overflow, TextOverflowEllipsis),
		); err != nil {
			return nil, err
		}
		if err := checkTextFont(style, cfg); err != nil {
			return nil, err
		}
		clr, err := resolveColor(style.Color, cfg.Roles)
		if err != nil {
			return nil, err
		}
		if clr == nil {
			clr = cfg.Roles.Foreground
		}
		style.Color = clr
		text, err := b.text(v.Text)
		if err != nil {
			return nil, err
		}
		return &textNode{text: text, style: style}, nil
	case *ImageNode:
		img := v.Image
		if img == nil && v.Key != "" {
			if cfg != nil && cfg.Images != nil {
				img = cfg.Images[v.Key]
			}
			if img == nil {
				return nil, imageKeyError(v.Key)
			}
		}
		if err := checkImage(img); err != nil {
			return nil, err
		}
		if err := checkEnum("image scale", v.Scale, ImageStretch); err != nil {
			return nil, err
		}
		if err := v.Dither.check(); err != nil {
			return nil, err
		}
		return &imageNode{img: img, scale: v.Scale, dither: v.Dither}, nil
	case *BarcodeNode:
		if err := count(&b.barcodes, maxBarcodes, "barcodes"); err != nil {
			return nil, err
		}
		bc, err := encodeBarcode(v)
		if err != nil {
			return nil, err
		}
		return &barcodeNode{code: bc}, nil
	case *GridNode:
		if err := checkDims("Grid",
			dim{"row gap", v.RowGap},
			dim{"column gap", v.ColGap},
			dim{"padding", v.Padding},
		); err != nil {
			return nil, err
		}
		if len(v.Columns) == 0 {
			return nil, errors.New("demy: Grid has no columns")
		}
		if len(v.Rows) > 0 {
			// Implied rows are counted once the number of children is known.
			if err := b.countGrid(len(v.Rows), len(v.Columns)); err != nil {
				return nil, err
			}
		}
		if len(v.Columns) > maxGridCells {
			return nil, b.countGrid(0, len(v.Columns))
		}
		if err := checkTracks("column", v.Columns); err != nil {
			return nil, err
		}
		if err := checkTracks("row", v.Rows); err != nil {
			return nil, err
		}
		children, err := b.buildCells(v, depth+1)
		if err != nil {
			return nil, err
		}
		return &gridNode{
			columns:  normalizeTracks(v.Columns),
			rows:     normalizeTracks(v.Rows),
			rowGap:   v.RowGap,
			colGap:   v.ColGap,
			padding:  v.Padding,
			children: children,
		}, nil
	case *GridRowNode:
		return nil, errors.New("demy: GridRow must be a direct child of Grid")
	default:
		return nil, fmt.Errorf("demy: unknown node type %T", n)
	}
}

// text sanitizes s and counts it against the text limits.
func (b *builder) text(s string) (string, error) {
	// Sanitizing only grows text, so longer input fails before it's copied.
	if len(s) <= maxTextBytes {
		s = sanitizeText(s)
	}
	if len(s) > maxTextBytes {
		return "", fmt.Errorf("demy: Text has %d bytes, more than %d", len(s), maxTextBytes)
	}
	b.textBytes += len(s)
	if b.textBytes > maxTreeTextBytes {
		return "", fmt.Errorf("demy: node tree has more than %d bytes of text, counting each use of a shared node", maxTreeTextBytes)
	}
	return s, nil
}

// sanitizeText replaces each invalid UTF-8 byte, and each control character
// other than tab, line feed, and carriage return, with U+FFFD, and each
// paragraph separator (U+2029) with a line feed. Vector text shaping panics on
// invalid UTF-8 and on text after a paragraph separator, and control characters would otherwise
// render differently in vector and bitmap fonts.
func sanitizeText(s string) string {
	replace := func(r rune) bool {
		return r == utf8.RuneError || r == '\u2029' || unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r'
	}
	if !strings.ContainsFunc(s, replace) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s { // invalid bytes decode as utf8.RuneError, one per byte
		switch {
		case r == '\u2029':
			r = '\n'
		case replace(r):
			r = utf8.RuneError
		}
		b.WriteRune(r)
	}
	return b.String()
}

// checkTextFont reports an error unless style names a loaded font in
// cfg.Fonts and, for a vector font, a non-zero size.
func checkTextFont(style Style, cfg *Config) error {
	if style.Font == "" {
		return errors.New("demy: Text has no font; set Style.Font or Config.DefaultTextStyle.Font")
	}
	var ff *FontFamily
	if cfg != nil {
		ff = cfg.Fonts[style.Font]
	}
	if ff == nil {
		return fmt.Errorf("demy: font %q not found in Config.Fonts", style.Font)
	}
	if !ff.isLoaded() {
		return fmt.Errorf("font %q: %w", style.Font, errFontNotLoaded)
	}
	if !ff.isBitmap() && style.Size == 0 {
		return fmt.Errorf("demy: Text in font %q has no size; set Style.Size or Config.DefaultTextStyle.Size", style.Font)
	}
	return nil
}

// maxImagePixels bounds the pixel count of an image. Resampling cost grows with
// the source size, so an image with huge bounds but no pixel data, such as
// image.Uniform, could otherwise stall a render.
const maxImagePixels = 1 << 26

// checkImage reports an error for a missing image, or one whose bounds are
// empty, wider or taller than maxPixelDimension, or larger than maxImagePixels.
func checkImage(img image.Image) error {
	if v := reflect.ValueOf(img); !v.IsValid() || v.Kind() == reflect.Pointer && v.IsNil() {
		return errors.New("demy: Image has no image or key")
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || w > maxPixelDimension || h > maxPixelDimension || w*h > maxImagePixels {
		return fmt.Errorf("demy: Image bounds %v out of range: each side must be in [1, %d] and the area at most %d pixels",
			b, maxPixelDimension, maxImagePixels)
	}
	return nil
}

// maxDimension bounds every size, gap, and weight in a node tree so untrusted
// scenes can't request unbounded allocations or overflow layout math.
const maxDimension = 1 << 15

// maxNodeDepth bounds node tree nesting so recursion in measure, layout, and
// draw can't exhaust the stack.
const maxNodeDepth = 1000

// maxNodes bounds the number of nodes in a tree, counting each use of a
// shared node, so a small tree that reuses nodes can't expand into an
// unbounded amount of layout work.
const maxNodes = 1 << 14

// maxGridCells bounds the tracks and cells of all Grids in a tree. It leaves
// room for the cells of any Grid within maxNodes whose rows are implied.
const maxGridCells = 1 << 15

// maxClippedNodes bounds Frames and Boxes with Clip, each of which rasterizes
// and composites a sub-canvas up to the size of the whole canvas.
const maxClippedNodes = 128

// maxBarcodes bounds barcodes, which are encoded while building the tree.
const maxBarcodes = 16

// maxTextBytes bounds the UTF-8 length of one Text. Line breaking time grows
// faster than linearly with paragraph length.
const maxTextBytes = 1 << 13

// maxTreeTextBytes bounds the total UTF-8 length of all Text in a tree,
// counting each use of a shared node.
const maxTreeTextBytes = 1 << 16

type dim struct {
	name string
	v    float64
}

// checkDims reports an error if any value is NaN, infinite, negative, or
// larger than maxDimension.
func checkDims(kind string, dims ...dim) error {
	for _, d := range dims {
		if math.IsNaN(d.v) || d.v < 0 || d.v > maxDimension {
			return fmt.Errorf("demy: %s %s %v out of range [0, %d]", kind, d.name, d.v, maxDimension)
		}
	}
	return nil
}

func checkTracks(kind string, tracks []GridTrack) error {
	for _, t := range tracks {
		if err := checkDims("Grid", dim{kind + " size", t.size}, dim{kind + " weight", t.weight}); err != nil {
			return err
		}
	}
	return nil
}

// normalizeTracks returns tracks with Fr weights of 0 replaced by 1, as for
// Spacer and Weighted.
func normalizeTracks(tracks []GridTrack) []GridTrack {
	zeroFr := func(t GridTrack) bool { return t.kind == gridTrackFr && t.weight == 0 }
	if !slices.ContainsFunc(tracks, zeroFr) {
		return tracks
	}
	tracks = slices.Clone(tracks)
	for i, t := range tracks {
		if zeroFr(t) {
			tracks[i].weight = 1
		}
	}
	return tracks
}

// isNilNode reports whether n is nil or a typed nil pointer.
func isNilNode(n Node) bool {
	if n == nil {
		return true
	}
	v := reflect.ValueOf(n)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

// buildCells builds a Grid's children in cell order. A GridRow starts a new row
// and fills it; the cells it leaves, and those before it, are empty spacers.
// With explicit rows, children beyond the last cell are dropped, so measure,
// layout, and draw never see them.
func (b *builder) buildCells(v *GridNode, depth int) ([]node, error) {
	cols := len(v.Columns)
	rowStart := func(cell int) int { return (cell + cols - 1) / cols * cols }

	// Count the cells first, since a few GridRows can imply a large grid.
	cells := 0
	for _, child := range v.Children {
		if row, ok := child.(*GridRowNode); ok && row != nil {
			if err := count(&b.nodes, maxNodes, "nodes"); err != nil {
				return nil, err
			}
			if len(row.Children) > cols {
				return nil, fmt.Errorf("demy: GridRow has %d cells in a Grid with %d columns", len(row.Children), cols)
			}
			cells = rowStart(cells) + cols
		} else if !isNilNode(child) {
			cells++
		}
	}
	limit := len(v.Rows) * cols
	if len(v.Rows) == 0 {
		if err := b.countGrid(rowStart(cells)/cols, cols); err != nil {
			return nil, err
		}
		limit = cells
	}

	out := make([]node, 0, min(cells, limit))
	pad := func(end int) {
		for len(out) < min(end, limit) {
			out = append(out, &spacerNode{})
		}
	}
	cells = 0
	add := func(child Node) error {
		built, err := b.build(child, dirVertical, depth)
		if err != nil {
			return err
		}
		pad(cells)
		if cells < limit {
			out = append(out, built)
		}
		cells++
		return nil
	}
	for _, child := range v.Children {
		row, ok := child.(*GridRowNode)
		if !ok || row == nil {
			if !isNilNode(child) {
				if err := add(child); err != nil {
					return nil, err
				}
			}
			continue
		}
		start := rowStart(cells)
		for i, cell := range row.Children {
			if isNilNode(cell) {
				continue
			}
			cells = start + i
			if err := add(cell); err != nil {
				return nil, err
			}
		}
		cells = start + cols
		pad(cells)
	}
	return out, nil
}

// buildChildren converts a slice of exported Nodes, skipping nil entries.
func (b *builder) buildChildren(nodes []Node, parentDir layoutDir, depth int) ([]node, error) {
	result := make([]node, 0, len(nodes))
	for _, n := range nodes {
		if isNilNode(n) {
			continue
		}
		built, err := b.build(n, parentDir, depth)
		if err != nil {
			return nil, err
		}
		result = append(result, built)
	}
	return result, nil
}

// imageKeyError reports an ImageNode key missing from Config.Images.
type imageKeyError string

func (e imageKeyError) Error() string {
	return "demy: image key " + string(e) + " not found in Config.Images"
}
