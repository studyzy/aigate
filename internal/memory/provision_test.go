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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/memory"
)

type provUser struct {
	UserID     string
	Username   string
	ExternalID string
	DefaultKey string
}

type provKey struct {
	KeyID     string
	UserID    string
	Name      string
	KeyValue  string
	ExpiresAt string
	Revoked   bool
}

type provTeam struct {
	TeamID      string
	Name        string
	OwnerUserID string
	Status      string
}

type provAgent struct {
	AgentID     string
	TeamID      string
	OwnerUserID string
	Name        string
	Status      string
}

type provCall struct {
	Path    string
	Body    map[string]any
	UserKey string
}

type provCoreMock struct {
	mu             sync.Mutex
	users          map[string]provUser
	keys           map[string]provKey
	teams          []provTeam
	agents         []provAgent
	calls          []provCall
	seq            int
	teamCreateCode int
	teamCreateMsg  string
	userCreateCode int
	userCreateMsg  string
	hookOnce       sync.Once
	onTeamList     func()
}

func newProvCoreMock() *provCoreMock {
	return &provCoreMock{
		users: make(map[string]provUser),
		keys:  make(map[string]provKey),
	}
}

func (m *provCoreMock) nextIDLocked(prefix string) string {
	m.seq++
	return fmt.Sprintf("%s-%d", prefix, m.seq)
}

func (m *provCoreMock) writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	raw, _ := json.Marshal(payload)
	_, _ = w.Write(raw)
}

func (m *provCoreMock) okData(w http.ResponseWriter, data any) {
	m.writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": "", "data": data})
}

