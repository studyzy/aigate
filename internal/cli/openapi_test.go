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

package cli_test

import (
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/version"
)

// openapiOp 是 docs/openapi.yaml 里的一个端点操作：方法 + 路径模板。
type openapiOp struct {
	method string
	path   string
}

// openapiAdminOpRe 抽取 openapi 路径块下的方法行（4 空格缩进）。
var (
	openapiPathRe = regexp.MustCompile(`^  (/\S+):\s*$`)
	openapiOpRe   = regexp.MustCompile(`^    (get|post|put|delete|patch):\s*$`)
)

// parseOpenAPIConsoleOps 读取 docs/openapi.yaml，返回 CLI 应覆盖的控制面操作：
// 管理面 /admin/*、用户面 /api/user/*，以及 /healthz、/version、/metrics。数据面 /v1/* 与
// 数据面 MCP 入口（/mcp*）不封装为 aigatectl 命令。
func parseOpenAPIConsoleOps(t *testing.T) []openapiOp {
	t.Helper()
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读 docs/openapi.yaml 失败: %v", err)
	}
	var ops []openapiOp
	cur := ""
	for _, line := range strings.Split(string(data), "\n") {
		if m := openapiPathRe.FindStringSubmatch(line); m != nil {
			cur = m[1]
			continue
		}
		m := openapiOpRe.FindStringSubmatch(line)
		if m == nil || cur == "" {
			continue
		}
		if !strings.HasPrefix(cur, "/admin/") && !strings.HasPrefix(cur, "/api/user/") &&
			cur != "/healthz" && cur != "/version" && cur != "/metrics" {
			continue
		}
		ops = append(ops, openapiOp{method: strings.ToUpper(m[1]), path: cur})
	}
	if len(ops) == 0 {
		t.Fatal("docs/openapi.yaml 未解析出任何控制面操作，格式可能已变")
	}
	return ops
}

// opKey 把一次真实请求归一成 (method, 路径模板)：把路径段中的值替换回
// openapi 占位符（{date} / {id} / {target_id} / {price_id}），以便与 openapi 模板比较。
// 段位置上的固定字面量（strategies、kinds、templates 等）保持原样。
func opKey(method, path string) openapiOp {
	segs := strings.Split(path, "/")
	for i, seg := range segs {
		if seg == "" {
			continue
		}
		// 纯数字段一律视为 {id}；日历日期的 {date} 保留；模板路径里的字符串 id
		// （/admin/guardrails/templates/<template>/instantiate）同样归一为 {id}。
		if isDigits(seg) {
			segs[i] = "{id}"
		} else if isDate(seg) {
			segs[i] = "{date}"
		} else if i >= 2 && segs[i-1] == "templates" {
			segs[i] = "{id}"
		}
	}
	return openapiOp{method: method, path: strings.Join(segs, "/")}
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func isDate(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	return isDigits(s[:4]) && isDigits(s[5:7]) && isDigits(s[8:])
}

// normalizeTemplate 把 openapi 路径模板里的占位符统一归一：数字占位符名
// （{id}、{target_id}、{price_id}）统一成 {id}，日期占位符 {date} 保持。
func normalizeTemplate(path string) openapiOp {
	segs := strings.Split(path, "/")
	for i, seg := range segs {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") && seg != "{date}" {
			segs[i] = "{id}"
		}
	}
	return openapiOp{path: strings.Join(segs, "/")}
}

// registryOps 返回 CLI 注册表中的命令对应的归一化 (method, 路径模板) 集合：经
// httptest 记录真实请求得到，避免只查文档而放过实现漏注册。每条命令按 docs 表格
// 的展开规则补 --id / --sub-id / --data。
func registryOps(t *testing.T, rows []docsCommandRow) map[openapiOp]string {
	t.Helper()
	got := map[openapiOp]string{}
	for _, row := range rows {
		args := docsArgs(row)
		srv, ch := newRecordingServer(t, http.StatusOK, []byte(`{"ok":true}`))
		result := runCLI(t, append([]string{"--url", srv.URL}, args...)...)
		if result.code != 0 {
			t.Fatalf("命令 %q 退出码 = %d (stderr=%q)", row.command, result.code, result.stderr)
		}
		rec := recvRecorded(t, ch)
		got[opKey(rec.method, rec.path)] = row.command
	}
	return got
}

