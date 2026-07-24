//nolint:wsl_v5 // Parser steps are grouped around Goldmark state and AST traversal.
package markdown

import (
	"bytes"
	"fmt"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	goldmarkhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"go.abhg.dev/goldmark/frontmatter"

	"github.com/YashedP/Anchor/internal/model"
)

type Parser struct {
	md goldmark.Markdown
}

func NewParser() *Parser {
	return &Parser{md: goldmark.New(
		goldmark.WithExtensions(extension.GFM, extension.Footnote, extension.Typographer, &frontmatter.Extender{}),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
		goldmark.WithRendererOptions(goldmarkhtml.WithHardWraps(), goldmarkhtml.WithXHTML()),
	)}
}

func (p *Parser) ParseWithFrontmatter(source []byte) (content []byte, meta map[string]any, err error) {
	context := parser.NewContext()
	var buf bytes.Buffer
	if err = p.md.Convert(source, &buf, parser.WithContext(context)); err != nil {
		return nil, nil, fmt.Errorf("convert markdown with frontmatter: %w", err)
	}

	data := frontmatter.Get(context)
	if data == nil {
		return buf.Bytes(), make(map[string]any), nil
	}
	if err = data.Decode(&meta); err != nil {
		meta = make(map[string]any)
	}

	return buf.Bytes(), meta, nil
}

func (p *Parser) ExtractHeadings(source []byte) []model.DocHeading {
	doc := p.md.Parser().Parse(text.NewReader(source))
	headings := make([]model.DocHeading, 0)
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		heading, ok := node.(*ast.Heading)
		if !entering || !ok || heading.Level < 2 || heading.Level > 3 {
			return ast.WalkContinue, nil
		}
		idAttribute, ok := heading.Attribute([]byte("id"))
		if !ok {
			return ast.WalkContinue, nil
		}
		id, ok := idAttribute.([]byte)
		if !ok || len(id) == 0 {
			return ast.WalkContinue, nil
		}
		var label bytes.Buffer
		for child := heading.FirstChild(); child != nil; child = child.NextSibling() {
			if textNode, ok := child.(*ast.Text); ok {
				label.Write(textNode.Segment.Value(source))
			}
		}
		if label.Len() > 0 {
			headings = append(headings, model.DocHeading{ID: string(id), Text: label.String(), Level: heading.Level})
		}

		return ast.WalkContinue, nil
	})

	return headings
}
