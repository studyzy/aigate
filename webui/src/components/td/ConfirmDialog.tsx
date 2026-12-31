import { Button } from "tdesign-react";

import { useI18n } from "@/i18n";
import { Dialog } from "./Dialog";

export function ConfirmDialog({
  open,
  title,
  description,
  confirmLabel,
  danger,
  busy,
  onConfirm,
  onCancel,
}: {
  open: boolean;
  title: string;
  description?: string;
  confirmLabel?: string;
  danger?: boolean;
  busy?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const { t } = useI18n();
  return (
    <Dialog
      open={open}
      role="alertdialog"
      ariaLabel={title}
      title={title}
      width={384}
      closeOnOverlayClick={false}
      closeBtn={false}
      onClose={onCancel}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={() => onCancel()}>
            {t("common.cancel")}
          </Button>
          <Button
            theme={danger ? "danger" : "primary"}
            disabled={busy}
            tag="button"
            onClick={() => onConfirm()}
          >
            {confirmLabel ?? t("common.confirm")}
          </Button>
        </>
      }
    >
      {description ? <p className="text-sm text-slate-600">{description}</p> : null}
    </Dialog>
  );
}