// docsArgs 按文档命令与路径模板构造一次真实调用参数：占位符 {date}/{template}
// 用固定字符串，{id}/{target_id}/{price_id} 用正整数值，写方法带空 JSON 请求体。
func docsArgs(row docsCommandRow) []string {
	args := append([]string{}, strings.Fields(row.command)...)
	id, sub := "7", "9"
	switch {
	case strings.Contains(row.path, "{date}"):
		args = append(args, "--id", "2026-10-01")
	case strings.Contains(row.path, "/templates/{id}/"):
		args = append(args, "--id", "baseline-pii-protection")
	case strings.Contains(row.path, "{id}"):
		args = append(args, "--id", id)
	}
	if strings.Contains(row.path, "{target_id}") || strings.Contains(row.path, "{price_id}") ||
		strings.Contains(row.path, "{user_id}") {
		args = append(args, "--sub-id", sub)
	}
	if row.method == http.MethodPost || row.method == http.MethodPut {
		args = append(args, "--data", `{}`)
	}
	return args
}

// TestOpenAPICoverage 是 CLI 与 openapi 的单一事实源断言：docs/openapi.yaml 的
// 每个控制面操作（管理面 + 用户面 + healthz + version + metrics）都必须有且仅有一条命令
// 以相同的 HTTP 方法与路径发出；文档表格声明的命令集合也必须与之一致。
func TestOpenAPICoverage(t *testing.T) {
	ops := parseOpenAPIConsoleOps(t)
	rows := parseDocsCommands(t)
	registry := registryOps(t, rows)

	byOp := map[openapiOp]string{}
	for _, op := range ops {
		norm := normalizeTemplate(op.path)
		byOp[openapiOp{method: op.method, path: norm.path}] = ""
	}
	var missing, unexpected []string
	for op, cmd := range registry {
		if _, ok := byOp[op]; ok {
			byOp[op] = cmd
			continue
		}
		unexpected = append(unexpected, cmd+" -> "+op.method+" "+op.path)
	}
	for op, cmd := range byOp {
		if cmd == "" {
			missing = append(missing, op.method+" "+op.path)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	if len(missing) > 0 {
		t.Errorf("openapi 控制面端点缺少 aigatectl 命令（%d 条）:\n  %s", len(missing), strings.Join(missing, "\n  "))
	}
	if len(unexpected) > 0 {
		t.Errorf("aigatectl 命令指向了 openapi 之外的控制面端点（%d 条）:\n  %s", len(unexpected), strings.Join(unexpected, "\n  "))
	}
}

// TestOpenAPIImportOpenAPICoverage 钉住新增导入端点的契约计数链：
// openapi.yaml 的 2 空格 path 块 + 4 空格 post 必须被解析出恰一条操作（重复的
// path 块会让计数变成 2），
// 命令总表必须有同方法同路径且命令为 `mcp import-openapi` 的一行，
// info.version 仍等于 version.Version（本次不递增版本号）。
func TestOpenAPIImportOpenAPICoverage(t *testing.T) {
	const path = "/admin/mcp/servers/import-openapi"
	ops := 0
	for _, op := range parseOpenAPIConsoleOps(t) {
		if op.method == http.MethodPost && op.path == path {
			ops++
		}
	}
	if ops != 1 {
		t.Errorf("docs/openapi.yaml 中 %s %s 操作数 = %d, 期望恰 1 条", http.MethodPost, path, ops)
	}
	rows := 0
	for _, row := range parseDocsCommands(t) {
		if row.method != http.MethodPost || row.path != path {
			continue
		}
		rows++
		if row.command != "mcp import-openapi" {
			t.Errorf("导入端点的文档命令 = %q, 期望 %q", row.command, "mcp import-openapi")
		}
		if got := len(strings.Fields(row.command)); got < 1 || got > 3 {
			t.Errorf("文档命令 %q 的 token 数 = %d, 期望 1..3", row.command, got)
		}
	}
	if rows != 1 {
		t.Errorf("命令总表中导入端点的行数 = %d, 期望 1", rows)
	}
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读 docs/openapi.yaml 失败: %v", err)
	}
	if !strings.Contains(string(data), "\n  version: "+version.Version+"\n") {
		t.Errorf("docs/openapi.yaml 的 info.version 未与 version.Version=%q 同步", version.Version)
	}
}

// TestOpenAPIImageContract 是生图契约的轻量断言：`/v1/images/generations` 的
// 数据面 path 块存在、每一处协议枚举都含全部 11 种协议（含 `openai-images`）、
// `/v1/models` 的 `mode` 枚举含 `image`，且 `info.version` 与网关版本号一致。
// 只按缩进解析 YAML 片段（不引入解析依赖），断言的是枚举集合本身而不是某一行号。
func TestOpenAPIImageContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读 docs/openapi.yaml 失败: %v", err)
	}
	content := string(data)

	// ① 数据面 path 块存在（缩进 2 空格，同 /v1/embeddings 等数据面路径）。
	if !strings.Contains(content, "\n  /v1/images/generations:\n") {
		t.Error("docs/openapi.yaml 缺少数据面 path 块 /v1/images/generations")
	}
	if !strings.Contains(content, "\n  /v1/images/edits:\n") {
		t.Error("docs/openapi.yaml 缺少数据面 path 块 /v1/images/edits")
	}

	// ② 协议枚举（`protocol_types:` 的 items enum、discover 的单值 `model_type:`）
	// 都含全部 11 种协议。现有 6 处 protocol_types + 1 处 model_type。
	lines := strings.Split(content, "\n")
	checkProtocolEnums(t, lines, protocolEnumCount{protocolTypes: 6, modelTypes: 1})

	// ③ /v1/models 的 mode 枚举必须含 image。
	modeEnum := ""
	for _, line := range lines {
		if !strings.HasPrefix(line, "                enum: [chat, embedding, decisions") {
			continue
		}
		modeEnum = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "enum:"))
		break
	}
	if modeEnum == "" {
		t.Fatal("docs/openapi.yaml 未找到 mode 枚举（enum: [chat, embedding, decisions…]）")
	}
	if !yamlEnumContains(modeEnum, "image") {
		t.Errorf("mode 枚举缺少 image: %q", modeEnum)
	}

	// ④ info.version 与网关版本号同步。
	if !strings.Contains(content, "\n  version: "+version.Version+"\n") {
		t.Errorf("docs/openapi.yaml 的 info.version 未与 version.Version=%q 同步", version.Version)
	}
}

