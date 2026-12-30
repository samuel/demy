package demy

import (
	"cmp"
	"slices"

	"golang.org/x/text/unicode/bidi"
)

// go-text reports only whether each run is left to right, which isn't enough to
// order nested runs such as a number in Hebrew in an English sentence. This
// file computes the embedding levels of the Unicode Bidirectional Algorithm
// (UAX #9), whose rule numbers the comments give.

const (
	maxBidiDepth    = 125
	maxBidiBrackets = 63
	levelRemoved    = -1 // a formatting character the algorithm ignores (X9)
)

func bidiClass(r rune) bidi.Class {
	p, _ := bidi.LookupRune(r)
	return p.Class()
}

func isIsolateInitiator(c bidi.Class) bool {
	return c == bidi.LRI || c == bidi.RLI || c == bidi.FSI
}

// firstStrongRTL reports whether the first strong character of classes, outside
// any isolate, is right to left (P2, P3).
func firstStrongRTL(classes []bidi.Class) bool {
	depth := 0
	for _, c := range classes {
		switch {
		case isIsolateInitiator(c):
			depth++
		case c == bidi.PDI:
			depth = max(depth-1, 0)
		case depth > 0:
		case c == bidi.L:
			return false
		case c == bidi.R, c == bidi.AL:
			return true
		}
	}
	return false
}

// resolveBidi returns whether a paragraph is right to left, and the embedding
// level of each character. The levels are nil if all of it is left to right.
func resolveBidi(text []rune, dir TextDirection) (rtl bool, levels []int8) {
	classes := make([]bidi.Class, len(text))
	mixed := false
	for i, r := range text {
		if r < 0x80 && ('a' <= r|0x20 && r|0x20 <= 'z') {
			continue // L is the zero Class
		}
		classes[i] = bidiClass(r)
		switch classes[i] {
		case bidi.R, bidi.AL, bidi.AN, bidi.RLE, bidi.RLO, bidi.RLI:
			mixed = true
		}
	}
	switch dir {
	case TextDirectionLTR:
	case TextDirectionRTL:
		rtl = true
	default:
		rtl = mixed && firstStrongRTL(classes)
	}
	if !rtl && !mixed {
		return false, nil
	}
	return rtl, bidiLevels(text, classes, rtl)
}

// bidiLevels returns the embedding level of each character, or levelRemoved. It
// modifies classes.
func bidiLevels(text []rune, classes []bidi.Class, rtl bool) []int8 {
	var para int8
	if rtl {
		para = 1
	}
	orig := slices.Clone(classes)
	match := matchIsolates(orig)
	levels := explicitLevels(orig, classes, match, para)

	// Level runs (BD7), as lists of the characters that aren't removed.
	var runs [][]int
	last := -1
	for i, l := range levels {
		if l == levelRemoved {
			continue
		}
		if last < 0 || levels[last] != l {
			runs = append(runs, nil)
		}
		runs[len(runs)-1] = append(runs[len(runs)-1], i)
		last = i
	}

	// Join the level runs an isolate interrupts into isolating run sequences
	// (X10), and resolve each.
	byStart := make(map[int]int, len(runs)) // first character → run
	for i, run := range runs {
		byStart[run[0]] = i
	}
	edge := func(run int) int8 { // the level of a run, or the paragraph's outside the text
		if run < 0 || run >= len(runs) {
			return para
		}
		return levels[runs[run][0]]
	}
	// Resolving changes levels, so find every sequence first.
	type sequence struct {
		chars    []int
		level    int8
		sos, eos bidi.Class
	}
	var seqs []sequence
	for i, run := range runs {
		if orig[run[0]] == bidi.PDI && match[run[0]] >= 0 {
			continue // part of the sequence with its initiator
		}
		level := levels[run[0]]
		sos := levelClass(max(level, edge(i-1)))
		chars, end := run, i
		for {
			tail := chars[len(chars)-1]
			if !isIsolateInitiator(orig[tail]) {
				end++
				break
			}
			if match[tail] < 0 {
				end = len(runs) // the isolate continues to the end
				break
			}
			end = byStart[match[tail]]
			chars = append(chars, runs[end]...)
		}
		seqs = append(seqs, sequence{chars, level, sos, levelClass(max(level, edge(end)))})
	}
	for _, s := range seqs {
		resolveSequence(text, orig, classes, levels, s.chars, s.level, s.sos, s.eos)
	}

	// Trailing whitespace and separators take the paragraph's level (L1).
	trailing := true
	for i, c := range slices.Backward(orig) {
		switch {
		case levels[i] == levelRemoved:
			continue
		case c == bidi.B, c == bidi.S:
			trailing = true
		case c == bidi.WS, c == bidi.PDI, isIsolateInitiator(c):
		default:
			trailing = false
		}
		if trailing {
			levels[i] = para
		}
	}
	return levels
}

