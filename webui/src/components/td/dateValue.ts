// dateValue 统一 DatePicker/TimePicker 显示格式与业务字符串格式：
// 业务格式固定为 YYYY-MM-DD / YYYY-MM-DDTHH:mm / HH:mm / YYYY-MM，
// 组件显示格式为 YYYY-MM-DD / YYYY-MM-DD HH:mm / HH:mm / YYYY-MM（无秒、无时区偏移）。
// 空值统一归一为 ""：TDesign 原始清空值 DatePicker=""、TimePicker=null、多选=[]；
// 若某业务 state 需要 null/[]，由该调用点显式转换，不在本模块里猜。

export type DateKind = "date" | "datetime-local" | "time" | "month";

const pad = (n: number) => String(n).padStart(2, "0");

function formatParts(kind: DateKind, ymd: string, ym: string, hm: string): string {
  switch (kind) {
    case "date":
      return ymd;
    case "datetime-local":
      return ymd + "T" + hm;
    case "time":
      return hm;
    case "month":
      return ym;
  }
}

export function fromPickerValue(kind: DateKind, raw: unknown): string {
  if (raw === undefined || raw === null || raw === "") return "";
  if (raw instanceof Date) {
    if (Number.isNaN(raw.getTime())) return "";
    const ymd = String(raw.getFullYear()) + "-" + pad(raw.getMonth() + 1) + "-" + pad(raw.getDate());
    const ym = String(raw.getFullYear()) + "-" + pad(raw.getMonth() + 1);
    const hm = pad(raw.getHours()) + ":" + pad(raw.getMinutes());
    return formatParts(kind, ymd, ym, hm);
  }
  const s = String(raw).trim();
  if (!s) return "";
  const dateM = s.match(/(\d{4}-\d{2}-\d{2})/);
  const hmM = s.match(/(\d{2}:\d{2})/);
  const ymM = s.match(/(\d{4}-\d{2})/);
  switch (kind) {
    case "date":
      return dateM ? dateM[1] : "";
    case "datetime-local":
      return dateM && hmM ? dateM[1] + "T" + hmM[1] : "";
    case "time":
      return hmM ? hmM[1] : "";
    case "month":
      return ymM ? ymM[1] : "";
  }
}

export function toPickerText(kind: DateKind, value: string | null | undefined): string {
  if (value === null || value === undefined) return "";
  const s = value.trim();
  if (!s) return "";
  const out = fromPickerValue(kind, s);
  return kind === "datetime-local" ? out.replace("T", " ") : out;
}