// TestOpenAPIRerankContract 钉住重排契约：/v1/rerank 数据面 path 存在、
// 所有协议枚举含 cohere-rerank、所有内部模型 mode 枚举含 rerank，而
// /admin/provider-models/discover 的“上游声明 mode”枚举保持不变。
func TestOpenAPIRerankContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读 docs/openapi.yaml 失败: %v", err)
	}
	content := string(data)

	if !strings.Contains(content, "\n  /v1/rerank:\n") {
		t.Error("docs/openapi.yaml 缺少数据面 path 块 /v1/rerank")
	}

	lines := strings.Split(content, "\n")
	checkProtocolEnums(t, lines, protocolEnumCount{protocolTypes: 6, modelTypes: 1})

	// 四处 mode 枚举：/v1/models、上游模型响应、服务模型响应必须含 rerank；
	// 发现接口的“上游声明 mode”必须仍只有 chat/embedding/decisions。
	withRerank := 0
	withoutRerank := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "enum: [chat, embedding, decisions") {
			continue
		}
		if yamlEnumContains(trimmed, "rerank") {
			withRerank++
		} else {
			withoutRerank++
		}
	}
	if withRerank != 3 || withoutRerank != 1 {
		t.Fatalf("mode 枚举 rerank 统计 = 含 %d / 不含 %d, 期望 含 3 / 不含 1（发现接口保持原枚举）", withRerank, withoutRerank)
	}

	if !strings.Contains(content, "\n  version: "+version.Version+"\n") {
		t.Errorf("docs/openapi.yaml 的 info.version 未与 version.Version=%q 同步", version.Version)
	}
}

