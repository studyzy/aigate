// numberValue 仅服务白名单用 InputNumber 的字段：在 InputNumber（数值/空值）与原有 string 表单 state 之间做转换，
// 不做 clamp 或新增范围校验，保持原有提交校验行为不变。
// 注意：旧 <Input type="number"> 默认保持字符串语义，不走本模块；
// 旧代码用 Number(e.target.value)（清空变 0）的字段必须在调用点显式转 0，不能套用本模块的 "" 语义。
// 超过 16 位有效数字的值不要走 Number()，保留字符串或启用 InputNumber 的 largeNumber 策略。

export function toNumberInputValue(value: string | number | null | undefined): number | undefined {
  if (value === "" || value === null || value === undefined) return undefined;
  const n = Number(value);
  return Number.isFinite(n) ? n : undefined;
}

export function fromNumberInputValue(value: unknown): string {
  if (value === undefined || value === null || value === "") return "";
  return String(value);
}

// 仅用于旧代码用 Number(e.target.value)、清空得到 0 的字段：显式选择 0 语义。
export function fromNumberInputValueAsNumber(value: unknown): number {
  if (value === undefined || value === null || value === "") return 0;
  const n = Number(value);
  return Number.isFinite(n) ? n : 0;
}
