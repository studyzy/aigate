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

package admin_test

// 音频价目管理面：5 个新基础价字段的默认值、持久化回显、负值拒绝、纠错省略继承、
// 审计与纠错快照 JSON，以及自定义计价拒绝非零基础价。

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

type audioPriceBaseResp struct {
	InputNanos          int64 `json:"input_nanos,string"`
	OutputNanos         int64 `json:"output_nanos,string"`
	CacheReadNanos      int64 `json:"cache_read_nanos,string"`
	CacheWriteNanos     int64 `json:"cache_write_nanos,string"`
	InputCharacterNanos int64 `json:"input_character_nanos,string"`
	InputAudioNanos     int64 `json:"input_audio_nanos,string"`
	OutputAudioNanos    int64 `json:"output_audio_nanos,string"`
	InputSecondNanos    int64 `json:"input_second_nanos,string"`
	OutputSecondNanos   int64 `json:"output_second_nanos,string"`
}

type audioPriceResp struct {
	ID   uint               `json:"id"`
	Base audioPriceBaseResp `json:"base"`
}

type audioPriceCorrectionResp struct {
	Price audioPriceResp `json:"price"`
}

type audioGroupModelResp struct {
	ID           uint            `json:"id"`
	CurrentPrice *audioPriceResp `json:"current_price"`
}

type audioGroupResp struct {
	Models []audioGroupModelResp `json:"models"`
}

var audioBaseKeys = []string{
	"input_character_nanos", "input_audio_nanos", "output_audio_nanos",
	"input_second_nanos", "output_second_nanos",
}

func audioBaseMap(extra map[string]any) map[string]any {
	base := map[string]any{
		"input_nanos": "0", "output_nanos": "4000000",
		"cache_read_nanos": "0", "cache_write_nanos": "0",
	}
	for k, v := range extra {
		base[k] = v
	}
	return base
}

func audioPriceBody(baseExtra map[string]any) map[string]any {
	return map[string]any{
		"effective_at": "2026-11-01T00:00:00Z",
		"peak_hours":   "{}",
		"base":         audioBaseMap(baseExtra),
		"rates":        []map[string]any{},
	}
}

// assertRawBaseStrings 断言原始 JSON 的 base 对象中每个键都是十进制字符串且值符合期望。
func assertRawBaseStrings(t *testing.T, baseObj map[string]any, want map[string]string) {
	t.Helper()
	for key, wantValue := range want {
		got, ok := baseObj[key].(string)
		if !ok {
			t.Fatalf("base.%s = %#v, want JSON string", key, baseObj[key])
		}
		if got != wantValue {
			t.Fatalf("base.%s = %q, want %q", key, got, wantValue)
		}
	}
}

