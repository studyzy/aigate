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

package agentua_test

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/agentua"
)

func pngDataURI(extra int) string {
	raw := append([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, make([]byte, extra)...)
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)
}

func TestValidateProfiles(t *testing.T) {
	if agentua.MaxAgentProfiles != 200 {
		t.Errorf("MaxAgentProfiles = %d, want 200", agentua.MaxAgentProfiles)
	}

	valid := []struct {
		name  string
		items []agentua.Profile
	}{
		{"empty slice", []agentua.Profile{}},
		{"builtin icon", []agentua.Profile{{Name: "openclaw", Icon: "builtin:claude-code"}}},
		{"png icon", []agentua.Profile{{Name: "hermes", Icon: pngDataURI(100)}}},
		{"empty icon allowed", []agentua.Profile{{Name: "hermes", Icon: ""}}},
		{"max 200 items", func() []agentua.Profile {
			out := make([]agentua.Profile, agentua.MaxAgentProfiles)
			for i := range out {
				out[i] = agentua.Profile{Name: fmt.Sprintf("agent-%d", i)}
			}
			return out
		}()},
	}
	for _, tc := range valid {
		t.Run("valid_"+tc.name, func(t *testing.T) {
			if err := agentua.ValidateProfiles(tc.items); err != nil {
				t.Errorf("ValidateProfiles(%s) error = %v, want nil", tc.name, err)
			}
		})
	}

	tooMany := make([]agentua.Profile, agentua.MaxAgentProfiles+1)
	for i := range tooMany {
		tooMany[i] = agentua.Profile{Name: fmt.Sprintf("agent-%d", i)}
	}

	invalid := []struct {
		name  string
		items []agentua.Profile
	}{
		{"empty name", []agentua.Profile{{Name: "", Icon: ""}}},
		{"uppercase name", []agentua.Profile{{Name: "OpenClaw", Icon: ""}}},
		{"space in name", []agentua.Profile{{Name: "my agent", Icon: ""}}},
		{"duplicate name", []agentua.Profile{{Name: "openclaw"}, {Name: "openclaw"}}},
		{"201 items", tooMany},
		{"https icon", []agentua.Profile{{Name: "openclaw", Icon: "https://example.com/a.png"}}},
		{"svg data uri", []agentua.Profile{{Name: "openclaw", Icon: "data:image/svg+xml;base64,PHN2Zz48L3N2Zz4="}}},
		{"non png magic", []agentua.Profile{{Name: "openclaw", Icon: "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("not-a-png-content"))}}},
		{"invalid base64", []agentua.Profile{{Name: "openclaw", Icon: "data:image/png;base64,!!!not-base64!!!"}}},
		{"too short png", []agentua.Profile{{Name: "openclaw", Icon: "data:image/png;base64,AAAA"}}},
		{"oversize png decoded", []agentua.Profile{{Name: "openclaw", Icon: pngDataURI(33 * 1024)}}},
		{"builtin bad chars", []agentua.Profile{{Name: "openclaw", Icon: "builtin:Bad_Key"}}},
		{"builtin empty suffix", []agentua.Profile{{Name: "openclaw", Icon: "builtin:"}}},
		{"builtin long suffix", []agentua.Profile{{Name: "openclaw", Icon: "builtin:" + strings.Repeat("a", 41)}}},
	}
	for _, tc := range invalid {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			err := agentua.ValidateProfiles(tc.items)
			if err == nil {
				t.Fatalf("ValidateProfiles(%s) expected error, got nil", tc.name)
			}
			if !strings.HasPrefix(err.Error(), "agent_profiles") {
				t.Errorf("error %q must start with agent_profiles", err.Error())
			}
		})
	}
}

func TestDecodeProfiles(t *testing.T) {
	t.Run("valid array", func(t *testing.T) {
		items, err := agentua.DecodeProfiles([]byte(`[{"name":"openclaw","icon":"builtin:claude-code"},{"name":"hermes","icon":""}]`))
		if err != nil {
			t.Fatalf("DecodeProfiles error = %v", err)
		}
		if len(items) != 2 || items[0].Name != "openclaw" || items[0].Icon != "builtin:claude-code" || items[1].Icon != "" {
			t.Errorf("unexpected items: %+v", items)
		}
	})

	t.Run("empty array", func(t *testing.T) {
		items, err := agentua.DecodeProfiles([]byte(`[]`))
		if err != nil {
			t.Fatalf("DecodeProfiles([]) error = %v", err)
		}
		if len(items) != 0 {
			t.Errorf("len(items) = %d, want 0", len(items))
		}
	})

	badInputs := []string{
		`{}`,
		`null`,
		`""`,
		`[`,
		`[{"name":"openclaw","icon":"","extra":1}]`,
		`[{"name":"OpenClaw","icon":""}]`,
		`[{"name":"openclaw","icon":"https://example.com/a.png"}]`,
	}
	for _, in := range badInputs {
		_, err := agentua.DecodeProfiles([]byte(in))
		if err == nil {
			t.Errorf("DecodeProfiles(%s) expected error, got nil", in)
			continue
		}
		if !strings.HasPrefix(err.Error(), "agent_profiles") {
			t.Errorf("DecodeProfiles(%s) error %q must start with agent_profiles", in, err.Error())
		}
	}
}

func TestDecodeProfilesIconRequired(t *testing.T) {
	t.Run("explicit empty icon allowed", func(t *testing.T) {
		items, err := agentua.DecodeProfiles([]byte(`[{"name":"openclaw","icon":""}]`))
		if err != nil {
			t.Fatalf("DecodeProfiles error = %v, want nil", err)
		}
		if len(items) != 1 || items[0].Name != "openclaw" || items[0].Icon != "" {
			t.Fatalf("unexpected items: %+v", items)
		}
	})

	badInputs := []string{
		`[{"name":"a"}]`,
		`[{"name":"openclaw","icon":null}]`,
		`[{"name":"openclaw","icon":123}]`,
		`[{"name":"openclaw","icon":true}]`,
		`[123]`,
		`[null]`,
		`["openclaw"]`,
	}
	for _, in := range badInputs {
		_, err := agentua.DecodeProfiles([]byte(in))
		if err == nil {
			t.Errorf("DecodeProfiles(%s) expected error, got nil", in)
			continue
		}
		if !strings.HasPrefix(err.Error(), "agent_profiles") {
			t.Errorf("DecodeProfiles(%s) error %q must start with agent_profiles", in, err.Error())
		}
	}
}
