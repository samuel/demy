package demy

import (
	"slices"
	"strings"
	"testing"

	gobidi "github.com/go-text/typesetting/bidi"
	"golang.org/x/image/font/gofont/goregular"
)

// bidiFamily returns Go Regular with Hebrew and Arabic fallbacks.
func bidiFamily(t *testing.T) *FontFamily {
	t.Helper()
	ff := MustLoadFontBytes(goregular.TTF)
	if err := ff.AddFallback(
		MustLoadFontFile("testdata/fonts/NotoSansHebrew-subset.ttf"),
		MustLoadFontFile("testdata/fonts/NotoSansArabic-subset.ttf"),
	); err != nil {
		t.Fatal(err)
	}
	return ff
}

// lineText returns a laid-out line's characters from left to right. It only
// works for characters that have a glyph of their own.
func lineText(t *testing.T, ff *FontFamily, lay textLayout, line int, alphabet string) string {
	t.Helper()
	names := map[placedGlyph]rune{}
	for _, r := range alphabet + " …" {
		for fi, fs := range lay.faces {
			if id, ok := fs.face.NominalGlyph(r); ok {
				names[placedGlyph{id: id, face: int32(fi)}] = r
			}
		}
	}
	var b strings.Builder
	x := -1.0
	for _, g := range lay.lines[line].glyphs {
		if g.x < x {
			t.Errorf("glyph at %v after one at %v", g.x, x)
		}
		x = g.x
		r, ok := names[placedGlyph{id: g.id, face: g.face}]
		if !ok {
			r = '?'
		}
		b.WriteRune(r)
	}
	return b.String()
}

func reversed(s string) string {
	r := []rune(s)
	slices.Reverse(r)
	return string(r)
}

func TestBidiLineOrder(t *testing.T) {
	ff := bidiFamily(t)
	const shalom, olam = "שלום", "עולם"
	s, o := reversed(shalom), reversed(olam)
	tests := map[string]struct {
		text string
		dir  TextDirection
		want string
		rtl  bool
	}{
		"latin":                     {"abc 12", 0, "abc 12", false},
		"latin forced rtl":          {"abc 12", TextDirectionRTL, "abc 12", true},
		"latin period forced rtl":   {"abc.", TextDirectionRTL, ".abc", true},
		"hebrew":                    {shalom + " " + olam, 0, o + " " + s, true},
		"hebrew number latin":       {shalom + " 12 abc " + olam, 0, o + " abc 12 " + s, true},
		"hebrew forced ltr":         {shalom + " abc", TextDirectionLTR, s + " abc", false},
		"number in hebrew in latin": {"abc " + shalom + " 12 " + olam + " def", 0, "abc " + o + " 12 " + s + " def", false},
		"number between scripts":    {shalom + " 12abc", TextDirectionLTR, "12 " + s + "abc", false},
		"arabic digits then hebrew": {"abc ١٢ " + shalom, 0, "abc " + s + " ١٢", false},
		"digits decide nothing":     {"12 " + shalom, 0, s + " 12", true},
		"no letters":                {"12.", 0, "12.", false},
		"trailing spaces":           {shalom + "   ", 0, "  " + s, true},
		"trailing spaces ltr":       {shalom + "   ", TextDirectionLTR, s + "  ", false},
		"brackets are mirrored":     {shalom + " (12)", 0, "(12) " + s, true},
	}
	for name, tt := range tests {
		lay := ff.layoutText(tt.text, Style{Direction: tt.dir}, 16, unbounded)
		if got := lineText(t, ff, lay, 0, tt.text); got != tt.want {
			t.Errorf("%s: got %q, want %q", name, got, tt.want)
		}
		if lay.lines[0].rtl != tt.rtl {
			t.Errorf("%s: rtl = %v, want %v", name, lay.lines[0].rtl, tt.rtl)
		}
	}
}

func TestBidiParagraphs(t *testing.T) {
	lay := bidiFamily(t).layoutText("abc\nשלום\n\n12\nעולם abc", Style{}, 16, unbounded)
	var got []bool
	for _, l := range lay.lines {
		got = append(got, l.rtl)
	}
	if want := []bool{false, true, false, false, true}; !slices.Equal(got, want) {
		t.Errorf("rtl = %v, want %v", got, want)
	}
}

// TestBidiWrap checks that each line is ordered separately, and that the space
// at a line break isn't left inside the line.
func TestBidiWrap(t *testing.T) {
	ff := bidiFamily(t)
	const text = "אאאא בבבב גגגג"
	word := ff.layoutText("אאאא בבבב", Style{}, 16, unbounded).width
	for _, dir := range []TextDirection{TextDirectionRTL, TextDirectionLTR} {
		lay := ff.layoutText(text, Style{Direction: dir}, 16, word*1.1)
		if len(lay.lines) != 2 {
			t.Fatalf("direction %d: %d lines, want 2", dir, len(lay.lines))
		}
		if got, want := lineText(t, ff, lay, 0, text), "בבבב אאאא"; got != want {
			t.Errorf("direction %d: first line %q, want %q", dir, got, want)
		}
		if got := lay.lines[0].width; got != word {
			t.Errorf("direction %d: first line is %v wide, want %v", dir, got, word)
		}
	}
}

