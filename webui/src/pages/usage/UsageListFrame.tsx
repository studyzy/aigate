import type { ReactNode } from "react";
import { Button } from "tdesign-react";

import { QueryError } from "@/components/ui/QueryError";
import { Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { formatNumber } from "@/lib/format";

interface UsageListFrameProps {
  note: string;
  filtered: boolean;
  filteredText: string;
  onClearFilters: () => void;
  error: unknown;
  onRetry: () => void;
  loading: boolean;
  empty: ReactNode;
  isEmpty: boolean;
  total: number;
  page: number;
  pageSize: number;
  onPage: (next: number) => void;
  children: ReactNode;
}

/** UsageListFrame 是轮次/会话列表的共享壳：说明、筛选横幅、错误/加载/空态、内容与分页。 */
export function UsageListFrame({
  note,
  filtered,
  filteredText,
  onClearFilters,
  error,
  onRetry,
  loading,
  empty,
  isEmpty,
  total,
  page,
  pageSize,
  onPage,
  children,
}: UsageListFrameProps): JSX.Element {
  const { t } = useI18n();
  return (
    <div>
      <p className="mb-3 text-xs text-slate-500">{note}</p>
      {filtered ? (
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-surface-raised px-3 py-2 text-xs text-slate-600">
          <span>{filteredText}</span>
          <Button theme="default" variant="outline" onClick={onClearFilters}>
            {t("usage.clearFilters")}
          </Button>
        </div>
      ) : null}
      {error ? (
        <QueryError error={error} onRetry={onRetry} />
      ) : loading ? (
        <Spinner label={t("common.loading")} />
      ) : (
        <>
          {isEmpty ? empty : children}
          {isEmpty ? null : (
            <div className="mt-3 flex items-center justify-between text-sm text-slate-600">
              <span>
                {formatNumber(total)} · {page}/{Math.max(1, Math.ceil(total / pageSize))}
              </span>
              <div className="flex gap-2">
                <Button theme="default" variant="outline" disabled={page <= 1} tag="button" onClick={() => onPage(page - 1)}>
                  {t("usage.prev")}
                </Button>
                <Button
                  theme="default"
                  variant="outline"
                  disabled={page * pageSize >= total}
                  tag="button"
                  onClick={() => onPage(page + 1)}
                >
                  {t("usage.next")}
                </Button>
              </div>
            </div>
          )}
        </>
      )}
    </div>
  );
}