// levelClass returns the direction of an embedding level.
func levelClass(level int8) bidi.Class {
	if level%2 != 0 {
		return bidi.R
	}
	return bidi.L
}

// matchIsolates pairs isolate initiators with their PDI, giving the index of
// the other, or -1 for a character without one (BD9).
func matchIsolates(classes []bidi.Class) []int {
	match := make([]int, len(classes))
	var open []int
	for i, c := range classes {
		match[i] = -1
		switch {
		case isIsolateInitiator(c):
			open = append(open, i)
		case c == bidi.PDI && len(open) > 0:
			j := open[len(open)-1]
			open = open[:len(open)-1]
			match[i], match[j] = j, i
		}
	}
	return match
}

// explicitLevels returns the levels that embeddings, overrides, and isolates set
// (X1–X9), and applies overrides to classes.
func explicitLevels(orig, classes []bidi.Class, match []int, para int8) []int8 {
	type status struct {
		level    int8
		override bidi.Class // ON for none
		isolate  bool
	}
	stack := []status{{level: para, override: bidi.ON}}
	var overflowIsolates, overflowEmbeddings, isolates int
	levels := make([]int8, len(orig))
	// next returns the least level above the current one in a direction.
	next := func(rtl bool) int8 {
		l := stack[len(stack)-1].level + 1
		if (l%2 != 0) != rtl {
			l++
		}
		return l
	}
	set := func(i int) {
		top := stack[len(stack)-1]
		levels[i] = top.level
		if top.override != bidi.ON {
			classes[i] = top.override
		}
	}
	for i, c := range orig {
		switch c {
		case bidi.RLE, bidi.LRE, bidi.RLO, bidi.LRO:
			levels[i] = levelRemoved
			l := next(c == bidi.RLE || c == bidi.RLO)
			if l <= maxBidiDepth && overflowIsolates == 0 && overflowEmbeddings == 0 {
				s := status{level: l, override: bidi.ON}
				switch c {
				case bidi.RLO:
					s.override = bidi.R
				case bidi.LRO:
					s.override = bidi.L
				}
				stack = append(stack, s)
			} else if overflowIsolates == 0 {
				overflowEmbeddings++
			}
		case bidi.RLI, bidi.LRI, bidi.FSI:
			set(i)
			rtl := c == bidi.RLI
			if c == bidi.FSI {
				end := match[i]
				if end < 0 {
					end = len(orig)
				}
				rtl = firstStrongRTL(orig[i+1 : end])
			}
			if l := next(rtl); l <= maxBidiDepth && overflowIsolates == 0 && overflowEmbeddings == 0 {
				isolates++
				stack = append(stack, status{level: l, override: bidi.ON, isolate: true})
			} else {
				overflowIsolates++
			}
		case bidi.PDI:
			switch {
			case overflowIsolates > 0:
				overflowIsolates--
			case isolates > 0:
				overflowEmbeddings = 0
				for !stack[len(stack)-1].isolate {
					stack = stack[:len(stack)-1]
				}
				stack = stack[:len(stack)-1]
				isolates--
			}
			set(i)
		case bidi.PDF:
			levels[i] = levelRemoved
			switch {
			case overflowIsolates > 0:
			case overflowEmbeddings > 0:
				overflowEmbeddings--
			case len(stack) > 1 && !stack[len(stack)-1].isolate:
				stack = stack[:len(stack)-1]
			}
		case bidi.BN:
			levels[i] = levelRemoved
		case bidi.B:
			levels[i] = para
		default:
			set(i)
		}
	}
	return levels
}

// resolveSequence sets the levels of an isolating run sequence: the characters
// seq, at one level, between text of the directions sos and eos.
func resolveSequence(text []rune, orig, classes []bidi.Class, levels []int8, seq []int, level int8, sos, eos bidi.Class) {
	types := make([]bidi.Class, len(seq))
	for i, c := range seq {
		types[i] = classes[c]
	}
	resolveWeak(types, sos)
	embedding := levelClass(level)
	resolveBrackets(text, orig, types, seq, embedding, sos)

	// Neutral characters take the direction of the text around them if both
	// sides agree, or the embedding direction (N1, N2).
	before := sos
	for i := 0; i < len(types); {
		if s := strongClass(types[i]); s != bidi.ON {
			before = s
			i++
			continue
		}
		end, after := i, eos
		for ; end < len(types); end++ {
			if s := strongClass(types[end]); s != bidi.ON {
				after = s
				break
			}
		}
		c := embedding
		if before == after {
			c = before
		}
		for ; i < end; i++ {
			types[i] = c
		}
	}

	// Implicit levels (I1, I2).
	for i, c := range seq {
		switch {
		case types[i] == embedding:
			levels[c] = level
		case embedding == bidi.L && types[i] != bidi.R:
			levels[c] = level + 2
		default:
			levels[c] = level + 1
		}
	}
}