func (m *provCoreMock) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			m.writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"code": 405, "message": "method not allowed"})
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body := map[string]any{}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				m.writeJSON(w, http.StatusBadRequest, map[string]any{"code": 400, "message": "bad json"})
				return
			}
		}
		m.mu.Lock()
		m.calls = append(m.calls, provCall{Path: r.URL.Path, Body: body, UserKey: r.Header.Get("x-tdai-user-key")})
		m.mu.Unlock()

		switch r.URL.Path {
		case "/v3/meta/user/get":
			m.mu.Lock()
			u, ok := m.users[provStr(body["user_id"])]
			m.mu.Unlock()
			if !ok {
				m.writeJSON(w, http.StatusNotFound, map[string]any{"code": 404, "message": "user_not_found"})
				return
			}
			m.okData(w, map[string]any{"user_id": u.UserID, "username": u.Username, "external_id": u.ExternalID})
		case "/v3/meta/user/find-by-external":
			ext := provStr(body["external_id"])
			m.mu.Lock()
			var found *provUser
			for _, u := range m.users {
				if u.ExternalID == ext {
					uc := u
					found = &uc
					break
				}
			}
			m.mu.Unlock()
			if found == nil {
				m.okData(w, nil)
				return
			}
			m.okData(w, map[string]any{"user_id": found.UserID, "username": found.Username, "external_id": found.ExternalID})
		case "/v3/meta/user/create":
			uid := provStr(body["user_id"])
			if uid == "" || strings.Contains(uid, "|") || len(uid) > 64 {
				m.writeJSON(w, http.StatusBadRequest, map[string]any{"code": 400, "message": "invalid user_id"})
				return
			}
			m.mu.Lock()
			if m.userCreateCode != 0 {
				code, msg := m.userCreateCode, m.userCreateMsg
				m.userCreateCode = 0
				m.mu.Unlock()
				m.writeJSON(w, code, map[string]any{"code": code, "message": msg})
				return
			}
			if _, exists := m.users[uid]; exists {
				m.mu.Unlock()
				m.writeJSON(w, http.StatusInternalServerError, map[string]any{"code": 500, "message": "duplicate user_id"})
				return
			}
			u := provUser{UserID: uid, Username: provStr(body["username"]), ExternalID: provStr(body["external_id"]), DefaultKey: "uk-" + uid}
			m.users[uid] = u
			m.mu.Unlock()
			m.okData(w, map[string]any{"user_id": u.UserID, "default_user_key": u.DefaultKey})
		case "/v3/meta/user-key/list":
			uid := provStr(body["user_id"])
			items := make([]map[string]any, 0)
			m.mu.Lock()
			for _, k := range m.keys {
				if k.UserID == uid && !k.Revoked {
					items = append(items, map[string]any{"key_id": k.KeyID, "name": k.Name, "is_default": k.Name == "default", "expires_at": k.ExpiresAt})
				}
			}
			m.mu.Unlock()
			m.okData(w, map[string]any{"items": items})
		case "/v3/meta/user-key/revoke":
			id := provStr(body["key_id"])
			m.mu.Lock()
			k, ok := m.keys[id]
			if ok {
				k.Revoked = true
				m.keys[id] = k
			}
			m.mu.Unlock()
			m.okData(w, map[string]any{"key_id": id})
		case "/v3/meta/user-key/create":
			uid := provStr(body["user_id"])
			m.mu.Lock()
			kid := m.nextIDLocked("key")
			k := provKey{KeyID: kid, UserID: uid, Name: provStr(body["name"]), KeyValue: "tmp-val-" + kid, ExpiresAt: provStr(body["expires_at"])}
			m.keys[kid] = k
			m.mu.Unlock()
			m.okData(w, map[string]any{"key_id": k.KeyID, "key_value": k.KeyValue})
		case "/v3/meta/team/list":
			if m.onTeamList != nil {
				m.hookOnce.Do(m.onTeamList)
			}
			name := provStr(body["name"])
			items := make([]map[string]any, 0)
			m.mu.Lock()
			for _, t := range m.teams {
				if name == "" || t.Name == name {
					items = append(items, map[string]any{"team_id": t.TeamID, "name": t.Name, "owner_user_id": t.OwnerUserID, "status": t.Status})
				}
			}
			m.mu.Unlock()
			m.okData(w, map[string]any{"items": items})
		case "/v3/meta/team/create":
			m.mu.Lock()
			code, msg := m.teamCreateCode, m.teamCreateMsg
			if code != 0 {
				m.teamCreateCode = 0
			}
			m.mu.Unlock()
			if code != 0 {
				m.writeJSON(w, code, map[string]any{"code": code, "message": msg})
				return
			}
			m.mu.Lock()
			tid := m.nextIDLocked("team")
			t := provTeam{TeamID: tid, Name: provStr(body["name"]), OwnerUserID: provStr(body["owner_user_id"]), Status: "active"}
			m.teams = append(m.teams, t)
			m.mu.Unlock()
			m.okData(w, map[string]any{"team_id": t.TeamID})
		case "/v3/meta/agent/list":
			m.mu.Lock()
			items := make([]map[string]any, 0)
			ownerFilter := provStr(body["owner_user_id"])
			for _, a := range m.agents {
				if a.TeamID == provStr(body["team_id"]) && a.Name == provStr(body["name"]) && a.Status == provStr(body["status"]) && (ownerFilter == "" || a.OwnerUserID == ownerFilter) {
					items = append(items, map[string]any{"agent_id": a.AgentID, "status": a.Status, "name": a.Name})
				}
			}
			m.mu.Unlock()
			m.okData(w, map[string]any{"items": items})
		case "/v3/meta/agent/create":
			m.mu.Lock()
			aid := m.nextIDLocked("agt")
			a := provAgent{AgentID: aid, TeamID: provStr(body["team_id"]), OwnerUserID: provStr(body["owner_user_id"]), Name: provStr(body["name"]), Status: "active"}
			m.agents = append(m.agents, a)
			m.mu.Unlock()
			m.okData(w, map[string]any{"agent_id": a.AgentID})
		default:
			m.writeJSON(w, http.StatusNotFound, map[string]any{"code": 404, "message": "unknown path"})
		}
	})
}

func provStr(v any) string {
	s, _ := v.(string)
	return s
}

func (m *provCoreMock) snapshotCalls() []provCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]provCall, len(m.calls))
	copy(out, m.calls)
	return out
}

func (m *provCoreMock) countPath(path string) int {
	n := 0
	for _, c := range m.snapshotCalls() {
		if c.Path == path {
			n++
		}
	}
	return n
}

type provDir struct {
	mu    sync.Mutex
	users map[uint]memory.UserRef
}

func (d *provDir) GetUser(ctx context.Context, id uint) (memory.UserRef, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	u, ok := d.users[id]
	if !ok {
		return memory.UserRef{}, memory.ErrUserNotFound
	}
	return u, nil
}

func (d *provDir) ListEnabledUsers(ctx context.Context) ([]memory.UserRef, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]memory.UserRef, 0, len(d.users))
	for _, u := range d.users {
		if u.Enabled {
			out = append(out, u)
		}
	}
	return out, nil
}

