package demy

import (
	"image"
	"math"
	"slices"
	"strings"
	"testing"

	"golang.org/x/image/font/gofont/goregular"
)

func testFont(t testing.TB, name string) *FontFamily {
	t.Helper()
	ff, err := LoadFontFile(name, "testdata/fonts/"+name+"-subset.ttf")
	if err != nil {
		t.Fatal(err)
	}
	return ff
}

func withFallbacks(t testing.TB, ff *FontFamily, fallbacks ...*FontFamily) *FontFamily {
	t.Helper()
	if err := ff.AddFallback(fallbacks...); err != nil {
		t.Fatal(err)
	}
	return ff
}

func goSans() *FontFamily { return MustLoadFontBytes("sans", goregular.TTF) }

// glyphFaces returns the face index of each glyph of s's only line.
func glyphFaces(t *testing.T, ff *FontFamily, s string) []int32 {
	t.Helper()
	lay := ff.layoutText(s, Style{}, 16, unbounded)
	if len(lay.lines) != 1 {
		t.Fatalf("%q: %d lines, want 1", s, len(lay.lines))
	}
	var out []int32
	for _, g := range lay.lines[0].glyphs {
		if g.id == 0 && g.face != 0 {
			t.Errorf("%q: missing glyph drawn from fallback %d, want the primary face", s, g.face)
		}
		out = append(out, g.face)
	}
	return out
}

