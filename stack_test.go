package demy

import (
	"context"
	"errors"
	"image"
	"image/color"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"golang.org/x/image/font/gofont/goregular"
)

// layoutTree builds n and lays it out in a w×h canvas.
func layoutTree(t *testing.T, n Node, w, h float64) node {
	t.Helper()
	cfg := &Config{Fonts: map[string]*FontFamily{
		"sans": MustLoadFontBytes("sans", goregular.TTF),
		"px":   MustLoadBDFBytes("px", []byte(testBDF)),
	}}
	built, err := buildNode(n, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	built.measure(&measureCtx{fonts: cfg.Fonts, dpmm: 4, scale: 1, availW: w, availH: h})
	built.layout(nodeRect{w: w, h: h})
	return built
}

// frames returns the bounds of the Frame nodes under n in order.
func frames(n node) []nodeRect {
	var out []nodeRect
	var children []node
	switch v := n.(type) {
	case *frameNode:
		return []nodeRect{{v.bounds.x, v.bounds.y, v.w, v.h}}
	case *vstackNode:
		children = v.children
	case *hstackNode:
		children = v.children
	case *zstackNode:
		children = v.children
	case *boxNode:
		children = v.children
	case *gridNode:
		children = v.children
	case *weightedNode:
		children = []node{v.child}
	}
	for _, c := range children {
		out = append(out, frames(c)...)
	}
	return out
}

func texts(n node) []*textNode {
	var out []*textNode
	var children []node
	switch v := n.(type) {
	case *textNode:
		return []*textNode{v}
	case *vstackNode:
		children = v.children
	case *hstackNode:
		children = v.children
	case *zstackNode:
		children = v.children
	case *boxNode:
		children = v.children
	case *gridNode:
		children = v.children
	case *weightedNode:
		children = []node{v.child}
	case *frameNode:
		children = v.children
	}
	for _, c := range children {
		out = append(out, texts(c)...)
	}
	return out
}

// TestStackFillsParent checks that stacks with spacers or weighted children
// keep their spacing in parents that size them to their content.
func TestStackFillsParent(t *testing.T) {
	f := func() *FrameNode { return Frame(10, 10) }
	row := func() *HStackNode { return HStack(f(), Spacer(), f()) }
	col := func() *VStackNode { return VStack(f(), Spacer(), f()) }
	tests := map[string]struct {
		n    Node
		want []nodeRect
	}{
		"row in centered vstack": {VStack(AlignCenter, row()), []nodeRect{{0, 0, 10, 10}, {90, 0, 10, 10}}},
		"row in zstack":          {ZStack(ZAlignCenter, row()), []nodeRect{{0, 45, 10, 10}, {90, 45, 10, 10}}},
		"column in hstack":       {HStack(col()), []nodeRect{{0, 0, 10, 10}, {0, 90, 10, 10}}},
		"column in zstack":       {ZStack(ZAlignCenter, col()), []nodeRect{{45, 0, 10, 10}, {45, 90, 10, 10}}},
		// The outer row is as wide as its content, set by the 50 pixel frame.
		"row in a content-sized column": {
			HStack(VStack(AlignCenter, Frame(50, 10), row())),
			[]nodeRect{{0, 0, 50, 10}, {0, 10, 10, 10}, {40, 10, 10, 10}},
		},
		"column beside a taller sibling": {
			VStack(HStack(AlignCenter, Frame(10, 50), col())),
			[]nodeRect{{0, 0, 10, 50}, {10, 0, 10, 10}, {10, 40, 10, 10}},
		},
		// Each unit of weight is 20 pixels, the most any weighted child needs.
		"weighted column in vstack": {
			VStack(VStack(Weighted(1, Frame(10, 20)), Weighted(2, Frame(10, 10))), f()),
			[]nodeRect{{0, 0, 10, 20}, {0, 20, 10, 10}, {0, 60, 10, 10}},
		},
		"weighted row in hstack": {
			HStack(HStack(Weighted(1, Frame(20, 10)), Weighted(2, Frame(10, 10))), f()),
			[]nodeRect{{0, 0, 20, 10}, {20, 0, 10, 10}, {60, 0, 10, 10}},
		},
	}
	for name, tt := range tests {
		if got := frames(layoutTree(t, tt.n, 100, 100)); !slices.Equal(got, tt.want) {
			t.Errorf("%s: frames at %v, want %v", name, got, tt.want)
		}
	}
}

// TestWeightedTextNaturalWidth checks that weighted text in a content-sized
// row doesn't wrap.
func TestWeightedTextNaturalWidth(t *testing.T) {
	st := Style{Font: "sans", Size: 12}
	for _, s := range []string{"label", "a much longer label"} {
		n := HStack(HStack(Weighted(1, Text(s, st)), Weighted(3, Text("value", st)), Spacer(0.7)))
		for _, txt := range texts(layoutTree(t, n, 2000, 100)) {
			if len(txt.lay.lines) != 1 {
				t.Errorf("%q takes %d lines, want 1", txt.text, len(txt.lay.lines))
			}
		}
	}
}

func TestStackLengthExtremeWeights(t *testing.T) {
	n := HStack(HStack(Weighted(math.SmallestNonzeroFloat64, Frame(10, 10)), Spacer(maxDimension)), Frame(5, 5))
	for _, r := range frames(layoutTree(t, n, 100, 100)) {
		if math.IsNaN(r.x) || math.IsInf(r.x, 0) {
			t.Errorf("frame at %v", r)
		}
	}
}

func TestWidthCap(t *testing.T) {
	tests := []struct {
		widths []float64
		avail  float64
		want   float64
	}{
		{nil, 10, unbounded},
		{[]float64{10, 20}, 30, unbounded},
		{[]float64{10, 200}, 100, 90},
		{[]float64{200, 10, 200}, 100, 45},
		{[]float64{50, 50}, 40, 20},
		{[]float64{10, unbounded}, 100, 90},
		{[]float64{10, 20}, -5, 0},
	}
	for _, tt := range tests {
		if got := widthCap(tt.widths, tt.avail); got != tt.want {
			t.Errorf("widthCap(%v, %v) = %v, want %v", tt.widths, tt.avail, got, tt.want)
		}
	}
}

// TestShortTextKeepsWidth checks that a short text beside a long one stays on
// one line, and that the long one gets the rest of the width.
func TestShortTextKeepsWidth(t *testing.T) {
	st := Style{Font: "sans", Size: 12}
	short, long := Text("Short label", st), Text("a long value that needs to wrap onto several lines to fit here", st)
	for name, n := range map[string]Node{
		"hstack": HStack(short, long),
		"grid":   Grid(Columns(GridAuto(), GridAuto()), short, long),
	} {
		got := texts(layoutTree(t, n, 300, 300))
		if l := len(got[0].lay.lines); l != 1 {
			t.Errorf("%s: short text takes %d lines, want 1", name, l)
		}
		if w := got[0].bounds.w + got[1].bounds.w; w < 240 || w > 300 {
			t.Errorf("%s: texts are %v wide together, want most of 300", name, w)
		}
	}
}

// TestGridAutoLeavesFrShare checks that a wide Auto column leaves an Fr
// column its share.
func TestGridAutoLeavesFrShare(t *testing.T) {
	long := Text("a long value that needs to wrap onto several lines to fit here", Style{Font: "sans", Size: 12})
	n := Grid(Columns(GridFixed(20), GridAuto(), GridFr(1)), Frame(1, 1), long, Frame(1, 1))
	g := layoutTree(t, n, 220, 300).(*gridNode) //nolint:forcetypeassert // built from a GridNode
	if g.colWidths[1] > 100 || g.colWidths[2] < 100 {
		t.Errorf("column widths = %v, want Auto at most 100 and Fr at least 100", g.colWidths)
	}
}

func TestAlignBaseline(t *testing.T) {
	big, small := Style{Font: "sans", Size: 40}, Style{Font: "sans", Size: 10}
	tests := map[string]Node{
		"texts":            HStack(AlignBaseline, Text("23.4", big), Text("°C", small)),
		"small first":      HStack(AlignBaseline, Padding(7), Text("°C", small), Text("23.4", big)),
		"bitmap":           HStack(AlignBaseline, Text("23.4", big), Text("A", Style{Font: "px"})),
		"multiple lines":   HStack(AlignBaseline, Text("23.4", big), Text("a\nb\nc\nd\ne\nf\ng\nh", small)),
		"weighted":         HStack(AlignBaseline, Weighted(1, Text("23.4", big)), Weighted(1, Text("°C", small))),
		"box":              HStack(AlignBaseline, Text("23.4", big), Box(Padding(3), Border(1, Black), Text("°C", small))),
		"frame":            HStack(AlignBaseline, Text("23.4", big), Frame(40, 40, Text("°C", small))),
		"vstack":           HStack(AlignBaseline, Text("23.4", big), VStack(Padding(2), Gap(3), Frame(5, 5), Text("°C", small))),
		"weighted vstack":  VStack(HStack(AlignBaseline, Text("23.4", big), Box(VStack(Weighted(1, Frame(5, 5)), Text("°C", small), Weighted(1, Frame(5, 9)))))),
		"centered hstack":  HStack(AlignBaseline, Text("23.4", big), HStack(AlignCenter, Padding(1), Frame(5, 30), Text("°C", small))),
		"bottom hstack":    HStack(AlignBaseline, Text("23.4", big), HStack(AlignEnd, Frame(5, 30), Text("°C", small))),
		"nested baselines": HStack(AlignBaseline, Text("23.4", big), HStack(AlignBaseline, Frame(5, 30), Text("°C", small))),
		"zstack":           HStack(AlignBaseline, Text("23.4", big), ZStack(ZAlignCenter, Frame(30, 30), Text("°C", small))),
		"grid":             HStack(AlignBaseline, Text("23.4", big), Grid(Columns(GridAuto()), Padding(2), RowGap(3), Frame(5, 5), Text("°C", small))),
	}
	baseline := func(n *textNode) float64 {
		if n.style.Font == "px" {
			return n.bounds.y + float64(MustLoadBDFBytes("px", []byte(testBDF)).bitmapVariant(FontRegular).ascent)
		}
		return n.bounds.y + n.lay.lines[0].baseline
	}
	for name, n := range tests {
		root := layoutTree(t, n, 300, 200)
		got := texts(root)
		a, b := baseline(got[0]), baseline(got[1])
		if math.Abs(a-b) > 1e-9 {
			t.Errorf("%s: baselines at %v and %v, want them equal", name, a, b)
		}
		for _, txt := range got {
			if txt.bounds.y < 0 {
				t.Errorf("%s: %q starts above the stack at %v", name, txt.text, txt.bounds.y)
			}
		}
	}

	// A child without text rests on the baseline.
	root := layoutTree(t, HStack(AlignBaseline, Text("23.4", big), Frame(10, 10)), 300, 200)
	if got, want := frames(root)[0].y+10, baseline(texts(root)[0]); math.Abs(got-want) > 1e-9 {
		t.Errorf("frame's bottom at %v, want the baseline %v", got, want)
	}

	// The stack's height includes the parts above and below the baseline.
	h := layoutTree(t, VStack(HStack(AlignBaseline, Frame(5, 100), Text("a\nb", small)), Frame(1, 1)), 300, 300)
	if y, want := frames(h)[1].y, 100+texts(h)[0].lay.height-texts(h)[0].lay.lines[0].baseline; math.Abs(y-want) > 1e-9 {
		t.Errorf("next sibling at %v, want %v", y, want)
	}
}

// TestBarcodeQuietZone checks that a code leaves 4 white modules on each side.
func TestBarcodeQuietZone(t *testing.T) {
	for _, size := range []int{29, 60, 100} { // "demy" is a 21 module code
		c := MustNew(Config{PixelWidth: size, PixelHeight: size, PhysicalWidthMM: 10, PhysicalHeightMM: 10, Scale: 1})
		img, err := c.Render(t.Context(), ZStack(Box(Background(Black), Frame(float64(size), float64(size))), Barcode("demy")), Grayscale)
		if err != nil {
			t.Fatal(err)
		}
		g := img.(*image.Gray) //nolint:forcetypeassert // Grayscale returns *image.Gray
		module := size / 29
		var code image.Rectangle
		for y := range size {
			for x := range size {
				if g.GrayAt(x, y).Y == 0 {
					code = code.Union(image.Rect(x, y, x+1, y+1))
				}
			}
		}
		if code.Dx() != 21*module || code.Min.X < 4*module || size-code.Max.X < 4*module || code.Min.Y < 4*module || size-code.Max.Y < 4*module {
			t.Errorf("%d pixels: code covers %v, want 21 modules of %d pixels with a margin of 4", size, code, module)
		}
	}
	c := MustNew(Config{PixelWidth: 28, PixelHeight: 28, PhysicalWidthMM: 10, PhysicalHeightMM: 10, Scale: 1})
	if _, err := c.Render(t.Context(), Barcode("demy"), RGBA); err == nil {
		t.Error("28 pixels: expected an error for a code whose margin doesn't fit")
	}
}

// diffuseFull is error diffusion that keeps every pixel's value, for
// comparison with diffuse.
func diffuseFull(src *image.Gray, q *quantizer, kernel []diffusion) []uint8 {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	vals := make([]float64, w*h)
	for i := range vals {
		vals[i] = float64(src.Pix[i/w*src.Stride+i%w])
	}
	out := make([]uint8, w*h)
	for i, v := range vals {
		x, y := i%w, i/w
		p := nearestPalette(v, q.levels)
		out[i] = uint8(p)
		for _, k := range kernel {
			if nx, ny := x+k.dx, y+k.dy; nx >= 0 && nx < w && ny < h {
				vals[ny*w+nx] += (v - float64(q.levels[p].Y)) * k.weight
			}
		}
	}
	return out
}

func TestDiffuseMatchesFull(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for _, size := range []image.Point{{1, 1}, {1, 9}, {9, 1}, {2, 2}, {7, 3}, {64, 50}} {
		img := image.NewGray(image.Rectangle{Max: size})
		for i := range img.Pix {
			img.Pix[i] = uint8(rng.IntN(256))
		}
		q := mustQuantizer(t, PaletteGray4)
		for _, algo := range []Dither{FloydSteinberg, Atkinson} {
			kernel := ditherKernel(algo)
			if !slices.Equal(diffuse(nil, img, q.levels, kernel), diffuseFull(img, q, kernel)) {
				t.Errorf("%v, algorithm %v: output differs", size, algo)
			}
		}
	}
}

// TestQuantizeStops checks that each quantization loop stops when the context
// is done.
func TestQuantizeStops(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rs := &renderState{ctx: ctx}
	// White is not index 0 in either palette, so any quantized pixel shows.
	img := solidRGBA(4, 40, color.RGBA{255, 255, 255, 255})
	gray := toGray(nil, img)
	bw, bwr := mustQuantizer(t, PaletteBW), mustQuantizer(t, PaletteBWR)
	for _, algo := range []Dither{NoDithering, FloydSteinberg} {
		for name, pix := range map[string][]uint8{
			"toGray":       toGray(rs, img).Pix,
			"grayIndices":  bw.grayIndices(rs, gray, algo),
			"colorIndices": bwr.colorIndices(rs, img, img.Rect, algo),
		} {
			if slices.ContainsFunc(pix, func(v uint8) bool { return v != 0 }) {
				t.Errorf("%s, algorithm %v: ran after the context was done", name, algo)
			}
		}
	}
	if !errors.Is(rs.stopErr(), context.Canceled) {
		t.Errorf("stopErr = %v, want context.Canceled", rs.stopErr())
	}
}
