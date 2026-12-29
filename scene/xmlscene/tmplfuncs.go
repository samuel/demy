package xmlscene

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"reflect"
	"text/template"
	"unicode/utf8"
)

const (
	escapeFunc = "xmlscene_escape"
	checkFunc  = "xmlscene_check"
	rawFunc    = "raw"
)

// maxTemplateStrings bounds the total size of the strings that template
// functions return in one execution. Templates can keep strings in variables
// without printing them, so MaxTemplateOutput alone doesn't bound memory.
const maxTemplateStrings = 8 * MaxTemplateOutput

// rawXML marks a value that the template inserts without escaping.
type rawXML string

// templateExec holds the state of one template execution. Its functions
// replace the text/template builtins that can return strings longer than their
// arguments.
type templateExec struct {
	ctx  context.Context
	used int // bytes of strings returned by functions
}

func (e *templateExec) funcs() template.FuncMap {
	return template.FuncMap{
		checkFunc:  func() (string, error) { return "", e.ctx.Err() },
		escapeFunc: e.escape,
		rawFunc:    func(v any) (rawXML, error) { s, err := e.sprint(v); return rawXML(s), err },
		"print":    e.sprint,
		"println":  e.limited(fmt.Sprintln),
		"html":     e.limited(template.HTMLEscaper),
		"js":       e.limited(template.JSEscaper),
		"urlquery": e.limited(template.URLQueryEscaper),
		"printf":   e.sprintf,
	}
}

func (e *templateExec) sprint(args ...any) (string, error) { return e.limited(fmt.Sprint)(args...) }

func (e *templateExec) escape(args ...any) (string, error) {
	if len(args) == 1 {
		if r, ok := args[0].(rawXML); ok {
			return string(r), nil
		}
	}
	return e.limited(func(args ...any) string {
		var buf bytes.Buffer
		_ = xml.EscapeText(&buf, []byte(fmt.Sprint(args...))) //nolint:errcheck // writes to a bytes.Buffer can't fail
		return buf.String()
	})(args...)
}

// limited wraps a function whose result is at most a few times larger than its
// arguments, checking the size of the arguments first and then the result.
func (e *templateExec) limited(fn func(...any) string) func(...any) (string, error) {
	return func(args ...any) (string, error) {
		var total int
		for _, a := range args {
			if total += argSize(a); total > MaxTemplateOutput {
				return "", errStringTooLong
			}
		}
		return e.charge(fn(args...))
	}
}

func (e *templateExec) sprintf(format string, args ...any) (string, error) {
	if printfBound(format, args) > MaxTemplateOutput {
		return "", errStringTooLong
	}
	return e.charge(fmt.Sprintf(format, args...))
}

var errStringTooLong = fmt.Errorf("string could be more than %d bytes", MaxTemplateOutput)

// charge counts s against the limits.
func (e *templateExec) charge(s string) (string, error) {
	if len(s) > MaxTemplateOutput {
		return "", errStringTooLong
	}
	if e.used += len(s); e.used > maxTemplateStrings {
		return "", fmt.Errorf("strings built by the template take more than %d bytes", maxTemplateStrings)
	}
	return s, nil
}

// argSize returns the printed size of a, or of the value it points to if that
// is larger, since some functions print the latter.
func argSize(a any) int {
	switch s := a.(type) {
	case string:
		return len(s)
	case rawXML:
		return len(s)
	}
	size := len(fmt.Sprint(a))
	if v := reflect.ValueOf(a); v.Kind() == reflect.Pointer && !v.IsNil() && v.Elem().CanInterface() {
		size = max(size, len(fmt.Sprint(v.Elem().Interface())))
	}
	return size
}

// printfBound returns an upper bound on the length of
// fmt.Sprintf(format, args...), stopping early past MaxTemplateOutput. It
// overestimates: a directive can name any argument with an index, so each is
// assumed to print the largest one.
func printfBound(format string, args []any) int {
	const (
		maxWidth    = 10_000_009 // fmt accepts one more digit after 1,000,000
		maxStar     = 1_000_000  // fmt rejects larger arguments to *
		extraPerArg = 64         // fmt's notes on unused arguments and bad verbs
		strGrowth   = 12         // %q, %x, and %+q of a string
		valueGrowth = 64         // other verbs, such as %b, for each value in a list
	)
	var plain, grown int // largest argument with %v or %s, and with any verb
	elems := 1           // most values one argument can print, each padded to the width
	total := len(format)
	for _, a := range args {
		size := argSize(a)
		plain = max(plain, size)
		switch reflect.ValueOf(a).Kind() {
		case reflect.String:
			grown = max(grown, size*strGrowth)
		case reflect.Slice, reflect.Array, reflect.Map, reflect.Struct, reflect.Pointer, reflect.Interface:
			elems = max(elems, size)
			grown = max(grown, size*valueGrowth)
		default:
			grown = max(grown, size*valueGrowth)
		}
		// Unused arguments are printed after the output.
		if total += size + extraPerArg; total > MaxTemplateOutput {
			return total
		}
	}
	for i := 0; i < len(format); {
		if format[i] != '%' {
			i++
			continue
		}
		i++
		var width, num int
		var flagged, index, done bool
		size := grown // also for a malformed directive, which can print an argument
		for i < len(format) && !done {
			c := format[i]
			switch {
			case c >= '0' && c <= '9':
				if !index {
					num = min(num*10+int(c-'0'), maxWidth)
				}
				i++
				continue
			case c == '[':
				index = true
			case c == ']':
				index = false
			case c == '*':
				width += starWidth(args, maxStar)
			case c == '+' || c == '#':
				flagged = true
			case c == '-' || c == ' ' || c == '.':
			case c == '%':
				// Always start another directive here, since fmt does after a
				// malformed one. This only overestimates "%%".
				done = true
				continue
			case index:
			default:
				if !flagged && (c == 'v' || c == 's') {
					// %s of a list of non-strings prints a note per value.
					size = plain
					if c == 's' && elems > 1 {
						size = grown
					}
				}
				done = true
			}
			width, num = min(width+num, 4*maxWidth), 0
			if done {
				_, n := utf8.DecodeRuneInString(format[i:])
				i += n
			} else {
				i++
			}
		}
		total += size + (width+num)*elems + extraPerArg
		if total > MaxTemplateOutput {
			return total
		}
	}
	return total
}

// starWidth returns the largest width or precision that a "*" can take from
// args.
func starWidth(args []any, limit int) int {
	var widest int
	for _, a := range args {
		v := reflect.ValueOf(a)
		switch {
		case v.CanInt():
			n := v.Int()
			if n < 0 {
				n = -n // a negative width pads on the right
			}
			if n < 0 || n > int64(limit) {
				n = int64(limit)
			}
			widest = max(widest, int(n))
		case v.CanUint():
			widest = max(widest, int(min(v.Uint(), uint64(limit))))
		}
	}
	return widest
}
