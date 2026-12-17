package web

import (
	"context"
	"net/http"

	"charm.land/log/v2"
	"github.com/gorilla/handlers"
	"github.com/gorilla/mux"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/proto"
)

// NewRouter returns a new HTTP router.
func NewRouter(ctx context.Context) http.Handler {
	logger := log.FromContext(ctx).WithPrefix("http")
	router := mux.NewRouter()

	cfg := config.FromContext(ctx)

	// Health routes
	HealthController(ctx, router)

	// The web UI is built first so release downloads can use its session.
	var ui *webUI
	var sessionUser func(*http.Request) proto.User
	if cfg.Web.Enabled {
		ui = newWebUI()
		sessionUser = func(r *http.Request) proto.User {
			user, _ := ui.session(r)
			return user
		}
	}

	// Release files come before git, whose greedy routes would take a
	// file named HEAD or a tag ending in "info".
	ReleaseController(ctx, router, sessionUser)

	// Git routes
	GitController(ctx, router)

	// The web UI takes what the git, LFS and go-get routes leave.
	if ui != nil {
		ui.register(router)
	}

	router.PathPrefix("/").HandlerFunc(renderNotFound)

	// Context handler
	// Adds context to the request
	h := NewLoggingMiddleware(router, logger)
	h = NewContextHandler(ctx)(h)
	h = handlers.RecoveryHandler()(h)

	h = handlers.CORS(handlers.AllowedHeaders(cfg.HTTP.CORS.AllowedHeaders),
		handlers.AllowedOrigins(cfg.HTTP.CORS.AllowedOrigins),
		handlers.AllowedMethods(cfg.HTTP.CORS.AllowedMethods),
	)(h)

	return h
}