type provRow struct {
	rec         memory.MappingRecord
	leaseToken  string
	leaseUntil  *time.Time
	nextRetryAt *time.Time
	lastError   string
}

type provRepo struct {
	mu   sync.Mutex
	rows map[uint]*provRow

	acquireCalls atomic.Int32
	updateCalls  atomic.Int32
}

func newProvRepo() *provRepo {
	return &provRepo{rows: make(map[uint]*provRow)}
}

func (r *provRepo) GetByUserID(ctx context.Context, userID uint) (*memory.MappingRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.rows[userID]
	if !ok {
		return nil, memory.ErrMappingNotFound
	}
	c := row.rec
	return &c, nil
}

func (r *provRepo) Acquire(ctx context.Context, userID uint, token string, leaseUntil time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	r.acquireCalls.Add(1)
	row, ok := r.rows[userID]
	if !ok {
		lu := leaseUntil
		r.rows[userID] = &provRow{rec: memory.MappingRecord{UserID: userID, Status: "pending"}, leaseToken: token, leaseUntil: &lu}
		return true, nil
	}
	if row.rec.Status == "active" {
		return false, nil
	}
	if row.leaseUntil != nil && row.leaseUntil.After(now) {
		return false, nil
	}
	if row.nextRetryAt != nil && row.nextRetryAt.After(now) {
		return false, nil
	}
	lu := leaseUntil
	row.leaseToken = token
	row.leaseUntil = &lu
	return true, nil
}

func (r *provRepo) Update(ctx context.Context, userID uint, leaseToken string, fields map[string]any) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updateCalls.Add(1)
	row, ok := r.rows[userID]
	if !ok || row.leaseToken != leaseToken || row.rec.Status == "active" {
		return false, nil
	}
	for k, v := range fields {
		switch k {
		case "memory_user_id":
			row.rec.MemoryUserID, _ = v.(string)
		case "team_id":
			row.rec.TeamID, _ = v.(string)
		case "agent_id":
			row.rec.AgentID, _ = v.(string)
		case "user_key_plain":
			row.rec.UserKeyPlain, _ = v.(string)
		case "status":
			row.rec.Status, _ = v.(string)
		case "retry_count":
			if n, ok := v.(int); ok {
				row.rec.RetryCount = n
			}
		case "lease_until":
			if tp, ok := v.(*time.Time); ok {
				row.leaseUntil = tp
			}
		case "next_retry_at":
			if tp, ok := v.(*time.Time); ok {
				row.nextRetryAt = tp
			}
		case "last_error":
			row.lastError, _ = v.(string)
		}
	}
	return true, nil
}

func (r *provRepo) ListDueUserIDs(ctx context.Context, now time.Time, limit int) ([]uint, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]uint, 0)
	for id, row := range r.rows {
		if row.rec.Status == "active" || row.nextRetryAt == nil || row.nextRetryAt.After(now) {
			continue
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (r *provRepo) getRow(userID uint) *provRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.rows[userID]
	if !ok {
		return nil
	}
	cp := *row
	return &cp
}

func (r *provRepo) putRow(row *provRow) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *row
	r.rows[row.rec.UserID] = &cp
}

type provFixture struct {
	core   *provCoreMock
	dir    *provDir
	repo   *provRepo
	reload atomic.Int32
	p      *memory.Provisioner
	sysKey string
	srv    *httptest.Server
}

func newProvFixture(t *testing.T, users ...memory.UserRef) *provFixture {
	t.Helper()
	allowPrivateUpstreamsForTest(t)
	core := newProvCoreMock()
	srv := httptest.NewServer(core.handler())
	t.Cleanup(srv.Close)
	cfg, err := memory.ParseConfig(json.RawMessage(fmt.Sprintf(`{"endpoint":%q,"auto_provision":true,"admin_user_key_credential_id":1,"meta_timeout_ms":2000}`, srv.URL)))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	f := &provFixture{
		core:   core,
		dir:    &provDir{users: make(map[uint]memory.UserRef)},
		repo:   newProvRepo(),
		sysKey: "sys-admin-key",
		srv:    srv,
	}
	for _, u := range users {
		f.dir.users[u.ID] = u
	}
	mc := memory.NewMetaClient(cfg, nil)
	f.p = memory.NewProvisioner(cfg, memory.ProvisionerDeps{
		Meta: mc,
		Dir:  f.dir,
		Repo: f.repo,
		AdminUserKeyFn: func(ctx context.Context) (string, error) {
			return f.sysKey, nil
		},
		Reload: func() { f.reload.Add(1) },
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		f.p.Stop(ctx)
	})
	return f
}

