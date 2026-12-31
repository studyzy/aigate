// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type { PriceBase, PriceRate, ProviderModel, ProviderModelPrice } from "@/api/types";
import { setLang, translate } from "@/i18n";
import { api } from "@/lib/api";
import { ToastProvider } from "@/components/ui/Toast";

import { PriceEditor } from "./PriceEditor";

const STATE = vi.hoisted(() => ({
  prices: [] as unknown[],
  correctionPrice: null as unknown,
  affected: 2,
  skipped: 1,
  resynced: 0,
  settingsFailure: "",
}));

// 只替身网络边界：组件仍走真实的 useQuery / React Query / i18n。
vi.mock("@/lib/api", () => ({
  api: vi.fn(async (path: string, init?: { method?: string; body?: string }) => {
    const url = String(path).split("?")[0];
    if (url === "/admin/provider-models/1/prices" && !init?.method) {
      return { prices: STATE.prices };
    }
    if (url === "/admin/provider-model-groups/1/prices" && init?.method === "POST") {
      return {};
    }
    if (url === "/admin/provider-model-groups/1" && init?.method === "PUT") {
      if (STATE.settingsFailure) throw new Error(STATE.settingsFailure);
      return {};
    }
    const correctMatch = url.match(/^\/admin\/provider-model-groups\/1\/prices\/(\d+)\/correct$/);
    if (correctMatch && init?.method === "POST") {
      const id = Number(correctMatch[1]);
      const corrected = STATE.correctionPrice as { id: number } | null;
      if (corrected) {
        STATE.prices = STATE.prices.map((p) => ((p as { id: number }).id === id ? corrected : p));
      }
      return {
        models: [],
        affected_usage_count: STATE.affected,
        skipped_upstream_count: STATE.skipped,
        resynced_usage_count: STATE.resynced,
      };
    }
    const deleteMatch = url.match(/^\/admin\/provider-model-groups\/1\/prices\/(\d+)$/);
    if (deleteMatch && init?.method === "DELETE") {
      const id = Number(deleteMatch[1]);
      STATE.prices = STATE.prices.filter((p) => (p as { id: number }).id !== id);
      return {};
    }
    return {};
  }),
}));

function makeModel(overrides: Partial<ProviderModel> = {}): ProviderModel {
  return {
    id: 1,
    provider: "openai",
    model_id: "mock",
    model_name: "Mock",
    url: "http://127.0.0.1:19090/v1",
    credential_id: 1,
    protocol_types: ["openai-completions"],
    billing_mode: "per_token",
    custom_http_headers: null,
    quota_day: 0,
    rpm_limit: 0,
    tpm_limit: 0,
    enabled: true,
    currency: "CNY",
    enable_peak_pricing: true,
    use_upstream_cost: false,
    context_window: 0,
    max_output_tokens: 0,
    supports_image: false,
    effort_levels: [],
    current_price: null,
    created_at: "",
    updated_at: "",
    ...overrides,
  };
}

