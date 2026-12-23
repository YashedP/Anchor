package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/YashedP/go-boilerplate/internal/markdown"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

var ErrBlogPostNotFound = errors.New("blog post not found")

type BlogService struct {
	parser      *markdown.Parser
	contentPath string

	log contentLog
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

func (s *BlogService) Posts(ctx context.Context, sortBy string) ([]*model.BlogPost, error) {
	pattern := filepath.Join(s.contentPath, "blog", "*.md")

	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("glob blog posts: %w", err)
	}

	var (
		posts    []*model.BlogPost
		problems contentProblems
	)

	// Every request reads and renders the files again. A post that cannot be read is
	// left out, so the step itself does not fail.
	_ = telemetry.Phase(ctx, "load blog posts", func(context.Context) error {
		for _, file := range files {
			post, err := s.loadPost(filepath.Base(file[:len(file)-3]), &problems)
			if err != nil {
				problems.unreadable = append(problems.unreadable, filepath.Base(file))
				problems.reason = err

				continue
			}

			posts = append(posts, post)
		}

		return nil
	})

	problems.record(ctx, "blog")
	s.log.write(ctx, "blog", problems)
	sortBlogPosts(posts, sortBy)

	return posts, nil
}

func (s *BlogService) Post(ctx context.Context, slug string) (*model.BlogPost, error) {
	var (
		post     *model.BlogPost
		problems contentProblems
		err      error
	)

	_ = telemetry.Phase(ctx, "load blog post", func(context.Context) error {
		post, err = s.loadPost(slug, &problems)
		if errors.Is(err, ErrBlogPostNotFound) {
			return nil // A 404, not a step that failed.
		}

		return err
	})

	if err != nil {
		return nil, err
	}

	// The list of all posts writes the line.
	problems.record(ctx, "blog")

	return post, nil
}

// loadPost reads one post, and adds to problems what it holds that cannot be read.
//
//nolint:funcorder // Beside the two methods that share it.
func (s *BlogService) loadPost(slug string, problems *contentProblems) (*model.BlogPost, error) {
	path := filepath.Join(s.contentPath, "blog", slug+".md")

	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrBlogPostNotFound, slug)
	}

	document, err := s.parser.ParseDocument(content)
	if err != nil {
		return nil, fmt.Errorf("parse blog post markdown: %w", err)
	}

	meta := document.Meta
	if document.MetaErr != nil {
		problems.frontMatter = append(problems.frontMatter, slug+".md")
		problems.metaReason = document.MetaErr
	}

	post := &model.BlogPost{
		Slug:        slug,
		HTMLContent: string(document.HTML),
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

	if meta["date"] != nil && post.Date.IsZero() {
		problems.dates = append(problems.dates, slug+".md")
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

func (s *BlogService) PostsByTag(ctx context.Context, tag, sortBy string) ([]*model.BlogPost, error) {
	allPosts, err := s.Posts(ctx, sortBy)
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
