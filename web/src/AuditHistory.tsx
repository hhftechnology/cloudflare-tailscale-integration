import { useEffect, useState } from "react";
import { RefreshCw } from "lucide-react";
import { errorText, type Api } from "./api";
import { Banner, Button } from "./ui";
import { LoadingRows } from "./Loading";

type AuditEvent = {
  at: number;
  event: string;
  actor?: string;
  target?: string;
};
const eventNames: Record<string, string> = {
  "login-failed": "Failed local sign-in observed",
  login: "Signed in",
  setup: "Created initial administrator",
  recover: "Recovered account on the host",
  "enable-totp": "Enabled two-step verification",
  "recovery-code": "Used a recovery code",
};

function eventName(event: string) {
  const role = event.split("-").at(-1);
  if (event.startsWith("create-")) return "Created account · " + role;
  if (event.startsWith("set-role-")) return "Changed manual access · " + role;
  if (event.startsWith("oidc-group-"))
    return "Updated OpenID Connect access · " + role;
  return eventNames[event] || "Account event";
}

export function AuditHistory({ api }: { api: Api }) {
  const [events, setEvents] = useState<AuditEvent[]>();
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState("");
  const [reload, setReload] = useState(0);
  useEffect(() => {
    let current = true;
    api.get("/audit").then(
      ({ events }) => {
        if (!current) return;
        setEvents(events ?? []);
        setError("");
        setBusy(false);
      },
      (error: unknown) => {
        if (!current) return;
        setError(errorText(error));
        setBusy(false);
      },
    );
    return () => {
      current = false;
    };
  }, [api, reload]);

  const refreshing = busy && (events !== undefined || error !== "");

  return (
    <section className="panel" aria-labelledby="account-audit-title">
      <div className="panel-head stack">
        <div className="bar">
          <h2 id="account-audit-title">Account audit history</h2>
          <Button
            appearance="secondary"
            startIcon={RefreshCw}
            aria-disabled={busy}
            onClick={() => {
              if (busy) return;
              setBusy(true);
              setReload((value) => value + 1);
            }}
          >
            {refreshing ? "Refreshing…" : "Refresh"}
          </Button>
        </div>
        <p className="subtle">
          Latest 50 account events. Failed local sign-ins show at most one
          anonymous entry per five-minute window for the past 24 hours.
        </p>
      </div>
      {refreshing && (
        <span className="sr-only" role="status">
          Refreshing account activity…
        </span>
      )}
      {busy && !events && !error && (
        <LoadingRows label="Loading account activity…" />
      )}
      {error && (
        <div className="row">
          <Banner
            type="danger"
            title={
              events
                ? "Showing previously loaded account activity"
                : "Could not load account activity"
            }
          >
            {error}
          </Banner>
        </div>
      )}
      {events &&
        (events.length ? (
          <ul aria-label="Recent account events">
            {events.map(({ at, event, actor, target }, index) => {
              const time = new Date(at * 1000);
              return (
                <li className="row stack" key={index}>
                  <strong>{eventName(event)}</strong>
                  <div className="line subtle">
                    <time dateTime={time.toISOString()}>
                      {time.toLocaleString()}
                    </time>
                    {actor && <span>Actor: {actor}</span>}
                    {target && target !== actor && (
                      <span>Account: {target}</span>
                    )}
                  </div>
                </li>
              );
            })}
          </ul>
        ) : (
          <p className="row" role="status">
            No account events recorded.
          </p>
        ))}
    </section>
  );
}