// strongClass returns the direction a resolved type has for its neighbors:
// numbers count as R, and neutral characters give ON.
func strongClass(c bidi.Class) bidi.Class {
	switch c {
	case bidi.L:
		return bidi.L
	case bidi.R, bidi.EN, bidi.AN:
		return bidi.R
	}
	return bidi.ON
}

// resolveWeak resolves marks, numbers, and their separators (W1–W7).
func resolveWeak(types []bidi.Class, sos bidi.Class) {
	prev, strong := sos, sos
	for i, c := range types {
		if c == bidi.NSM { // W1
			c = prev
			if c == bidi.PDI || isIsolateInitiator(c) {
				c = bidi.ON
			}
		}
		prev = c
		switch c {
		case bidi.L, bidi.R:
			strong = c
		case bidi.AL: // W3
			strong, c = c, bidi.R
		case bidi.EN: // W2
			if strong == bidi.AL {
				c = bidi.AN
			}
		}
		types[i] = c
	}
	for i := 1; i < len(types)-1; i++ { // W4
		if a := types[i-1]; a == types[i+1] &&
			(a == bidi.EN && (types[i] == bidi.ES || types[i] == bidi.CS) || a == bidi.AN && types[i] == bidi.CS) {
			types[i] = a
		}
	}
	for i := 0; i < len(types); i++ { // W5
		if types[i] != bidi.ET {
			continue
		}
		end := i
		for end < len(types) && types[end] == bidi.ET {
			end++
		}
		if i > 0 && types[i-1] == bidi.EN || end < len(types) && types[end] == bidi.EN {
			for j := i; j < end; j++ {
				types[j] = bidi.EN
			}
		}
		i = end - 1
	}
	strong = sos
	for i, c := range types {
		switch c {
		case bidi.L, bidi.R:
			strong = c
		case bidi.EN: // W7
			if strong == bidi.L {
				types[i] = bidi.L
			}
		case bidi.ES, bidi.ET, bidi.CS: // W6
			types[i] = bidi.ON
		}
	}
}

// resolveBrackets gives both brackets of a pair one direction, from the text in
// them and before them (N0).
func resolveBrackets(text []rune, orig, types []bidi.Class, seq []int, embedding, sos bidi.Class) {
	type bracket struct {
		closer rune
		at     int
	}
	var (
		open  []bracket
		pairs [][2]int
	)
scan:
	for i, c := range seq {
		if types[i] != bidi.ON {
			continue
		}
		r := canonicalBracket(text[c])
		p, _ := bidi.LookupRune(r)
		switch {
		case !p.IsBracket():
		case p.IsOpeningBracket():
			if len(open) == maxBidiBrackets {
				break scan
			}
			open = append(open, bracket{[]rune(bidi.ReverseString(string(r)))[0], i})
		default:
			for j, b := range slices.Backward(open) {
				if b.closer == r {
					pairs = append(pairs, [2]int{b.at, i})
					open = open[:j]
					break
				}
			}
		}
	}
	slices.SortFunc(pairs, func(a, b [2]int) int { return cmp.Compare(a[0], b[0]) })

	before, at := sos, 0 // the direction of the text before types[at]
	for _, pair := range pairs {
		for ; at < pair[0]; at++ {
			if s := strongClass(types[at]); s != bidi.ON {
				before = s
			}
		}
		dir := bidi.ON
		for _, c := range types[pair[0]+1 : pair[1]] {
			if s := strongClass(c); s == embedding {
				dir = embedding
				break
			} else if s != bidi.ON {
				dir = s
			}
		}
		if dir == bidi.ON {
			continue
		}
		if dir != embedding && dir != before {
			dir = embedding
		}
		for _, i := range pair {
			types[i] = dir
			// Marks on a bracket follow it.
			for j := i + 1; j < len(seq) && orig[seq[j]] == bidi.NSM; j++ {
				types[j] = dir
			}
		}
	}
}

// canonicalBracket maps the angle brackets that are canonically equivalent to
// others.
func canonicalBracket(r rune) rune {
	switch r {
	case '\u2329':
		return '\u3008'
	case '\u232a':
		return '\u3009'
	}
	return r
}

// visualOrder returns the order in which to place runs with the given levels
// from left to right (L2).
func visualOrder(levels []int8) []int {
	order := make([]int, len(levels))
	var highest int8
	for i, l := range levels {
		order[i] = i
		highest = max(highest, l)
	}
	for l := highest; l > 0; l-- {
		for i := 0; i < len(order); i++ {
			start := i
			for i < len(order) && levels[order[i]] >= l {
				i++
			}
			slices.Reverse(order[start:i])
		}
	}
	return order
}