func TestProvisionHappyPathCreatesNamedUserAndPersonalSpace(t *testing.T) {
	f := newProvFixture(t, memory.UserRef{ID: 3, Username: "studyzy", Type: "user", Enabled: true})
	if err := f.p.ProvisionNow(context.Background(), 3); err != nil {
		t.Fatalf("ProvisionNow: %v", err)
	}

	var createUser *provCall
	teamCalls, agentListCalls := []provCall{}, []provCall{}
	for _, c := range f.core.snapshotCalls() {
		switch c.Path {
		case "/v3/meta/user/create":
			c := c
			createUser = &c
		case "/v3/meta/team/create":
			teamCalls = append(teamCalls, c)
		case "/v3/meta/agent/create":
			agentListCalls = append(agentListCalls, c)
		case "/v3/meta/user-key/create":
			t.Errorf("unexpected user-key/create call on fresh create: %+v", c)
		}
	}
	if createUser == nil {
		t.Fatal("expected user/create call")
	}
	if createUser.Body["user_id"] != "studyzy" || createUser.Body["external_id"] != "aigate:3" {
		t.Errorf("user/create body = %v", createUser.Body)
	}
	if createUser.UserKey != f.sysKey {
		t.Errorf("user/create x-tdai-user-key = %q, want sysKey %q", createUser.UserKey, f.sysKey)
	}
	if len(teamCalls) != 1 || teamCalls[0].UserKey != "uk-studyzy" {
		t.Errorf("team/create calls = %+v, want 1 call with uk-studyzy", teamCalls)
	}
	if len(agentListCalls) != 1 || agentListCalls[0].UserKey != "uk-studyzy" {
		t.Errorf("agent/create calls = %+v, want 1 call with uk-studyzy", agentListCalls)
	}
	row := f.repo.getRow(3)
	if row == nil || row.rec.Status != "active" || row.rec.MemoryUserID != "studyzy" || row.rec.TeamID == "" || row.rec.AgentID == "" {
		t.Fatalf("row = %+v, want active with full triple", row)
	}
	if row.leaseUntil != nil {
		t.Errorf("lease_until should be cleared on active")
	}
	if got := f.reload.Load(); got != 1 {
		t.Errorf("Reload count = %d, want 1", got)
	}
}

func TestProvisionSkipsInactiveAndDoesNotReuseForeignUserID(t *testing.T) {
	f := newProvFixture(t, memory.UserRef{ID: 42, Username: "admin", Type: "user", Enabled: true})
	f.dir.users[99] = memory.UserRef{ID: 99, Username: "off", Type: "user", Enabled: false}
	f.core.users["admin"] = provUser{UserID: "admin", Username: "other-admin", ExternalID: "external:stranger", DefaultKey: "stranger-key"}

	if err := f.p.ProvisionNow(context.Background(), 99); err != nil {
		t.Fatalf("ProvisionNow disabled user: %v", err)
	}
	if f.core.countPath("/v3/meta/user/create") != 0 {
		t.Fatal("disabled user must not trigger user/create")
	}
	if err := f.p.ProvisionNow(context.Background(), 12345); err != nil {
		t.Fatalf("ProvisionNow missing user: %v", err)
	}

	if err := f.p.ProvisionNow(context.Background(), 42); err != nil {
		t.Fatalf("ProvisionNow user 42: %v", err)
	}
	row := f.repo.getRow(42)
	if row == nil || row.rec.MemoryUserID == "admin" || !strings.HasPrefix(row.rec.MemoryUserID, "admin-u42") {
		t.Fatalf("memory_user_id = %+v, want fallback starting with admin-u42 and never admin", row)
	}
	if row.rec.Status != "active" {
		t.Fatalf("status = %q, want active", row.rec.Status)
	}
	if f.core.users["admin"].ExternalID != "external:stranger" {
		t.Fatal("foreign admin user must not be hijacked")
	}
}

