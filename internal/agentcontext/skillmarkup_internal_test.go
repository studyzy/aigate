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

package agentcontext

import "testing"

func TestStripSkillMarkup(t *testing.T) {
	disabled := map[string]struct{}{"alpha": {}}
	cases := []struct {
		name     string
		text     string
		disabled map[string]struct{}
		want     string
		changed  bool
	}{
		{
			name:     "removes matching directory entry line",
			text:     "<available_skills>\n- `alpha`: desc alpha\n- `beta`: desc beta\n</available_skills>",
			disabled: disabled,
			want:     "<available_skills>\n- `beta`: desc beta\n</available_skills>",
			changed:  true,
		},
		{
			name:     "removes matching skill element",
			text:     "<available_skills>\n<skill><name>alpha</name><location>/x</location></skill>\n<skill><name>beta</name><location>/y</location></skill>\n</available_skills>",
			disabled: disabled,
			want:     "<available_skills>\n<skill><name>beta</name><location>/y</location></skill>\n</available_skills>",
			changed:  true,
		},
		{
			name:     "removes matching skill content block",
			text:     "intro\n<skill_content name=\"alpha\">secret</skill_content>\n<skill_content name=\"beta\">keep</skill_content>\n",
			disabled: disabled,
			want:     "intro\n<skill_content name=\"beta\">keep</skill_content>\n",
			changed:  true,
		},
		{
			name:     "keeps unclosed skill content block",
			text:     "<skill_content name=\"alpha\">secret",
			disabled: disabled,
			want:     "<skill_content name=\"alpha\">secret",
			changed:  false,
		},
		{
			name:     "removes indented multiline skill content block",
			text:     "before\n  <skill_content name=\"alpha\">\n  secret\n  </skill_content>\n  <skill_content name=\"beta\">\n  keep\n  </skill_content>\nafter\n",
			disabled: disabled,
			want:     "before\n  <skill_content name=\"beta\">\n  keep\n  </skill_content>\nafter\n",
			changed:  true,
		},
		{
			name:     "keeps entries outside available skills block",
			text:     "- `alpha`: desc alpha\nplain mention alpha",
			disabled: disabled,
			want:     "- `alpha`: desc alpha\nplain mention alpha",
			changed:  false,
		},
		{
			name:     "keeps unclosed available skills block",
			text:     "<available_skills>\n- `alpha`: desc alpha\n",
			disabled: disabled,
			want:     "<available_skills>\n- `alpha`: desc alpha\n",
			changed:  false,
		},
		{
			name:     "matches disabled name exactly",
			text:     "<available_skills>\n- `Alpha`: desc alpha\n</available_skills>",
			disabled: disabled,
			want:     "<available_skills>\n- `Alpha`: desc alpha\n</available_skills>",
			changed:  false,
		},
		{
			name:     "keeps markup when nothing disabled",
			text:     "<available_skills>\n- `alpha`: desc alpha\n</available_skills>\n<skill_content name=\"alpha\">secret</skill_content>",
			disabled: map[string]struct{}{},
			want:     "<available_skills>\n- `alpha`: desc alpha\n</available_skills>\n<skill_content name=\"alpha\">secret</skill_content>",
			changed:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := stripSkillMarkup(tc.text, tc.disabled)
			if got != tc.want || changed != tc.changed {
				t.Fatalf("stripSkillMarkup() = (%q, %v), want (%q, %v)", got, changed, tc.want, tc.changed)
			}
		})
	}
}
