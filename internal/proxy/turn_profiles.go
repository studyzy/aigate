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

package proxy

// 本文件是轮次判定的声明表：已知客户端的匹配条件、元数据层、会话/父会话/轮次 ID 来源、
// 辅助请求条件与用户消息过滤规则全部以数据表达；判定引擎在 turn_infer.go，表内不出现
// 按 Agent 分流的命令式分支。表外客户端使用通用规则（profile 为 nil）。

// messageScope 是用户消息规则的生效粒度：整条消息或逐文本块。
type messageScope int

const (
	scopeMessage messageScope = iota
	scopeBlock
)

// prefixKeep 表达「以 prefix 开头且包含 contains」的匹配规则。
type prefixKeep struct {
	prefix   string
	contains string
}

// prefixWithin 表达「以 prefix 开头，且余下文本中 contains 的起始下标不超过 maxOffset」的匹配规则。
type prefixWithin struct {
	prefix    string
	contains  string
	maxOffset int
}

// tagPair 是一对需要整体剥离的开闭标签。
type tagPair struct {
	open  string
	close string
}

// carriedContextRule 描述承接上下文消息的尾部提取：以 prefix 开头时，取最后出现的 endPrefix
// 之后第一个 closing 字节之后的内容作为真实提问。
type carriedContextRule struct {
	prefix    string
	endPrefix string
	closing   byte
}

// headerPrefix 是「请求头值以某前缀开头」的匹配条件。
type headerPrefix struct {
	header string
	prefix string
}

// bodyStringMatch 是「请求体 JSON 路径值为字符串且非空」的匹配条件；prefix 非空时要求前缀匹配。
type bodyStringMatch struct {
	path   []string
	prefix string // 为空表示 Trim 后非空即可
}

// metaLayerKind 是元数据记录层的形态。
type metaLayerKind int

const (
	metaLayerBodyObject metaLayerKind = iota
	metaLayerHeaderJSON
	metaLayerBodyStringJSON
)

// metaLayer 描述一层元数据来源：请求体对象、请求头 JSON 或请求体路径上的 JSON 字符串/对象。
type metaLayer struct {
	kind   metaLayerKind
	header string
	path   []string
}

// idSourceKind 是标识候选来源的形态。
type idSourceKind int

const (
	idSourceBodyString idSourceKind = iota
	idSourceBodyJSONField
	idSourceMetaField
)

// idSource 是一条标识候选来源；whenMeta 非空时仅当合并元数据命中 whenValues 才使用该来源。
type idSource struct {
	kind       idSourceKind
	path       []string
	key        string
	metaName   string
	whenMeta   string
	whenValues []string
}

// auxRules 是辅助请求的额外条件：合并元数据的字段命中取值即整请求按单条处理。
type auxRules struct {
	metaValues map[string][]string
}

// userMessageRules 是计入用户消息的过滤/改写规则。noticePrefixes/noticeContains/
// noticeContainsWithin 任一非空即启用通知模式：命中通知的消息仅在已出现 assistant 且最近
// assistant 带工具调用时丢弃。
type userMessageRules struct {
	scope                 messageScope
	injectedPrefixes      []string
	keepContains          []prefixKeep
	noticePrefixes        []string
	noticeContains        []prefixKeep
	noticeContainsWithin  []prefixWithin
	stripBlocks           []tagPair
	carried               *carriedContextRule
	requestSinglePrefixes []string
}

// clientProfile 是一个已知客户端的声明式规则集合；name 仅用于测试与调试。
type clientProfile struct {
	name        string
	match       profileMatch
	meta        []metaLayer
	bodySession []idSource
	bodyParent  []idSource
	turnID      []idSource
	aux         auxRules
	user        userMessageRules
}

// profileMatch 是 profile 匹配条件：任一非空条件命中即匹配。
type profileMatch struct {
	uaTokens       []string
	headerPrefixes []headerPrefix
	headerPresent  []string
	bodyStrings    []bodyStringMatch
}

// 以下前缀列表从旧的分支实现原样迁出，由声明表与全局辅助表复用。