function makePrice(overrides: Partial<ProviderModelPrice> = {}): ProviderModelPrice {
  const base: PriceBase = {
    input_nanos: "75000000",
    output_nanos: "4000000000",
    cache_read_nanos: "15000000",
    cache_write_nanos: "50000000",
  };
  const rates: PriceRate[] = [
    { id: 1, component: "output", period: "peak", context_min_tokens: 0, amount_nanos: "8000000000" },
  ];
  return {
    id: 7,
    provider_model_id: 1,
    currency: "CNY",
    effective_at: "2026-01-01T00:00:00Z",
    peak_hours: "{}",
    base,
    rates,
    pricing_mode: "",
    unit_price_nanos: "0",
    usage_count: 0,
    created_at: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

function renderEditor(model = makeModel()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <PriceEditor model={model} onClose={() => {}} />
      </ToastProvider>
    </QueryClientProvider>,
  );
}

function calls(method: string, pattern: RegExp) {
  return vi
    .mocked(api)
    .mock.calls.filter(([path, init]) => pattern.test(String(path)) && init?.method === method);
}

function postBody(pattern: RegExp): Record<string, unknown> {
  const call = calls("POST", pattern).at(-1);
  return JSON.parse(String(call?.[1]?.body ?? "{}")) as Record<string, unknown>;
}

describe("PriceEditor", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
    STATE.prices = [];
    STATE.correctionPrice = null;
    STATE.affected = 2;
    STATE.skipped = 1;
    STATE.resynced = 0;
    STATE.settingsFailure = "";
  });

  it("renders the tier matrix and submits base nanos strings with an empty rates array", async () => {
    const { container } = renderEditor(makeModel());
    const input = await screen.findByTestId("price-base-input");
    expect(screen.getByTestId("price-base-output")).toBeInTheDocument();
    expect(screen.getByTestId("price-base-cache_read")).toBeInTheDocument();
    expect(screen.getByTestId("price-base-cache_write")).toBeInTheDocument();
    expect(container.querySelector('[data-testid^="price-rate-"]')).toBeNull();

    fireEvent.change(input, { target: { value: "0.075" } });
    fireEvent.change(screen.getByTestId("price-base-output"), { target: { value: "4" } });
    fireEvent.change(screen.getByTestId("price-base-cache_read"), { target: { value: "0.015" } });
    fireEvent.change(screen.getByTestId("price-base-cache_write"), { target: { value: "0.05" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));

    await waitFor(() => expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(1));
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices$/);
    expect(body.currency).toBe("CNY");
    expect(body.base).toEqual({
      input_nanos: "75000000",
      output_nanos: "4000000000",
      cache_read_nanos: "15000000",
      cache_write_nanos: "50000000",
    });
    for (const value of Object.values(body.base as Record<string, unknown>)) {
      expect(typeof value).toBe("string");
    }
    expect(body.rates).toEqual([]);
    expect(typeof body.effective_at).toBe("string");
  });

  it("submits a peak rate row when peak pricing is enabled", async () => {
    renderEditor(makeModel());
    await screen.findByTestId("price-base-input");

    fireEvent.change(screen.getByTestId("price-peak-output"), { target: { value: "8" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));

    await waitFor(() => expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(1));
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices$/);
    expect(body.rates).toEqual([
      { component: "output", period: "peak", context_min_tokens: 0, amount_nanos: "8000000000" },
    ]);
  });

  it("adds a context tier and submits its base and peak rows", async () => {
    renderEditor(makeModel());
    await screen.findByTestId("price-base-input");

    fireEvent.click(screen.getByTestId("price-tier-add"));
    fireEvent.change(screen.getByTestId("price-tier-0-threshold"), { target: { value: "128000" } });
    fireEvent.change(screen.getByTestId("price-tier-0-base-input"), { target: { value: "2" } });
    fireEvent.change(screen.getByTestId("price-tier-0-peak-output"), { target: { value: "3" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));

    await waitFor(() => expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(1));
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices$/);
    expect(body.rates).toEqual(
      expect.arrayContaining([
        { component: "input", period: "", context_min_tokens: 128000, amount_nanos: "2000000000" },
        { component: "output", period: "peak", context_min_tokens: 128000, amount_nanos: "3000000000" },
      ]),
    );
  });

  it("rejects duplicate thresholds without posting", async () => {
    renderEditor(makeModel());
    await screen.findByTestId("price-base-input");

    fireEvent.click(screen.getByTestId("price-tier-add"));
    fireEvent.click(screen.getByTestId("price-tier-add"));
    fireEvent.change(screen.getByTestId("price-tier-0-threshold"), { target: { value: "128000" } });
    fireEvent.change(screen.getByTestId("price-tier-1-threshold"), { target: { value: "128000" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));

    expect(await screen.findByText(translate("en", "price.tier.invalid"))).toBeInTheDocument();
    expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(0);
  });

  it("hides the peak column when the switch is off and restores entered values", async () => {
    renderEditor(makeModel());
    await screen.findByTestId("price-base-input");
    const peak = screen.getByTestId("price-peak-output");
    fireEvent.change(peak, { target: { value: "7" } });

    const toggle = screen.getByTestId("price-peak-pricing");
    fireEvent.click(toggle);
    expect(screen.queryByTestId("price-peak-output")).toBeNull();
    expect(screen.getByTestId("price-peak-disabled-hint")).toHaveTextContent(
      translate("en", "price.peakDisabledRatesHint"),
    );

    fireEvent.click(toggle);
    expect((screen.getByTestId("price-peak-output") as HTMLInputElement).value).toBe("7");
  });

  it("corrects a snapshot prefilled with peak rows, blocks delete, and reports recalculated rows", async () => {
    const original = makePrice({ usage_count: 3 });
    STATE.prices = [original];
    STATE.correctionPrice = {
      ...original,
      base: { ...original.base, output_nanos: "2000000000" },
    };
    renderEditor(makeModel());

    const correctButton = await screen.findByTestId("price-row-correct-7");
    const deleteButton = screen.getByTestId("price-row-delete-7") as HTMLButtonElement;
    expect(deleteButton.disabled).toBe(true);
    expect(deleteButton).toHaveAttribute("title", translate("en", "price.deleteBlocked"));

    fireEvent.click(correctButton);
    expect(screen.getByTestId("price-submit-correct")).toBeInTheDocument();
    expect(screen.queryByTestId("price-submit-append")).toBeNull();
    const effective = screen.getByTestId("price-effective-at") as HTMLInputElement;
    expect(effective.readOnly).toBe(true);
    const currency = screen.getByTestId("price-currency-readonly") as HTMLInputElement;
    expect(currency.readOnly).toBe(true);
    expect(currency.value).toBe("CNY");
    expect((screen.getByTestId("price-base-output") as HTMLInputElement).value).toBe("4");
    expect((screen.getByTestId("price-peak-output") as HTMLInputElement).value).toBe("8");

    fireEvent.change(screen.getByTestId("price-base-output"), { target: { value: "2" } });
    fireEvent.click(screen.getByTestId("price-submit-correct"));
    const confirm = await screen.findByRole("alertdialog");
    expect(confirm).toHaveTextContent(translate("en", "price.correctConfirm"));
    expect(within(confirm).getByRole("button", { name: "Confirm" })).toHaveClass("bg-red-600");
    expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices\/7\/correct$/)).toHaveLength(0);

    fireEvent.click(within(confirm).getByRole("button", { name: "Confirm" }));
    await waitFor(() =>
      expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices\/7\/correct$/)).toHaveLength(1),
    );
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices\/7\/correct$/);
    expect(body).not.toHaveProperty("currency");
    expect(body).not.toHaveProperty("effective_at");
    expect(body.base).toEqual({
      input_nanos: "75000000",
      output_nanos: "2000000000",
      cache_read_nanos: "15000000",
      cache_write_nanos: "50000000",
    });
    expect(body.rates).toEqual([
      { component: "output", period: "peak", context_min_tokens: 0, amount_nanos: "8000000000" },
    ]);

    const toastText = translate("en", "price.correctDone", { affected: 2, skipped: 1 });
    expect(await screen.findByText(toastText)).toBeInTheDocument();
    await waitFor(() => {
      const row = screen.getByTestId("price-version");
      expect(within(row).getByTestId("price-row-base")).toHaveTextContent("Output 2");
    });
    expect(screen.queryByTestId("price-submit-correct")).toBeNull();
  });

  it("preserves peak_hours when correcting while peak pricing is disabled", async () => {
    const peakHours = JSON.stringify({
      timezone: "Asia/Shanghai",
      windows: [{ days: [1, 2, 3, 4, 5], start: "09:00", end: "12:00" }],
    });
    STATE.prices = [makePrice({ peak_hours: peakHours })];
    renderEditor(makeModel({ enable_peak_pricing: false }));
    await screen.findByTestId("price-base-input");

    fireEvent.click(screen.getByTestId("price-row-correct-7"));
    expect((screen.getByTestId("peak-timezone") as HTMLSelectElement).value).toBe("Asia/Shanghai");
    expect(screen.queryByTestId("price-peak-output")).toBeNull();
    fireEvent.click(screen.getByTestId("price-submit-correct"));
    const confirm = await screen.findByRole("alertdialog");
    fireEvent.click(within(confirm).getByRole("button", { name: "Confirm" }));

    await waitFor(() =>
      expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices\/7\/correct$/)).toHaveLength(1),
    );
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices\/7\/correct$/);
    expect(body.peak_hours).toBe(peakHours);
    expect(body.rates).toEqual([
      { component: "output", period: "peak", context_min_tokens: 0, amount_nanos: "8000000000" },
    ]);
  });

  it("marks only a snapshot that is already effective as current", async () => {
    const future = makePrice({ id: 8, effective_at: "2999-01-01T00:00:00Z" });
    const past = makePrice({ id: 7, effective_at: "2000-01-01T00:00:00Z" });
    STATE.prices = [future, past];
    renderEditor(makeModel());
    await screen.findByTestId("price-versions");

    const rows = screen.getAllByTestId("price-version");
    expect(rows).toHaveLength(2);
    expect(within(rows[0]).queryByText(translate("en", "price.current"))).toBeNull();
    expect(within(rows[1]).getByText(translate("en", "price.current"))).toBeInTheDocument();
  });

  it("asks for confirmation before submitting when the base tier cache write price is zero", async () => {
    renderEditor(makeModel());
    await screen.findByTestId("price-base-input");
    fireEvent.change(screen.getByTestId("price-base-input"), { target: { value: "1" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(translate("en", "price.cacheWriteFreeWarning"));
    expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(0);

    fireEvent.click(within(dialog).getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(1));
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices$/);
    expect((body.base as Record<string, string>).input_nanos).toBe("1000000000");
    expect((body.base as Record<string, string>).cache_write_nanos).toBe("0");
  });

  it("disables deleting snapshots while a correction is in progress", async () => {
    STATE.prices = [makePrice({ id: 7, usage_count: 0 })];
    renderEditor(makeModel());
    const correct = await screen.findByTestId("price-row-correct-7");
    const del = screen.getByTestId("price-row-delete-7") as HTMLButtonElement;
    expect(del.disabled).toBe(false);

    fireEvent.click(correct);
    expect(del.disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: translate("en", "common.cancel") }));
    expect(del.disabled).toBe(false);
  });

  it("rebuilds the correction draft from the local peak-pricing toggle", async () => {
    STATE.prices = [
      makePrice({
        rates: [
          { id: 1, component: "input", period: "", context_min_tokens: 0, amount_nanos: "100000000" },
          { id: 2, component: "input", period: "offpeak", context_min_tokens: 0, amount_nanos: "200000000" },
          { id: 3, component: "output", period: "peak", context_min_tokens: 0, amount_nanos: "8000000000" },
        ],
      }),
    ];
    renderEditor(makeModel());
    await screen.findByTestId("price-row-correct-7");

    fireEvent.click(screen.getByTestId("price-peak-pricing"));
    fireEvent.click(screen.getByTestId("price-row-correct-7"));
    expect((screen.getByTestId("price-base-input") as HTMLInputElement).value).toBe("0.1");

    fireEvent.click(screen.getByTestId("price-submit-correct"));
    const confirm = await screen.findByRole("alertdialog");
    fireEvent.click(within(confirm).getByRole("button", { name: "Confirm" }));
    await waitFor(() =>
      expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices\/7\/correct$/)).toHaveLength(1),
    );
    expect(postBody(/^\/admin\/provider-model-groups\/1\/prices\/7\/correct$/).base).toMatchObject({
      input_nanos: "100000000",
    });
  });

  it("does not append peak rates when peak pricing is off", async () => {
    STATE.prices = [makePrice()];
    renderEditor(makeModel({ enable_peak_pricing: false }));
    await screen.findByTestId("price-base-input");

    fireEvent.click(screen.getByTestId("price-submit-append"));
    await waitFor(() => expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(1));
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices$/);
    expect(body.peak_hours).toBe("{}");
    expect(body.rates).toEqual([]);
  });

  it("saves unsaved settings before appending a snapshot", async () => {
    renderEditor(makeModel({ enable_peak_pricing: false }));
    await screen.findByTestId("price-base-input");

    fireEvent.click(screen.getByTestId("price-peak-pricing"));
    fireEvent.change(screen.getByTestId("price-base-input"), { target: { value: "0.075" } });
    fireEvent.change(screen.getByTestId("price-base-output"), { target: { value: "4" } });
    fireEvent.change(screen.getByTestId("price-base-cache_read"), { target: { value: "0.015" } });
    fireEvent.change(screen.getByTestId("price-base-cache_write"), { target: { value: "0.05" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));

    await waitFor(() => expect(calls("PUT", /^\/admin\/provider-model-groups\/1$/)).toHaveLength(1));
    const settings = calls("PUT", /^\/admin\/provider-model-groups\/1$/)[0];
    expect(JSON.parse(String(settings[1]?.body))).toMatchObject({ currency: "CNY", enable_peak_pricing: true });
    await waitFor(() => expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(1));
    // 设置必须先落库，否则服务端仍按关闭峰谷计价，刚填的峰值价会被静默忽略。
    const order = vi.mocked(api).mock.calls;
    expect(order.findIndex(([, init]) => init?.method === "PUT")).toBeLessThan(
      order.findIndex(([path, init]) => init?.method === "POST" && String(path).endsWith("/prices")),
    );
    expect(
      screen.queryByText(translate("en", "price.saveSettings") + ": " + translate("en", "price.settingsHint")),
    ).toBeNull();
  });

  it("does not append a snapshot when saving settings fails", async () => {
    STATE.settingsFailure = "settings rejected";
    renderEditor(makeModel({ enable_peak_pricing: false }));
    await screen.findByTestId("price-base-input");

    fireEvent.click(screen.getByTestId("price-peak-pricing"));
    fireEvent.click(screen.getByTestId("price-submit-append"));

    expect((await screen.findAllByText("settings rejected")).length).toBeGreaterThan(0);
    expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(0);
  });

  it("renders custom pricing fields and submits a per_call payload without token fields", async () => {
    renderEditor(makeModel({ protocol_types: ["custom-passthrough"] }));
    const mode = (await screen.findByTestId("price-pricing-mode")) as HTMLSelectElement;
    expect(mode.value).toBe("per_call");
    expect(screen.getByTestId("price-unit-price")).toBeInTheDocument();
    expect(screen.queryByTestId("price-usage-field")).toBeNull();
    expect(screen.queryByTestId("price-usage-aggregate")).toBeNull();
    // token 基础价、峰谷费率与峰谷时段编辑都不应出现在自定义协议下。
    expect(screen.queryByTestId("price-base-input")).toBeNull();
    expect(screen.queryByTestId("price-base-output")).toBeNull();
    expect(screen.queryByTestId("price-peak-output")).toBeNull();
    expect(screen.queryByTestId("price-tier-add")).toBeNull();
    expect(screen.queryByTestId("peak-timezone")).toBeNull();

    fireEvent.change(screen.getByTestId("price-unit-price"), { target: { value: "1000000000" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));

    await waitFor(() => expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(1));
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices$/);
    expect(body).toMatchObject({
      currency: "CNY",
      pricing_mode: "per_call",
      unit_price_nanos: "1000000000",
    });
    expect(typeof body.effective_at).toBe("string");
    expect(body).not.toHaveProperty("base");
    expect(body).not.toHaveProperty("rates");
    expect(body).not.toHaveProperty("peak_hours");
    expect(body).not.toHaveProperty("usage_field");
    expect(body).not.toHaveProperty("usage_aggregate");
  });

  it("submits a field payload with field path and aggregation when field pricing is selected", async () => {
    renderEditor(makeModel({ protocol_types: ["custom-passthrough"] }));
    fireEvent.change(await screen.findByTestId("price-pricing-mode"), { target: { value: "field" } });
    const aggregate = screen.getByTestId("price-usage-aggregate") as HTMLSelectElement;
    expect(aggregate.value).toBe("last");
    fireEvent.change(screen.getByTestId("price-usage-field"), { target: { value: "usage.total_tokens" } });
    fireEvent.change(aggregate, { target: { value: "sum" } });
    fireEvent.change(screen.getByTestId("price-unit-price"), { target: { value: "250" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));

    await waitFor(() => expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(1));
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices$/);
    expect(body).toMatchObject({
      pricing_mode: "field",
      unit_price_nanos: "250",
      usage_field: "usage.total_tokens",
      usage_aggregate: "sum",
    });
    expect(body).not.toHaveProperty("base");
    expect(body).not.toHaveProperty("rates");
    expect(body).not.toHaveProperty("peak_hours");
  });

  it("prefills custom pricing from the latest snapshot and hides correction", async () => {
    STATE.prices = [
      makePrice({
        id: 8,
        pricing_mode: "field",
        unit_price_nanos: "125",
        usage_field: "data.credits",
        usage_aggregate: "sum",
        base: { input_nanos: "0", output_nanos: "0", cache_read_nanos: "0", cache_write_nanos: "0" },
        rates: [],
      }),
    ];
    renderEditor(makeModel({ protocol_types: ["custom-passthrough"] }));
    const mode = (await screen.findByTestId("price-pricing-mode")) as HTMLSelectElement;
    await waitFor(() => expect(mode.value).toBe("field"));
    expect((screen.getByTestId("price-unit-price") as HTMLInputElement).value).toBe("125");
    expect((screen.getByTestId("price-usage-field") as HTMLInputElement).value).toBe("data.credits");
    expect((screen.getByTestId("price-usage-aggregate") as HTMLSelectElement).value).toBe("sum");
    expect(screen.getByTestId("price-row-custom")).toBeInTheDocument();
    expect(screen.queryByTestId("price-row-correct-8")).toBeNull();
  });

  it("rejects an invalid custom unit price and missing field path without posting", async () => {
    renderEditor(makeModel({ protocol_types: ["custom-passthrough"] }));
    fireEvent.change(await screen.findByTestId("price-unit-price"), { target: { value: "1.5" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));
    expect(await screen.findByText(translate("en", "price.custom.unitInvalid"))).toBeInTheDocument();
    expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(0);

    fireEvent.change(screen.getByTestId("price-unit-price"), { target: { value: "10" } });
    fireEvent.change(screen.getByTestId("price-pricing-mode"), { target: { value: "field" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));
    expect(await screen.findByText(translate("en", "price.custom.fieldRequired"))).toBeInTheDocument();
    expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(0);
  });

  it("renders five audio base inputs and submits them as nanos strings", async () => {
    renderEditor(makeModel());
    await screen.findByTestId("price-base-input");

    const audioValues: Record<string, string> = {
      input_character_nanos: "10000",
      input_audio_nanos: "6000000",
      output_audio_nanos: "12000000",
      input_second_nanos: "30000",
      output_second_nanos: "40000",
    };
    for (const [key, value] of Object.entries(audioValues)) {
      fireEvent.change(screen.getByTestId("price-base-" + key), { target: { value } });
    }
    fireEvent.change(screen.getByTestId("price-base-input"), { target: { value: "0" } });
    fireEvent.change(screen.getByTestId("price-base-output"), { target: { value: "4" } });
    fireEvent.change(screen.getByTestId("price-base-cache_read"), { target: { value: "0" } });
    fireEvent.change(screen.getByTestId("price-base-cache_write"), { target: { value: "0" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));

    await waitFor(() => expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(1));
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices$/);
    expect(body.base).toEqual({
      input_nanos: "0",
      output_nanos: "4000000000",
      cache_read_nanos: "0",
      cache_write_nanos: "0",
      ...audioValues,
    });
    for (const value of Object.values(body.base as Record<string, unknown>)) {
      expect(typeof value).toBe("string");
    }
  });

	it("prefills saved audio base prices and includes them in correction payloads", async () => {
		const base = makePrice().base;
    const original = makePrice({
      base: { ...base, input_character_nanos: "10000", output_audio_nanos: "12000000" },
    });
    STATE.prices = [original];
    STATE.correctionPrice = {
      ...original,
      base: { ...original.base, output_audio_nanos: "24000000" },
    };
    renderEditor(makeModel());
    const correctButton = await screen.findByTestId("price-row-correct-7");
    expect(screen.getByTestId("price-row-audio")).toHaveTextContent("0.00001");
    fireEvent.click(correctButton);
    expect((screen.getByTestId("price-base-input_character_nanos") as HTMLInputElement).value).toBe("10000");
    expect((screen.getByTestId("price-base-output_audio_nanos") as HTMLInputElement).value).toBe("12000000");
    fireEvent.change(screen.getByTestId("price-base-output_audio_nanos"), { target: { value: "24000000" } });
    fireEvent.click(screen.getByTestId("price-submit-correct"));
    const confirm = await screen.findByRole("alertdialog");
    fireEvent.click(within(confirm).getByRole("button", { name: "Confirm" }));
    await waitFor(() =>
      expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices\/7\/correct$/)).toHaveLength(1),
    );
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices\/7\/correct$/);
		expect(body.base).toMatchObject({
			input_character_nanos: "10000",
			output_audio_nanos: "24000000",
		});
	});

  it("omits zero audio base prices echoed by the server from correction payloads", async () => {
    STATE.prices = [
      makePrice({
        base: {
          ...makePrice().base,
          input_character_nanos: "0",
          input_audio_nanos: "0",
          output_audio_nanos: "0",
          input_second_nanos: "0",
          output_second_nanos: "0",
        },
      }),
    ];
    renderEditor(makeModel());
    await screen.findByTestId("price-row-correct-7");
    await waitFor(() =>
      expect((screen.getByTestId("price-base-input_character_nanos") as HTMLInputElement).value).toBe(""),
    );
    fireEvent.click(screen.getByTestId("price-row-correct-7"));
    expect((screen.getByTestId("price-base-output_audio_nanos") as HTMLInputElement).value).toBe("");
    fireEvent.click(screen.getByTestId("price-submit-correct"));
    const confirm = await screen.findByRole("alertdialog");
    fireEvent.click(within(confirm).getByRole("button", { name: "Confirm" }));
    await waitFor(() =>
      expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices\/7\/correct$/)).toHaveLength(1),
    );
    const body = postBody(/^\/admin\/provider-model-groups\/1\/prices\/7\/correct$/);
    expect(body.base).toEqual(makePrice().base);
  });

	it("rejects an invalid audio base price without posting", async () => {
    renderEditor(makeModel());
    await screen.findByTestId("price-base-input");
    fireEvent.change(screen.getByTestId("price-base-input_character_nanos"), { target: { value: "1.5" } });
    fireEvent.click(screen.getByTestId("price-submit-append"));
    expect(await screen.findByText(translate("en", "price.audio.invalid"))).toBeInTheDocument();
    expect(calls("POST", /^\/admin\/provider-model-groups\/1\/prices$/)).toHaveLength(0);
  });
});