func TestAddFallbackErrors(t *testing.T) {
	sans := goSans()
	px := MustLoadBDFBytes("px", []byte(testBDF))
	ok := testFont(t, "NotoSansHebrew")
	for name, err := range map[string]error{
		"nil":              sans.AddFallback(ok, nil),
		"not loaded":       sans.AddFallback(ok, &FontFamily{}),
		"itself":           sans.AddFallback(ok, sans),
		"bitmap on vector": sans.AddFallback(ok, px),
		"vector on bitmap": px.AddFallback(sans),
		"to not loaded":    new(FontFamily).AddFallback(sans),
	} {
		if err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if len(sans.fallbacks) != 0 {
		t.Errorf("failed calls added %d fallbacks", len(sans.fallbacks))
	}
}

func TestAddFallbackChain(t *testing.T) {
	a, b, c := goSans(), testFont(t, "NotoSansHebrew"), testFont(t, "NotoSansSymbols2")
	withFallbacks(t, b, c)
	withFallbacks(t, a, b, c)
	if !slices.Equal(a.fallbacks, []*FontFamily{b, c}) {
		t.Errorf("a has %d fallbacks, want b and c once each", len(a.fallbacks))
	}
	withFallbacks(t, c, a) // a cycle: a → c → a
	if !slices.Equal(c.fallbacks, []*FontFamily{a, b}) {
		t.Errorf("c has %d fallbacks, want a and b", len(c.fallbacks))
	}
	if got := glyphFaces(t, c, "a☀ש"); !slices.Equal(got, []int32{1, 0, 2}) {
		t.Errorf("faces = %v, want [1 0 2]", got)
	}
}

func TestFallbackFaces(t *testing.T) {
	sans := withFallbacks(t, goSans(), testFont(t, "NotoSansHebrew"), testFont(t, "NotoSans"), testFont(t, "NotoSansSymbols2"))
	tests := []struct {
		text string
		want []int32
	}{
		{"abc", []int32{0, 0, 0}},
		{"a☀b", []int32{0, 3, 0}},
		{"☀ ☁ a", []int32{3, 3, 3, 3, 0}},       // spaces stay in the face before them
		{"a漢b", []int32{0, 0, 0}},               // in no face
		{"☀\ufe0fa", []int32{3, 3, 0}},          // variation selectors stay with their base
		{"e\u0301", []int32{0}},                 // composed to é, which the primary has
		{"x\u0301", []int32{2, 2}},              // only NotoSans has both
		{"b\u0323", []int32{0, 2}},              // no face has both; the mark is still shown
		{"a\u05d1\u05bc", []int32{0, 1, 1}},     // point after its letter
		{"\u05d1\u05bca", []int32{1, 1, 0}},     // runs in both orders
		{"a\u200db", []int32{0, 0, 0}},          // joiners
		{"\u200d☀\u200da", []int32{0, 3, 3, 0}}, // joiners at the start and after a fallback
	}
	for _, tt := range tests {
		if got := glyphFaces(t, sans, tt.text); !slices.Equal(got, tt.want) {
			t.Errorf("%+q: glyph faces = %v, want %v", tt.text, got, tt.want)
		}
	}
	if got := glyphFaces(t, goSans(), "a☀"); !slices.Equal(got, []int32{0, 0}) {
		t.Errorf("without fallbacks: glyph faces = %v", got)
	}
}

// TestFallbackSize checks that a fallback with other units per em is measured
// and drawn at the text's size.
func TestFallbackSize(t *testing.T) {
	hebrew := testFont(t, "NotoSansHebrew")
	sans := withFallbacks(t, goSans(), hebrew)
	if a, b := sans.faces[FontRegular].Upem(), hebrew.faces[FontRegular].Upem(); a == b {
		t.Fatalf("both fonts have %d units per em; the test needs different ones", a)
	}
	draw := func(ff *FontFamily) (float64, image.Rectangle) {
		cfg := Config{
			PixelWidth: 100, PixelHeight: 100, PhysicalWidthMM: 25, PhysicalHeightMM: 25, Scale: 1,
			Fonts: map[string]*FontFamily{"f": ff},
		}
		img, err := MustNew(cfg).Render(t.Context(), Text("ש", Style{Font: "f", Size: 30}), Grayscale)
		if err != nil {
			t.Fatal(err)
		}
		var ink image.Rectangle
		for y := range 100 {
			for x := range 100 {
				if img.(*image.Gray).GrayAt(x, y).Y < 128 { //nolint:forcetypeassert // Grayscale returns *image.Gray
					ink = ink.Union(image.Rect(x, y, x+1, y+1))
				}
			}
		}
		return ff.layoutText("ש", Style{}, 40, unbounded).width, ink
	}
	wantW, wantInk := draw(hebrew)
	w, ink := draw(sans)
	if math.Abs(w-wantW) > 0.05 {
		t.Errorf("width = %v, want %v as in the font itself", w, wantW)
	}
	if ink.Dx() != wantInk.Dx() || ink.Dy() != wantInk.Dy() || ink.Empty() {
		t.Errorf("ink covers %v, want the size of %v", ink, wantInk)
	}
	if _, box := draw(goSans()); box.Size() == ink.Size() {
		t.Error("the fallback's glyph has the size of the primary's missing glyph box")
	}
}

func TestFallbackLineMetrics(t *testing.T) {
	arabic := testFont(t, "NotoSansArabic")
	sans := withFallbacks(t, goSans(), arabic)
	p, f := lineMetrics(sans.faces[FontRegular], 16), lineMetrics(arabic.faces[FontRegular], 16)
	if f.ascent <= p.ascent || f.descent <= p.descent {
		t.Fatalf("fallback metrics %v aren't larger than the primary's %v", f, p)
	}
	both := p.max(f)
	lay := sans.layoutText("a\nم\na", Style{}, 16, unbounded)
	want := []float64{p.ascent}
	want = append(want, want[0]+p.descent+p.gap+both.ascent)
	want = append(want, want[1]+both.descent+both.gap+p.ascent)
	for i, l := range lay.lines {
		if math.Abs(l.baseline-want[i]) > 1e-9 {
			t.Errorf("line %d baseline = %v, want %v", i, l.baseline, want[i])
		}
	}
	if h := want[2] + p.descent; math.Abs(lay.height-h) > 1e-9 {
		t.Errorf("height = %v, want %v", lay.height, h)
	}
}

// TestFallbackEllipsis uses a primary font without "…".
func TestFallbackEllipsis(t *testing.T) {
	st := Style{MaxLines: 1, Overflow: TextOverflowEllipsis}
	hebrew := withFallbacks(t, testFont(t, "NotoSansHebrew"), goSans())
	lay := hebrew.layoutText(strings.Repeat("שלום ", 20), st, 16, 100)
	if len(lay.lines) != 1 || lay.lines[0].width > 100 {
		t.Fatalf("%d lines, width %v; want 1 within 100", len(lay.lines), lay.width)
	}
	if !slices.ContainsFunc(lay.lines[0].glyphs, func(g placedGlyph) bool { return g.face == 1 && g.id != 0 }) {
		t.Error("no ellipsis from the fallback")
	}
}

func TestFallbackStyle(t *testing.T) {
	hebrew := testFont(t, "NotoSansHebrew")
	lay := withFallbacks(t, goSans(), hebrew).layoutText("aש", Style{Weight: FontBold}, 16, unbounded)
	if fs := lay.faces[1]; fs.face != hebrew.faces[FontRegular] || fs.fauxBold == 0 {
		t.Errorf("fallback face = %+v, want the regular face thickened", fs)
	}
}

func TestBitmapFallback(t *testing.T) {
	replace := func(pairs ...string) *FontFamily {
		return MustLoadBDFBytes("px", []byte(strings.NewReplacer(pairs...).Replace(testBDF)))
	}
	// The fallback has 'B' and '…' in place of 'A' and 'g', is 12 pixels wide,
	// and has a larger ascent.
	fallback := replace("ENCODING 65", "ENCODING 66", "ENCODING 103", "ENCODING 8230", "DWIDTH 8 0", "DWIDTH 12 0",
		"FONT_ASCENT 6", "FONT_ASCENT 9", "DEFAULT_CHAR 65", "DEFAULT_CHAR 66")
	px := withFallbacks(t, replace(), fallback)
	bf := px.bitmapVariant(FontBold)
	if w := bmpLineWidth(bf, []rune("AB?")); w != 8+12+8 {
		t.Errorf("width = %d, want 28: 'A', 'B' from the fallback, and the primary's default character", w)
	}
	lines := layoutBitmapText(bf, "AAAAAAAA", 40, Style{MaxLines: 1, Overflow: TextOverflowEllipsis})
	if got := string(lines[0]); got != "AAA…" {
		t.Errorf("line = %q, want %q", got, "AAA…")
	}

	n := &textNode{text: "AB", style: Style{Font: "px", Color: Black}, bounds: nodeRect{w: 100, h: 20}}
	fonts := map[string]*FontFamily{"px": px}
	n.measure(&measureCtx{fonts: fonts, scale: 1, availW: unbounded, availH: unbounded})
	dctx := &drawCtx{fonts: fonts, scale: 1}
	n.draw(dctx)
	if len(dctx.textBlits) != 2 {
		t.Fatalf("%d glyphs drawn, want 2", len(dctx.textBlits))
	}
	// Both glyphs are 6 pixels tall and sit on the baseline.
	if a, b := dctx.textBlits[0], dctx.textBlits[1]; a.destY != b.destY || b.destX != 8 {
		t.Errorf("glyphs at (%d,%d) and (%d,%d), want them on one baseline", a.destX, a.destY, b.destX, b.destY)
	}
}
