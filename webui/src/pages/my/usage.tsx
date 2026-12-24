import { PageHeader } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";

export function MyUsagePage() {
  const { t } = useI18n();
  return (
    <section>
      <PageHeader title={t("nav.myUsage")} />
    </section>
  );
}