// TestOpenAPIBatchesContract 钉住批处理 API 的规格链：3 个规范 path 块共 4 个操作
// （/v1/batches 的 post/get、/{batch_id} 的 get、/{batch_id}/cancel 的 post），
// 每个操作都带 tags: [data-plane] 与 bearerAuth、200/400/401/502 响应，
// 带路径模板的 path 块声明必填 batch_id 路径参数，且描述覆盖三套前缀别名、
// 选路/协议守卫与边界口径。只按缩进解析 YAML 片段（不引入解析依赖），
// 与 TestOpenAPIImageContract 同风格。
func TestOpenAPIBatchesContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读 docs/openapi.yaml 失败: %v", err)
	}
	lines := strings.Split(string(data), "\n")

	// 按缩进切出 path 块（2 空格）与操作块（4 空格方法行）；
	// 路径级 parameters: 归入 path 块，方法行之后的归入该操作块。
	pathBlocks := map[string][]string{}
	opBlocks := map[string][]string{}
	curPath, curOp := "", ""
	for _, line := range lines {
		if line != "" && !strings.HasPrefix(line, " ") {
			curPath, curOp = "", ""
			continue
		}
		if m := openapiPathRe.FindStringSubmatch(line); m != nil {
			curPath, curOp = m[1], ""
			pathBlocks[curPath] = nil
			continue
		}
		if curPath == "" {
			continue
		}
		pathBlocks[curPath] = append(pathBlocks[curPath], line)
		if m := openapiOpRe.FindStringSubmatch(line); m != nil {
			curOp = strings.ToUpper(m[1]) + " " + curPath
			opBlocks[curOp] = nil
			continue
		}
		if curOp != "" {
			opBlocks[curOp] = append(opBlocks[curOp], line)
		}
	}

	wantOps := []string{
		http.MethodPost + " /v1/batches",
		http.MethodGet + " /v1/batches",
		http.MethodGet + " /v1/batches/{batch_id}",
		http.MethodPost + " /v1/batches/{batch_id}/cancel",
	}
	for _, op := range wantOps {
		if _, ok := opBlocks[op]; !ok {
			t.Errorf("docs/openapi.yaml 缺少规范操作 %s", op)
		}
	}
	// 别名只在描述中记录（与 /v1/decisions 的既有惯例一致），不得另立 path 块。
	batchOps := 0
	for op := range opBlocks {
		path := strings.SplitN(op, " ", 2)[1]
		if strings.HasPrefix(path, "/v1/batches") || strings.HasPrefix(path, "/batches") {
			batchOps++
		}
	}
	if batchOps != len(wantOps) {
		t.Errorf("批处理规范操作数 = %d, 期望 %d（别名不另立 path 块）", batchOps, len(wantOps))
	}

	descriptions := ""
	for _, op := range wantOps {
		block := strings.Join(opBlocks[op], "\n")
		descriptions += block + "\n"
		if !strings.Contains(block, "      tags: [data-plane]") {
			t.Errorf("操作 %s 缺少 tags: [data-plane]", op)
		}
		if !strings.Contains(block, "        - bearerAuth: []") {
			t.Errorf("操作 %s 缺少 - bearerAuth: []", op)
		}
		for _, code := range []string{"'200':", "'400':", "'401':", "'502':"} {
			if !strings.Contains(block, "        "+code) {
				t.Errorf("操作 %s 缺少 %s 响应", op, code)
			}
		}
	}

	// 带 {batch_id} 的 path 块必须在路径级 parameters 声明必填 string 路径参数。
	for _, path := range []string{"/v1/batches/{batch_id}", "/v1/batches/{batch_id}/cancel"} {
		block := strings.Join(pathBlocks[path], "\n")
		if idx := strings.Index(block, "\n    get:"); idx >= 0 {
			block = block[:idx]
		}
		if idx := strings.Index(block, "\n    post:"); idx >= 0 {
			block = block[:idx]
		}
		for _, want := range []string{"parameters:", "- name: batch_id", "in: path", "required: true", "type: string"} {
			if !strings.Contains(block, want) {
				t.Errorf("path 块 %s 的路径级参数缺少 %q", path, want)
			}
		}
	}

	// 描述覆盖三套前缀别名、选路/协议守卫与边界口径。
	for _, token := range []string{
		"/v1/batches", "/batches", "/{provider}/v1/batches",
		"unsupported upstream protocol for batches",
		"openai-completions", "openai-responses", "sk-ag-", "?model=",
		"after", "limit", "12 条路由", "不落批次状态", "不代管文件",
	} {
		if !strings.Contains(descriptions, token) {
			t.Errorf("批处理操作的 description 未覆盖 %q", token)
		}
	}
}

