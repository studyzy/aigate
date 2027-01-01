// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { MeContext } from "@/components/MeContext";
import { setLang } from "@/i18n";
import { selectOptionIn } from "@/test/tdesign";

// 只替身规则编辑器的输出：它按契约把 JSON 文本交给 QuotaDrawer，这里直接注入
// "100 → -" 中间态会产出的不合法文本（limit: NaN 经 JSON.stringify 变成 null）。
vi.mock("@/components/QuotaRuleEditor", () => ({
  QuotaRuleEditor: ({ value, onChange }: { value: string; onChange: (next: string) => void }) => (
    <div>
      <output data-testid="raw-rules">{value}</output>
      <button type="button" onClick={() => onChange('[{"mode":"day","limit":null}]')}>
        emit invalid
      </button>
      <button type="button" onClick={() => onChange('[{"mode":"day","limit":200},{"mode":"month","limit":500}]')}>
        emit valid
      </button>
    </div>
  ),
}));

import { QuotaDrawer } from "./QuotaDrawer";
import type { SummaryEntity } from "./types";

const saveQuota = vi.fn().mockResolvedValue({});

const entity: SummaryEntity = {
  id: 7,
  name: "alice",
  enabled: true,
  groupId: 3,
  createdAt: "",
  tokenQuotaRules: '[{"mode":"day","limit":100},{"mode":"month","limit":500}]',
  rpmLimit: 5,
  tpmLimit: 10,
  maxParallelRequests: 2,
};

function renderDrawer() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MeContext.Provider value={{ id: 1, username: "admin", role: "admin", group_id: 0, group_name: "" }}>
        <QuotaDrawer
          entity={entity}
          inheritedRules={[]}
          source="none"
          copy={{ unlimitedPolicyHint: "No periodic quota is applied at the entity level." }}
          saveQuota={saveQuota}
          onClose={() => undefined}
          onSaved={() => undefined}
        />
      </MeContext.Provider>
    </QueryClientProvider>,
  );
}

describe("QuotaDrawer raw editor output", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    saveQuota.mockClear();
  });

  it("keeps an invalid intermediate output instead of clearing every rule", async () => {
    renderDrawer();
    expect(screen.getByTestId("raw-rules").textContent).toBe(entity.tokenQuotaRules);

    fireEvent.click(screen.getByRole("button", { name: "emit invalid" }));
    // 逐字解析会把 null 规则当成空规则，value 变 "" 并连带清空其它行；这里必须原样保留。
    expect(screen.getByTestId("raw-rules").textContent).toBe('[{"mode":"day","limit":null}]');
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect((await screen.findByRole("alert")).textContent).toContain("Enter a valid quota limit");
    expect(saveQuota).not.toHaveBeenCalled();

    // 切策略再切回来也不能把原始输出替换成默认规则。
    await selectOptionIn(screen.getByLabelText("Policy") as HTMLElement, "Explicitly unlimited");
    await selectOptionIn(screen.getByLabelText("Policy") as HTMLElement, "Custom rules");
    expect(screen.getByTestId("raw-rules").textContent).toBe('[{"mode":"day","limit":null}]');
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(screen.getByRole("alert").textContent).toContain("Enter a valid quota limit");
    expect(saveQuota).not.toHaveBeenCalled();
  });

  it("parses the raw text on submit and saves all rows", async () => {
    renderDrawer();
    fireEvent.click(screen.getByRole("button", { name: "emit valid" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(saveQuota).toHaveBeenCalledTimes(1));
    const body = saveQuota.mock.calls[0]?.[0] as { token_quota_rules: string };
    expect(JSON.parse(body.token_quota_rules)).toEqual([
      { mode: "day", limit: 200 },
      { mode: "month", limit: 500 },
    ]);
  });
});
