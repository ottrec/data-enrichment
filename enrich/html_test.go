package enrich

import (
	"fmt"
	"strings"
	"testing"
)

// renderItems prints a list's items one per line, indented by depth, each
// with the source text its offsets select.
func renderItems(src string, items []liNode, depth int) string {
	var sb strings.Builder
	for _, li := range items {
		fmt.Fprintf(&sb, "%s%q %q\n", strings.Repeat("  ", depth), li.Head, src[li.Off[0]:li.Off[1]])
		sb.WriteString(renderItems(src, li.Items, depth+1))
	}
	return sb.String()
}

// TestNestedLists pins where splitBlock finds the list under an item. An
// li's head text leaves out the lists under it at any depth, and only a
// list that was the li's own child was read, so one inside a div, or
// written beside the li in the parent list, was in neither: its items were
// dropped, and the offsets of every li after them were the wrong li's.
func TestNestedLists(t *testing.T) {
	for _, tc := range []struct {
		name, html, want string
	}{
		{
			"a list right under its li",
			`<ul><li>A<ul><li>B</li></ul></li><li>C</li></ul>`,
			`"A" "<li>A<ul><li>B</li></ul></li>"
  "B" "<li>B</li>"
"C" "<li>C</li>"
`,
		},
		{
			"a list in a div under its li",
			`<ul><li>A<div><ul><li>B</li><li>B2<span><ol><li>B3</li></ol></span></li></ul></div></li><li>C</li></ul>`,
			`"A" "<li>A<div><ul><li>B</li><li>B2<span><ol><li>B3</li></ol></span></li></ul></div></li>"
  "B" "<li>B</li>"
  "B2" "<li>B2<span><ol><li>B3</li></ol></span></li>"
    "B3" "<li>B3</li>"
"C" "<li>C</li>"
`,
		},
		{
			"a list written beside its li",
			`<ul><li>A</li><ul><li>B</li></ul><li>C</li></ul>`,
			`"A" "<li>A</li>"
  "B" "<li>B</li>"
"C" "<li>C</li>"
`,
		},
		{
			"a list written in a list with no li before it",
			`<ul><ul><li>B</li></ul><li>C</li></ul>`,
			`"B" "<li>B</li>"
"C" "<li>C</li>"
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parts, ok := splitBlock(tc.html)
			if !ok || len(parts) != 1 || parts[0].Kind != "list" {
				t.Fatalf("not one list: %+v", parts)
			}
			if got := renderItems(tc.html, parts[0].Items, 0); got != tc.want {
				t.Errorf("got:\n%swant:\n%s", got, tc.want)
			}
		})
	}
}