// TestPriceAudio_CreateDefaultsZero 省略新 5 项创建成功，响应与列表均回显零值字符串。
func TestPriceAudio_CreateDefaultsZero(t *testing.T) {
	t.Parallel()

	srv, store, _ := newTestBillingServer(t)
	_, token := seedAdmin(t, store)
	modelID := createBillingModel(t, srv, token, map[string]any{"currency": "CNY"})
	pricesPath := fmt.Sprintf("/admin/provider-models/%d/prices", modelID)

	status, raw := doRequest(t, srv, http.MethodPost, pricesPath, token, audioPriceBody(nil))
	assertStatus(t, status, http.StatusCreated, raw)
	created := mustDecode[audioPriceResp](t, raw)
	zeroFields := []struct {
		name string
		got  int64
	}{
		{"input_character_nanos", created.Base.InputCharacterNanos},
		{"input_audio_nanos", created.Base.InputAudioNanos},
		{"output_audio_nanos", created.Base.OutputAudioNanos},
		{"input_second_nanos", created.Base.InputSecondNanos},
		{"output_second_nanos", created.Base.OutputSecondNanos},
	}
	for _, f := range zeroFields {
		if f.got != 0 {
			t.Fatalf("%s = %d, want 0", f.name, f.got)
		}
	}
	rawObj := mustDecode[map[string]any](t, raw)
	baseObj, ok := rawObj["base"].(map[string]any)
	if !ok {
		t.Fatalf("base = %#v, want object", rawObj["base"])
	}
	want := map[string]string{
		"input_nanos": "0", "output_nanos": "4000000",
		"cache_read_nanos": "0", "cache_write_nanos": "0",
	}
	for _, key := range audioBaseKeys {
		want[key] = "0"
	}
	assertRawBaseStrings(t, baseObj, want)

	status, raw = doRequest(t, srv, http.MethodGet, pricesPath, token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	listed := mustDecode[struct {
		Prices []audioPriceResp `json:"prices"`
	}](t, raw)
	if len(listed.Prices) != 1 || listed.Prices[0].Base.InputCharacterNanos != 0 ||
		listed.Prices[0].Base.InputAudioNanos != 0 || listed.Prices[0].Base.OutputAudioNanos != 0 ||
		listed.Prices[0].Base.InputSecondNanos != 0 || listed.Prices[0].Base.OutputSecondNanos != 0 {
		t.Fatalf("listed prices = %+v, want zero audio base fields", listed.Prices)
	}
}

// TestPriceAudio_CreatePersistsAndEchoes 传入 5 个新字段后响应与列表按原值回显且原始 JSON 为字符串。
func TestPriceAudio_CreatePersistsAndEchoes(t *testing.T) {
	t.Parallel()

	srv, store, _ := newTestBillingServer(t)
	_, token := seedAdmin(t, store)
	modelID := createBillingModel(t, srv, token, map[string]any{"currency": "CNY"})
	pricesPath := fmt.Sprintf("/admin/provider-models/%d/prices", modelID)

	baseExtra := map[string]any{
		"input_character_nanos": "10000",
		"input_audio_nanos":     "6000000",
		"output_audio_nanos":    "12000000",
		"input_second_nanos":    "30000",
		"output_second_nanos":   "40000",
	}
	status, raw := doRequest(t, srv, http.MethodPost, pricesPath, token, audioPriceBody(baseExtra))
	assertStatus(t, status, http.StatusCreated, raw)
	created := mustDecode[audioPriceResp](t, raw)
	if created.Base.InputCharacterNanos != 10000 || created.Base.InputAudioNanos != 6_000_000 ||
		created.Base.OutputAudioNanos != 12_000_000 || created.Base.InputSecondNanos != 30000 ||
		created.Base.OutputSecondNanos != 40000 {
		t.Fatalf("created base = %+v, want audio fields echoed", created.Base)
	}
	rawObj := mustDecode[map[string]any](t, raw)
	baseObj, ok := rawObj["base"].(map[string]any)
	if !ok {
		t.Fatalf("base = %#v, want object", rawObj["base"])
	}
	want := map[string]string{
		"input_nanos": "0", "output_nanos": "4000000",
		"cache_read_nanos": "0", "cache_write_nanos": "0",
		"input_character_nanos": "10000", "input_audio_nanos": "6000000",
		"output_audio_nanos": "12000000", "input_second_nanos": "30000",
		"output_second_nanos": "40000",
	}
	assertRawBaseStrings(t, baseObj, want)

	status, raw = doRequest(t, srv, http.MethodGet, pricesPath, token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	listed := mustDecode[struct {
		Prices []audioPriceResp `json:"prices"`
	}](t, raw)
	if len(listed.Prices) != 1 {
		t.Fatalf("listed prices = %#v, want 1", listed.Prices)
	}
	got := listed.Prices[0].Base
	if got.InputCharacterNanos != 10000 || got.InputAudioNanos != 6_000_000 ||
		got.OutputAudioNanos != 12_000_000 || got.InputSecondNanos != 30000 ||
		got.OutputSecondNanos != 40000 {
		t.Fatalf("listed base = %+v, want persisted audio fields", got)
	}
}

// TestPriceAudio_RejectsNegative 任一新增基础价为负时创建与纠错均返回 400 与统一错误信息。
func TestPriceAudio_RejectsNegative(t *testing.T) {
	t.Parallel()

	srv, store, _ := newTestBillingServer(t)
	_, token := seedAdmin(t, store)
	modelID := createBillingModel(t, srv, token, map[string]any{"currency": "CNY"})
	pricesPath := fmt.Sprintf("/admin/provider-models/%d/prices", modelID)

	for _, key := range audioBaseKeys {
		t.Run("create "+key, func(t *testing.T) {
			status, raw := doRequest(t, srv, http.MethodPost, pricesPath, token,
				audioPriceBody(map[string]any{key: "-1"}))
			assertStatus(t, status, http.StatusBadRequest, raw)
			if msg := decodeError(t, raw).Error.Message; !strings.Contains(msg, "base prices must not be negative") {
				t.Fatalf("error message = %q, want base prices must not be negative", msg)
			}
		})
	}

	status, raw := doRequest(t, srv, http.MethodPost, pricesPath, token, audioPriceBody(nil))
	assertStatus(t, status, http.StatusCreated, raw)
	priceID := mustDecode[audioPriceResp](t, raw).ID
	correctPath := fmt.Sprintf("/admin/model-prices/%d/correct", priceID)
	for _, key := range audioBaseKeys {
		t.Run("correct "+key, func(t *testing.T) {
			status, raw := doRequest(t, srv, http.MethodPost, correctPath, token, map[string]any{
				"peak_hours": "{}",
				"base":       audioBaseMap(map[string]any{key: "-1"}),
				"rates":      []map[string]any{},
			})
			assertStatus(t, status, http.StatusBadRequest, raw)
			if msg := decodeError(t, raw).Error.Message; !strings.Contains(msg, "base prices must not be negative") {
				t.Fatalf("error message = %q, want base prices must not be negative", msg)
			}
		})
	}
}

// TestPriceAudio_CorrectionInheritsOmitted 纠错省略新字段时沿用当前快照值，显式提供时替换；
// 响应、持久化快照、审计 JSON 与纠错快照 JSON 均包含新字段。
func TestPriceAudio_CorrectionInheritsOmitted(t *testing.T) {
	t.Parallel()

	srv, store, _ := newTestBillingServer(t)
	_, token := seedAdmin(t, store)
	modelID := createBillingModel(t, srv, token, map[string]any{"currency": "CNY"})
	pricesPath := fmt.Sprintf("/admin/provider-models/%d/prices", modelID)

	status, raw := doRequest(t, srv, http.MethodPost, pricesPath, token, audioPriceBody(map[string]any{
		"input_character_nanos": "10000",
		"input_audio_nanos":     "6000000",
		"output_audio_nanos":    "12000000",
		"input_second_nanos":    "30000",
		"output_second_nanos":   "40000",
	}))
	assertStatus(t, status, http.StatusCreated, raw)
	priceID := mustDecode[audioPriceResp](t, raw).ID
	correctPath := fmt.Sprintf("/admin/model-prices/%d/correct", priceID)

	// 第一次纠错只带原有 4 项：新 5 项必须沿用旧值。
	status, raw = doRequest(t, srv, http.MethodPost, correctPath, token, map[string]any{
		"peak_hours": "{}",
		"base": map[string]any{
			"input_nanos": "0", "output_nanos": "2000000",
			"cache_read_nanos": "0", "cache_write_nanos": "0",
		},
		"rates": []map[string]any{},
	})
	assertStatus(t, status, http.StatusOK, raw)
	corrected := mustDecode[audioPriceCorrectionResp](t, raw)
	got := corrected.Price.Base
	if got.InputCharacterNanos != 10000 || got.InputAudioNanos != 6_000_000 ||
		got.OutputAudioNanos != 12_000_000 || got.InputSecondNanos != 30000 ||
		got.OutputSecondNanos != 40000 || got.OutputNanos != 2_000_000 {
		t.Fatalf("corrected base = %+v, want omitted audio fields preserved", got)
	}
	rawObj := mustDecode[map[string]any](t, raw)
	priceObj, ok := rawObj["price"].(map[string]any)
	if !ok {
		t.Fatalf("price = %#v, want object", rawObj["price"])
	}
	respBase, ok := priceObj["base"].(map[string]any)
	if !ok {
		t.Fatalf("price.base = %#v, want object", priceObj["base"])
	}
	assertRawBaseStrings(t, respBase, map[string]string{
		"input_nanos": "0", "output_nanos": "2000000",
		"cache_read_nanos": "0", "cache_write_nanos": "0",
		"input_character_nanos": "10000", "input_audio_nanos": "6000000",
		"output_audio_nanos": "12000000", "input_second_nanos": "30000",
		"output_second_nanos": "40000",
	})

	snap, err := store.GetProviderModelPriceSnapshot(context.Background(), priceID)
	if err != nil {
		t.Fatalf("get snapshot: %v", err)
	}
	if snap.Price.BaseInputCharacterNanos != 10000 || snap.Price.BaseInputAudioNanos != 6_000_000 ||
		snap.Price.BaseOutputAudioNanos != 12_000_000 || snap.Price.BaseInputSecondNanos != 30000 ||
		snap.Price.BaseOutputSecondNanos != 40000 {
		t.Fatalf("persisted price header = %+v, want audio fields preserved", snap.Price)
	}

	var recs []model.AIModelPriceCorrection
	if err := store.UnscopedDB().Where("price_id = ?", priceID).Order("id ASC").Find(&recs).Error; err != nil {
		t.Fatalf("list correction records: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("correction records = %d, want 1", len(recs))
	}
	for _, key := range audioBaseKeys {
		if !containsJSONKey(recs[0].BeforeJSON, key) || !containsJSONKey(recs[0].AfterJSON, key) {
			t.Fatalf("snapshot JSON missing %s: before=%s after=%s", key, recs[0].BeforeJSON, recs[0].AfterJSON)
		}
	}
	if !strings.Contains(recs[0].AfterJSON, "\"output_audio_nanos\":\"12000000\"") ||
		!strings.Contains(recs[0].BeforeJSON, "\"output_audio_nanos\":\"12000000\"") {
		t.Fatalf("snapshot JSON audio values = before=%s after=%s", recs[0].BeforeJSON, recs[0].AfterJSON)
	}

	auditRows := loadAuditRows(t, store, model.AdminAuditLogFilter{
		Action: "correct", ResourceType: "provider_model_price", ResourceID: priceID,
	})
	if len(auditRows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(auditRows))
	}
	baseChange := auditChangeByField(t, decodeAuditChanges(t, auditRows[0]), "base")
	beforeBase, ok := baseChange["before"].(map[string]any)
	if !ok {
		t.Fatalf("audit before = %#v, want object", baseChange["before"])
	}
	afterBase, ok := baseChange["after"].(map[string]any)
	if !ok {
		t.Fatalf("audit after = %#v, want object", baseChange["after"])
	}
	for _, key := range audioBaseKeys {
		if _, ok := beforeBase[key]; !ok {
			t.Fatalf("audit before missing %s: %#v", key, beforeBase)
		}
		if _, ok := afterBase[key]; !ok {
			t.Fatalf("audit after missing %s: %#v", key, afterBase)
		}
	}
	if afterBase["output_audio_nanos"] != float64(12000000) {
		t.Fatalf("audit after output_audio_nanos = %#v, want 12000000", afterBase["output_audio_nanos"])
	}

	// 第二次纠错显式提供 output_audio_nanos：替换该值，其余省略项继续沿用。
	status, raw = doRequest(t, srv, http.MethodPost, correctPath, token, map[string]any{
		"peak_hours": "{}",
		"base": map[string]any{
			"input_nanos": "0", "output_nanos": "2000000",
			"cache_read_nanos": "0", "cache_write_nanos": "0",
			"output_audio_nanos": "24000000",
		},
		"rates": []map[string]any{},
	})
	assertStatus(t, status, http.StatusOK, raw)
	got2 := mustDecode[audioPriceCorrectionResp](t, raw).Price.Base
	if got2.OutputAudioNanos != 24_000_000 || got2.InputCharacterNanos != 10000 ||
		got2.InputAudioNanos != 6_000_000 || got2.InputSecondNanos != 30000 ||
		got2.OutputSecondNanos != 40000 {
		t.Fatalf("second corrected base = %+v, want output_audio replaced and others inherited", got2)
	}
	if err := store.UnscopedDB().Where("price_id = ?", priceID).Order("id ASC").Find(&recs).Error; err != nil {
		t.Fatalf("list correction records after second: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("correction records = %d, want 2", len(recs))
	}
	if !strings.Contains(recs[1].BeforeJSON, "\"output_audio_nanos\":\"12000000\"") ||
		!strings.Contains(recs[1].AfterJSON, "\"output_audio_nanos\":\"24000000\"") ||
		!strings.Contains(recs[1].AfterJSON, "\"input_character_nanos\":\"10000\"") {
		t.Fatalf("second snapshot JSON = before=%s after=%s", recs[1].BeforeJSON, recs[1].AfterJSON)
	}
	snap2, err := store.GetProviderModelPriceSnapshot(context.Background(), priceID)
	if err != nil {
		t.Fatalf("get snapshot after second: %v", err)
	}
	if snap2.Price.BaseOutputAudioNanos != 24_000_000 || snap2.Price.BaseInputCharacterNanos != 10000 {
		t.Fatalf("persisted price after second = %+v", snap2.Price)
	}
}

// containsJSONKey 判断快照 JSON 文本中是否包含指定键。
func containsJSONKey(raw, key string) bool {
	return strings.Contains(raw, "\""+key+"\"")
}

// TestPriceAudio_GroupCorrectionInheritsOmitted 模型组纠错同样省略继承新字段，避免整组音频价被清零。
func TestPriceAudio_GroupCorrectionInheritsOmitted(t *testing.T) {
	t.Parallel()

	srv, store, _ := newTestBillingServer(t)
	_, token := seedAdmin(t, store)
	c1 := createCredential(t, srv, token, "audio-gc-c1", []map[string]any{headerSecret("api_key", "sk-audio-1")}, nil)
	c2 := createCredential(t, srv, token, "audio-gc-c2", []map[string]any{headerSecret("api_key", "sk-audio-2")}, nil)
	groupBody := createGroupReqForModel("audio-group-correct", []uint{c1.ID, c2.ID})
	groupBody["currency"] = "CNY"
	status, raw := doRequest(t, srv, http.MethodPost, "/admin/provider-model-groups", token, groupBody)
	assertStatus(t, status, http.StatusCreated, raw)
	group := mustDecode[modelGroupResp](t, raw).Models
	if len(group) != 2 {
		t.Fatalf("group models = %+v, want 2", group)
	}
	groupPath := "/admin/provider-model-groups/" + itoa(group[0].ID)

	effective := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	status, raw = doRequest(t, srv, http.MethodPost, groupPath+"/prices", token, map[string]any{
		"effective_at": effective,
		"peak_hours":   "{}",
		"base": audioBaseMap(map[string]any{
			"input_character_nanos": "10000",
			"output_audio_nanos":    "12000000",
		}),
		"rates": []map[string]any{},
	})
	assertStatus(t, status, http.StatusCreated, raw)
	priced := mustDecode[audioGroupResp](t, raw).Models
	if len(priced) != 2 || priced[0].CurrentPrice == nil || priced[1].CurrentPrice == nil {
		t.Fatalf("priced group = %+v", priced)
	}
	priceIDs := []uint{priced[0].CurrentPrice.ID, priced[1].CurrentPrice.ID}

	status, raw = doRequest(t, srv, http.MethodPost, groupPath+"/prices/"+itoa(priceIDs[0])+"/correct", token, map[string]any{
		"peak_hours": "{}",
		"base": map[string]any{
			"input_nanos": "0", "output_nanos": "2000000",
			"cache_read_nanos": "0", "cache_write_nanos": "0",
		},
		"rates": []map[string]any{},
	})
	assertStatus(t, status, http.StatusOK, raw)
	corrected := mustDecode[audioGroupResp](t, raw).Models
	if len(corrected) != 2 {
		t.Fatalf("corrected group = %+v, want 2 models", corrected)
	}
	for _, m := range corrected {
		if m.CurrentPrice == nil || m.CurrentPrice.Base.InputCharacterNanos != 10000 ||
			m.CurrentPrice.Base.OutputAudioNanos != 12_000_000 || m.CurrentPrice.Base.OutputNanos != 2_000_000 {
			t.Fatalf("corrected group model = %+v, want audio fields preserved", m)
		}
	}
	for _, pid := range priceIDs {
		snap, err := store.GetProviderModelPriceSnapshot(context.Background(), pid)
		if err != nil {
			t.Fatalf("get snapshot %d: %v", pid, err)
		}
		if snap.Price.BaseInputCharacterNanos != 10000 || snap.Price.BaseOutputAudioNanos != 12_000_000 {
			t.Fatalf("snapshot %d header = %+v, want audio fields preserved", pid, snap.Price)
		}
	}

	// 未知 priceID 的快照读取失败直接返回 404，不写审计且不改动已保存音频配置。
	auditFilter := model.AdminAuditLogFilter{
		Action: "correct", ResourceType: "provider_model_group_price", ResourceID: group[0].ID,
	}
	auditBefore := loadAuditRows(t, store, auditFilter)
	status, raw = doRequest(t, srv, http.MethodPost, groupPath+"/prices/999999/correct", token, map[string]any{
		"peak_hours": "{}",
		"base":       audioBaseMap(nil),
		"rates":      []map[string]any{},
	})
	assertStatus(t, status, http.StatusNotFound, raw)
	if msg := decodeError(t, raw).Error.Message; !strings.Contains(msg, "price not found") {
		t.Fatalf("unknown price error message = %q, want price not found", msg)
	}
	if auditAfter := loadAuditRows(t, store, auditFilter); len(auditAfter) != len(auditBefore) {
		t.Fatalf("audit rows after unknown price = %d, want %d", len(auditAfter), len(auditBefore))
	}
	for _, pid := range priceIDs {
		snap, err := store.GetProviderModelPriceSnapshot(context.Background(), pid)
		if err != nil {
			t.Fatalf("get snapshot %d after unknown price: %v", pid, err)
		}
		if snap.Price.BaseInputCharacterNanos != 10000 || snap.Price.BaseOutputAudioNanos != 12_000_000 ||
			snap.Price.BaseOutputNanos != 2_000_000 {
			t.Fatalf("snapshot %d header after unknown price = %+v, want unchanged", pid, snap.Price)
		}
	}
}

// TestPriceAudio_CustomPricingZeroBase 自定义计价带非零新基础价返回模型层一致错误。
func TestPriceAudio_CustomPricingZeroBase(t *testing.T) {
	t.Parallel()

	srv, _, token := newAdminServer(t)
	resp := postCustomModel(t, srv, token, "m-audio-custom", customBaseURL)
	pricesPath := fmt.Sprintf("/admin/provider-models/%d/prices", resp.ID)
	status, raw := doRequest(t, srv, http.MethodPost, pricesPath, token, map[string]any{
		"effective_at":     "2026-11-01T00:00:00Z",
		"pricing_mode":     model.PricingModePerCall,
		"unit_price_nanos": "100",
		"base":             audioBaseMap(map[string]any{"output_audio_nanos": "1"}),
	})
	assertStatus(t, status, http.StatusBadRequest, raw)
	if msg := decodeError(t, raw).Error.Message; !strings.Contains(msg, "base prices must be zero for custom pricing") {
		t.Fatalf("error message = %q, want base prices must be zero for custom pricing", msg)
	}
}
