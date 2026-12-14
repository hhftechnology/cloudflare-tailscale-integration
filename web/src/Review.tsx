import { useEffect, useState } from "react";
import { ArrowRight } from "lucide-react";
import type { Api, Draft, Preview, Import, Route } from "./api";
import { Banner, Checkbox, Form } from "./ui";

export function endpoint(config: Draft, route: Route) {
  const connector = config.connectors.find((c) => c.id === route.connectorId);
  return (
    route.hostname ??
    (connector?.hostname ?? connector?.name ?? "Node") + ":" + route.port
  );
}
function Affected({ before, after }: { before: Draft; after: Draft }) {
  function describe(config: Draft, id: string) {
    const route = config.routes.find((r) => r.id === id);
    if (!route) return null;
    const service = config.services.find((s) => s.id === route.serviceId);
    const connector = config.connectors.find((c) => c.id === route.connectorId);
    return [
      connector?.name,
      endpoint(config, route),
      route.access ?? "private",
      route.policyId,
      service?.name,
      service?.target,
      connector?.enabled ? "enabled" : "disabled",
    ]
      .filter(Boolean)
      .join(" · ");
  }
  const ids = new Set([...before.routes, ...after.routes].map((r) => r.id));
  return Array.from(ids).map((id) => {
    const old = describe(before, id),
      next = describe(after, id);
    if (old === next) return null;
    return (
      <div key={id} className="diff">
        {old && (
          <p>
            <strong>Before</strong> {old}
          </p>
        )}
        {next ? (
          <p>
            <strong>After</strong> {next}
          </p>
        ) : (
          <p>Remove this route</p>
        )}
      </div>
    );
  });
}
export function Review({
  api,
  review,
  active,
  draft,
  done,
  cancel,
  admin,
}: {
  api: Api;
  review: Preview;
  active: Draft;
  draft: Draft;
  done: () => void;
  cancel: () => void;
  admin: boolean;
}) {
  const [confirmed, setConfirmed] = useState(false);
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, []);
  const remaining = review.expiresAt
    ? Date.parse(review.expiresAt) - now
    : Infinity;
  const published = review.publicHosts ?? [];
  return (
    <Form
      submit="Apply changes"
      cancel={cancel}
      disabled={
        remaining <= 0 || (published.length > 0 && (!admin || !confirmed))
      }
      action={async () => {
        await api.post(
          "/drafts/{id}/apply",
          { reviewId: review.reviewId, confirmPublic: confirmed },
          draft.id,
        );
        done();
      }}
    >
      <p>
        Review changes to version {draft.version}. Applying may interrupt
        affected connections.
      </p>
      {remaining <= 60000 && (
        <Banner
          type="warning"
          title={
            remaining <= 0
              ? "Review expired"
              : "Review expires in less than a minute"
          }
        >
          Close this dialog and review the draft again to renew it.
        </Banner>
      )}
      <ul className="changes">
        {review.changes?.map((text, i) => (
          <li key={i}>{text}</li>
        ))}
      </ul>
      <Affected before={active} after={draft} />
      {review.warnings?.map((text, i) => (
        <Banner key={i} type="warning" title={text} />
      ))}
      {published.length > 0 && (
        <>
          <Banner
            type="danger"
            title="Anyone can reach these hostnames without signing in through Cloudflare."
          >
            {published.map((host) => (
              <span className="block" key={host}>
                {host}
              </span>
            ))}
          </Banner>
          <Checkbox
            label="I confirm public access for every hostname listed above"
            checked={confirmed}
            onCheckedChange={setConfirmed}
          />
        </>
      )}
    </Form>
  );
}

export function ImportTunnel({
  api,
  id,
  snapshot,
  done,
  cancel,
}: {
  api: Api;
  id: string;
  snapshot: Import;
  done: () => void;
  cancel: () => void;
}) {
  const [confirmed, setConfirmed] = useState(false);
  return (
    <Form
      submit="Create import draft"
      cancel={cancel}
      disabled={!snapshot.backupId || !confirmed}
      action={async () => {
        await api.post(
          "/connectors/{id}/adopt",
          { backupId: snapshot.backupId },
          id,
        );
        done();
      }}
    >
      <p>
        Tunnel version {snapshot.version} · {snapshot.routes?.length ?? 0}{" "}
        routes
      </p>
      {snapshot.routes?.map((r, i) => (
        <div className="line" key={i}>
          <code>{r.hostname}</code>
          <ArrowRight size={16} />
          <code>{r.target}</code>
          <span>
            {r.access === "protected"
              ? "Cloudflare Access"
              : r.access === "public"
                ? "Public"
                : "Unknown protection"}{" "}
            {r.policyId}
          </span>
        </div>
      ))}
      {snapshot.warnings?.map((text, i) => (
        <Banner type="warning" title={text} key={i} />
      ))}
      {snapshot.backupId ? (
        <p>
          Backup <code>{snapshot.backupId}</code>
        </p>
      ) : (
        <Banner
          type="danger"
          title="No backup is available. Keep management in Cloudflare."
        />
      )}
      <Checkbox
        label="Transfer this entire tunnel to the service manager on apply"
        checked={confirmed}
        onCheckedChange={setConfirmed}
      />
    </Form>
  );
}
