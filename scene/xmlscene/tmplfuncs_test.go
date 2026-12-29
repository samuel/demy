package xmlscene

import (
	"fmt"
	"strings"
	"testing"

	"samuelks.com/demy"
)

func TestTemplateStringLimits(t *testing.T) {
	tests := map[string]string{
		"print":          `{{$x := "aaaaaaaa"}}{{range 40}}{{$x = print $x $x}}{{end}}<spacer/>`,
		"println":        `{{$x := "aaaaaaaa"}}{{range 40}}{{$x = println $x $x}}{{end}}<spacer/>`,
		"printf":         `{{$x := "aaaaaaaa"}}{{range 40}}{{$x = printf "%s%s" $x $x}}{{end}}<spacer/>`,
		"printf index":   `{{$x := "aaaaaaaa"}}{{range 40}}{{$x = printf "%[1]s%[1]s" $x}}{{end}}<spacer/>`,
		"printf width":   `{{$x := printf "` + strings.Repeat("%1000000d", 1000) + `" 1}}<spacer/>`,
		"printf star":    `{{$x := printf "` + strings.Repeat("%[1]*d", 1000) + `" 1000000}}<spacer/>`,
		"html":           `{{$x := "&&&&&&&&"}}{{range 18}}{{$x = print $x $x}}{{end}}{{$x = html $x}}<spacer/>`,
		"js":             `{{$x := "''''''''"}}{{range 40}}{{$x = js $x}}{{end}}<spacer/>`,
		"urlquery":       `{{$x := "%%%%%%%%"}}{{range 18}}{{$x = print $x $x}}{{end}}{{$x = urlquery $x}}<spacer/>`,
		"raw":            `{{$x := "aaaaaaaa"}}{{range 40}}{{$x = print (raw $x) (raw $x)}}{{end}}<spacer/>`,
		"repeated args":  `{{$x := "aaaaaaaa"}}{{range 18}}{{$x = print $x $x}}{{end}}{{$y := print` + strings.Repeat(" $x", 1000) + `}}<spacer/>`,
		"many live ones": `{{$x := "aaaaaaaa"}}{{range 18}}{{$x = print $x $x}}{{end}}{{range 1000}}{{$y := print $x}}{{end}}<spacer/>`,
	}
	for name, tmpl := range tests {
		_, err := Execute(t.Context(), []byte(tmpl), nil, demy.Config{})
		if err == nil || !strings.Contains(err.Error(), "bytes") {
			t.Errorf("%s: err = %v, want a size limit error", name, err)
		}
	}
}

// TestTemplateFuncs checks that the limited functions print what the
// text/template builtins do.
func TestTemplateFuncs(t *testing.T) {
	tests := map[string]string{
		`{{print 1 2 "a"}}`:                   "1 2a",
		`{{println "a" 1}}`:                   "a 1\n",
		`{{printf "%5.1f|%-3d|%q" .F 7 "x"}}`: `  2.5|7  |"x"`,
		`{{printf "%d%%" 50}}`:                "50%",
		`{{printf "%*d" 4 7}}`:                "   7",
		`{{html "<b>" | raw}}`:                "<b>",
		`{{urlquery "a b"}}`:                  "a+b",
		`{{js "'"}}`:                          `\'`,
		`{{"<&>"}}`:                           "<&>",
	}
	for tmpl, want := range tests {
		n, err := Execute(t.Context(), []byte("<text>"+tmpl+"</text>"), map[string]any{"F": 2.5}, demy.Config{})
		if err != nil {
			t.Errorf("%s: %v", tmpl, err)
			continue
		}
		if got := n.(*demy.TextNode).Text; got != want { //nolint:forcetypeassert // test
			t.Errorf("%s = %q, want %q", tmpl, got, want)
		}
	}
}

func FuzzPrintfBound(f *testing.F) {
	for _, format := range []string{
		"%s%d", "%[1]q%[2]*d", "%5 %1000000d", "%%%1000d", "%+v%#v", "% #x", "%[3]*.[2]*[1]f", "%b%b%b%b", "%!", "%[", "%5é%100d",
	} {
		f.Add(format, "a\xff\U0010ffff", 1000, 1e300)
	}
	f.Fuzz(func(t *testing.T, format, s string, n int, x float64) {
		for _, args := range [][]any{nil, {s, n, x}, {n, n}, {[]any{s, n, x, n}, n}, {map[string]any{s: x}, []int{n, n}}, {nil, true, []byte(s)}} {
			bound := printfBound(format, args)
			if bound > MaxTemplateOutput {
				continue
			}
			if got := len(fmt.Sprintf(format, args...)); got > bound {
				t.Errorf("Sprintf(%q, %#v) is %d bytes, bound is %d", format, args, got, bound)
			}
		}
	})
}