// TestOpenAPIRealtimeContract 钉住实时语音入口的规格链：3 条 WebSocket get: 路径、
// 6 处 protocol_types + 1 处 model_type 枚举含两个实时协议、3 处内部模型 mode
// 枚举含 realtime（发现接口的 mode 枚举保持不变）、info.version 与网关版本号一致。
func TestOpenAPIRealtimeContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读 docs/openapi.yaml 失败: %v", err)
	}
	content := string(data)
	lines := strings.Split(content, "\n")

	for _, path := range []string{
		"/v1/realtime",
		"/realtime",
		"/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent",
	} {
		found := false
		for i, line := range lines {
			if line != "  "+path+":" {
				continue
			}
			found = true
			if i+1 >= len(lines) || lines[i+1] != "    get:" {
				t.Errorf("docs/openapi.yaml 的 %s 缺少紧随其后的 get: 操作", path)
			}
			break
		}
		if !found {
			t.Errorf("docs/openapi.yaml 缺少实时入口 path 块 %s", path)
		}
	}

	checkProtocolEnums(t, lines, protocolEnumCount{protocolTypes: 6, modelTypes: 1})

	withRealtime, withoutRealtime := 0, 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "enum: [chat, embedding, decisions") {
			continue
		}
		if yamlEnumContains(trimmed, "realtime") {
			withRealtime++
		} else {
			withoutRealtime++
		}
	}
	if withRealtime != 3 || withoutRealtime != 1 {
		t.Errorf("mode 枚举 realtime 统计 = 含 %d / 不含 %d, 期望 含 3 / 不含 1（发现接口保持原枚举）",
			withRealtime, withoutRealtime)
	}

	if !strings.Contains(content, "\n  version: "+version.Version+"\n") {
		t.Errorf("docs/openapi.yaml 的 info.version 未与 version.Version=%q 同步", version.Version)
	}
}

// allProtocolValues 是 openapi 协议枚举必须包含的全部 11 种取值。
var allProtocolValues = []string{
	"openai-completions", "anthropic-messages", "openai-responses",
	"openai-decisions", "systemone", "gemini-generate-content",
	"openai-embeddings", "openai-images", "cohere-rerank",
	"openai-realtime", "gemini-live",
}

// protocolEnumCount 统计 openapi 中各类协议字段枚举的数量。
type protocolEnumCount struct {
	protocolTypes int // protocol_types: 列表字段的 items enum
	modelTypes    int // discover 请求的单值 model_type: enum
	scalarTypes   int // 仍带 enum 的单值 protocol_type:（down 行无枚举，不计）
}

// checkProtocolEnums 按缩进解析每处协议枚举，并断言其包含全部 11 种协议取值。
func checkProtocolEnums(t *testing.T, lines []string, want protocolEnumCount) {
	t.Helper()
	var got protocolEnumCount
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch trimmed {
		case "protocol_types:", "model_type:", "protocol_type:":
		default:
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		enum := nextEnumLine(lines, i, indent)
		if enum == "" {
			// down 行的 protocol_type 恒为空串、没有 enum；只对带枚举的协议字段断言。
			if trimmed == "protocol_type:" {
				continue
			}
			t.Errorf("第 %d 行 %s 之后未找到 enum 行", i+1, trimmed)
			continue
		}
		switch trimmed {
		case "protocol_types:":
			got.protocolTypes++
		case "model_type:":
			got.modelTypes++
		default:
			got.scalarTypes++
		}
		for _, v := range allProtocolValues {
			if !yamlEnumContains(enum, v) {
				t.Errorf("第 %d 行 %s 枚举缺少 %s: %q", i+1, trimmed, v, enum)
			}
		}
	}
	if got != want {
		t.Fatalf("docs/openapi.yaml 解析出 protocol_types=%d、model_type=%d、protocol_type=%d 处协议枚举, 期望 %d、%d、%d",
			got.protocolTypes, got.modelTypes, got.scalarTypes,
			want.protocolTypes, want.modelTypes, want.scalarTypes)
	}
}

