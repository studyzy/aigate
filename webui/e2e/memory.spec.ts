import { expect, test, type APIRequestContext } from "@playwright/test";

import { ADMIN_TOKEN, chooseSelect, clickCheckbox, login, seed } from "./helpers";

const auth = { Authorization: "Bearer " + ADMIN_TOKEN };

interface MemoryBinding {
  id: number;
  api_key_id: number;
  memory_user_id: string;
  team_id: string;
  agent_id: string;
  task_id: string;
  enabled: boolean;
}

async function listBindings(request: APIRequestContext): Promise<MemoryBinding[]> {
  const res = await request.get("/admin/memory/bindings", { headers: auth });
  expect(res.ok()).toBeTruthy();
  return ((await res.json()) as { items: MemoryBinding[] }).items;
}

test("create, edit and delete a memory binding from the menu", async ({ page, request }) => {
  const suffix = "memoryui-" + Date.now();
  await seed(request, suffix);

  const keysRes = await request.get("/admin/keys", { headers: auth });
  expect(keysRes.ok()).toBeTruthy();
  const keys = ((await keysRes.json()) as { keys: { id: number; name: string }[] }).keys;
  const key = keys.find((k) => k.name === "key-" + suffix);
  expect(key).toBeTruthy();
  const keyID = key!.id;

  await login(page);
  await page.getByRole("link", { name: "Memory library" }).click();
  await expect(page.getByRole("heading", { name: "Memory library" })).toBeVisible();
  await expect(page.getByTestId("memory-setup-guide")).toBeVisible();
  await expect(page.getByRole("link", { name: "Open the TencentDB-Agent-Memory repository" })).toHaveAttribute(
    "href",
    "https://github.com/TencentCloud/TencentDB-Agent-Memory",
  );
  await expect(page.getByRole("heading", { name: "Create the first binding" })).toBeVisible();

  const row = () => page.getByRole("row").filter({ hasText: "key-" + suffix });

  // 新建：默认启用，Task ID 留空。
  await page.getByRole("button", { name: "New binding" }).click();
  const createDialog = page.getByRole("dialog", { name: "New binding" });
  await chooseSelect(page, { label: /^API key/ }, `key-${suffix} (#${keyID})`);
  await createDialog.getByLabel(/^Memory user ID/).fill("mu-" + suffix);
  await createDialog.getByLabel(/^Team ID/).fill("team-" + suffix);
  await createDialog.getByLabel(/^Agent ID/).fill("agent-" + suffix);
  await expect(createDialog.getByRole("checkbox", { name: "Enabled" })).toBeChecked();
  await createDialog.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByRole("dialog")).toHaveCount(0);

  let createdID = 0;
  await expect
    .poll(async () => {
      const found = (await listBindings(request)).find((b) => b.api_key_id === keyID);
      createdID = found?.id ?? 0;
      return found;
    })
    .toMatchObject({
      api_key_id: keyID,
      memory_user_id: "mu-" + suffix,
      team_id: "team-" + suffix,
      agent_id: "agent-" + suffix,
      task_id: "",
      enabled: true,
    });
  await expect(row()).toBeVisible();
  await expect(page.getByTestId("memory-setup-guide")).toHaveCount(0);

  // 编辑：填写 Task ID 并停用。
  await row().getByRole("button", { name: "Edit", exact: true }).click();
  const editDialog = page.getByRole("dialog", { name: "Edit binding" });
  await editDialog.getByLabel(/^Task ID/).fill("task-" + suffix);
  await clickCheckbox(editDialog, "Enabled");
  await editDialog.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByRole("dialog")).toHaveCount(0);

  await expect
    .poll(async () => (await listBindings(request)).find((b) => b.id === createdID))
    .toMatchObject({ task_id: "task-" + suffix, enabled: false });
  await expect(row()).toContainText("Disabled");

  // 删除：确认框内确认后行与绑定都消失。
  await row().getByRole("button", { name: "Delete", exact: true }).click();
  const confirm = page.getByRole("alertdialog", { name: "Delete this memory binding?" });
  await confirm.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(row()).toHaveCount(0);
  await expect
    .poll(async () => (await listBindings(request)).some((b) => b.id === createdID))
    .toBe(false);
});
