package routes

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/model"
)

type Router struct {
	appMux    *http.ServeMux
	knownMux  *http.ServeMux
	apiKeyMux *http.ServeMux
}

var _ middleware.APIKeyRoutePolicy = (*Router)(nil)

func NewRouter() *Router {
	return &Router{
		appMux:    http.NewServeMux(),
		knownMux:  http.NewServeMux(),
		apiKeyMux: http.NewServeMux(),
	}
}

func (r *Router) Handler() http.Handler {
	return r.appMux
}

func (r *Router) Handle(pattern string, handler http.Handler) {
	r.knownMux.Handle(pattern, http.HandlerFunc(noopRouteHandler))
	r.appMux.Handle(pattern, handler)
}

// HandleFunc registers non-API routes, including browser redirect/handoff
// endpoints such as OAuth callbacks and email-token verification links.
// Use HandleAPI for JSON API routes where returned errors should become
// Problem Details responses; redirect-based browser routes should stay here.
func (r *Router) HandleFunc(pattern string, handler http.HandlerFunc) {
	r.knownMux.HandleFunc(pattern, noopRouteHandler)
	r.appMux.HandleFunc(pattern, handler)
}

// HandleAPI registers a standard JSON API route that does not accept Bearer API-key auth.
func (r *Router) HandleAPI(
	pattern string,
	handler api.HandlerFunc,
	wrappers ...func(api.HandlerFunc) api.HandlerFunc,
) {
	r.knownMux.HandleFunc(pattern, noopRouteHandler)
	r.appMux.HandleFunc(pattern, api.Handle(wrapAPIHandler(handler, wrappers...)))
}

// HandleAPIKey registers a JSON API route that accepts Bearer API-key auth.
func (r *Router) HandleAPIKey(
	pattern string,
	requiredAction model.APIAction,
	handler api.HandlerFunc,
	wrappers ...func(api.HandlerFunc) api.HandlerFunc,
) {
	r.knownMux.HandleFunc(pattern, noopRouteHandler)
	r.apiKeyMux.HandleFunc(pattern, noopRouteHandler)

	// Apply API access last so it runs first for API-key requests. This keeps
	// insufficient_scope ahead of route wrappers.
	finalHandler := wrapAPIHandler(handler, wrappers...)
	finalHandler = middleware.RequireAPIAccess(requiredAction, finalHandler)

	r.appMux.HandleFunc(pattern, api.Handle(finalHandler))
}

func (r *Router) HandleFallback(pattern string, handler http.HandlerFunc) {
	r.appMux.HandleFunc(pattern, func(w http.ResponseWriter, request *http.Request) {
		allowedMethods := r.allowedMethods(request.URL.Path)
		if len(allowedMethods) != 0 {
			w.Header().Set("Allow", strings.Join(allowedMethods, ", "))
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)

			return
		}

		handler(w, request)
	})
}

func (r *Router) Exists(method, path string) bool {
	return muxMatches(r.knownMux, method, path)
}

func (r *Router) AllowsAPIKey(method, path string) bool {
	return muxMatches(r.apiKeyMux, method, path)
}

func muxMatches(mux *http.ServeMux, method, path string) bool {
	request := &http.Request{
		Method: method,
		URL:    &url.URL{Path: path},
	}
	_, pattern := mux.Handler(request)

	return pattern != ""
}

func (r *Router) allowedMethods(path string) []string {
	methods := []string{
		http.MethodGet,
		http.MethodHead,
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
		http.MethodOptions,
	}
	allowed := make([]string, 0, len(methods))

	for _, method := range methods {
		if r.Exists(method, path) {
			allowed = append(allowed, method)
		}
	}

	return allowed
}

func wrapAPIHandler(handler api.HandlerFunc, wrappers ...func(api.HandlerFunc) api.HandlerFunc) api.HandlerFunc {
	finalHandler := handler
	for _, wrapper := range wrappers {
		finalHandler = wrapper(finalHandler)
	}

	return finalHandler
}

func noopRouteHandler(http.ResponseWriter, *http.Request) {}
