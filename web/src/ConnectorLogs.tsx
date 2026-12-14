import type { components, paths } from "./api.generated";

type LogsResponse =
  paths["/connectors/{id}/logs"]["get"]["responses"][200]["content"]["application/json"];
type ConnectorEvent = components["schemas"]["ConnectorEvent"];
type Health = components["schemas"]["WorkerHealth"]["status"];

const healthLabel: Record<Health, string> = {
  starting: "Starting",
  healthy: "Healthy",
  unhealthy: "Unhealthy",
  running: "Running; no health result",
  stopped: "Stopped",
  missing: "No worker container",
  unavailable: "Worker health unavailable",
};

function Entry({ event }: { event: ConnectorEvent }) {
  return (
    <>
      <time className="subtle" dateTime={event.lastAt}>
        {new Date(event.lastAt).toLocaleString()}
      </time>
      <p>
        {event.message}
        {event.count > 1 && <span> (×{event.count})</span>}
      </p>
    </>
  );
}

export function ConnectorLogs({
  logs,
  events,
  lastError,
  tunnelEvents,
  workerHealth,
  routeId,
}: LogsResponse & { routeId?: string }) {
  const history = events;
  const tunnel = tunnelEvents;
  const route =
    routeId && history?.filter((event) => event.routeId === routeId);
  return (
    <>
      {lastError && (
        <section className="panel summary">
          <h3>Last error</h3>
          <Entry event={lastError} />
        </section>
      )}
      {workerHealth && (
        <p>
          <strong>Worker health:</strong> {healthLabel[workerHealth.status]}
        </p>
      )}
      {route && route.length > 0 && (
        <section className="panel summary">
          <h3>Selected route</h3>
          <ul>
            {route.map((event, i) => (
              <li className="row" key={i}>
                <Entry event={event} />
              </li>
            ))}
          </ul>
        </section>
      )}
      <section className="panel summary">
        <h3>Connector activity</h3>
        {history && history.length > 0 ? (
          <ul>
            {history.map((event, i) => (
              <li className="row" key={i}>
                <Entry event={event} />
              </li>
            ))}
          </ul>
        ) : !events && logs.length > 0 ? (
          <pre>{logs.join("\n")}</pre>
        ) : (
          <p>No connector activity yet.</p>
        )}
      </section>
      {tunnel && tunnel.length > 0 && (
        <section className="panel summary">
          <h3>Tunnel diagnostics</h3>
          <p className="subtle">Recognized error categories, not raw output.</p>
          <ul>
            {tunnel.map((event, i) => (
              <li className="row" key={i}>
                <Entry event={event} />
              </li>
            ))}
          </ul>
        </section>
      )}
    </>
  );
}
