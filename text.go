package demy

import (
	"maps"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/go-text/typesetting/di"
	"github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/font/opentype"
	"github.com/go-text/typesetting/language"
	"github.com/go-text/typesetting/shaping"
	"golang.org/x/image/math/fixed"
)

// textLayout is text laid out by a measurement, which draw reuses so text is
// laid out once and drawn with the lines it was measured with. Sizes are in
// logical pixels.
type textLayout struct {
	lines       []textLine  // vector fonts
	faces       []faceStyle // vector fonts: the family's face, then its fallbacks'
	bitmapLines [][]rune    // bitmap fonts
	width       float64     // widest line
	height      float64
}

// textLine is one laid-out line: its glyphs in visual order, positioned
// relative to the line's left edge and baseline.
type textLine struct {
	glyphs   []placedGlyph
	width    float64
	baseline float64 // from the top of the text
	rtl      bool    // in a right-to-left paragraph
}

type placedGlyph struct {
	id   font.GID
	face int32   // index in textLayout.faces
	x, y float64 // Y down
}

// faceStyle is the face chosen for a requested style, with the faux bold and
// italic that make up the difference.
type faceStyle struct {
	face       *font.Face
	style      FontStyle // requested style, normalized
	fauxBold   float64   // outline offset per side, as a fraction of the em
	fauxItalic float64   // horizontal shear
	size       float64   // em size in logical pixels
}

// closestStyle returns the style in loaded closest to want, preferring matching
// weight, then matching slant. Ties go to the lower style value so the choice
// is deterministic. loaded must not be empty.
func closestStyle[T any](loaded map[FontStyle]T, want FontStyle) FontStyle {
	want = want.normalized()
	if _, ok := loaded[want]; ok {
		return want
	}
	var best FontStyle
	bestDiff := math.Inf(1)
	for _, s := range slices.Sorted(maps.Keys(loaded)) {
		diff := math.Abs(want.fauxWeight() - s.fauxWeight())
		if want.italic() != s.italic() {
			diff += 0.02
		}
		if diff < bestDiff {
			best, bestDiff = s, diff
		}
	}
	return best
}

// face picks the closest face to want.
func (ff *FontFamily) face(want FontStyle) faceStyle {
	want = want.normalized()
	best := closestStyle(ff.faces, want)
	fs := faceStyle{face: ff.faces[best], style: want}
	// Only thicken; a lighter weight is drawn with the closest face.
	if d := want.fauxWeight() - best.fauxWeight(); d >= 0.0005 {
		fs.fauxBold = d
	}
	switch {
	case want.italic() && !best.italic():
		fs.fauxItalic = 0.3
	case !want.italic() && best.italic():
		fs.fauxItalic = -0.3
	}
	return fs
}

// textShaper holds go-text's shaping state, which isn't safe for concurrent
// use. Faces cache glyph lookups and the shaper caches fonts by face, so each
// textShaper shapes with its own copies of the family's faces.
type textShaper struct {
	shaper  shaping.HarfbuzzShaper
	wrapper shaping.LineWrapper
	seg     shaping.Segmenter
	faces   map[*font.Face]*font.Face // family face → this shaper's copy
}

// shaperPool keeps idle textShapers for reuse. Unlike a sync.Pool, it isn't
// emptied by garbage collection, which would rebuild the faces' caches and the
// shaper's fonts and plans on most renders. It keeps at most GOMAXPROCS idle
// shapers.
type shaperPool struct {
	mu   sync.Mutex
	idle []*textShaper
}

func (p *shaperPool) get() *textShaper {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n := len(p.idle); n > 0 {
		ts := p.idle[n-1]
		p.idle = p.idle[:n-1]
		return ts
	}
	return &textShaper{faces: map[*font.Face]*font.Face{}}
}

func (p *shaperPool) put(ts *textShaper) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.idle) < runtime.GOMAXPROCS(0) {
		p.idle = append(p.idle, ts)
	}
}

// face returns this shaper's copy of the family face f.
func (ts *textShaper) face(f *font.Face) *font.Face {
	c, ok := ts.faces[f]
	if !ok {
		c = font.NewFace(f.Font)
		c.SetCoords(f.Coords())
		c.SetPpem(f.Ppem())
		ts.faces[f] = c
	}
	return c
}

