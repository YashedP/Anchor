package markdown

import (
	"bytes"
	"fmt"
	"html"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	goldmarkhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"go.abhg.dev/goldmark/frontmatter"

	"github.com/YashedP/Anchor/internal/model"
)

type Parser struct {
	md goldmark.Markdown
}

func NewParser() *Parser {
	md := goldmark.New(
		goldmark.WithExtensions(
			extension.GFM,
			extension.Footnote,
			extension.Typographer,
			&frontmatter.Extender{},
		),
		goldmark.WithParserOptions(
			parser.WithAutoHeadingID(),
		),
		goldmark.WithRendererOptions(
			goldmarkhtml.WithHardWraps(),
			goldmarkhtml.WithXHTML(),
		),
	)

	return &Parser{
		md: md,
	}
}

func (p *Parser) Parse(source []byte) ([]byte, error) {
	var buf bytes.Buffer

	err := p.md.Convert(source, &buf)
	if err != nil {
		return nil, fmt.Errorf("convert markdown: %w", err)
	}

	return buf.Bytes(), nil
}

// Document is a parsed file. Front matter that cannot be read leaves Meta empty
// and says why in MetaErr; the text is still there.
type Document struct {
	HTML    []byte
	Meta    map[string]any
	MetaErr error
}

func (p *Parser) ParseWithFrontmatter(source []byte) (content []byte, meta map[string]any, err error) {
	document, err := p.ParseDocument(source)

	return document.HTML, document.Meta, err
}

// ParseDocument is ParseWithFrontmatter for a caller that reports front matter
// it could not read.
func (p *Parser) ParseDocument(source []byte) (Document, error) {
	context := parser.NewContext()

	var buf bytes.Buffer

	if err := p.md.Convert(source, &buf, parser.WithContext(context)); err != nil {
		return Document{}, fmt.Errorf("convert markdown with frontmatter: %w", err)
	}

	document := Document{HTML: buf.Bytes(), Meta: map[string]any{}}

	if data := frontmatter.Get(context); data != nil {
		if err := data.Decode(&document.Meta); err != nil {
			document.Meta = map[string]any{}
			document.MetaErr = fmt.Errorf("decode front matter: %w", err)
		}
	}

	return document, nil
}

func (p *Parser) ExtractHeadings(source []byte) []model.DocHeading {
	doc := p.md.Parser().Parse(text.NewReader(source))
	headings := make([]model.DocHeading, 0)

	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}

		heading, ok := n.(*ast.Heading)
		if !ok || heading.Level < 2 || heading.Level > 3 {
			return ast.WalkContinue, nil
		}

		idAttr, ok := heading.Attribute([]byte("id"))
		if !ok {
			return ast.WalkContinue, nil
		}

		text := extractNodeText(heading, source)
		if text == "" {
			return ast.WalkContinue, nil
		}

		id, ok := idAttr.([]byte)
		if !ok || len(id) == 0 {
			return ast.WalkContinue, nil
		}

		headings = append(headings, model.DocHeading{
			ID:    string(id),
			Text:  text,
			Level: heading.Level,
		})

		return ast.WalkContinue, nil
	})

	return headings
}

// extractNodeText returns the heading's plain display text as the HTML renderer
// would show it: backslash escapes and entity references are resolved,
// Typographer replacements (curly quotes, apostrophes, dashes) become their
// characters, and code span content is kept verbatim. The heading id is
// generated separately by goldmark and is not derived from this text.
func extractNodeText(node ast.Node, source []byte) string {
	var textBuf bytes.Buffer

	var walk func(ast.Node)

	walk = func(current ast.Node) {
		for child := current.FirstChild(); child != nil; child = child.NextSibling() {
			switch n := child.(type) {
			case *ast.CodeSpan:
				for code := n.FirstChild(); code != nil; code = code.NextSibling() {
					if text, ok := code.(*ast.Text); ok {
						textBuf.Write(text.Segment.Value(source))
					}
				}
			case *ast.Text:
				if n.IsRaw() {
					textBuf.Write(n.Segment.Value(source))
				} else {
					textBuf.Write(resolveEntities(util.UnescapePunctuations(n.Segment.Value(source))))
				}
			case *ast.String:
				// Typographer emits pre-rendered HTML entities such as &rsquo;
				// flagged as code (written verbatim to HTML), so decode them.
				switch {
				case n.IsCode():
					textBuf.Write(resolveEntities(n.Value))
				case n.IsRaw():
					textBuf.Write(n.Value)
				default:
					textBuf.Write(resolveEntities(util.UnescapePunctuations(n.Value)))
				}
			default:
				walk(child)
			}
		}
	}

	walk(node)

	return textBuf.String()
}

func resolveEntities(value []byte) []byte {
	return []byte(html.UnescapeString(string(value)))
}