func TestProvisionCrashResumeUsesTempKeyAndRevokesWithoutCancel(t *testing.T) {
	f := newProvFixture(t, memory.UserRef{ID: 3, Username: "studyzy", Type: "user", Enabled: true})
	f.repo.putRow(&provRow{
		rec: memory.MappingRecord{UserID: 3, MemoryUserID: "studyzy", Status: "pending"},
	})
	// Core 侧已存在该 memory_user_id（上次崩溃前已创建成功）。
	f.core.users["studyzy"] = provUser{UserID: "studyzy", Username: "studyzy", ExternalID: "aigate:3", DefaultKey: "uk-studyzy"}
	// 预置两个残留临时 key（其中一个已过期）和一个 default key。
	f.core.keys["stale-1"] = provKey{KeyID: "stale-1", UserID: "studyzy", Name: "aigate-provision-tmp", ExpiresAt: time.Now().Add(-time.Hour).Format(time.RFC3339)}
	f.core.keys["stale-2"] = provKey{KeyID: "stale-2", UserID: "studyzy", Name: "aigate-provision-tmp", ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339)}
	f.core.keys["def-1"] = provKey{KeyID: "def-1", UserID: "studyzy", Name: "default", KeyValue: "uk-studyzy"}

	// 模拟 Stop 或外层 ctx 取消也不影响 defer 中的临时 key 回收：
	// 在 agent/create 返回后由 defer 用 context.WithoutCancel 执行 revoke。
	if err := f.p.ProvisionNow(context.Background(), 3); err != nil {
		t.Fatalf("ProvisionNow: %v", err)
	}

	if f.core.countPath("/v3/meta/user/create") != 0 {
		t.Fatalf("crash resume must not call user/create again")
	}
	revokedIDs := map[string]bool{}
	teamUserKey := ""
	var tmpCreatedKeyID string
	for _, c := range f.core.snapshotCalls() {
		if c.Path == "/v3/meta/user-key/revoke" {
			revokedIDs[provStr(c.Body["key_id"])] = true
		}
		if c.Path == "/v3/meta/team/create" {
			teamUserKey = c.UserKey
		}
	}
	if !revokedIDs["stale-1"] || !revokedIDs["stale-2"] {
		t.Errorf("expected stale aigate-provision-tmp keys revoked, got %v", revokedIDs)
	}
	if !strings.HasPrefix(teamUserKey, "tmp-val-key-") {
		t.Errorf("team/create UserKey = %q, want temporary key value", teamUserKey)
	}
	for id, k := range f.core.keys {
		if k.Name == "aigate-provision-tmp" && !k.Revoked {
			tmpCreatedKeyID = id
		}
	}
	if tmpCreatedKeyID != "" {
		t.Errorf("temporary key %s was not revoked after provisioning", tmpCreatedKeyID)
	}
	if row := f.repo.getRow(3); row == nil || row.rec.Status != "active" {
		t.Fatalf("row = %+v, want active", row)
	}
}

func TestProvisionTeamAndAgentFiltersArchived(t *testing.T) {
	f := newProvFixture(t, memory.UserRef{ID: 5, Username: "archtest", Type: "user", Enabled: true})
	f.core.teams = append(f.core.teams,
		provTeam{TeamID: "team-archived", Name: "aigate-personal-archtest", OwnerUserID: "archtest", Status: "archived"},
		provTeam{TeamID: "team-active", Name: "aigate-personal-archtest", OwnerUserID: "archtest", Status: "active"},
	)
	f.core.agents = append(f.core.agents, provAgent{AgentID: "agt-existing", TeamID: "team-active", OwnerUserID: "archtest", Name: "default", Status: "active"})

	if err := f.p.ProvisionNow(context.Background(), 5); err != nil {
		t.Fatalf("ProvisionNow: %v", err)
	}
	row := f.repo.getRow(5)
	if row == nil || row.rec.TeamID != "team-active" || row.rec.AgentID != "agt-existing" {
		t.Fatalf("row = %+v, want active team-active / agt-existing", row)
	}
	if f.core.countPath("/v3/meta/team/create") != 0 || f.core.countPath("/v3/meta/agent/create") != 0 {
		t.Errorf("should reuse existing active team and agent")
	}
	for _, c := range f.core.snapshotCalls() {
		if c.Path == "/v3/meta/agent/list" {
			if c.Body["status"] != "active" {
				t.Errorf("agent/list status = %v, want active", c.Body["status"])
			}
		}
	}
}

