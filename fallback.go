package demy

import (
	"errors"
	"slices"
	"unicode"

	"github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/harfbuzz"
	"github.com/go-text/typesetting/shaping"
	"golang.org/x/text/unicode/norm"
)

// AddFallback adds families to take characters from when this family lacks
// them, tried in order after any added earlier. A family's own fallbacks are
// added after it; ones it gains later are not. A fallback uses its style
// closest to the text's and is drawn at the same size.
//
// It returns an error, adding nothing, if a family is nil, not loaded, this
// family itself, or a bitmap family when this one is a vector family (or the
// reverse). Call it before the family is used in a Render.
func (ff *FontFamily) AddFallback(families ...*FontFamily) error {
	if !ff.isLoaded() {
		return errFontNotLoaded
	}
	for _, f := range families {
		switch {
		case f == nil:
			return errors.New("demy: fallback font family is nil")
		case !f.isLoaded():
			return errFontNotLoaded
		case f == ff:
			return errors.New("demy: a font family cannot be its own fallback")
		case f.isBitmap() != ff.isBitmap():
			return errors.New("demy: cannot mix vector and bitmap font families as fallbacks")
		}
	}
	add := func(f *FontFamily) {
		if f != ff && !slices.Contains(ff.fallbacks, f) {
			ff.fallbacks = append(ff.fallbacks, f)
		}
	}
	for _, f := range families {
		add(f)
		for _, g := range f.fallbacks {
			add(g)
		}
	}
	return nil
}

// appendByFace appends run to dst, split wherever its text needs another of
// faces. faces[0] is the primary face, used for characters no face has. Spaces
// and invisible characters stay in the face before them.
func appendByFace(dst []shaping.Input, run shaping.Input, faces []*font.Face) []shaping.Input {
	start, cur := run.RunStart, faces[0]
	use := func(i int, f *font.Face) {
		if f == cur {
			return
		}
		if i > start {
			part := run
			part.RunStart, part.RunEnd, part.Face = start, i, cur
			dst = append(dst, part)
		}
		start, cur = i, f
	}
	for i := run.RunStart; i < run.RunEnd; {
		end := i + 1
		for end < run.RunEnd && extendsCluster(run.Text[end]) {
			end++
		}
		cluster := run.Text[i:end]
		if len(cluster) == 1 && (unicode.IsSpace(cluster[0]) || harfbuzz.IsDefaultIgnorable(cluster[0])) {
			i = end
			continue
		}
		if f := clusterFace(cluster, faces); f != nil {
			use(i, f)
		} else {
			// No face has the whole cluster. Prefer the base character's face
			// for the marks, and show a mark it lacks from another.
			base := runeFace(cluster[0], faces[0], faces)
			for j, r := range cluster {
				use(i+j, runeFace(r, base, faces))
			}
		}
		i = end
	}
	run.RunStart, run.Face = start, cur
	return append(dst, run)
}

// extendsCluster reports whether r combines with the character before it:
// combining marks, variation selectors, and joiners.
func extendsCluster(r rune) bool {
	return r >= 0x300 && (unicode.IsMark(r) || r == '\u200c' || r == '\u200d')
}

// clusterFace returns the first face that can show all of cluster, or nil.
// The shaper composes and decomposes characters to suit the face, so a face
// needs only one of the equivalent forms.
func clusterFace(cluster []rune, faces []*font.Face) *font.Face {
	if hasGlyphs(faces[0], cluster) {
		return faces[0]
	}
	forms := [][]rune{cluster}
	s := string(cluster)
	for _, form := range []norm.Form{norm.NFC, norm.NFD} {
		if !form.IsNormalString(s) {
			forms = append(forms, []rune(form.String(s)))
		}
	}
	for _, f := range faces {
		for _, form := range forms {
			if hasGlyphs(f, form) {
				return f
			}
		}
	}
	return nil
}

// runeFace returns prefer if it has r, or else the first face that does, or
// prefer if none do.
func runeFace(r rune, prefer *font.Face, faces []*font.Face) *font.Face {
	one := []rune{r}
	if hasGlyphs(prefer, one) {
		return prefer
	}
	for _, f := range faces {
		if hasGlyphs(f, one) {
			return f
		}
	}
	return prefer
}

// hasGlyphs reports whether f has a glyph for each visible rune.
func hasGlyphs(f *font.Face, runes []rune) bool {
	for _, r := range runes {
		if _, ok := f.NominalGlyph(r); !ok && !harfbuzz.IsDefaultIgnorable(r) {
			return false
		}
	}
	return true
}