func TestBidiEllipsis(t *testing.T) {
	ff := bidiFamily(t)
	st := Style{MaxLines: 1, Overflow: TextOverflowEllipsis}
	full := ff.layoutText("שלום עולם", Style{}, 16, unbounded).width
	for text, want := range map[string]string{
		"שלום עולם": "…" + reversed("שלום"),
		"שלום abcd": "…" + reversed("שלום"),
		"שלום\nabc": "…" + reversed("שלום"),
	} {
		lay := ff.layoutText(text, st, 16, full*0.85)
		if got := lineText(t, ff, lay, 0, text); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
		if lay.width > full*0.85 {
			t.Errorf("%q: %v wide, limit %v", text, lay.width, full*0.85)
		}
	}
	st.Direction = TextDirectionLTR
	lay := ff.layoutText("שלום עולם", st, 16, full*0.85)
	if got, want := lineText(t, ff, lay, 0, "שלום עולם"), reversed("שלום")+"…"; got != want {
		t.Errorf("left to right: got %q, want %q", got, want)
	}
}

// TestArabicJoins checks that letters in a word take their joined forms.
func TestArabicJoins(t *testing.T) {
	ff := bidiFamily(t)
	const word = "سلام"
	lay := ff.layoutText(word, Style{}, 16, unbounded)
	joined := 0
	for _, g := range lay.lines[0].glyphs {
		isolated := slices.ContainsFunc([]rune(word), func(r rune) bool {
			id, _ := lay.faces[g.face].face.NominalGlyph(r)
			return id == g.id
		})
		if !isolated {
			joined++
		}
	}
	if joined < 3 { // the last letter follows an alef, which doesn't join
		t.Errorf("%d joined glyphs in %q, want at least 3", joined, word)
	}
}

func TestTextAlignPhysical(t *testing.T) {
	for _, tt := range []struct{ align, ltr, rtl TextAlign }{
		{TextAlignInherit, TextAlignLeft, TextAlignRight},
		{TextAlignStart, TextAlignLeft, TextAlignRight},
		{TextAlignEnd, TextAlignRight, TextAlignLeft},
		{TextAlignLeft, TextAlignLeft, TextAlignLeft},
		{TextAlignCenter, TextAlignCenter, TextAlignCenter},
		{TextAlignRight, TextAlignRight, TextAlignRight},
	} {
		if got := tt.align.physical(false); got != tt.ltr {
			t.Errorf("%d left to right = %d, want %d", tt.align, got, tt.ltr)
		}
		if got := tt.align.physical(true); got != tt.rtl {
			t.Errorf("%d right to left = %d, want %d", tt.align, got, tt.rtl)
		}
	}
}

// TestBidiDirectionMerge checks that a style can return to automatic direction.
func TestBidiDirectionMerge(t *testing.T) {
	base := Style{Direction: TextDirectionRTL}
	if got := mergeStyle(base, Style{}).Direction; got != TextDirectionRTL {
		t.Errorf("inherited direction = %d, want RTL", got)
	}
	if got := mergeStyle(base, Style{Direction: TextDirectionAuto}).Direction; got != TextDirectionAuto {
		t.Errorf("overridden direction = %d, want Auto", got)
	}
}

// TestBidiLongInput checks that text at the size limit made of brackets,
// isolates, and embeddings resolves.
func TestBidiLongInput(t *testing.T) {
	for _, s := range []string{"א()", "א[(", "\u2067", "\u2068א\u2069", "\u202b1", "א1,"} {
		text := []rune(strings.Repeat(s, maxTextBytes/len(s)))
		if _, levels := resolveBidi(text, TextDirectionAuto); len(levels) != len(text) {
			t.Errorf("%q: %d levels for %d characters", s, len(levels), len(text))
		}
	}
}

// TestBidiOverridePDI checks that an override applies to a PDI (X6a).
func TestBidiOverridePDI(t *testing.T) {
	_, levels := resolveBidi([]rune("\u202e\u0301\u202da\u202c\u2069\u202da"), TextDirectionLTR)
	if want := []int8{-1, 1, -1, 2, -1, 1, -1, 2}; !slices.Equal(levels, want) {
		t.Errorf("levels = %v, want %v", levels, want)
	}
}

// FuzzBidi compares levels with go-text's, which tells left to right and right
// to left characters apart. Each byte picks a character, together covering
// every bidi class.
func FuzzBidi(f *testing.F) {
	alphabet := []rune("ab1 ,+%.()[]אב١ع\u0301\u00ad\u200e\u200f\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069\u2329\u232a\u3008")
	for _, s := range []string{"a א 1 ב b", "ע ١1,% (a) [א]", "א\u2067ab\u2069(\u2068א\u2069)", "\u202eab\u202c 1+1 \u202aא\u202c"} {
		var in []byte
		for _, r := range s {
			in = append(in, byte(slices.Index(alphabet, r)))
		}
		f.Add(in, false)
		f.Add(in, true)
	}
	f.Fuzz(func(t *testing.T, in []byte, rtl bool) {
		if len(in) == 0 || len(in) > maxTextBytes {
			return
		}
		text := make([]rune, len(in))
		for i, b := range in {
			text[i] = alphabet[int(b)%len(alphabet)]
		}
		// go-text doesn't apply overrides to a PDI, as rule X6a says to.
		if slices.Contains(text, '\u2069') && (slices.Contains(text, '\u202d') || slices.Contains(text, '\u202e')) {
			return
		}
		dir, goDir := TextDirectionLTR, gobidi.LeftToRight
		if rtl {
			dir, goDir = TextDirectionRTL, gobidi.RightToLeft
		}
		_, levels := resolveBidi(text, dir)
		if levels == nil {
			levels = make([]int8, len(text))
		}
		var p gobidi.Paragraph
		runs := p.Segment(text, goDir)
		for i := range runs.NumRuns() {
			run := runs.Run(i)
			for j := run.Start; j < run.End; j++ {
				if levels[j] != levelRemoved && (levels[j]%2 == 0) != run.IsLeftToRight() {
					t.Fatalf("%+q: character %d has level %d, run is left to right: %v", string(text), j, levels[j], run.IsLeftToRight())
				}
			}
		}
	})
}