func TestProvisionQuotaErrorMarksFailedAndBacksOff(t *testing.T) {
	f := newProvFixture(t, memory.UserRef{ID: 11, Username: "quotau", Type: "user", Enabled: true})
	f.core.mu.Lock()
	f.core.teamCreateCode = http.StatusConflict
	f.core.teamCreateMsg = "team_limit_exceeded: quota reached"
	f.core.mu.Unlock()

	err := f.p.ProvisionNow(context.Background(), 11)
	if err == nil {
		t.Fatal("expected error from team_limit_exceeded")
	}
	row := f.repo.getRow(11)
	if row == nil || row.rec.Status != "failed" {
		t.Fatalf("row status = %+v, want failed", row)
	}
	if row.nextRetryAt == nil {
		t.Fatal("next_retry_at must be set")
	}
	diff := row.nextRetryAt.Sub(time.Now().UTC())
	if diff < 29*time.Minute || diff > 31*time.Minute {
		t.Errorf("next_retry_at diff = %v, want ~30m", diff)
	}
	if row.leaseUntil != nil {
		t.Errorf("lease_until should be released, got %v", row.leaseUntil)
	}

	before := len(f.core.snapshotCalls())
	err = f.p.ProvisionNow(context.Background(), 11)
	if !errors.Is(err, memory.ErrLeaseBusy) {
		t.Fatalf("second ProvisionNow err = %v, want ErrLeaseBusy", err)
	}
	if after := len(f.core.snapshotCalls()); after != before {
		t.Errorf("Core received %d new requests during lease-backoff rejection", after-before)
	}
}

func TestProvisionProjectAndUserNamespaceIsolation(t *testing.T) {
	f := newProvFixture(t,
		memory.UserRef{ID: 7, Username: "p-infra", Type: "user", Enabled: true},
		memory.UserRef{ID: 8, Username: "infra", Type: "project", Enabled: true},
	)
	if err := f.p.ProvisionNow(context.Background(), 7); err != nil {
		t.Fatalf("ProvisionNow user 7: %v", err)
	}
	if err := f.p.ProvisionNow(context.Background(), 8); err != nil {
		t.Fatalf("ProvisionNow project 8: %v", err)
	}
	r7 := f.repo.getRow(7)
	r8 := f.repo.getRow(8)
	if r7 == nil || r8 == nil {
		t.Fatal("missing rows")
	}
	if r7.rec.MemoryUserID == r8.rec.MemoryUserID {
		t.Fatalf("expected distinct memory_user_id, both got %q", r7.rec.MemoryUserID)
	}
	if r7.rec.MemoryUserID != "p-infra" {
		t.Errorf("user p-infra memory_user_id = %q, want p-infra", r7.rec.MemoryUserID)
	}
	if !strings.HasPrefix(r8.rec.MemoryUserID, "p-infra") {
		t.Errorf("project infra memory_user_id = %q, want prefix p-infra", r8.rec.MemoryUserID)
	}
	seenExt := map[string]bool{}
	for _, c := range f.core.snapshotCalls() {
		if c.Path == "/v3/meta/user/create" {
			seenExt[provStr(c.Body["external_id"])] = true
		}
	}
	if !seenExt["aigate:7"] || !seenExt["aigate:8"] {
		t.Errorf("expected external_id aigate:7 and aigate:8, got %v", seenExt)
	}
}

func TestProvisionRetryCandidatesAreNotCompounded(t *testing.T) {
	f := newProvFixture(t, memory.UserRef{ID: 42, Username: "retryname", Type: "user", Enabled: true})
	// 前 2 次冲突且 find-by-external 未命中（模拟候选被占），第 3 次成功。
	f.core.users["retryname"] = provUser{UserID: "retryname", Username: "other1", ExternalID: "ext:1", DefaultKey: "k1"}
	f.core.users["retryname-u42"] = provUser{UserID: "retryname-u42", Username: "other2", ExternalID: "ext:2", DefaultKey: "k2"}

	if err := f.p.ProvisionNow(context.Background(), 42); err != nil {
		t.Fatalf("ProvisionNow: %v", err)
	}
	var tried []string
	for _, c := range f.core.snapshotCalls() {
		if c.Path == "/v3/meta/user/create" {
			tried = append(tried, provStr(c.Body["user_id"]))
		}
	}
	want := []string{"retryname", "retryname-u42", "retryname-u42-2"}
	if strings.Join(tried, ",") != strings.Join(want, ",") {
		t.Fatalf("create candidates = %v, want clean non-compounded %v", tried, want)
	}
	if row := f.repo.getRow(42); row == nil || row.rec.MemoryUserID != "retryname-u42-2" {
		t.Fatalf("row = %+v, want memory_user_id retryname-u42-2", row)
	}
}