// nextEnumLine 从 lines[i+1] 起找到该属性块（缩进大于 indent）内的 enum 行，返回其取值部分；
// 遇到同级或更浅的行说明该属性块已结束。
func nextEnumLine(lines []string, i, indent int) string {
	for j := i + 1; j < len(lines); j++ {
		line := lines[j]
		if line == "" || !strings.HasPrefix(line, " ") {
			return ""
		}
		if strings.HasPrefix(strings.TrimSpace(line), "enum:") {
			return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "enum:"))
		}
		if len(line)-len(strings.TrimLeft(line, " ")) <= indent {
			return ""
		}
	}
	return ""
}

// yamlEnumContains 判断 YAML flow 枚举（`[a, b, c]`）是否含指定取值。
func yamlEnumContains(enum, value string) bool {
	trimmed := strings.TrimSpace(enum)
	trimmed = strings.TrimPrefix(trimmed, "[")
	trimmed = strings.TrimSuffix(trimmed, "]")
	for _, item := range strings.Split(trimmed, ",") {
		if strings.TrimSpace(item) == value {
			return true
		}
	}
	return false
}

// openapiFilesDoc 是 Files 数据面契约的缩进解析结果：操作块、path 级头部与全文。
type openapiFilesDoc struct {
	blocks  map[openapiOp]string
	headers map[string]string
	content string
}

// openapiFilesPaths 是 Files 代理的 6 个 path 模板（规范 3 个 + /{provider} 镜像 3 个）。
var openapiFilesPaths = []string{
	"/v1/files", "/v1/files/{id}", "/v1/files/{id}/content",
	"/{provider}/v1/files", "/{provider}/v1/files/{id}", "/{provider}/v1/files/{id}/content",
}

// parseOpenAPIFilesDoc 沿用 parseOpenAPIConsoleOps 的缩进解析法（2 空格 path / 4 空格方法），
// 只切出 Files 数据面操作；path 与方法之间的 path 级 parameters 归入 headers。
func parseOpenAPIFilesDoc(t *testing.T) openapiFilesDoc {
	t.Helper()
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读 docs/openapi.yaml 失败: %v", err)
	}
	files := make(map[string]bool, len(openapiFilesPaths))
	for _, path := range openapiFilesPaths {
		files[path] = true
	}
	doc := openapiFilesDoc{
		blocks:  map[openapiOp]string{},
		headers: map[string]string{},
		content: string(data),
	}
	curPath, curOp := "", openapiOp{}
	block, header := []string{}, []string{}
	flush := func() {
		if curOp.path != "" {
			doc.blocks[curOp] = strings.Join(block, "\n")
		}
		if curPath != "" && files[curPath] && header != nil {
			doc.headers[curPath] = strings.Join(header, "\n")
		}
	}
	for _, line := range strings.Split(doc.content, "\n") {
		if m := openapiPathRe.FindStringSubmatch(line); m != nil {
			flush()
			curPath, curOp, block, header = m[1], openapiOp{}, nil, nil
			continue
		}
		if m := openapiOpRe.FindStringSubmatch(line); m != nil && files[curPath] {
			flush()
			curOp = openapiOp{method: strings.ToUpper(m[1]), path: curPath}
			block = []string{line}
			continue
		}
		if curOp.path != "" {
			block = append(block, line)
		} else if curPath != "" && files[curPath] {
			header = append(header, line)
		}
	}
	flush()
	return doc
}