// singleFace resolves every rune to one face.
type singleFace struct{ face *font.Face }

func (s singleFace) ResolveFace(rune) *font.Face { return s.face }

// lineMetric holds a face's distances around the baseline.
type lineMetric struct{ ascent, descent, gap float64 }

func (m lineMetric) max(o lineMetric) lineMetric {
	return lineMetric{max(m.ascent, o.ascent), max(m.descent, o.descent), max(m.gap, o.gap)}
}

// lineMetrics returns the face's ascent, descent, and line gap at size.
func lineMetrics(face *font.Face, size float64) lineMetric {
	ext, _ := face.FontHExtents()
	scale := size / float64(face.Upem())
	return lineMetric{float64(ext.Ascender) * scale, -float64(ext.Descender) * scale, float64(ext.LineGap) * scale}
}

func toFixed(v float64) fixed.Int26_6   { return fixed.Int26_6(math.Round(v * 64)) }
func fromFixed(v fixed.Int26_6) float64 { return float64(v) / 64 }

// shapingLanguage is fixed so output doesn't depend on the host's locale.
var shapingLanguage = language.NewLanguage("en")

// maxWrapWidth stands in for an unbounded width.
const maxWrapWidth = fixed.Int26_6(math.MaxInt32 >> 1)

// wrappedLine is a line of shaped runs in visual order.
type wrappedLine struct {
	runs []shaping.Output
	rtl  bool
}

// newWrappedLine puts the runs of a line in visual order. The spaces that end
// its text go at the end of the line in the paragraph's direction, whatever
// text they follow, and the last is dropped. The ellipsis, if the last run is
// one, goes after them.
func newWrappedLine(l shaping.Line, text []rune, levels []int8, rtl, hasEllipsis bool) wrappedLine {
	runs := slices.Clone(l)
	var ellipsis []shaping.Output
	if hasEllipsis {
		runs, ellipsis = runs[:len(runs)-1], runs[len(runs)-1:]
	}

	var spaces []shaping.Output
	isSpace := func(g shaping.Glyph) bool { return g.Width == 0 && unicode.IsSpace(text[g.TextIndex()]) }
	for len(runs) > 0 {
		run := &runs[len(runs)-1]
		all, n := run.Glyphs, 0
		if run.Direction == di.DirectionRTL {
			for n < len(all) && isSpace(all[n]) {
				n++
			}
		} else {
			for n < len(all) && isSpace(all[len(all)-1-n]) {
				n++
			}
		}
		if n == 0 {
			break
		}
		end := *run
		if run.Direction == di.DirectionRTL {
			end.Glyphs, run.Glyphs = all[:n], all[n:]
		} else {
			end.Glyphs, run.Glyphs = all[len(all)-n:], all[:len(all)-n]
		}
		if len(spaces) == 0 {
			end.Glyphs = end.Glyphs[1:]
		}
		spaces = append(spaces, end)
		if len(run.Glyphs) > 0 {
			break
		}
		runs = runs[:len(runs)-1]
	}

	line := wrappedLine{rtl: rtl}
	if levels == nil {
		line.runs = runs
	} else {
		runLevels := make([]int8, len(runs))
		for i, run := range runs {
			runLevels[i] = rangeLevel(levels[run.Runes.Offset:run.Runes.Offset+run.Runes.Count], rtl)
		}
		for _, i := range visualOrder(runLevels) {
			line.runs = append(line.runs, runs[i])
		}
	}
	if rtl {
		line.runs = slices.Concat(ellipsis, spaces, line.runs)
	} else {
		line.runs = slices.Concat(line.runs, spaces, ellipsis)
	}
	return line
}

// rangeLevel returns the level of a run's characters.
func rangeLevel(levels []int8, rtl bool) int8 {
	for _, l := range levels {
		if l != levelRemoved {
			return l
		}
	}
	if rtl {
		return 1
	}
	return 0
}

