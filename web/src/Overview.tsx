import {
  ArrowUpRight,
  BookOpen,
  CircleCheck,
  CircleX,
  Cable,
  FolderGit2,
  Info,
  MessagesSquare,
  Network,
  Server,
  ShieldCheck,
  TriangleAlert,
  History,
  type LucideIcon,
} from "lucide-react";
import { NavItem } from "../yads/components/Nav/NavItem";
import { Heading } from "../yads/components/Text";
import { cn } from "../yads/lib/cn";
import { focusRing } from "../yads/lib/focus";
import type { State } from "./api";
import { Brand, Status } from "./ui";
import { version } from "../package.json";

const repo =
  "https://github.com/hhftechnology/cloudflare-tailscale-integration";
const links = [
  ["Documentation", repo + "/blob/main/README.md", BookOpen],
  ["Source on GitHub", repo, FolderGit2],
  ["Community forum", "https://forum.hhf.technology", MessagesSquare],
] as const;

export function ProjectLinks({ navigation = false }: { navigation?: boolean }) {
  if (navigation)
    return links.map(([label, href, Icon]) => (
      <NavItem
        key={href}
        href={href}
        render={<a target="_blank" rel="noopener noreferrer" />}
        startIcon={Icon}
        end={<ArrowUpRight size={14} aria-hidden />}
      >
        {label}
      </NavItem>
    ));
  return (
    <div className="project-links">
      {links.map(([label, href]) => (
        <a
          key={href}
          href={href}
          target="_blank"
          rel="noopener noreferrer"
          className={cn("rounded-xs", focusRing)}
        >
          {label}
          <ArrowUpRight size={14} aria-hidden />
        </a>
      ))}
    </div>
  );
}
export function Footer() {
  return (
    <section
      className="panel summary project-footer"
      aria-labelledby="project-title"
    >
      <Heading level={2} size="lg" className="line" id="project-title">
        <Info size={16} />
        Project
      </Heading>
      <div className="bar">
        <div className="line">
          <Brand />
          <code className="subtle">
            {import.meta.env.VITE_CTI_VERSION || `v${version}`}
          </code>
        </div>
        <ProjectLinks />
      </div>
    </section>
  );
}

type View = "Services" | "Connectors" | "Operations";
type Observed = { status?: string };
function health(items: Observed[]) {
  const good = items.filter((item) =>
    ["active", "connected", "ready", "online", "success"].includes(
      item.status ?? "",
    ),
  ).length;
  const failed = items.filter((item) =>
    ["failed", "error", "interrupted", "partial", "uncertain"].includes(
      item.status ?? "",
    ),
  ).length;
  return { good, failed, other: items.length - good - failed };
}
function HealthCard({
  label,
  items,
  explore,
}: {
  label: string;
  items: Observed[];
  explore: () => void;
}) {
  const { good, failed, other } = health(items);
  const percent = items.length ? Math.round((good * 100) / items.length) : 0;
  return (
    <div className="panel metric">
      <div className="bar">
        <strong>{label}</strong>
        <button
          className={cn("jump rounded-xs", focusRing)}
          aria-label={"Explore " + label}
          onClick={explore}
        >
          Explore
        </button>
      </div>
      <div className="line chart">
        <div className="health-ring">
          <svg
            viewBox="0 0 100 100"
            aria-hidden="true"
            fill="none"
            strokeWidth="12"
          >
            <circle cx="50" cy="50" r="42" stroke="currentColor" />
            <circle
              className="good"
              cx="50"
              cy="50"
              r="42"
              pathLength="100"
              stroke="currentColor"
              strokeDasharray={percent + " 100"}
            />
          </svg>
          <strong>{items.length ? percent + "%" : "–"}</strong>
        </div>
        <ul className="legend">
          <li>
            <CircleCheck className="good" />
            {label === "Deployment steps" ? "Success" : "Active"}{" "}
            <strong>{good}</strong>
          </li>
          <li>
            <TriangleAlert className="warn" />
            Inactive <strong>{other}</strong>
          </li>
          <li>
            <CircleX className="problem" />
            Errors <strong>{failed}</strong>
          </li>
        </ul>
      </div>
    </div>
  );
}

