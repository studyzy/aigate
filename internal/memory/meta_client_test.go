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

package memory_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/memory"
)

func metaTestConfig(t *testing.T, endpoint string) memory.Config {
	t.Helper()
	cfg, err := memory.ParseConfig(json.RawMessage(`{"endpoint":` + `"` + endpoint + `"` + `,"meta_timeout_ms":2000}`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	return cfg
}

func TestMetaClientDoesNotInjectIdentity(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	var gotBody map[string]any
	var gotAuth, gotUserKey, gotServiceID, gotContentType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		gotAuth = r.Header.Get("Authorization")
		gotUserKey = r.Header.Get("x-tdai-user-key")
		gotServiceID = r.Header.Get("x-tdai-service-id")
		gotContentType = r.Header.Get("Content-Type")
		_, _ = io.WriteString(w, `{"code":0,"message":"","data":{"ok":true}}`)
	}))
	defer server.Close()

	client := memory.NewMetaClient(metaTestConfig(t, server.URL), func(ctx context.Context) (string, error) {
		return "gw-tok", nil
	})
	body := map[string]any{"user_id": "studyzy", "name": "alice"}
	data, err := client.PostMeta(context.Background(), "/v3/user/add", body, "user-key-1")
	if err != nil {
		t.Fatalf("PostMeta error = %v", err)
	}
	if string(data) != `{"ok":true}` {
		t.Errorf("data = %s, want {\"ok\":true}", string(data))
	}
	if gotBody["user_id"] != "studyzy" {
		t.Errorf("body user_id = %v, want studyzy", gotBody["user_id"])
	}
	if _, exists := gotBody["team_id"]; exists {
		t.Errorf("body team_id was unexpectedly injected: %v", gotBody["team_id"])
	}
	if gotAuth != "Bearer gw-tok" {
		t.Errorf("Authorization = %q, want Bearer gw-tok", gotAuth)
	}
	if gotUserKey != "user-key-1" {
		t.Errorf("x-tdai-user-key = %q, want user-key-1", gotUserKey)
	}
	if gotServiceID != "aigate" {
		t.Errorf("x-tdai-service-id = %q, want aigate", gotServiceID)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
}

func TestMetaClientStructuredErrors(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":404,"message":"user_not_found: not found"}`)
		case "/null":
			_, _ = io.WriteString(w, `{"code":0,"message":"","data":null}`)
		case "/code-err":
			_, _ = io.WriteString(w, `{"code":40001,"message":"biz failed","data":null}`)
		default:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `plain failure`)
		}
	}))
	defer server.Close()

	client := memory.NewMetaClient(metaTestConfig(t, server.URL), nil)
	_, err := client.PostMeta(context.Background(), "/missing", map[string]any{}, "uk")
	if err == nil {
		t.Fatal("PostMeta /missing expected error")
	}
	var cse *memory.CoreStatusError
	if !errors.As(err, &cse) {
		t.Fatalf("error %v is not *CoreStatusError", err)
	}
	if cse.HTTPStatus != 404 || cse.Code != 404 || !errors.Is(err, memory.ErrCoreStatus) {
		t.Errorf("CoreStatusError = %+v, is(ErrCoreStatus)=%v", cse, errors.Is(err, memory.ErrCoreStatus))
	}

	data, err := client.PostMeta(context.Background(), "/null", map[string]any{}, "")
	if err != nil {
		t.Fatalf("PostMeta /null error = %v", err)
	}
	if string(data) != "null" && len(data) != 0 {
		t.Errorf("data = %q, want null or empty", string(data))
	}

	_, err = client.PostMeta(context.Background(), "/code-err", map[string]any{}, "")
	if !errors.Is(err, memory.ErrCoreCode) || errors.Is(err, memory.ErrCoreStatus) {
		t.Errorf("PostMeta /code-err error = %v, want ErrCoreCode", err)
	}
	if !errors.As(err, &cse) || cse.Code != 40001 {
		t.Errorf("PostMeta /code-err CoreStatusError = %+v", cse)
	}

	_, err = client.PostMeta(context.Background(), "/non-json", map[string]any{}, "")
	if !errors.As(err, &cse) || cse.Code != http.StatusBadGateway || !strings.Contains(cse.Message, "plain failure") {
		t.Errorf("PostMeta non-json CoreStatusError = %+v, err=%v", cse, err)
	}
}

func TestMetaClientTokenErrorAndInvalidPath(t *testing.T) {
	cfg, err := memory.ParseConfig(json.RawMessage(`{"endpoint":"http://127.0.0.1:1"}`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	client := memory.NewMetaClient(cfg, func(ctx context.Context) (string, error) {
		return "", errors.New("secret store down")
	})
	_, err = client.PostMeta(context.Background(), "/ok", map[string]any{}, "")
	if !errors.Is(err, memory.ErrCredentialUnavailable) {
		t.Errorf("token error = %v, want ErrCredentialUnavailable", err)
	}
	if _, err := client.PostMeta(context.Background(), "//evil", nil, ""); err == nil {
		t.Error("expected error for // path")
	}
	if _, err := client.PostMeta(context.Background(), "no-slash", nil, ""); err == nil {
		t.Error("expected error for relative path")
	}
}
