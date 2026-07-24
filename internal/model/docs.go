package model

type DocPage struct {
	Title       string       `json:"title"`
	Slug        string       `json:"slug"`
	Path        string       `json:"path"`
	Order       int          `json:"order"`
	Description string       `json:"description"`
	Content     string       `json:"content,omitempty"`
	HTMLContent string       `json:"html_content,omitempty"`
	Headings    []DocHeading `json:"headings,omitempty"`
	Children    []*DocPage   `json:"children,omitempty"`
	Parent      *DocPage     `json:"-"`
}

type DocHeading struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Level int    `json:"level"`
}