func TestProvisionClearsStaleUserKeyWhenMemoryUserID404(t *testing.T) {
	f := newProvFixture(t, memory.UserRef{ID: 7, Username: "newname", Type: "user", Enabled: true})
	// 本地残留 MemoryUserID="deleted-old" 与旧用户的 default key；Core 中 deleted-old 已 404，
	// 而 find-by-external("aigate:7") 指向已存在的 Core 用户 "found-existing"。
	f.repo.putRow(&provRow{
		rec: memory.MappingRecord{UserID: 7, MemoryUserID: "deleted-old", UserKeyPlain: "uk-OLD-user", Status: "pending"},
	})
	f.core.users["found-existing"] = provUser{UserID: "found-existing", Username: "found-existing", ExternalID: "aigate:7", DefaultKey: "uk-found"}

	if err := f.p.ProvisionNow(context.Background(), 7); err != nil {
		t.Fatalf("ProvisionNow: %v", err)
	}
	// 因为本地 UserKeyPlain 已失效清空，应当签发临时 key（不带旧 key），team/create 绝不使用 uk-OLD-user。
	for _, c := range f.core.snapshotCalls() {
		if c.Path == "/v3/meta/team/create" && c.UserKey == "uk-OLD-user" {
			t.Fatal("team/create used stale UserKeyPlain from a 404'd memory_user_id")
		}
	}
	if f.core.countPath("/v3/meta/user-key/create") != 1 {
		t.Errorf("expected 1 temp user-key/create, got %d", f.core.countPath("/v3/meta/user-key/create"))
	}
	row := f.repo.getRow(7)
	if row == nil || row.rec.Status != "active" || row.rec.MemoryUserID != "found-existing" {
		t.Fatalf("row = %+v, want active found-existing", row)
	}
}

// TestProvisionPersistsClearedStaleUserKey 验证切换到不同 Memory 用户时清空的 user_key_plain 立即落库，
// 中途失败后重试不会读回旧用户密钥。
func TestProvisionPersistsClearedStaleUserKey(t *testing.T) {
	f := newProvFixture(t, memory.UserRef{ID: 8, Username: "switchuser", Type: "user", Enabled: true})
	f.repo.putRow(&provRow{
		rec: memory.MappingRecord{UserID: 8, MemoryUserID: "deleted-old", UserKeyPlain: "uk-OLD-user", Status: "pending"},
	})
	f.core.users["found-existing"] = provUser{UserID: "found-existing", Username: "found-existing", ExternalID: "aigate:8", DefaultKey: "uk-found"}
	// 令后续 team/create 失败，开通停在 pending，以便检查已持久化的映射行。
	f.core.teamCreateCode = http.StatusInternalServerError
	f.core.teamCreateMsg = "boom"

	if err := f.p.ProvisionNow(context.Background(), 8); err == nil {
		t.Fatal("ProvisionNow should fail at team/create")
	}
	row := f.repo.getRow(8)
	if row == nil {
		t.Fatal("row missing")
	}
	if row.rec.MemoryUserID != "found-existing" {
		t.Fatalf("persisted MemoryUserID = %q, want found-existing", row.rec.MemoryUserID)
	}
	if row.rec.UserKeyPlain != "" {
		t.Fatalf("persisted UserKeyPlain = %q, want empty after switching memory user", row.rec.UserKeyPlain)
	}
}

// TestProvisionAutoProvisionDisabledDoesNothing 验证 auto_provision=false 时 Start 与 ProvisionNow
// 均不发 Core 请求、不写映射表、不触发绑定重载。
func TestProvisionAutoProvisionDisabledDoesNothing(t *testing.T) {
	f := newProvFixture(t, memory.UserRef{ID: 5, Username: "disableduser", Type: "user", Enabled: true})
	cfg, err := memory.ParseConfig(json.RawMessage(fmt.Sprintf(`{"endpoint":%q,"auto_provision":false,"admin_user_key_credential_id":1,"meta_timeout_ms":2000}`, f.srv.URL)))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	p := memory.NewProvisioner(cfg, memory.ProvisionerDeps{
		Meta:           memory.NewMetaClient(cfg, nil),
		Dir:            f.dir,
		Repo:           f.repo,
		AdminUserKeyFn: func(context.Context) (string, error) { return f.sysKey, nil },
		Reload:         func() { f.reload.Add(1) },
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		p.Stop(ctx)
	})
	p.Start()
	if err := p.ProvisionNow(context.Background(), 5); err != nil {
		t.Fatalf("ProvisionNow with auto_provision=false: %v", err)
	}
	// 给 Start 仍可能启动的后台 goroutine 留出调度时间，再断言零调用零写入。
	time.Sleep(200 * time.Millisecond)
	if calls := f.core.snapshotCalls(); len(calls) != 0 {
		t.Fatalf("auto_provision=false 时仍发起 %d 次 Core 请求: %+v", len(calls), calls)
	}
	if n := f.repo.acquireCalls.Load(); n != 0 {
		t.Fatalf("auto_provision=false 时 Acquire 调用 %d 次, want 0", n)
	}
	if n := f.repo.updateCalls.Load(); n != 0 {
		t.Fatalf("auto_provision=false 时 Update 调用 %d 次, want 0", n)
	}
	if row := f.repo.getRow(5); row != nil {
		t.Fatalf("auto_provision=false 时不应产生映射行: %+v", row)
	}
	if n := f.reload.Load(); n != 0 {
		t.Fatalf("auto_provision=false 时不应触发 Reload, got %d", n)
	}
}

