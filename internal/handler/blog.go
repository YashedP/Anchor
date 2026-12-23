package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
)

type BlogHandler struct {
	blogService blogService
}

type blogService interface {
	Posts(ctx context.Context, sortBy string) ([]*model.BlogPost, error)
	Post(ctx context.Context, slug string) (*model.BlogPost, error)
	PostsByTag(ctx context.Context, tag, sortBy string) ([]*model.BlogPost, error)
}

var _ blogService = (*service.BlogService)(nil)

func NewBlogHandler(blogService blogService) *BlogHandler {
	return &BlogHandler{
		blogService: blogService,
	}
}

type listBlogPostsRequest struct {
	Limit  int    `query:"limit"  validate:"min=1,max=100"`
	Cursor int    `query:"cursor" validate:"min=0"`
	Sort   string `query:"sort"   validate:"oneof=recent title"`
}

type blogPostsResponse struct {
	Items      []*model.BlogPost `json:"items"`
	Limit      int               `json:"limit"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

// APIListPosts lists blog posts.
//
//	@Summary		List blog posts
//	@Description	Returns parsed blog posts from backend-owned markdown content.
//	@Tags			content
//	@Produce		json
//	@Param			limit	query		int		false	"Page size"		default(25)		minimum(1)	maximum(100)
//	@Param			cursor	query		int		false	"Offset cursor"	default(0)		minimum(0)
//	@Param			sort	query		string	false	"Sort order"	default(recent)	Enums(recent,title)
//	@Success		200		{object}	blogPostsResponse
//	@Failure		422		{object}	api.Problem
//	@Failure		500		{object}	api.Problem
//	@Router			/v1/content/blog/posts [get]
func (h *BlogHandler) APIListPosts(w http.ResponseWriter, r *http.Request) error {
	request := listBlogPostsRequest{
		Limit: api.DefaultLimit,
		Sort:  service.BlogSortRecent,
	}

	if err := api.ParseQuery(r, &request); err != nil {
		return err //nolint:wrapcheck
	}

	if err := api.Validate(request); err != nil {
		return err //nolint:wrapcheck
	}

	posts, err := h.blogService.Posts(r.Context(), request.Sort)
	if err != nil {
		return fmt.Errorf("list blog posts: %w", err)
	}

	page, nextCursor := sliceBlogPosts(posts, request.Limit, request.Cursor)
	api.WriteJSON(r.Context(), w, http.StatusOK, blogPostsResponse{
		Items:      page,
		Limit:      request.Limit,
		NextCursor: nextCursor,
	})

	return nil
}

// APIShowPost returns one blog post.
//
//	@Summary		Get blog post
//	@Description	Returns one parsed blog post by slug.
//	@Tags			content
//	@Produce		json
//	@Param			slug	path		string	true	"Blog post slug"
//	@Success		200		{object}	model.BlogPost
//	@Failure		404		{object}	api.Problem
//	@Failure		422		{object}	api.Problem
//	@Router			/v1/content/blog/posts/{slug} [get]
func (h *BlogHandler) APIShowPost(w http.ResponseWriter, r *http.Request) error {
	slug := r.PathValue("slug")

	path := model.PathRequest{Path: slug}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	post, err := h.blogService.Post(r.Context(), path.Path)
	if err != nil {
		if errors.Is(err, service.ErrBlogPostNotFound) {
			return api.Error(http.StatusNotFound, "blog_post_not_found", "Blog post not found", "The requested blog post was not found.") //nolint:wrapcheck
		}

		return fmt.Errorf("load blog post: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, post)

	return nil
}

// APIListByTag lists blog posts with a tag.
//
//	@Summary		List blog posts by tag
//	@Description	Returns parsed blog posts matching a tag.
//	@Tags			content
//	@Produce		json
//	@Param			tag		path		string	true	"Blog tag"
//	@Param			limit	query		int		false	"Page size"		default(25)		minimum(1)	maximum(100)
//	@Param			cursor	query		int		false	"Offset cursor"	default(0)		minimum(0)
//	@Param			sort	query		string	false	"Sort order"	default(recent)	Enums(recent,title)
//	@Success		200		{object}	blogPostsResponse
//	@Failure		422		{object}	api.Problem
//	@Failure		500		{object}	api.Problem
//	@Router			/v1/content/blog/tags/{tag}/posts [get]
func (h *BlogHandler) APIListByTag(w http.ResponseWriter, r *http.Request) error {
	tag := r.PathValue("tag")

	path := model.PathRequest{Path: tag}
	if err := api.Validate(path); err != nil {
		return err //nolint:wrapcheck
	}

	request := listBlogPostsRequest{
		Limit: api.DefaultLimit,
		Sort:  service.BlogSortRecent,
	}

	if err := api.ParseQuery(r, &request); err != nil {
		return err //nolint:wrapcheck
	}

	if err := api.Validate(request); err != nil {
		return err //nolint:wrapcheck
	}

	posts, err := h.blogService.PostsByTag(r.Context(), path.Path, request.Sort)
	if err != nil {
		return fmt.Errorf("list blog posts by tag: %w", err)
	}

	page, nextCursor := sliceBlogPosts(posts, request.Limit, request.Cursor)
	api.WriteJSON(r.Context(), w, http.StatusOK, blogPostsResponse{
		Items:      page,
		Limit:      request.Limit,
		NextCursor: nextCursor,
	})

	return nil
}

func sliceBlogPosts(posts []*model.BlogPost, limit, offset int) ([]*model.BlogPost, string) {
	if offset >= len(posts) {
		return []*model.BlogPost{}, ""
	}

	end := min(offset+limit+1, len(posts))
	page := posts[offset:end]

	if len(page) <= limit {
		return page, ""
	}

	return page[:limit], strconv.Itoa(offset + limit)
}
