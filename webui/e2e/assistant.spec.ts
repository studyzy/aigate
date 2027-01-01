import { expect, test, type APIRequestContext, type Page } from "@playwright/test";

import {
  ADMIN_TOKEN,
  chooseSelect,
  clickCheckbox,
  enableAssistantViaAPI,
  login,
  seedAssistantServiceModel,
} from "./helpers";

const HEADERS = { Authorization: "Bearer " + ADMIN_TOKEN };

function compactSuffix(): string {
  // 短后缀让首条消息生成的会话标题（≤40 字符）仍包含用户名，便于刷新后定位会话。
  return Date.now().toString(36);
}

function assistantDialog(page: Page) {
  return page.getByRole("dialog", { name: "Admin Assistant", exact: true });
}

async function openAssistantEntry(page: Page) {
  await page.getByRole("button", { name: "Open Admin Assistant", exact: true }).click();
  await expect(assistantDialog(page)).toBeVisible();
}

async function openAssistant(page: Page) {
  await login(page);
  await openAssistantEntry(page);
}

async function sendAssistantMessage(page: Page, content: string) {
  await assistantDialog(page)
    .getByRole("button", { name: "New conversation", exact: true })
    .click();
  const composer = page.getByRole("textbox", { name: "Never paste keys or passwords" });
  await expect(composer).toBeEnabled();
  await composer.fill(content);
  await page.getByRole("button", { name: "Send", exact: true }).click();
}

function approvalCard(page: Page, approvalId?: string) {
  if (approvalId) return page.getByTestId("approval-card-" + approvalId);
  return page.locator('[data-testid^="approval-card-"]').first();
}

