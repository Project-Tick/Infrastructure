// Copyright (C) 2026 Project Tick.
// All Rights Reserved.
//
// Unless explicitly acquired and licensed from Licensor under another
// license, the contents of this file are subject to the Reciprocal Public
// License ("RPL") Version 1.5, or subsequent versions as allowed by the RPL,
// and You may not copy or use this file in either source code or executable
// form, except in compliance with the terms and conditions of the RPL.
//
// All software distributed under the RPL is provided strictly on an "AS
// IS" basis, WITHOUT WARRANTY OF ANY KIND, EITHER EXPRESS OR IMPLIED, AND
// LICENSOR HEREBY DISCLAIMS ALL SUCH WARRANTIES, INCLUDING WITHOUT
// LIMITATION, ANY WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR
// PURPOSE, QUIET ENJOYMENT, OR NON-INFRINGEMENT. See the RPL for specific
// language governing rights and limitations under the RPL.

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