func TestProvisionRevokesTempKeyWhenCtxCancelled(t *testing.T) {
	f := newProvFixture(t, memory.UserRef{ID: 3, Username: "studyzy", Type: "user", Enabled: true})
	f.repo.putRow(&provRow{
		rec: memory.MappingRecord{UserID: 3, MemoryUserID: "studyzy", Status: "pending"},
	})
	f.core.users["studyzy"] = provUser{UserID: "studyzy", Username: "studyzy", ExternalID: "aigate:3"}

	callerCtx, cancelCaller := context.WithCancel(context.Background())
	f.core.onTeamList = func() {
		// 在开通流程进行到 team/list 时取消调用方 ctx。
		cancelCaller()
	}

	if err := f.p.ProvisionNow(callerCtx, 3); err != nil {
		t.Fatalf("ProvisionNow must not be interrupted by caller ctx cancel: %v", err)
	}
	// 验证取消后的 callerCtx 确实已取消，且吊销请求在真实服务器端被处理（即 revoke 未被取消上下文阻断）。
	select {
	case <-callerCtx.Done():
	default:
		t.Fatal("expected callerCtx to be cancelled")
	}
	for _, c := range f.core.snapshotCalls() {
		if c.Path == "/v3/meta/agent/list" {
			if c.Body["owner_user_id"] != "studyzy" || c.Body["status"] != "active" {
				t.Errorf("agent/list body filter = %v, want owner_user_id=studyzy and status=active", c.Body)
			}
		}
	}
	f.core.mu.Lock()
	defer f.core.mu.Unlock()
	for id, k := range f.core.keys {
		if k.Name == "aigate-provision-tmp" && !k.Revoked {
			t.Errorf("temp key %s was not revoked after caller ctx cancel", id)
		}
	}
}

func TestProvisionerConcurrentStartStopNoRace(t *testing.T) {
	f := newProvFixture(t, memory.UserRef{ID: 31, Username: "concuser", Type: "user", Enabled: true})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			f.p.Start()
		}()
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			f.p.Stop(ctx)
			f.p.Enqueue(uint(100 + i))
		}(i)
	}
	wg.Wait()
}

func TestProvisionerEnqueueNonBlockingAndStop(t *testing.T) {
	// 塞满队列测试不调用 Start，因此不会消费队列。
	f := newProvFixture(t)
	for i := 0; i < 1024; i++ {
		f.p.Enqueue(uint(i + 1))
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			f.p.Enqueue(uint(10000 + i))
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Enqueue blocked on full queue")
	}

	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		f.p.Stop(ctx)
		f.p.Stop(ctx)
	}()
	select {
	case <-stopDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop is not idempotent or hung")
	}

	// 验证 Start + 存量扫描 + worker 消费 + Stop 优雅退出。
	f2 := newProvFixture(t,
		memory.UserRef{ID: 21, Username: "scanuser1", Type: "user", Enabled: true},
		memory.UserRef{ID: 22, Username: "scanuser2", Type: "user", Enabled: true},
	)
	f2.p.Start()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r1, r2 := f2.repo.getRow(21), f2.repo.getRow(22)
		if r1 != nil && r2 != nil && r1.rec.Status == "active" && r2.rec.Status == "active" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	f2.p.Stop(ctx)
	if r1 := f2.repo.getRow(21); r1 == nil || r1.rec.Status != "active" {
		t.Fatalf("scanned user 21 not provisioned: %+v", r1)
	}
}
