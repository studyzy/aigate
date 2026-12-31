import { expect, test } from "@playwright/test";

import { ADMIN_TOKEN, chooseSelect, fillDateTime, login } from "./helpers";

const auth = { Authorization: "Bearer " + ADMIN_TOKEN };

test("filters audit logs, expands the diff and exports csv", async ({ page, request }) => {
  const suffix = "audit-" + Date.now();
  const username = "user-" + suffix;
  const startedAt = Date.now();

  // 审计落库由管理面写请求触发：先建普通用户（action=create），再把它提升为管理员，
  // 留下唯一一条 action=update / resource_type=user 且带 role: user → admin 字段差异的记录。
  const created = await request.post("/admin/users", {
    headers: auth,
    data: { username, email: username + "@example.com", password: "Passw0rd!" },
  });
  expect(created.ok()).toBeTruthy();
  const id = ((await created.json()) as { id: number }).id;

  const updated = await request.put("/admin/users/" + id, {
    headers: auth,
    data: { role: "admin" },
  });
  expect(updated.ok()).toBeTruthy();
  const endedAt = Date.now();

  // 审计记录在写请求返回前同步落库；仍轮询一次，避免测试与落库产生竞态。
  await expect
    .poll(
      async () => {
        const res = await request.get("/admin/audit-logs?action=update&resource_type=user&resource_id=" + id, {
          headers: auth,
        });
        if (!res.ok()) return 0;
        return ((await res.json()) as { total: number }).total;
      },
      { message: "audit log for role update was not persisted", timeout: 15_000 },
    )
    .toBeGreaterThanOrEqual(1);

  await login(page);
  await page.getByRole("link", { name: "Audit logs" }).click();
  await expect(page.getByRole("heading", { name: "Audit logs" })).toBeVisible();

  // 时间筛选：绝对时间戳在浏览器本地换算成 datetime-local，前后各留 5 分钟吸收分钟截断。
  const window = await page.evaluate(
    ({ from, to }) => {
      const fmt = (ms: number) => {
        const d = new Date(ms);
        const p = (n: number) => String(n).padStart(2, "0");
        return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
      };
      return { start: fmt(from - 5 * 60_000), end: fmt(to + 5 * 60_000) };
    },
    { from: startedAt, to: endedAt },
  );
  // 筛选项的 label 包着控件：getByLabel 默认按子串匹配，End 会撞上 Resource type 选项里的
  // "Billing calendar"，统一用精确正则匹配 label。日期控件显示格式为 YYYY-MM-DD HH:mm。
  await fillDateTime(page, /^Start$/, window.start);
  await expect(page).toHaveURL(/[?&]start=/);
  await fillDateTime(page, /^End$/, window.end);
  await expect(page).toHaveURL(/[?&]end=/);

  await chooseSelect(page, { label: /^Action$/ }, "Update");
  await expect(page).toHaveURL(/[?&]action=update/);
  await chooseSelect(page, { label: /^Resource type$/ }, "User");
  await expect(page).toHaveURL(/[?&]resource_type=user/);
  await page.getByRole("textbox", { name: "Resource ID", exact: true }).fill(String(id));
  await expect(page).toHaveURL(new RegExp("[?&]resource_id=" + id + "(?:&|$)"));

  // 展开后详情里还有一张字段差异表，故固定取外层表并按 aria-expanded 只选数据行。
  const table = page.getByRole("table").first();
  const rows = table.locator("tbody tr[aria-expanded]");
  await expect(rows).toHaveCount(1);
  await expect(rows).toContainText(username);

  await rows.click();
  await expect(page).toHaveURL(/[?&]audit_log_id=\d+/);
  const detail = table.locator("tbody tr").filter({ has: page.locator("td[colspan]") });
  await expect(detail).toContainText("PUT");
  await expect(detail).toContainText("/admin/users/" + id);
  // 字段级 before→after：本次只改 role，差异表（详情行内嵌表）唯一一行为 user → admin。
  const changeRow = detail.locator("tbody tr");
  await expect(changeRow).toHaveCount(1);
  await expect(changeRow.locator("td")).toHaveText(["role", "user", "admin"]);

  const [download] = await Promise.all([
    page.waitForEvent("download"),
    page.getByRole("button", { name: "Export CSV" }).click(),
  ]);
  expect(download.suggestedFilename()).toBe("audit-logs.csv");

  // 导出接口带鉴权直接校验：13 列表头固定，筛选命中目标用户。
  const res = await request.get(
    "/admin/audit-logs/export?action=update&resource_type=user&resource_id=" + id,
    { headers: auth },
  );
  expect(res.status()).toBe(200);
  expect(res.headers()["content-type"]).toMatch(/^text\/csv/);
  const body = await res.text();
  expect(body.split(/\r?\n/)[0]).toBe(
    "id,created_at,actor_id,actor_username,action,resource_type,resource_id,resource_name,changes,method,path,status_code,client_ip",
  );
  expect(body).toContain(username);
});
