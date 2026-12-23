package service

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/YashedP/go-boilerplate/internal/markdown"
	"github.com/YashedP/go-boilerplate/internal/model"
)

var ErrBlogPostNotFound = errors.New("blog post not found")

type BlogService struct {
	parser      *markdown.Parser
	contentPath string

	mu sync.Mutex
	// leftOut is the last logged list of unreadable posts.
	leftOut string
}

const (
	BlogSortRecent = "recent"
	BlogSortTitle  = "title"
)

func NewBlogService(contentPath string) *BlogService {
	return &BlogService{
		parser:      markdown.NewParser(),
		contentPath: contentPath,
	}
}

func (s *BlogService) Posts(sortBy string) ([]*model.BlogPost, error) {
	pattern := filepath.Join(s.contentPath, "blog", "*.md")

	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("glob blog posts: %w", err)
	}

	var (
		posts   []*model.BlogPost
		leftOut []string
		reason  error
	)

	for _, file := range files {
		post, err := s.Post(filepath.Base(file[:len(file)-3]))
		if err != nil {
			leftOut = append(leftOut, filepath.Base(file))
			reason = err

			continue
		}

		posts = append(posts, post)
	}

	s.logLeftOut(leftOut, reason)
	sortBlogPosts(posts, sortBy)

	return posts, nil
}

func (s *BlogService) Post(slug string) (*model.BlogPost, error) {
	path := filepath.Join(s.contentPath, "blog", slug+".md")

	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrBlogPostNotFound, slug)
	}

	htmlContent, meta, err := s.parser.ParseWithFrontmatter(content)
	if err != nil {
		return nil, fmt.Errorf("parse blog post markdown: %w", err)
	}

	post := &model.BlogPost{
		Slug:        slug,
		HTMLContent: string(htmlContent),
		Content:     string(content),
	}

	title, ok := meta["title"].(string)
	if ok {
		post.Title = title
	}

	author, ok := meta["author"].(string)
	if ok {
		post.Author = author
	}

	description, ok := meta["description"].(string)
	if ok {
		post.Description = description
	}

	dateStr, ok := meta["date"].(string)
	if ok {
		date, err := time.Parse("2006-01-02", dateStr)
		if err == nil {
			post.Date = date
		}
	}

	tags, ok := meta["tags"].([]any)
	if ok {
		for _, tag := range tags {
			tagStr, ok := tag.(string)
			if ok {
				post.Tags = append(post.Tags, tagStr)
			}
		}
	}

	heroImage, ok := meta["hero_image"].(string)
	if ok {
		post.HeroImage = heroImage
	}

	post.ReadTime = s.calculateReadTime(string(content))

	return post, nil
}

func (s *BlogService) PostsByTag(tag, sortBy string) ([]*model.BlogPost, error) {
	allPosts, err := s.Posts(sortBy)
	if err != nil {
		return nil, err
	}

	var posts []*model.BlogPost

	for _, post := range allPosts {
		for _, postTag := range post.Tags {
			if strings.EqualFold(postTag, tag) {
				posts = append(posts, post)

				break
			}
		}
	}

	return posts, nil
}

// logLeftOut names the posts that could not be read, once for as long as the
// list stays the same: every request reads the posts again.
func (s *BlogService) logLeftOut(files []string, reason error) {
	list := strings.Join(files, ", ")

	s.mu.Lock()
	changed := list != s.leftOut
	s.leftOut = list
	s.mu.Unlock()

	if changed && len(files) > 0 {
		slog.Warn("content not loaded", "content", "blog", "count", len(files), "files", list, "error", reason)
	}
}

func sortBlogPosts(posts []*model.BlogPost, sortBy string) {
	switch sortBy {
	case BlogSortTitle:
		sort.Slice(posts, func(i, j int) bool {
			if posts[i].Title == posts[j].Title {
				return posts[i].Slug < posts[j].Slug
			}

			return strings.ToLower(posts[i].Title) < strings.ToLower(posts[j].Title)
		})
	default:
		sort.Slice(posts, func(i, j int) bool {
			if posts[i].Date.Equal(posts[j].Date) {
				return posts[i].Slug < posts[j].Slug
			}

			return posts[i].Date.After(posts[j].Date)
		})
	}
}

func (s *BlogService) calculateReadTime(content string) int {
	words := strings.Fields(content)
	wordsPerMinute := 200

	readTime := max(len(words)/wordsPerMinute, 1)

	return readTime
}