test("keeps the floating assistant across navigation and supports full screen and minimize", async ({
  page,
}) => {
  await login(page);
  await openAssistantEntry(page);
  const panel = assistantDialog(page);

  await page.locator("aside").getByRole("link", { name: "Usage", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Usage", exact: true })).toBeVisible();
  await expect(panel).toBeVisible();

  const compact = await panel.boundingBox();
  expect(compact).not.toBeNull();
  await panel.getByRole("button", { name: "Full screen", exact: true }).click();
  await expect(panel).toHaveAttribute("aria-modal", "true");
  await expect(panel.getByRole("button", { name: "Exit full screen", exact: true })).toBeVisible();
  const fullscreen = await panel.boundingBox();
  expect(fullscreen).not.toBeNull();
  expect(fullscreen!.width).toBeGreaterThan(compact!.width);
  expect(fullscreen!.height).toBeGreaterThan(compact!.height);

  // 全屏时设置抽屉必须覆盖在全屏窗口之上，而不是被窗口遮住。
  await panel.getByRole("button", { name: "Settings", exact: true }).click();
  const settings = page.getByRole("dialog", { name: "Assistant settings", exact: true });
  await expect(settings).toBeVisible();
  await settings.getByRole("button", { name: "Close", exact: true }).click();
  await expect(settings).toBeHidden();

  await panel.getByRole("button", { name: "Exit full screen", exact: true }).click();
  await expect(panel).not.toHaveAttribute("aria-modal", "true");
  await panel.getByRole("button", { name: "Minimize", exact: true }).click();
  await expect(panel).toBeHidden();
  await expect(
    page.getByRole("button", { name: "Open Admin Assistant", exact: true }),
  ).toBeVisible();
  const launcher = page
    .getByRole("button", { name: "Open Admin Assistant", exact: true });
  const launcherBox = await launcher.boundingBox();
  const viewport = page.viewportSize();
  expect(launcherBox).not.toBeNull();
  expect(viewport).not.toBeNull();
  expect(viewport!.height - (launcherBox!.y + launcherBox!.height)).toBeGreaterThanOrEqual(24);
});

async function findUser(request: APIRequestContext, username: string) {
  const res = await request.get("/admin/users", { headers: HEADERS });
  expect(res.ok()).toBeTruthy();
  const users = (await res.json()).users as { username: string; email: string }[];
  return users.find((user) => user.username === username);
}

async function auditHas(
  request: APIRequestContext,
  resourceType: string,
  predicate: (log: {
    action: string;
    resource_name: string;
    method: string;
    path: string;
    status_code: number;
    changes: { field: string; before: unknown; after: unknown }[];
  }) => boolean,
) {
  const res = await request.get(
    "/admin/audit-logs?resource_type=" + resourceType + "&page_size=100",
    { headers: HEADERS },
  );
  if (!res.ok()) return false;
  const logs = (await res.json()).logs as {
    action: string;
    resource_name: string;
    method: string;
    path: string;
    status_code: number;
    changes: { field: string; before: unknown; after: unknown }[];
  }[];
  return logs.some(predicate);
}

test("enables the assistant, approves a write through the card and audits it", async ({ page, request }) => {
  const suffix = compactSuffix();
  const username = "alice-" + suffix;
  const { serviceModelID } = await seedAssistantServiceModel(request, suffix);

  await openAssistant(page);
  await page.getByRole("button", { name: "Settings", exact: true }).click();
  const drawer = page.getByRole("dialog", { name: "Assistant settings" });
  await expect(drawer).toBeVisible();

  await chooseSelect(page, { testId: "assistant-settings-model" }, new RegExp("#" + serviceModelID + "\\)$"));
  await clickCheckbox(drawer, "Enable assistant");
  await drawer.getByRole("button", { name: "Save settings", exact: true }).click();
  await expect(drawer.getByRole("status")).toContainText("Settings saved");

  const configRes = await request.get("/admin/assistant/config", { headers: HEADERS });
  expect(configRes.ok()).toBeTruthy();
  const config = await configRes.json();
  expect(config.enabled).toBe(true);
  expect(config.ready).toBe(true);
  expect(config.service_model_id).toBe(serviceModelID);
  expect(config.internal_key.prefix).toMatch(/^sk-ag-..…/);
  const ownerLabel = config.internal_key.owner_username || "#" + config.internal_key.owner_id;

  // 专用 Key 面板只展示前缀/属主，不出现密钥明文。
  await expect(drawer).toContainText(config.internal_key.prefix);
  await expect(drawer).toContainText(ownerLabel);
  const drawerText = await drawer.innerText();
  expect(drawerText).not.toMatch(/sk-ag-[0-9a-f]{8,}/);

  await drawer.getByRole("button", { name: "Close", exact: true }).click();
  await expect(drawer).toBeHidden();
  await expect(page.getByText("Ready", { exact: false }).first()).toBeVisible();

  await sendAssistantMessage(page, "create assistant user " + username);

  const card = approvalCard(page);
  await expect(card).toBeVisible();
  const chatLog = assistantDialog(page).getByRole("log");
  await expect(
    chatLog.getByText("create assistant user " + username, { exact: true }),
  ).toHaveCount(1);
  await expect
    .poll(() =>
      chatLog.evaluate(
        (el) => el.scrollHeight - el.scrollTop - el.clientHeight,
      ),
    )
    .toBeLessThanOrEqual(32);
  await expect(card).toContainText("POST /admin/users");
  await expect(card).toContainText("Changes");
  await expect(card).toContainText("Impact");
  await expect(card).toContainText("Secret fields");
  const passwordInput = card.locator('input[type="password"]');
  await expect(passwordInput).toBeVisible();

  const approve = card.getByRole("button", { name: "Approve and run", exact: true });
  await expect(approve).toBeDisabled();
  await passwordInput.fill("Passw0rd!e2e");
  await expect(approve).toBeEnabled();

  const approvalId = ((await card.getAttribute("data-testid")) ?? "").replace("approval-card-", "");
  expect(approvalId).not.toBe("");
  await approve.click();

  await expect(card).toContainText("Executed (HTTP status 201)");
  await expect(page.getByRole("log")).toContainText("User " + username + " processed.");

  // 时间线顺序：审批卡（嵌在工具调用块内）必须位于最终助手文本之前，且随后仍保持贴底。
  const finalText = "User " + username + " processed.";
  await expect
    .poll(() =>
      page.getByRole("log").evaluate((el, text) => {
        const approval = el.querySelector('[data-testid^="approval-card-"]');
        if (!approval) return "approval card is not inside the timeline";
        const matches = Array.from(el.querySelectorAll("*")).filter((node) =>
          (node.textContent ?? "").includes(text),
        );
        const textEl = matches[matches.length - 1];
        if (!textEl) return "final assistant text is not inside the timeline";
        if ((approval.compareDocumentPosition(textEl) & Node.DOCUMENT_POSITION_FOLLOWING) === 0) {
          return "approval card is not before the final assistant text";
        }
        return null;
      }, finalText),
    )
    .toBeNull();
  await expect
    .poll(() => chatLog.evaluate((el) => el.scrollHeight - el.scrollTop - el.clientHeight))
    .toBeLessThanOrEqual(4);

  const created = await findUser(request, username);
  expect(created?.email).toBe(username + "@example.com");

  // 工具调用台账（读 + 写）与审批决策审计。
  await expect
    .poll(
      () =>
        auditHas(
          request,
          "assistant_tool_invocation",
          (log) =>
            log.action === "invoke" &&
            log.resource_name === "get_admin_users" &&
            log.method === "GET" &&
            log.path === "/admin/users" &&
            log.status_code === 200,
        ),
      { message: "read tool invocation audit missing", timeout: 10_000 },
    )
    .toBe(true);
  await expect
    .poll(
      () =>
        auditHas(
          request,
          "assistant_tool_invocation",
          (log) =>
            log.action === "invoke" &&
            log.resource_name === "post_admin_users" &&
            log.method === "POST" &&
            log.path === "/admin/users" &&
            log.status_code === 201,
        ),
      { message: "write tool invocation audit missing", timeout: 10_000 },
    )
    .toBe(true);
  await expect
    .poll(
      () =>
        auditHas(
          request,
          "assistant_approval",
          (log) =>
            log.action === "update" &&
            log.resource_name === approvalId &&
            log.changes.some((change) => change.field === "approve" && change.after === true) &&
            log.changes.some((change) => change.field === "status"),
        ),
      { message: "approval decision audit missing", timeout: 10_000 },
    )
    .toBe(true);
});

test("denies a write from the approval card and leaves the user uncreated", async ({ page, request }) => {
  const suffix = compactSuffix();
  const username = "bob-" + suffix;
  const { serviceModelID } = await seedAssistantServiceModel(request, suffix);
  await enableAssistantViaAPI(request, serviceModelID);

  await openAssistant(page);
  await sendAssistantMessage(page, "create assistant user " + username);

  const card = approvalCard(page);
  await expect(card).toBeVisible();
  const approvalId = ((await card.getAttribute("data-testid")) ?? "").replace("approval-card-", "");
  expect(approvalId).not.toBe("");

  await card.getByRole("button", { name: "Deny", exact: true }).click();
  const dialog = page.getByRole("alertdialog", { name: "Deny this operation" });
  await expect(dialog).toBeVisible();
  await dialog.getByPlaceholder("Explain why the operation is denied").fill("Wrong parameters");
  await dialog.getByRole("button", { name: "Deny operation", exact: true }).click();

  await expect(card).toContainText("Denied; the operation was not executed");
  await expect(page.getByRole("log")).toContainText("User " + username + " was not processed.");
  expect(await findUser(request, username)).toBeUndefined();

  await expect
    .poll(
      () =>
        auditHas(
          request,
          "assistant_approval",
          (log) =>
            log.action === "update" &&
            log.resource_name === approvalId &&
            log.changes.some((change) => change.field === "approve" && change.after === false),
        ),
      { message: "denial decision audit missing", timeout: 10_000 },
    )
    .toBe(true);
});

test("keeps a pending approval across a page reload and completes it", async ({ page, request }) => {
  const suffix = compactSuffix();
  const username = "carol-" + suffix;
  const { serviceModelID } = await seedAssistantServiceModel(request, suffix);
  await enableAssistantViaAPI(request, serviceModelID);

  await openAssistant(page);
  await sendAssistantMessage(page, "create assistant user " + username);

  const card = approvalCard(page);
  await expect(card).toBeVisible();
  const approvalId = ((await card.getAttribute("data-testid")) ?? "").replace("approval-card-", "");
  expect(approvalId).not.toBe("");

  // 刷新即断开 SSE 并重新加载会话：审批仍需来自会话详情，且重新订阅后能收完后续事件。
  await page.reload();
  await openAssistantEntry(page);
  await assistantDialog(page).getByRole("button", { name: "Conversations", exact: true }).click();
  const conversations = page.getByRole("dialog", { name: "Conversations", exact: true });
  const sessionItem = conversations.getByRole("button").filter({ hasText: username }).first();
  await expect(sessionItem).toBeVisible();
  await sessionItem.click();
  await expect(conversations).toBeHidden();
  await expect(approvalCard(page, approvalId)).toBeVisible();

  const reloadedCard = approvalCard(page, approvalId);
  // 重载后审批卡仍挂在其 tool-call 块内，且时间线底部就是该审批/工具块（不是旧固定区）。
  await expect
    .poll(() => reloadedCard.evaluate((el) => Boolean(el.closest("[data-testid^='tool-call-']"))))
    .toBe(true);
  await expect
    .poll(() =>
      page.getByRole("log").evaluate((el, id) => {
        const card = el.querySelector(`[data-testid="approval-card-${id}"]`);
        if (!card) return "approval card is not inside the timeline";
        const toolBlock = card.closest("[data-testid^='tool-call-']");
        if (!toolBlock || !el.contains(toolBlock)) return "approval card is not inside a tool-call block";
        const toolBlocks = Array.from(el.querySelectorAll("[data-testid^='tool-call-']"));
        if (toolBlocks[toolBlocks.length - 1] !== toolBlock) {
          return "approval/tool block is not the bottom block of the timeline";
        }
        return null;
      }, approvalId),
    )
    .toBeNull();
  const passwordInput = reloadedCard.locator('input[type="password"]');
  await expect(passwordInput).toBeVisible();
  await passwordInput.fill("Passw0rd!e2e");
  await reloadedCard.getByRole("button", { name: "Approve and run", exact: true }).click();

  await expect(reloadedCard).toContainText("Executed (HTTP status 201)");
  await expect(page.getByRole("log")).toContainText("User " + username + " processed.");
  expect((await findUser(request, username))?.email).toBe(username + "@example.com");
});

test("renders user bubble and assistant markdown through TDesign ChatMessage", async ({ page, request }) => {
  const suffix = compactSuffix();
  const { serviceModelID } = await seedAssistantServiceModel(request, suffix);
  await enableAssistantViaAPI(request, serviceModelID);

  await openAssistant(page);
  await assistantDialog(page)
    .getByRole("button", { name: "New conversation", exact: true })
    .click();
  const composer = page.getByRole("textbox", { name: "Never paste keys or passwords" });
  await expect(composer).toBeEnabled();
  await composer.fill("markdown e2e " + suffix);
  await composer.press("Enter");

  const userBubble = page.locator(".assistant-msg-user").last();
  await expect(userBubble.locator("t-chat-item")).toBeVisible();
  await expect
    .poll(() =>
      userBubble
        .locator("t-chat-item")
        .evaluate((host) => host.shadowRoot?.textContent ?? ""),
    )
    .toContain("markdown e2e " + suffix);
  await expect
    .poll(() =>
      userBubble.locator("t-chat-item").evaluate((host) => ({
        roleAttr: host.getAttribute("role"),
        idAttr: host.getAttribute("id"),
      })),
    )
    .toEqual({ roleAttr: null, idAttr: null });

  const assistantBubble = page.locator(".assistant-msg-assistant").last();
  await expect(assistantBubble.locator('[slot="custom-0"] strong')).toHaveText("bold answer");
  await expect
    .poll(() =>
      assistantBubble.locator("t-chat-item").evaluate((host) => ({
        hasMarkdownFallback: host.shadowRoot?.querySelector("t-chat-md-content") !== null,
        roleAttr: host.getAttribute("role"),
        idAttr: host.getAttribute("id"),
      })),
    )
    .toEqual({ hasMarkdownFallback: false, roleAttr: null, idAttr: null });
});

test("does not stop an active run when pressing Enter in the composer", async ({ page, request }) => {
  const suffix = compactSuffix();
  const username = "enter-" + suffix;
  const { serviceModelID } = await seedAssistantServiceModel(request, suffix);
  await enableAssistantViaAPI(request, serviceModelID);

  await openAssistant(page);
  await sendAssistantMessage(page, "create assistant user " + username);
  const card = approvalCard(page);
  await expect(card).toBeVisible();
  const stop = page.getByRole("button", { name: "Stop", exact: true });
  await expect(stop).toBeVisible();

  const composer = page.getByRole("textbox", { name: "Never paste keys or passwords" });
  await composer.fill("keep draft");
  await composer.press("Shift+Enter");
  await expect(composer).toHaveValue("keep draft\n");
  await composer.press("Enter");

  await expect(stop).toBeVisible();
  await expect(card).toBeVisible();
  await expect(composer).toHaveValue("keep draft\n");
  await expect(page.getByRole("log").getByText("Stopped", { exact: true })).toHaveCount(0);
});

test("dark theme user bubble keeps the brand background color", async ({ page, request }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  const suffix = compactSuffix();
  const { serviceModelID } = await seedAssistantServiceModel(request, suffix);
  await enableAssistantViaAPI(request, serviceModelID);

  await openAssistant(page);
  await expect(page.locator("html")).toHaveClass(/dark/);
  await assistantDialog(page)
    .getByRole("button", { name: "New conversation", exact: true })
    .click();
  const composer = page.getByRole("textbox", { name: "Never paste keys or passwords" });
  await expect(composer).toBeEnabled();
  await composer.fill("markdown dark " + suffix);
  await page.getByRole("button", { name: "Send", exact: true }).click();

  const userBubble = page.locator(".assistant-msg-user").last();
  await expect(userBubble.locator("t-chat-item")).toBeVisible();
  await expect
    .poll(() =>
      userBubble.locator("t-chat-item").evaluate((host) => {
        const el = host.shadowRoot?.querySelector(".t-chat__text--user");
        return el ? getComputedStyle(el).backgroundColor : "";
      }),
    )
    .toBe("rgb(37, 99, 235)");
});

test("opens the approval mode select with Enter when the draft is empty", async ({ page, request }) => {
  const suffix = compactSuffix();
  const { serviceModelID } = await seedAssistantServiceModel(request, suffix);
  await enableAssistantViaAPI(request, serviceModelID);

  await openAssistant(page);
  const dialog = assistantDialog(page);
  await dialog.getByRole("button", { name: "New conversation", exact: true }).click();
  const selectInput = dialog.getByTestId("assistant-mode-select").locator("input").first();
  await expect(selectInput).toBeEnabled();
  await selectInput.focus();
  await selectInput.press("Enter");
  const panel = page.locator(".t-popup.t-select__dropdown:visible");
  await expect(panel).toBeVisible();
  await panel.locator("li.t-select-option").filter({ hasText: "Automatic review" }).click();
  await expect(panel).toBeHidden();
  await expect(dialog.getByText("Automatic review is on", { exact: false })).toBeVisible();
});

test("clicks Stop to cancel an active run and shows Stopped", async ({ page, request }) => {
  const suffix = compactSuffix();
  const username = "stopclick-" + suffix;
  const { serviceModelID } = await seedAssistantServiceModel(request, suffix);
  await enableAssistantViaAPI(request, serviceModelID);

  await openAssistant(page);
  await sendAssistantMessage(page, "create assistant user " + username);
  const card = approvalCard(page);
  await expect(card).toBeVisible();
  const stop = page.getByRole("button", { name: "Stop", exact: true });
  await expect(stop).toBeVisible();
  await stop.click();
  await expect(page.getByRole("log").getByText("Stopped", { exact: true })).toBeVisible();
  await expect(stop).toBeHidden();
});

test("stops an active run when pressing Enter on the Stop button", async ({ page, request }) => {
  const suffix = compactSuffix();
  const username = "stopenter-" + suffix;
  const { serviceModelID } = await seedAssistantServiceModel(request, suffix);
  await enableAssistantViaAPI(request, serviceModelID);

  await openAssistant(page);
  await sendAssistantMessage(page, "create assistant user " + username);
  const card = approvalCard(page);
  await expect(card).toBeVisible();
  const stop = page.getByRole("button", { name: "Stop", exact: true });
  await expect(stop).toBeVisible();
  await stop.focus();
  await stop.press("Enter");
  await expect(page.getByRole("log").getByText("Stopped", { exact: true })).toBeVisible();
  await expect(stop).toBeHidden();
});
