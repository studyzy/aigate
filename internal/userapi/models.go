//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded a copy of the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
//
//

package userapi

import (
	"net/http"

	"aigate/internal/httpx"
	"aigate/internal/model"
)

type userServiceModel struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

type userServiceModelsResponse struct {
	ServiceModels []userServiceModel `json:"service_models"` // renamed:asserts-absence
}

// handleUserModels 实现 GET /api/user/models：返回当前用户已有密钥绑定过且已启用的下游模型候选。
func handleUserModels(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := currentUser(w, r)
		if !ok {
			return
		}
		ids, err := store.ListServiceModelIDsByOwner(r.Context(), user.ID)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		models := make([]userServiceModel, 0, len(ids))
		if len(ids) > 0 {
			allowed := make(map[uint]struct{}, len(ids))
			for _, id := range ids {
				allowed[id] = struct{}{}
			}
			rows, err := store.ListServiceModels(r.Context())
			if err != nil {
				writeInternalError(w, err)
				return
			}
			for _, row := range rows {
				if _, bound := allowed[row.ID]; !bound || !row.Enabled {
					continue
				}
				models = append(models, userServiceModel{ID: row.ID, Name: row.Name})
			}
		}
		httpx.WriteJSON(w, http.StatusOK, userServiceModelsResponse{ServiceModels: models})
	}
}