// appendByLevel appends run to dst, split where the embedding level changes.
func appendByLevel(dst []shaping.Input, run shaping.Input, levels []int8) []shaping.Input {
	cur := int8(levelRemoved)
	for i := run.RunStart; i < run.RunEnd; i++ {
		l := levels[i]
		if l == levelRemoved || l == cur {
			continue
		}
		if cur != levelRemoved {
			part := run
			part.RunEnd = i
			dst = append(dst, part)
			run.RunStart = i
		}
		cur = l
	}
	return append(dst, run)
}

// physical resolves a to left, center, or right in a paragraph's direction.
func (a TextAlign) physical(rtl bool) TextAlign {
	switch a {
	case TextAlignLeft, TextAlignCenter, TextAlignRight:
		return a
	}
	if rtl != (a == TextAlignEnd) {
		return TextAlignRight
	}
	return TextAlignLeft
}

// layoutText shapes and wraps s in ff to width (unbounded for no wrapping),
// keeping at most maxLines lines (0 for no limit). With ellipsis, a truncated
// last line ends in "…". Lines are separated by "\n", "\r\n", or "\r", and
// each starts a new line, even when empty.
func (ff *FontFamily) layoutText(s string, st Style, size, width float64) textLayout {
	if s == "" {
		return textLayout{}
	}
	lay := textLayout{faces: make([]faceStyle, 0, 1+len(ff.fallbacks))}
	lay.faces = append(lay.faces, ff.face(st.Weight))
	for _, fb := range ff.fallbacks {
		lay.faces = append(lay.faces, fb.face(st.Weight))
	}
	for i := range lay.faces {
		lay.faces[i].size = size
	}
	primary := lay.faces[0].face
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	paras := strings.Split(s, "\n")

	// The shaper rounds sizes up to whole pixels, so shape at one pixel per
	// font unit of the primary face and scale the result.
	upem := float64(primary.Upem())
	unit := size / upem // logical pixels per font unit
	maxW := maxWrapWidth
	if !isUnbounded(width) {
		maxW = toFixed(min(width/unit, fromFixed(maxWrapWidth)))
	}
	ts := ff.shapers.get()
	defer ff.shapers.put(ts)
	faces := make([]*font.Face, len(lay.faces)) // the shaper's copies of lay.faces
	for i, fs := range lay.faces {
		faces[i] = ts.face(fs.face)
	}
	sizeFixed := fixed.I(int(primary.Upem()))
	// shape returns the runs of a paragraph, each at one of its levels.
	shape := func(runes []rune, dir di.Direction, levels []int8) []shaping.Output {
		in := shaping.Input{
			Text:      runes,
			RunEnd:    len(runes),
			Direction: dir,
			Face:      faces[0],
			Size:      sizeFixed,
			Language:  shapingLanguage,
		}
		var outs []shaping.Output
		runs := ts.seg.Split(in, singleFace{faces[0]})
		if len(faces) > 1 {
			var split []shaping.Input
			for _, run := range runs {
				split = appendByFace(split, run, faces)
			}
			runs = split
		}
		if levels != nil {
			var split []shaping.Input
			for _, run := range runs {
				split = appendByLevel(split, run, levels)
			}
			runs = split
		}
		for _, run := range runs {
			outs = append(outs, ts.shaper.Shape(run))
		}
		return outs
	}
	ellipsis := st.MaxLines > 0 && st.Overflow == TextOverflowEllipsis

	var lines []wrappedLine
	for i, para := range paras {
		remaining := st.MaxLines - len(lines)
		if st.MaxLines > 0 && remaining <= 0 {
			break
		}
		runes := []rune(strings.ReplaceAll(para, "\t", " "))
		if len(runes) == 0 {
			lines = append(lines, wrappedLine{})
			continue
		}
		rtl, levels := resolveBidi(runes, st.Direction)
		cfg := shaping.WrapConfig{
			Direction:                     di.DirectionLTR,
			DisableTrailingWhitespaceTrim: true, // newWrappedLine trims
		}
		if rtl {
			cfg.Direction = di.DirectionRTL
		}
		if ellipsis {
			cfg.TruncateAfterLines = remaining
			cfg.TextContinues = i < len(paras)-1
			if outs := shape([]rune("…"), cfg.Direction, nil); len(outs) == 1 {
				cfg.Truncator = outs[0]
			}
		}
		wrapped, truncated := ts.wrapper.WrapParagraphF(cfg, maxW, runes, shaping.NewSliceIterator(shape(runes, cfg.Direction, levels)))
		for li, l := range wrapped {
			hasEllipsis := ellipsis && li == remaining-1 && (truncated > 0 || cfg.TextContinues)
			lines = append(lines, newWrappedLine(l, runes, levels, rtl, hasEllipsis))
		}
	}
	if st.MaxLines > 0 && len(lines) > st.MaxLines {
		lines = lines[:st.MaxLines]
	}

	metrics := make([]lineMetric, len(lay.faces))
	for i, fs := range lay.faces {
		metrics[i] = lineMetrics(fs.face, size)
	}
	stretch := st.LineHeight
	if stretch == 0 {
		stretch = 1
	}
	var y float64
	for i, l := range lines {
		// A line is as tall as the tallest face on it, and at least as tall as
		// the primary face.
		m := metrics[0]
		for _, out := range l.runs {
			m = m.max(metrics[slices.Index(faces, out.Face)])
		}
		a := m.ascent
		if i > 0 {
			a *= stretch
		}
		tl := textLine{baseline: y + a, rtl: l.rtl}
		var x float64
		for _, out := range l.runs {
			face := int32(slices.Index(faces, out.Face))
			for _, g := range out.Glyphs {
				tl.glyphs = append(tl.glyphs, placedGlyph{
					id:   g.GlyphID,
					face: face,
					x:    x + fromFixed(g.XOffset)*unit,
					y:    -fromFixed(g.YOffset) * unit,
				})
				x += fromFixed(g.Advance) * unit
			}
		}
		tl.width = x
		lay.width = max(lay.width, x)
		lay.lines = append(lay.lines, tl)
		lay.height = tl.baseline + m.descent
		y += a + (m.descent+m.gap)*stretch
	}
	return lay
}