export function Overview({
  state,
  navigate,
}: {
  state: State;
  navigate: (target: View) => void;
}) {
  const { services, connectors, routes, operations } = state;
  const tunnels = connectors.filter((c) => c.kind === "cloudflare");
  const identities = connectors.filter((c) => c.kind !== "cloudflare");
  const heading = (
    Icon: LucideIcon,
    label: string,
    view: View,
    action: string,
  ) => (
    <div className="bar">
      <Heading level={2} size="lg" className="line">
        <Icon size={16} />
        {label}
      </Heading>
      <button
        className={cn("jump rounded-xs", focusRing)}
        onClick={() => navigate(view)}
      >
        {action}
      </button>
    </div>
  );
  function amounts(entries: [string, number][], primary = false) {
    return (
      <dl className={primary ? "counts totals" : "counts"}>
        {entries.map(([label, value]) => (
          <div key={label}>
            <dt className="subtle">{label}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
    );
  }
  const last = operations[0];
  return (
    <>
      {amounts(
        [
          ["Services", services.length],
          ["Active routes", health(routes).good],
          ["Cloudflare tunnels", tunnels.length],
          ["Tailscale identities", identities.length],
        ],
        true,
      )}
      <section className="panel summary">
        {heading(
          Cable,
          "Active configuration",
          "Connectors",
          "Manage connectors",
        )}
        <div>
          <strong>Revision {state.version}</strong>
          <p className="subtle">
            {state.version === 0
              ? "Add your first service, then review and apply the draft."
              : state.draft
                ? "A draft is waiting for review. These numbers show the applied revision."
                : "Showing the last applied revision."}
          </p>
        </div>
      </section>
      <section className="panel summary">
        {heading(
          Server,
          "Service destinations",
          "Services",
          services.length ? "View services" : "Set up services",
        )}
        {services.length ? (
          <dl className="counts">
            {services.map((s) => (
              <div key={s.id}>
                <dt className="subtle">{s.name}</dt>
                <dd>
                  <code>{s.target}</code>
                </dd>
              </div>
            ))}
          </dl>
        ) : (
          <p className="subtle">No services configured.</p>
        )}
      </section>
      <section className="panel summary">
        <Heading level={2} size="lg" className="line">
          <Network size={16} />
          Connection health
        </Heading>
        <div className="metrics">
          <HealthCard
            label="Cloudflare tunnels"
            items={tunnels}
            explore={() => navigate("Connectors")}
          />
          <HealthCard
            label="Tailscale identities"
            items={identities}
            explore={() => navigate("Connectors")}
          />
          <HealthCard
            label="Routes"
            items={routes}
            explore={() => navigate("Services")}
          />
        </div>
      </section>
      <section className="panel summary">
        {heading(ShieldCheck, "Route access", "Services", "Manage routes")}
        {amounts([
          ["Private", routes.filter((r) => !r.access).length],
          [
            "Cloudflare Access",
            routes.filter((r) => r.access === "protected").length,
          ],
          ["Public bypass", routes.filter((r) => r.access === "public").length],
        ])}
      </section>
      <section className="panel summary">
        {heading(History, "Latest operation", "Operations", "View history")}
        {last ? (
          <>
            <div className="line">
              <Status value={last.status} />
              <span className="subtle">{last.results.length} checks</span>
            </div>
            <div className="metrics">
              <HealthCard
                label="Deployment steps"
                items={last.results}
                explore={() => navigate("Operations")}
              />
              <div className="step-list">
                {last.results.slice(0, 4).map((r) => (
                  <div className="bar" key={r.id}>
                    <span>{r.name}</span>
                    <Status value={r.status} />
                  </div>
                ))}
              </div>
            </div>
          </>
        ) : (
          <p className="subtle">No changes applied yet.</p>
        )}
      </section>
    </>
  );
}