// ompInjectedUserPrefixes 列出 omp 以 user 角色渲染、但不属于真人提问的消息前缀：内联工具
// 输出（各 dialect 的 result opener）、工具调用失败反馈、合成续跑、侧信道与压缩包装文本。
// `<system-reminder>` 块已由 humanText 剥离；`<system-notice>` 需区分用户插话。
var ompInjectedUserPrefixes = []string{
	// DeepSeek 内联工具结果/回答标记（omp 可能在其 `<` 后插入零宽空格）。
	"\x3c\uff5ctool\u2581output\u2581begin\uff5c\x3e",
	"\x3c\u200b\uff5ctool\u2581output\u2581begin\uff5c\x3e",
	"\x3c\uff5canswer\uff5c\x3e",
	"\x3c\u200b\uff5canswer\uff5c\x3e",
	// 其余 dialect 的结果标记。
	"<tool_response>",
	"<|tool_response>",
	"<function_results>",
	"<|im_system|>",
	"<|start|>functions.",
	"```tool_outputs",
	// omp 的工具协议失败反馈与注入/辅助标记。
	"Tool call failed:",
	"<system-injection>",
	"<title-request>",
	"<recap>",
	"<composer-prediction>",
	"<progress-check>",
	"Resume the user's latest intent.",
	"Active goal token budget reached.",
	"Continue active goal.",
	"<!-- Hidden continuation steer.",
	"Take this /btw side conversation into account:",
	"Ran `",
	"Ran Python:",
	"Images attached to ",
	"Prior model work/tool state available.",
	"Branch-return summary:",
	"Context replaced. The <handoff>",
	"Previous snapcompact archive source text:",
}

// claudeAuxiliarySystemPrefixes 列出 Claude Code 内部辅助请求的系统提示起始句（标题生成、
// 安全监控与对话摘要）；这些请求不并入用户轮次。
var claudeAuxiliarySystemPrefixes = []string{
	"You are naming a coding session",
	"You are a security monitor for autonomous AI coding agents.",
	"You are a helpful AI assistant tasked with summarizing conversations.",
}

// claudeInjectedUserPrefixes 列出 Claude Code 渲染在 user 角色、但不属于真人提问的消息前缀：
// 本地斜杠命令及其输出、命令提示、旧版本地命令 caveat、transcript 包装、工具加载提示等。
var claudeInjectedUserPrefixes = []string{
	"<local-command-caveat>",
	"<local-command-stdout>",
	"<local-command-stderr>",
	"<command-name>",
	"<command-message>",
	"<command-args>",
	"<command-stdout>",
	"<command-stderr>",
	"<transcript>",
	"</transcript>",
	"<user-prompt-submit-hook>",
	"<bash-stdout>",
	"<bash-stderr>",
	"Caveat: The messages below were generated by the user while running local commands.",
	"Tool loaded.",
}

// piPriorContextPrefix 是 Pi 承接上一 Agent 对话时注入的上下文消息起始前缀。
const piPriorContextPrefix = "[Conversation context carried over from an earlier agent in this chat."

// piPriorContextEndPrefix 是承接上下文结束标记的起始部分，标记后的内容才是本次用户真实提问。
const piPriorContextEndPrefix = "[End of prior conversation context. Respond to the user"

// piInjectedUserPrefixes 列出 pi 渲染在 user 角色、但不属于真人提问的注入上下文前缀
// （Hindsight / 记忆页、技能上下文与运行时快照等）。
var piInjectedUserPrefixes = []string{
	"<system-reminder>",
	"<skill_content",
	"<hindsight_",
	"<wenyuan_",
	"Current runtime context. This snapshot supersedes earlier runtime-context snapshots.",
	"Time sampled while preparing turn ",
	"[Conversation context carried over from an earlier agent in this chat.",
}

// piAuxiliarySystemPrefixes 列出 pi 内部辅助请求的系统提示起始句（下一条指令预测与上下文摘要）；
// 这些请求不并入用户轮次。
var piAuxiliarySystemPrefixes = []string{
	"You predict the user's single most logical next instruction to a coding agent",
	"You are a context summarization assistant.",
}

