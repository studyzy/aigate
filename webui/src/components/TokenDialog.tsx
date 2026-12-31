import { useRef, useState } from "react";
import { Button } from "tdesign-react";

import { useI18n } from "@/i18n";
import { Dialog } from "@/components/td/Dialog";
import { copyText } from "@/lib/clipboard";

/** TokenDialog 只在创建/rotate 后展示一次明文 token，title 可覆盖默认文案。 */
export function TokenDialog({
  token,
  onClose,
  title,
}: {
  token: string;
  onClose: () => void;
  title?: string;
}) {
  const { t } = useI18n();
  const [copied, setCopied] = useState(false);
  const preRef = useRef<HTMLPreElement>(null);
  const heading = title ?? t("key.oneTimeTitle");

  async function copy() {
    setCopied(await copyText(token, preRef.current));
  }

  return (
    <Dialog
      open
      role="dialog"
      ariaLabel={heading}
      title={heading}
      width={512}
      closeOnOverlayClick={false}
      closeBtn={false}
      onClose={onClose}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={() => void copy()}>
            {copied ? t("common.copied") : t("common.copy")}
          </Button>
          <Button theme="primary" onClick={() => onClose()}>
            {t("common.close")}
          </Button>
        </>
      }
    >
      <p className="mt-1 text-sm text-slate-600">{t("key.oneTimeHint")}</p>
      <pre ref={preRef} className="mt-3 overflow-x-auto rounded-lg bg-code p-3 text-xs text-emerald-300" data-testid="token-value">
        {token}
      </pre>
    </Dialog>
  );
}
