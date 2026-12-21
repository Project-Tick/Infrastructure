package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/auth/oauth"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/cla"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
	"gitlab.projecttick.org/pt/infrastructure/foreman/web"
)

func Router(pool *pgxpool.Pool, auth *oauth.GitLab, executions *ExecutionAPI, cfg config.Config, checks *cla.Checks) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID, middleware.Recoverer)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Frame-Options", "DENY")
			next.ServeHTTP(w, r)
		})
	})
	r.Get("/-/health", func(w http.ResponseWriter, r *http.Request) {
		status(w, http.StatusOK, "ok")
	})
	r.Get("/-/readiness", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			status(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		status(w, http.StatusOK, "ready")
	})
	r.Get("/auth/gitlab", auth.Login)
	r.Get("/auth/gitlab/callback", auth.Callback)
	r.Post("/auth/logout", auth.Logout)
	r.Post("/auth/local-preview", auth.PreviewLogin)
	r.Get("/api/v1/session", auth.Session)
	overviewRoutes(r, pool, auth, cfg)
	claRoutes(r, pool, auth, cfg)
	r.Post("/api/v1/webhooks/gitlab", gitlabWebhook(cfg, checks))
	if executions != nil {
		executions.Routes(r)
	}
	r.Handle("/*", web.Handler())
	return r
}

func status(w http.ResponseWriter, code int, value string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"status": value})
}