// kiloInjectedUserPrefixes 列出 Kilo Code 以 user 角色注入、但不属于真人提问的消息前缀：
// 达到最大步数后的强制收尾提示与后台任务工具输出后的续跑提示。
var kiloInjectedUserPrefixes = []string{
	"CRITICAL - MAXIMUM STEPS REACHED",
	"Summarize the task tool output above and continue with your task.",
}

// kiloAuxiliarySystemPrefixes 列出 Kilo Code 内部辅助请求的系统提示起始句（会话标题、上下文
// 压缩与摘要）；这些请求不并入用户轮次。
var kiloAuxiliarySystemPrefixes = []string{
	"You are a title generator.",
	"You are a context summarization agent.",
	"Summarize what was done in this conversation.",
}

// codexInjectedUserPrefixes 列出 Codex 渲染在 user 角色、但不属于真人提问的上下文片段起始标记
// （口径对齐 Codex contextual user fragment 标签）。
var codexInjectedUserPrefixes = []string{
	"# AGENTS.md instructions",
	"<INSTRUCTIONS>",
	"<user_instructions>",
	"<environment_context>",
	"<turn_aborted>",
	"<user_shell_command>",
	"<subagent_notification>",
	"<codex_internal_context>",
}

// dshUserContextPrefixes 列出 DSH 注入的上下文消息前缀（system-reminder 块外的其余形态）。
var dshUserContextPrefixes = []string{
	"<skill_content",
	"<hindsight_",
	"<wenyuan_",
	"Current runtime context. This snapshot supersedes earlier runtime-context snapshots.",
	"Time sampled while preparing turn ",
}

// dshUserNoticePrefixes 列出 DSH 注入的通知/代理消息前缀：非真人来源，但在模型最终回复之后
// 出现时可以开启新轮。
var dshUserNoticePrefixes = []string{
	"Background subagent ",
	"background job ",
	"The working directory changed from ",
	"This is an automatically generated checkpoint condensing an earlier span of the conversation",
	"[model changed: ",
	"The user changed the approval policy from ",
	"The approval policy changed from ",
	"You are repeating the exact same tool call with identical arguments.",
	"The Harness was restarted while you were working in this session. The user wants you to continue ",
	"<goal_round>",
	"Team message from ",
}

// dshUserAuxiliaryPrefixes 列出 DSH 辅助模型请求的指令前缀：不属用户提问；会话标题、修复
// 摘要等无对话历史的请求不归轮。
var dshUserAuxiliaryPrefixes = []string{
	"Write a Timeline report for ",
	"Repair the draft to meet the format and writing rules.",
	"Generate the session title from this JSON array of human messages:",
}

// dshCompactionInstructionPrefix 是 DSH 压缩摘要请求的最后一条用户指令；压缩请求按单条处理。
const dshCompactionInstructionPrefix = "You are performing a CONTEXT CHECKPOINT COMPACTION."

// globalAuxiliarySystemPrefixes 是去重合并后的全局辅助系统提示词前缀：对所有 chat 请求生效
// （不再要求先匹配 profile）。
var globalAuxiliarySystemPrefixes = mergeUniqueStrings(
	claudeAuxiliarySystemPrefixes,
	piAuxiliarySystemPrefixes,
	kiloAuxiliarySystemPrefixes,
)

