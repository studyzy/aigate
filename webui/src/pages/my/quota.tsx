import { PageHeader } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";

export function MyQuotaPage() {
  const { t } = useI18n();
  return (
    <section>
      <PageHeader title={t("nav.myQuota")} />
    </section>
  );
}
