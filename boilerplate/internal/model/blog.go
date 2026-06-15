package model

import (
	"time"
)

type BlogPost struct {
	Title       string    `json:"title"`
	Slug        string    `json:"slug"`
	Date        time.Time `json:"date"`
	Author      string    `json:"author"`
	Description string    `json:"description"`
	Tags        []string  `json:"tags"`
	Content     string    `json:"content,omitempty"`
	HTMLContent string    `json:"html_content,omitempty"`
	ReadTime    int       `json:"read_time"`
	HeroImage   string    `json:"hero_image,omitempty"`
}
