// 最小 OpenAI 兼容上游：模型列表 + 固定 chat completion，供 e2e 跑通拉取、转发与用量记账。
// 对带 tools 的流式 chat（管理助手）按固定脚本返回工具调用：先读用户、再写用户、最后给出文本。
import http from "node:http";

const port = Number(process.env.MOCK_UPSTREAM_PORT ?? 19090);

let toolCallSequence = 0;

function contentText(content) {
  if (typeof content === "string") return content;
  if (Array.isArray(content)) {
    return content
      .map((part) => {
        if (typeof part === "string") return part;
        if (part && typeof part.text === "string") return part.text;
        return "";
      })
      .join(" ");
  }
  return "";
}

// assistantToolFlow 解析管理助手请求：最后一个 user 消息中的用户名、其后的工具结果数量与文本。
function assistantToolFlow(body) {
  const messages = Array.isArray(body.messages) ? body.messages : [];
  let lastUser = -1;
  for (let i = messages.length - 1; i >= 0; i--) {
    if (messages[i] && messages[i].role === "user") {
      lastUser = i;
      break;
    }
  }
  const userText = lastUser >= 0 ? contentText(messages[lastUser].content) : "";
  const trailing = lastUser >= 0 ? messages.slice(lastUser + 1) : [];
  const toolMessages = trailing.filter((message) => message && message.role === "tool");
  const match = /user\s+([A-Za-z0-9_.-]+)/i.exec(userText);
  return {
    username: match ? match[1] : "alice",
    userText,
    toolCount: toolMessages.length,
    toolTexts: toolMessages.map((message) => contentText(message.content)),
  };
}

function chatChunk(responseId, created, model, delta, finishReason) {
  return {
    id: responseId,
    object: "chat.completion.chunk",
    created,
    model,
    choices: [{ index: 0, delta, finish_reason: finishReason }],
  };
}

function writeSSE(res, chunks) {
  res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache", Connection: "keep-alive" });
  for (const chunk of chunks) res.write("data: " + JSON.stringify(chunk) + "\n\n");
  res.write("data: [DONE]\n\n");
  res.end();
}

// writeAssistantToolFlow 按脚本流式返回工具调用/文本：
// 无工具结果 → 读用户（GET /admin/users）；1 个工具结果 → 写用户（POST /admin/users，密码留给确认卡）；
// ≥2 个工具结果 → 最终文本（被拒绝时明确说明未处理）。
function writeAssistantToolFlow(res, body) {
  const model = typeof body.model === "string" ? body.model : "mock-model";
  const { username, userText, toolCount, toolTexts } = assistantToolFlow(body);
  // 同一次响应的所有 SSE 分片共享同一个 id/created（OpenAI 流式约定）。
  const responseId = "chatcmpl-" + (++toolCallSequence);
  const created = Math.floor(Date.now() / 1000);
  const chunk = (delta, finishReason) => chatChunk(responseId, created, model, delta, finishReason);
  // 含 markdown 的提示词返回粗体文本，供 e2e 验证聊天 Markdown 渲染。
  if (/\bmarkdown\b/i.test(userText)) {
    writeSSE(res, [
      chunk({ role: "assistant", content: "**bold answer**" }, null),
      chunk({}, "stop"),
    ]);
    return;
  }
  const toolChunks = (toolCallID, toolName, args) => [
    chunk(
      {
        role: "assistant",
        tool_calls: [
          { index: 0, id: toolCallID, type: "function", function: { name: toolName, arguments: args } },
        ],
      },
      null,
    ),
    chunk({}, "tool_calls"),
  ];
  if (toolCount === 0) {
    const args = JSON.stringify({ operation: "get_admin_users", arguments: {} });
    writeSSE(res, toolChunks("call_get_users_" + responseId, "aigate_users", args));
    return;
  }
  if (toolCount === 1) {
    const args = JSON.stringify({
      operation: "post_admin_users",
      arguments: { body: { username, email: username + "@example.com" } },
    });
    writeSSE(res, toolChunks("call_create_user_" + responseId, "aigate_users", args));
    return;
  }
  const denied = toolTexts.some((text) => /not approved|denied/i.test(text));
  const ending = denied ? " was not processed." : " processed.";
  writeSSE(res, [
    chunk({ role: "assistant", content: "User " }, null),
    chunk({ content: username }, null),
    chunk({ content: ending }, null),
    chunk({}, "stop"),
  ]);
}

const server = http.createServer((req, res) => {
  let body = "";
  req.on("data", (chunk) => (body += chunk));
  req.on("end", () => {
    const pathname = new URL(req.url ?? "/", "http://127.0.0.1").pathname;
    if (req.method === "GET" && pathname === "/v1/models") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(
        JSON.stringify({
          data: [
            { id: "mock-model-e2e", object: "model" },
            { id: "mock-model-fallback", object: "model" },
            {
              id: "mock-model-rich",
              object: "model",
              name: "Rich Mock",
              context_window: 200000,
              max_output_tokens: 64000,
              input_modalities: ["text", "image"],
              effort: { supported_levels: ["low", "high"] },
            },
          ],
        }),
      );
      return;
    }
    if (req.method === "POST" && pathname === "/v1/chat/completions") {
      let parsed = null;
      try {
        parsed = JSON.parse(body);
      } catch {
        parsed = null;
      }
      // 仅带 tools 的流式请求走助手脚本；普通请求保持原行为，避免影响既有 e2e。
      if (
        parsed &&
        parsed.stream === true &&
        Array.isArray(parsed.tools) &&
        parsed.tools.length > 0
      ) {
        writeAssistantToolFlow(res, parsed);
        return;
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(
        JSON.stringify({
          id: "chatcmpl-mock",
          object: "chat.completion",
          created: Math.floor(Date.now() / 1000),
          model: "mock-model",
          choices: [{ index: 0, message: { role: "assistant", content: "hello" }, finish_reason: "stop" }],
          usage: { prompt_tokens: 7, completion_tokens: 3, total_tokens: 10 },
        }),
      );
      return;
    }
    res.writeHead(404, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ error: { message: "not found" } }));
  });
});

server.listen(port, "127.0.0.1", () => {
  console.log("mock upstream listening on " + port);
});
