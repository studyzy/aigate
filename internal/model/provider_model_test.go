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

package model_test

import (
	"reflect"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

// TestProviderModelTableName 钉住合并后单表的表名：GORM 默认按类型名复数化会得到另一个
// 名字，但显式 TableName 才是契约（sql/init.sql 与裸 SQL 都按它写）。
func TestProviderModelTableName(t *testing.T) {
	t.Parallel()

	if got := (model.AIModel{}).TableName(); got != "ai_model" {
		t.Fatalf("AIModel.TableName() = %q, want ai_model", got)
	}
}

// TestProviderModelHasNoSecretColumns 断言上游模型实体不再携带密钥类字段。
//
// 模型自带的 api_key 与「按上游自备密钥」开关在双通道删除后已无读写者：上游密钥只经
// credential_id 实时解析。两个字段与 sql/init.sql 的同名列必须一起消失，否则会留下列级
// 技术债并让「模型行不保存密钥」这一不变量在 schema 上不成立（列名见
// schema_parity_internal_test.go 的 TestInitSQLRenameIsComplete）。
func TestProviderModelHasNoSecretColumns(t *testing.T) {
	t.Parallel()

	typ := reflect.TypeOf(model.AIModel{})
	for _, gone := range []string{"APIKey", "UserKeyRequired"} {
		if _, ok := typ.FieldByName(gone); ok {
			t.Errorf("ProviderModel still declares the removed field %q", gone)
		}
	}
}

// TestSchemaHasNoLegacyBindingTable 断言旧绑定表实体已不存在：密钥与模型的绑定只剩
// api_key_service_models（可见性）与 ai_model_targets（路由边）。
func TestSchemaHasNoLegacyBindingTable(t *testing.T) {
	t.Parallel()

	_, dsn := newTestStoreAt(t)
	db := openReadDB(t, dsn)
	for _, gone := range []string{"api_key_" + "models", "model_" + "routers"} {
		var n int64
		if err := db.Raw(
			"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?", gone,
		).Scan(&n).Error; err != nil {
			t.Fatalf("read sqlite_master: %v", err)
		}
		if n != 0 {
			t.Errorf("AutoMigrate still creates the removed table %q", gone)
		}
	}
}

func TestJoinEffortLevels(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   []string
		want string
	}{
		{"empty", nil, ""},
		{"sorted by ladder, not input order", []string{"high", "low", "medium"}, "low,medium,high"},
		{"case and spaces normalized", []string{" HIGH ", "Low"}, "low,high"},
		{"none sorts first", []string{"low", "none"}, "none,low"},
		{"blank entries dropped", []string{"", "low", "  "}, "low"},
		{"duplicates collapse", []string{"low", "low"}, "low"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := model.JoinEffortLevels(c.in); got != c.want {
				t.Fatalf("JoinEffortLevels(%v) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestSplitEffortLevels(t *testing.T) {
	t.Parallel()

	if got := model.SplitEffortLevels(""); got == nil || len(got) != 0 {
		t.Fatalf("empty stored value must yield an empty non-nil slice, got %#v", got)
	}
	got := model.SplitEffortLevels("low, medium ,high")
	if len(got) != 3 || got[0] != "low" || got[1] != "medium" || got[2] != "high" {
		t.Fatalf("SplitEffortLevels = %#v", got)
	}
}

func TestValidateEffortLevels(t *testing.T) {
	t.Parallel()

	if msg := model.ValidateEffortLevels([]string{"low", "medium", "high"}); msg != "" {
		t.Fatalf("valid levels rejected: %q", msg)
	}
	if msg := model.ValidateEffortLevels([]string{"LOW"}); msg != "" {
		t.Fatalf("uppercase level must be accepted: %q", msg)
	}
	if msg := model.ValidateEffortLevels(nil); msg != "" {
		t.Fatalf("empty list must be accepted: %q", msg)
	}
	if msg := model.ValidateEffortLevels([]string{"extreme"}); msg == "" {
		t.Fatal("unknown level must be rejected")
	}
	if msg := model.ValidateEffortLevels([]string{"low", "low"}); msg == "" {
		t.Fatal("duplicate level must be rejected")
	}
}

// TestListEnabledUpModelsByProvider 钉住 Files API 供应商选择的数据入口：
// 只返回该供应商启用的 up 行、按 id 升序，供应商名大小写不敏感，无行时返回空切片。
func TestListEnabledUpModelsByProvider(t *testing.T) {
	store := newTestStore(t)
	ctx := testCtx()

	// 同供应商的禁用 up 行、down 行，以及其他供应商的 up 行都不得混入结果。
	first := newTestProviderModel("files-a")
	first.Provider = "openai"
	if err := store.CreateProviderModel(ctx, first); err != nil {
		t.Fatalf("create first enabled openai up: %v", err)
	}
	disabled := newTestProviderModel("files-disabled")
	disabled.Provider = "openai"
	disabled.Enabled = false
	if err := store.CreateProviderModel(ctx, disabled); err != nil {
		t.Fatalf("create disabled openai up: %v", err)
	}
	second := newTestProviderModel("files-b")
	second.Provider = "openai"
	if err := store.CreateProviderModel(ctx, second); err != nil {
		t.Fatalf("create second enabled openai up: %v", err)
	}
	down := &model.AIModel{
		Name: "openai/down", Provider: "openai", Enabled: true,
		RoutingStrategy: "decision", RoutingStrategyArgs: "{}",
	}
	if err := store.CreateServiceModel(ctx, down); err != nil {
		t.Fatalf("create openai down: %v", err)
	}
	other := newTestProviderModel("files-other")
	other.Provider = "other"
	if err := store.CreateProviderModel(ctx, other); err != nil {
		t.Fatalf("create other provider up: %v", err)
	}
	want := []uint{first.ID, second.ID}

	list := func(provider string) []model.AIModel {
		t.Helper()
		got, err := store.ListEnabledUpModelsByProvider(ctx, provider)
		if err != nil {
			t.Fatalf("ListEnabledUpModelsByProvider(%q): %v", provider, err)
		}
		return got
	}
	got := list("openai")
	if len(got) != len(want) {
		t.Fatalf("openai rows = %d, want %d (%+v)", len(got), len(want), got)
	}
	for i, m := range got {
		if m.ID != want[i] || !m.IsUp() || !m.Enabled || m.Provider != "openai" {
			t.Errorf("row %d = %+v, want enabled up row %d of openai", i, m, want[i])
		}
	}
	mixed := list("OpenAI")
	if len(mixed) != len(got) {
		t.Fatalf("OpenAI rows = %d, want %d", len(mixed), len(got))
	}
	for i := range mixed {
		if mixed[i].ID != got[i].ID {
			t.Errorf("OpenAI row %d = %d, want %d", i, mixed[i].ID, got[i].ID)
		}
	}
	missing := list("missing")
	if missing == nil || len(missing) != 0 {
		t.Fatalf("missing rows = %#v, want empty non-nil slice", missing)
	}
}
