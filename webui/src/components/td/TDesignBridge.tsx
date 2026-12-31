import type { ReactNode } from "react";
import { ConfigProvider } from "tdesign-react";
import zhCN from "tdesign-react/es/locale/zh_CN";
import enUS from "tdesign-react/es/locale/en_US";

import { useI18n } from "@/i18n";

// TDesignBridge 把 AIGate 现有解析语言（en / zh-CN）传给 TDesign ConfigProvider，
// 主题无需 JS 桥接：TDesign 暗色变量选择器原生就是 :root.dark，与现有 html.dark 一致。
export function TDesignBridge({ children }: { children: ReactNode }) {
  const { lang } = useI18n();
  return <ConfigProvider globalConfig={lang === "zh-CN" ? zhCN : enUS}>{children}</ConfigProvider>;
}
