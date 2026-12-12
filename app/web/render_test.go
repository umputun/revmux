package web

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMDRenderer_document(t *testing.T) {
	tests := []struct {
		name, src string
		want      []string
		not       []string
	}{
		{name: "raw block", src: "<script>alert(1)</script>\n\ntext", want: []string{"&lt;script&gt;alert(1)&lt;/script&gt;", "<p>text</p>"}, not: []string{"<script"}},
		{name: "raw inline", src: "a <img src=x onerror=alert(1)> b", want: []string{"a &lt;img src=x onerror=alert(1)&gt; b"}, not: []string{"<img"}},
		{name: "raw style block", src: "<div style=\"position:fixed\">\nover\n</div>", want: []string{"&lt;div style=&quot;position:fixed&quot;&gt;"}, not: []string{"<div"}},
		{name: "script link", src: "[click](javascript:alert(1))", want: []string{`click <span class="address">(javascript:alert(1))</span>`}, not: []string{"<a", "href"}},
		{name: "http link", src: "[docs](http://example.com/?a=1&b=2)", want: []string{`docs <span class="address">(http://example.com/?a=1&amp;b=2)</span>`}, not: []string{"<a", "href"}},
		{name: "markup in a link address", src: "[x](<\"><script>>)", not: []string{"<script"}},
		{name: "autolink", src: "<https://example.com>", want: []string{"https://example.com"}, not: []string{"<a", "href"}},
		{name: "image", src: "![a *chart*](https://example.com/x.png)", want: []string{`a <em>chart</em> <span class="address">(https://example.com/x.png)</span>`}, not: []string{"<img"}},
		{name: "aligned table", src: "| a | b |\n|:-:|--:|\n| 1 | 2 |", want: []string{`<th align="center">a</th>`, `<td align="right">2</td>`}},
		{name: "unbalanced fence", src: "```go\nfmt.Println(\"<b>\")", want: []string{`<code class="language-go">`, "&lt;b&gt;"}, not: []string{"<b>"}},
		{name: "code span", src: "use `<script>`", want: []string{"<code>&lt;script&gt;</code>"}, not: []string{"<script"}},
		{name: "strikethrough and tasks", src: "- [x] ~~old~~", want: []string{"<del>old</del>", `type="checkbox"`}},
	}
	md := newMDRenderer()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := md.document(tt.src)
			require.NoError(t, err)
			for _, w := range tt.want {
				assert.Contains(t, string(got), w)
			}
			for _, n := range append(tt.not, ` style="`) {
				assert.NotContains(t, string(got), n)
			}
		})
	}
}

func TestMDRenderer_inline(t *testing.T) {
	md := newMDRenderer()
	assert.Equal(t, "run <code>a &lt;b&gt;</code> <b>now</b> &lt;i&gt;", string(md.inline("run `a <b>` **now** <i>")))
	assert.Equal(t, "[x](javascript:y)", string(md.inline("[x](javascript:y)")))
}