// outlineKey identifies a glyph outline with faux styling applied.
type outlineKey struct {
	face  *font.Face
	style FontStyle
	id    font.GID
}

// outline returns the glyph's outline in font units (Y up) with faux bold and
// italic applied. Outlines are cached per family; the count is bounded by the
// fonts' glyphs. Loading an outline only reads the face, so concurrent calls
// can share it.
func (ff *FontFamily) outline(fs faceStyle, id font.GID) []opentype.Segment {
	key := outlineKey{fs.face, fs.style, id}
	ff.outlineMu.RLock()
	segs, ok := ff.outlines[key]
	ff.outlineMu.RUnlock()
	if ok {
		return segs
	}
	if o, ok := fs.face.GlyphData(id).(font.GlyphOutline); ok {
		segs = slices.Clone(o.Segments)
		if fs.fauxBold > 0 {
			embolden(segs, float32(fs.fauxBold*float64(fs.face.Upem())))
		}
		if fs.fauxItalic != 0 {
			k := float32(fs.fauxItalic)
			for i := range segs {
				for j := range segs[i].Args {
					segs[i].Args[j].X += k * segs[i].Args[j].Y
				}
			}
		}
	}
	ff.outlineMu.Lock()
	defer ff.outlineMu.Unlock()
	if cached, ok := ff.outlines[key]; ok {
		return cached
	}
	if ff.outlines == nil {
		ff.outlines = map[outlineKey][]opentype.Segment{}
	}
	ff.outlines[key] = segs
	return segs
}

