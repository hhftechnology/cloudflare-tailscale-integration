import { Skeleton } from "../yads/components/Skeleton";

function Rows({ count }: { count: number }) {
  return Array.from({ length: count }, (_, row) => (
    <div className="row" key={row}>
      <Skeleton.Text className="max-w-44" />
      <Skeleton.Text appearance="subtle" className="max-w-64" />
    </div>
  ));
}

export function LoadingRows({
  label,
  count = 3,
}: {
  label: string;
  count?: number;
}) {
  return (
    <>
      <span className="sr-only" role="status">
        {label}
      </span>
      <div aria-busy="true">
        <Rows count={count} />
      </div>
    </>
  );
}

function PanelPlaceholder({
  count,
  action = false,
}: {
  count: number;
  action?: boolean;
}) {
  return (
    <div className="panel">
      <div className="panel-head bar">
        <Skeleton.Text className="w-36 max-w-full" />
        {action && <Skeleton appearance="subtle" className="h-8 w-20" />}
      </div>
      <Rows count={count} />
    </div>
  );
}

type View =
  "Dashboard" | "Services" | "Connectors" | "Operations" | "Users" | "Settings";

export function ConfigurationLoading({ page }: { page: View }) {
  return (
    <>
      <span className="sr-only" role="status">
        Loading configuration…
      </span>
      <div className="stack" aria-busy="true">
        {page === "Dashboard" && (
          <div className="counts totals" aria-hidden="true">
            {[0, 1, 2, 3].map((tile) => (
              <div key={tile}>
                <Skeleton.Text size="sm" className="max-w-28" />
                <Skeleton.Text size="xl" className="max-w-12" />
              </div>
            ))}
          </div>
        )}
        {["Services", "Connectors", "Users"].includes(page) && (
          <div className="bar" aria-hidden="true">
            {page === "Services" && (
              <Skeleton.Text className="w-36 max-w-full" />
            )}
            <Skeleton className="h-8 w-24" />
          </div>
        )}
        <PanelPlaceholder
          count={page === "Users" ? 3 : page === "Dashboard" ? 1 : 2}
          action={page !== "Users"}
        />
        {page !== "Users" && (
          <PanelPlaceholder count={page === "Settings" ? 3 : 1} />
        )}
      </div>
    </>
  );
}