// mergeUniqueStrings 按首次出现顺序合并多个字符串切片并去重。
func mergeUniqueStrings(lists ...[]string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, list := range lists {
		for _, s := range list {
			if seen[s] {
				continue
			}
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// clientProfiles 是有序声明表：按表顺序匹配，首个命中生效；未命中走通用规则（nil）。
var clientProfiles = []clientProfile{
	{
		name: "codex",
		match: profileMatch{
			uaTokens: []string{"codex"},
			headerPrefixes: []headerPrefix{
				{header: "originator", prefix: "codex"},
			},
			headerPresent: []string{"x-codex-turn-metadata"},
			bodyStrings: []bodyStringMatch{
				{path: []string{"client_metadata", "originator"}, prefix: "codex"},
				{path: []string{"client_metadata", "x-codex-turn-metadata"}},
			},
		},
		meta: []metaLayer{
			{kind: metaLayerBodyObject, path: []string{"client_metadata"}},
			{kind: metaLayerHeaderJSON, header: "x-codex-turn-metadata"},
			{kind: metaLayerBodyStringJSON, path: []string{"client_metadata", "x-codex-turn-metadata"}},
		},
		bodySession: []idSource{
			{kind: idSourceMetaField, metaName: "thread_id"},
			{kind: idSourceMetaField, metaName: "session_id"},
			{kind: idSourceBodyString, path: []string{"prompt_cache_key"}},
		},
		bodyParent: []idSource{
			{kind: idSourceMetaField, metaName: "parent_thread_id"},
			{kind: idSourceMetaField, metaName: "parent_session_id"},
			{
				kind:       idSourceMetaField,
				metaName:   "session_id",
				whenMeta:   "thread_source",
				whenValues: []string{"subagent"},
			},
		},
		turnID: []idSource{
			{kind: idSourceMetaField, metaName: "turn_id"},
		},
		aux: auxRules{metaValues: map[string][]string{
			"request_kind":  {"prewarm", "compaction", "memory"},
			"thread_source": {"thread_title", "memory_consolidation"},
			"turn_trigger":  {"thread_title", "memory_consolidation"},
		}},
		user: userMessageRules{
			scope:            scopeMessage,
			injectedPrefixes: codexInjectedUserPrefixes,
		},
	},
	{
		name: "omp",
		match: profileMatch{
			uaTokens: []string{"omp"},
		},
		bodySession: []idSource{
			{kind: idSourceBodyString, path: []string{"prompt_cache_key"}},
		},
		user: userMessageRules{
			scope:            scopeMessage,
			injectedPrefixes: ompInjectedUserPrefixes,
			keepContains: []prefixKeep{
				{prefix: "<system-notice>", contains: "User interjection during work:"},
			},
		},
	},
	{
		name: "dsh",
		match: profileMatch{
			uaTokens: []string{"deepseek-harness", "dsh"},
		},
		bodySession: []idSource{
			{kind: idSourceBodyString, path: []string{"prompt_cache_key"}},
		},
		user: userMessageRules{
			scope: scopeMessage,
			injectedPrefixes: append(
				append([]string{}, dshUserContextPrefixes...),
				dshUserAuxiliaryPrefixes...,
			),
			noticePrefixes: dshUserNoticePrefixes,
			noticeContains: []prefixKeep{
				{prefix: "The working directory ", contains: " is unavailable. The working directory is now "},
			},
			noticeContainsWithin: []prefixWithin{
				{prefix: "Agent ", contains: " sent a message: ", maxOffset: 128},
				{prefix: "Session ", contains: " sent a message: ", maxOffset: 128},
			},
			requestSinglePrefixes: []string{dshCompactionInstructionPrefix},
		},
	},
	{
		name: "claude-cli",
		match: profileMatch{
			uaTokens: []string{"claude-cli"},
		},
		bodySession: []idSource{
			{kind: idSourceBodyJSONField, path: []string{"metadata", "user_id"}, key: "session_id"},
			{kind: idSourceBodyString, path: []string{"metadata", "session_id"}},
			{kind: idSourceBodyString, path: []string{"prompt_cache_key"}},
		},
		user: userMessageRules{
			scope:            scopeBlock,
			injectedPrefixes: claudeInjectedUserPrefixes,
		},
	},
	{
		name: "pi",
		match: profileMatch{
			uaTokens: []string{"pi"},
		},
		bodySession: []idSource{
			{kind: idSourceBodyString, path: []string{"prompt_cache_key"}},
		},
		user: userMessageRules{
			scope:            scopeMessage,
			injectedPrefixes: piInjectedUserPrefixes,
			carried: &carriedContextRule{
				prefix:    piPriorContextPrefix,
				endPrefix: piPriorContextEndPrefix,
				closing:   ']',
			},
		},
	},
	{
		name: "kilo-code",
		match: profileMatch{
			uaTokens: []string{"kilo-code"},
		},
		bodySession: []idSource{
			{kind: idSourceBodyString, path: []string{"prompt_cache_key"}},
		},
		user: userMessageRules{
			scope: scopeBlock,
			stripBlocks: []tagPair{
				{open: "<environment_details>", close: "</environment_details>"},
			},
			injectedPrefixes: kiloInjectedUserPrefixes,
		},
	},
}