// drawText fills the laid-out lines of ff, aligned within width, with the
// text's top-left corner at (x, y). Coordinates are in logical pixels.
func (ff *FontFamily) drawText(p *painter, lay *textLayout, st Style, x, y, width, scale float64) {
	for _, l := range lay.lines {
		lx := x
		switch st.Align.physical(l.rtl) {
		case TextAlignCenter:
			lx += (width - l.width) / 2
		case TextAlignRight:
			lx += width - l.width
		}
		// Snapping the baseline to whole physical pixels keeps horizontal
		// stems and the baseline sharp.
		base := math.Floor((y+l.baseline)*scale + 0.5)
		var pa path
		for _, g := range l.glyphs {
			gx := (lx + g.x) * scale
			gy := base + g.y*scale
			fs := lay.faces[g.face]
			f := fs.size * scale / float64(fs.face.Upem())
			for _, seg := range ff.outline(fs, g.id) {
				pt := func(i int) (float32, float32) {
					a := seg.Args[i]
					return float32(gx + float64(a.X)*f), float32(gy - float64(a.Y)*f)
				}
				switch seg.Op {
				case opentype.SegmentOpMoveTo:
					pa.moveTo(pt(0))
				case opentype.SegmentOpLineTo:
					pa.lineTo(pt(0))
				case opentype.SegmentOpQuadTo:
					bx, by := pt(0)
					cx, cy := pt(1)
					pa.quadTo(bx, by, cx, cy)
				case opentype.SegmentOpCubeTo:
					bx, by := pt(0)
					cx, cy := pt(1)
					dx, dy := pt(2)
					pa.cubeTo(bx, by, cx, cy, dx, dy)
				}
			}
		}
		p.fill(&pa, st.Color)
	}
}

// embolden offsets each contour of segs outward by d font units, moving every
// point along the bisector of its neighboring edges, as FreeType's
// FT_Outline_EmboldenXY does.
func embolden(segs []opentype.Segment, d float32) {
	type ref struct{ seg, arg int }
	// Orientation: in Y-up coordinates TrueType outer contours run clockwise
	// (negative area), CFF counterclockwise.
	var area float32
	var contours [][]ref
	var cur []ref
	for i, s := range segs {
		if s.Op == opentype.SegmentOpMoveTo && len(cur) > 0 {
			contours = append(contours, cur)
			cur = nil
		}
		for j := range s.ArgsSlice() {
			cur = append(cur, ref{i, j})
		}
	}
	if len(cur) > 0 {
		contours = append(contours, cur)
	}
	at := func(r ref) opentype.SegmentPoint { return segs[r.seg].Args[r.arg] }
	for _, c := range contours {
		for i := range c {
			a, b := at(c[i]), at(c[(i+1)%len(c)])
			area += a.X*b.Y - b.X*a.Y
		}
	}
	if area == 0 {
		return
	}
	clockwise := area < 0

	for _, c := range contours {
		n := len(c)
		// The contour's closing point repeats its first; skip duplicates so
		// each direction comes from a real edge.
		pts := make([]opentype.SegmentPoint, n)
		for i, r := range c {
			pts[i] = at(r)
		}
		shifts := make([][2]float32, n)
		for i := range n {
			cur := pts[i]
			prev, next := cur, cur
			for k := 1; k < n && prev == cur; k++ {
				prev = pts[(i-k+n)%n]
			}
			for k := 1; k < n && next == cur; k++ {
				next = pts[(i+k)%n]
			}
			inX, inY, ok1 := unit(cur.X-prev.X, cur.Y-prev.Y)
			outX, outY, ok2 := unit(next.X-cur.X, next.Y-cur.Y)
			if !ok1 || !ok2 {
				continue
			}
			cos := inX*outX + inY*outY
			if cos <= -0.9375 { // too sharp a turn to shift reliably
				continue
			}
			cos++
			sx, sy := inY+outY, inX+outX
			if clockwise {
				sx = -sx
			} else {
				sy = -sy
			}
			sin := outX*inY - outY*inX
			if clockwise {
				sin = -sin
			}
			// Limit the shift on very sharp corners.
			if d*sin <= d*cos {
				sx, sy = sx*d/cos, sy*d/cos
			} else {
				sx, sy = sx*d/sin, sy*d/sin
			}
			shifts[i] = [2]float32{sx, sy}
		}
		for i, r := range c {
			segs[r.seg].Args[r.arg].X += shifts[i][0]
			segs[r.seg].Args[r.arg].Y += shifts[i][1]
		}
	}
}

func unit(x, y float32) (float32, float32, bool) {
	l := float32(math.Hypot(float64(x), float64(y)))
	if l == 0 {
		return 0, 0, false
	}
	return x / l, y / l, true
}
