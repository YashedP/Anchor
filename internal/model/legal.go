package model

type LegalPage struct {
	Title       string `json:"title"`
	Slug        string `json:"slug"`
	Content     string `json:"html_content"`
	LastUpdated string `json:"last_updated"`
}