// TestOpenAPIFilesContract 钉住 Files 代理的对外规格：6 个 path 模板 / 10 个操作、
// 每个操作带 bearerAuth 且不声明 required 的 Authorization 头参数、上传为 multipart、
// 下载为二进制响应、错误用既有 $ref 模板，以及 info.version 与网关版本一致。
func TestOpenAPIFilesContract(t *testing.T) {
	doc := parseOpenAPIFilesDoc(t)
	want := []openapiOp{
		{method: http.MethodPost, path: "/v1/files"},
		{method: http.MethodGet, path: "/v1/files"},
		{method: http.MethodGet, path: "/v1/files/{id}"},
		{method: http.MethodDelete, path: "/v1/files/{id}"},
		{method: http.MethodGet, path: "/v1/files/{id}/content"},
		{method: http.MethodPost, path: "/{provider}/v1/files"},
		{method: http.MethodGet, path: "/{provider}/v1/files"},
		{method: http.MethodGet, path: "/{provider}/v1/files/{id}"},
		{method: http.MethodDelete, path: "/{provider}/v1/files/{id}"},
		{method: http.MethodGet, path: "/{provider}/v1/files/{id}/content"},
	}
	for _, op := range want {
		if _, ok := doc.blocks[op]; !ok {
			t.Errorf("docs/openapi.yaml 缺少 Files 操作 %s %s", op.method, op.path)
		}
	}
	if len(doc.blocks) != len(want) {
		t.Errorf("Files 操作数 = %d, 期望 %d: %v", len(doc.blocks), len(want), doc.blocks)
	}
	for op, block := range doc.blocks {
		if !strings.Contains(block, "tags: [data-plane]") {
			t.Errorf("%s %s 缺少 tags: [data-plane]", op.method, op.path)
		}
		if !strings.Contains(block, "security:\n        - bearerAuth: []") {
			t.Errorf("%s %s 缺少 security: - bearerAuth: []", op.method, op.path)
		}
		if strings.Contains(block, "name: Authorization") {
			t.Errorf("%s %s 不应声明 Authorization 头参数", op.method, op.path)
		}
		if !strings.Contains(block, "$ref: '#/components/responses/") {
			t.Errorf("%s %s 的错误响应未复用 $ref 模板", op.method, op.path)
		}
	}
	// 全文不得出现 required 的 Authorization 头参数：鉴权只由 security 表达。
	lines := strings.Split(doc.content, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != "name: Authorization" {
			continue
		}
		lo, hi := i-4, i+5
		if lo < 0 {
			lo = 0
		}
		if hi > len(lines) {
			hi = len(lines)
		}
		near := strings.Join(lines[lo:hi], "\n")
		if strings.Contains(near, "in: header") && strings.Contains(near, "required: true") {
			t.Errorf("第 %d 行把 Authorization 声明为 required header 参数", i+1)
		}
	}
	for _, path := range []string{"/v1/files", "/{provider}/v1/files"} {
		block := doc.blocks[openapiOp{method: http.MethodPost, path: path}]
		for _, needle := range []string{"multipart/form-data:", "file:", "purpose:", "format: binary"} {
			if !strings.Contains(block, needle) {
				t.Errorf("POST %s 的 multipart requestBody 缺少 %q", path, needle)
			}
		}
		list := doc.blocks[openapiOp{method: http.MethodGet, path: path}]
		for _, needle := range []string{"name: purpose", "name: after", "name: limit", "in: query"} {
			if !strings.Contains(list, needle) {
				t.Errorf("GET %s 的列表参数缺少 %q", path, needle)
			}
		}
	}
	for _, path := range []string{"/v1/files/{id}/content", "/{provider}/v1/files/{id}/content"} {
		block := doc.blocks[openapiOp{method: http.MethodGet, path: path}]
		if !strings.Contains(block, "application/octet-stream:") || !strings.Contains(block, "format: binary") {
			t.Errorf("GET %s 缺少 application/octet-stream 二进制响应", path)
		}
	}
	for _, path := range openapiFilesPaths {
		header := doc.headers[path]
		if strings.Contains(path, "{provider}") && !strings.Contains(header, "name: provider") {
			t.Errorf("%s 缺少 provider 路径参数", path)
		}
		if strings.Contains(path, "{id}") &&
			(!strings.Contains(header, "name: id") || !strings.Contains(header, "in: path") ||
				!strings.Contains(header, "required: true")) {
			t.Errorf("%s 缺少必填的 id 路径参数", path)
		}
	}
	if !strings.Contains(doc.content, "\n  version: "+version.Version+"\n") {
		t.Errorf("docs/openapi.yaml 的 info.version 未与 version.Version=%q 同步", version.Version)
	}
}
