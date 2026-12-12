package web

import (
	"bytes"
	"fmt"
	"html"
	"html/template"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
)

var (
	codeSpan = regexp.MustCompile("`([^`\n]+)`")
	// a code span is taken whole, in bold text too, so a glob in it keeps its asterisks
	inlineSpan = regexp.MustCompile("`[^`\n]+`|\\*\\*(?:`[^`\n]+`|[^*`\n])+\\*\\*")
)

// mdRenderer turns text written by a model or a caller into HTML that can neither run nor load
// anything: raw HTML comes out as text, and a link or an image as its text and address.
type mdRenderer struct {
	md goldmark.Markdown
}

func newMDRenderer() *mdRenderer {
	md := &mdRenderer{}
	md.md = goldmark.New(
		goldmark.WithExtensions(
			// the default alignment writes a style attribute, which the page's policy blocks
			extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute)),
			extension.Strikethrough, extension.TaskList,
		),
		goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(md, 100))),
	)
	return md
}

// RegisterFuncs replaces goldmark's rendering of every node that could carry markup or an address.
func (md *mdRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindRawHTML, md.rawHTML)
	reg.Register(ast.KindHTMLBlock, md.htmlBlock)
	reg.Register(ast.KindLink, md.link)
	reg.Register(ast.KindAutoLink, md.autoLink)
	reg.Register(ast.KindImage, md.image)
}

func (md *mdRenderer) document(src string) (template.HTML, error) {
	var buf bytes.Buffer
	if err := md.md.Convert([]byte(src), &buf); err != nil {
		return "", fmt.Errorf("render markdown: %w", err)
	}
	return template.HTML(buf.String()), nil //nolint:gosec // every node that could carry markup is replaced above
}

// inline renders code spans and emphasis in one line of prose, and nothing else.
func (md *mdRenderer) inline(text string) template.HTML {
	out := inlineSpan.ReplaceAllStringFunc(html.EscapeString(text), func(span string) string {
		inner, bold := strings.CutPrefix(span, "**")
		inner = codeSpan.ReplaceAllString(strings.TrimSuffix(inner, "**"), "<code>$1</code>")
		if bold {
			return "<b>" + inner + "</b>"
		}
		return inner
	})
	return template.HTML(out) //nolint:gosec // escaped first, and the tags added carry no attributes
}

func (md *mdRenderer) rawHTML(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		segments := n.(*ast.RawHTML).Segments
		for i := range segments.Len() {
			seg := segments.At(i)
			_, _ = w.Write(util.EscapeHTML(seg.Value(src)))
		}
	}
	return ast.WalkSkipChildren, nil
}

func (md *mdRenderer) htmlBlock(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	block := n.(*ast.HTMLBlock)
	_, _ = w.WriteString("<pre>")
	for i := range block.Lines().Len() {
		line := block.Lines().At(i)
		_, _ = w.Write(util.EscapeHTML(line.Value(src)))
	}
	if block.HasClosure() {
		_, _ = w.Write(util.EscapeHTML(block.ClosureLine.Value(src)))
	}
	_, _ = w.WriteString("</pre>\n")
	return ast.WalkContinue, nil
}

func (md *mdRenderer) link(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		md.address(w, n.(*ast.Link).Destination)
	}
	return ast.WalkContinue, nil
}

func (md *mdRenderer) autoLink(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		_, _ = w.Write(util.EscapeHTML(n.(*ast.AutoLink).Label(src)))
	}
	return ast.WalkContinue, nil
}

func (md *mdRenderer) image(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		md.address(w, n.(*ast.Image).Destination)
	}
	return ast.WalkContinue, nil
}

func (md *mdRenderer) address(w util.BufWriter, dest []byte) {
	_, _ = w.WriteString(` <span class="address">(`)
	_, _ = w.Write(util.EscapeHTML(dest))
	_, _ = w.WriteString(")</span>")
}
