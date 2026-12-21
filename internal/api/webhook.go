package api

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"

	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/cla"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
)

func gitlabWebhook(cfg config.Config, checks *cla.Checks) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.GitLab.WebhookSecret == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Gitlab-Token")), []byte(cfg.GitLab.WebhookSecret)) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		var event struct {
			Kind       string `json:"object_kind"`
			Attributes struct {
				IID             int64  `json:"iid"`
				TargetProjectID int64  `json:"target_project_id"`
				State           string `json:"state"`
				LastCommit      struct {
					ID string `json:"id"`
				} `json:"last_commit"`
			} `json:"object_attributes"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&event); err != nil {
			http.Error(w, "Invalid webhook", http.StatusBadRequest)
			return
		}
		if event.Kind != "merge_request" || event.Attributes.State != "opened" || checks == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if event.Attributes.TargetProjectID <= 0 || event.Attributes.IID <= 0 {
			http.Error(w, "Invalid merge request", http.StatusBadRequest)
			return
		}
		if err := checks.Enqueue(r.Context(), cla.MRArgs{ProjectID: event.Attributes.TargetProjectID, IID: event.Attributes.IID, SHA: event.Attributes.LastCommit.ID}); err != nil {
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}
}
