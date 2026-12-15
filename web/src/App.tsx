import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import {
  Activity,
  LayoutDashboard,
  Boxes,
  Cable,
  Cloud,
  CloudDownload,
  FileDiff,
  Globe,
  KeyRound,
  Lock,
  Logs,
  Moon,
  Network,
  Pencil,
  Play,
  Plus,
  RefreshCw,
  RotateCw,
  Search,
  Server,
  Settings,
  Square,
  Sun,
  Trash2,
  UserRound,
  Users,
} from "lucide-react";
import {
  client,
  errorText,
  provider,
  writable,
  type Api,
  type Connector,
  type Draft,
  type Route,
  type Service,
  type Session,
  type State,
  type User,
} from "./api";
import { Account, EditUser, SignIn } from "./Account";
import { AuditHistory } from "./AuditHistory";
import { ConfigurationLoading, LoadingRows } from "./Loading";
import { Skeleton } from "../yads/components/Skeleton";
import { InputGroup } from "../yads/components/Input";
import {
  eligible,
  ServiceEditor,
  ConnectorEditor,
  RouteEditor,
} from "./editors";
import { endpoint, ImportTunnel, Review } from "./Review";
import { Badge, Banner, Button, Dialog, Form, Status } from "./ui";

import { Overview, ProjectLinks, Footer } from "./Overview";
import { Updates, UpdateBanner, useUpdates } from "./Updates";
import { ConnectorLogs } from "./ConnectorLogs";

import { AppShell } from "../yads/components/AppShell/AppShell";
import { MobileNav } from "../yads/components/Nav/MobileNav";
import { SideNav } from "../yads/components/Nav/SideNav";
import { NavItem } from "../yads/components/Nav/NavItem";
import { TopBar } from "../yads/components/TopBar/TopBar";
import { Heading, Text } from "../yads/components/Text";
import { cn } from "../yads/lib/cn";
import { focusRing } from "../yads/lib/focus";

export function App() {
  const [session, setSession] = useState<Session>();
  const [error, setError] = useState("");
  useEffect(() => {
    client()
      .get("/session")
      .then(setSession)
      .catch((e) => setError(errorText(e)));
  }, []);
  const api = useMemo(
    () =>
      client(session?.csrf, () =>
        setSession({ setup: false, oidc: !!session?.oidc }),
      ),
    [session?.csrf, session?.oidc],
  );
  if (error)
    return (
      <main className="gate">
        <Banner
          type="danger"
          title={error}
          action={<Button onClick={() => location.reload()}>Retry</Button>}
        />
      </main>
    );
  if (!session)
    return (
      <main className="gate">
        <span className="sr-only" role="status">
          Connecting to the manager…
        </span>
        <div className="login stack" aria-busy="true">
          <Skeleton.Text size="lg" className="max-w-44" />
          <Skeleton.Text className="max-w-24" />
          <Skeleton className="h-9 w-full" />
          <Skeleton.Text className="max-w-24" />
          <Skeleton className="h-9 w-full" />
          <Skeleton className="h-10 w-full" />
        </div>
      </main>
    );
  if (!session.user) return <SignIn session={session} done={setSession} />;
  return (
    <Dashboard
      api={api}
      user={session.user}
      logout={() => setSession({ setup: false, oidc: session.oidc })}
      enrolled={() =>
        setSession({ ...session, user: { ...session.user!, totp: true } })
      }
    />
  );
}
type DashboardProps = {
  api: Api;
  user: User;
  logout: () => void;
  enrolled: () => void;
};
const tabs = {
  Dashboard: LayoutDashboard,
  Services: Boxes,
  Connectors: Cable,
  Operations: Activity,
  Users,
  Settings,
};
type Page = keyof typeof tabs;
type Modal = { title: string; content: ReactNode };

function count(value: number, label: string) {
  return value + " " + label + (value === 1 ? "" : "s");
}

function Empty({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="empty stack">
      <div className="schematic" aria-hidden="true">
        <Network />
        <span />
        <Server />
        <span />
        <Cloud />
      </div>
      <h2>{title}</h2>
      {children}
    </div>
  );
}
function EditButtons({
  edit,
  remove,
  name,
}: {
  edit: () => void;
  remove: () => void;
  name: string;
}) {
  return (
    <div className="line tight">
      <Button
        appearance="ghost"
        aria-label={"Edit " + name}
        startIcon={Pencil}
        onClick={edit}
      />
      <Button
        appearance="ghost"
        aria-label={"Remove " + name}
        startIcon={Trash2}
        onClick={remove}
      />
    </div>
  );
}

export function Dashboard({ api, user, logout, enrolled }: DashboardProps) {
  const [state, setState] = useState<State>();
  const [users, setUsers] = useState<User[]>();
  const [usersError, setUsersError] = useState("");
  const [hash, setHash] = useState(() => location.hash);
  const candidate = hash.slice(1) as Page;
  const page =
    Object.hasOwn(tabs, candidate) &&
    (candidate !== "Users" || user.role === "admin")
      ? candidate
      : "Dashboard";
  const [collapsed, setCollapsed] = useState(false);
  useEffect(() => {
    const sync = () => setHash(location.hash);
    window.addEventListener("hashchange", sync);
    window.addEventListener("popstate", sync);
    return () => {
      window.removeEventListener("hashchange", sync);
      window.removeEventListener("popstate", sync);
    };
  }, []);
  const [modal, setModal] = useState<Modal>();
  const [error, setError] = useState("");
  const [pending, setPending] = useState(false),
    [actionError, setActionError] = useState("");
  const [activeView, setActiveView] = useState(false);
  const [search, setSearch] = useState("");
  const [dark, setDark] = useState(
    () => localStorage.getItem("theme") !== "light",
  );
  const generation = useRef(0);
  const main = useRef<HTMLElement>(null);
  const admin = user.role === "admin",
    edit = admin || user.role === "operator";
  const updates = useUpdates(api, state?.updates);
  const draft = edit ? state?.draft : undefined;
  const editing = !!draft && !activeView;
  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    localStorage.setItem("theme", dark ? "dark" : "light");
  }, [dark]);
  async function refresh() {
    const stamp = ++generation.current;
    const apply = (update: () => void) => {
      if (stamp === generation.current) update();
    };
    await Promise.all([
      api.get("/state").then(
        (value) =>
          apply(() => {
            setState(value);
            setError("");
          }),
        (error: unknown) => apply(() => setError(errorText(error))),
      ),
      page === "Users" && admin
        ? api.get("/users").then(
            ({ users }) =>
              apply(() => {
                setUsers(users ?? []);
                setUsersError("");
              }),
            (error: unknown) => apply(() => setUsersError(errorText(error))),
          )
        : undefined,
    ]);
  }

  useEffect(() => {
    if (modal || pending) return;
    void refresh();
    const timer = setInterval(
      () => {
        if (!document.hidden) void refresh();
      },
      page === "Operations" ? 3000 : 12000,
    );
    return () => {
      clearInterval(timer);
      generation.current++;
    };
  }, [page, modal, api, pending]);
  useEffect(() => {
    setSearch("");
    if (main.current) main.current.scrollTop = 0;
  }, [page]);
  function navigate(target: Page) {
    const next = "#" + target;
    if (location.hash !== next) history.pushState(null, "", next);
    setHash(next);
    setSearch("");
  }
  const close = () => setModal(undefined);
  function finish(target?: Page) {
    close();
    setActiveView(false);
    setSearch("");
    if (target) navigate(target);
  }
  function show(title: string, content: ReactNode) {
    setModal({ title, content });
  }
  async function query(action: () => Promise<void>) {
    if (pending) return;
    setPending(true);
    setActionError("");
    try {
      await action();
    } catch (e) {
      setActionError(errorText(e));
    } finally {
      setPending(false);
    }
  }
  function openLogs(c: Connector, routeId?: string) {
    void query(async () => {
      const data = await api.get("/connectors/{id}/logs", c.id);
      show(c.name + " logs", <ConnectorLogs {...data} routeId={routeId} />);
    });
  }
  function confirm(
    title: string,
    message: ReactNode,
    submit: string,
    action: () => Promise<unknown>,
    destructive = false,
  ) {
    show(
      title,
      <Form
        submit={submit}
        cancel={close}
        destructive={destructive}
        action={async () => {
          await action();
          finish();
        }}
      >
        {message}
      </Form>,
    );
  }
  const config = editing ? draft : state;
  const actions = edit && !state?.migrationRequired && (!draft || editing);
  async function save(config: Draft) {
    await api.post("/draft", writable(config));
    finish();
  }
  function content(config: Draft, state: State) {
    const editor = { config, save, cancel: close };
    function remove(
      type: "services" | "connectors" | "routes",
      id: string,
      name: string,
    ) {
      const routes = config.routes.filter(
        (r) => r.id !== id && r.serviceId !== id && r.connectorId !== id,
      );
      const count = config.routes.length - routes.length;
      confirm(
        "Remove " + name + "?",
        <p>
          {count} {count === 1 ? "route" : "routes"} will be removed on apply.
          The active configuration stays unchanged until review.
        </p>,
        "Remove from draft",
        () =>
          save({
            ...config,
            [type]: config[type].filter((item) => item.id !== id),
            routes,
          }),
        true,
      );
    }
    function routeEditor(service: Service, item?: Route) {
      show(
        item ? "Edit route" : "Add route",
        <RouteEditor
          {...editor}
          api={api}
          admin={admin}
          item={item}
          service={service}
        />,
      );
    }
    function routeRow(service: Service, r: Route) {
      const connector = config.connectors.find((c) => c.id === r.connectorId);
      const cloud = connector?.kind === "cloudflare";
      const access = r.access;
      const name = endpoint(config, r);
      return (
        <li className="row route" key={r.id}>
          <div className="line">
            <span className="port">{cloud ? <Cloud /> : <Network />}</span>
            <div className="line connector-name">
              <strong>{connector?.name}</strong>
              <span className="subtle">
                {connector && provider[connector.kind]}
              </span>
            </div>
          </div>
          <div className="route-endpoint">
            <span className="route-field-name subtle">Endpoint</span>
            <code>{name}</code>
            {r.error && <p className="problem">{r.error}</p>}
          </div>
          <div>
            <Badge
              color={access === "public" ? "orange" : cloud ? "blue" : "indigo"}
              startIcon={
                access === "public"
                  ? Globe
                  : access === "protected"
                    ? KeyRound
                    : Lock
              }
            >
              {access === "public"
                ? "Public"
                : access === "protected"
                  ? "Access"
                  : "Private"}
            </Badge>
          </div>
          <div>
            <Status value={editing ? "draft" : r.status} />
          </div>
          {actions && (admin || !cloud) && (
            <EditButtons
              name={"route " + name}
              edit={() => routeEditor(service, r)}
              remove={() => remove("routes", r.id, "route " + name)}
            />
          )}
        </li>
      );
    }
    function servicePanel(s: Service) {
      const routes = config.routes.filter((r) => r.serviceId === s.id);
      const connectors = eligible(config, s, admin);
      return (
        <article className="panel service" key={s.id}>
          <div className="bar panel-head service-head">
            <div className="line">
              <span className="tile">
                <Server size={20} />
              </span>
              <h2>{s.name}</h2>
            </div>
            <code className="subtle">{s.target}</code>
            <div className="line">
              {actions && connectors.length > 0 && (
                <Button
                  startIcon={Plus}
                  appearance="secondary"
                  onClick={() => routeEditor(s)}
                >
                  Add route
                </Button>
              )}
              {actions && admin && (
                <EditButtons
                  name={s.name}
                  edit={() =>
                    show("Edit service", <ServiceEditor {...editor} item={s} />)
                  }
                  remove={() => remove("services", s.id, s.name)}
                />
              )}
            </div>
          </div>
          {routes.length > 0 ? (
            <ul aria-label={s.name + " routes"}>
              {routes.map((r) => routeRow(s, r))}
            </ul>
          ) : (
            <div className="row line subtle">
              No routes assigned.
              {!connectors.length && actions && admin && (
                <Button
                  appearance="ghost"
                  startIcon={Cable}
                  onClick={() => navigate("Connectors")}
                >
                  Set up a connector
                </Button>
              )}
            </div>
          )}
        </article>
      );
    }
    if (page === "Settings")
      return (
        <div className="stack">
          <Updates {...updates} admin={admin} />
          {admin && <AuditHistory api={api} />}
        </div>
      );
    if (page === "Dashboard")
      return (
        <>
          <UpdateBanner
            status={updates.status}
            open={() => navigate("Settings")}
          />
          <Overview state={state} navigate={navigate} />
        </>
      );
    if (page === "Services") {
      const q = search.trim().toLowerCase();
      const services = config.services.filter((s) =>
        [
          s.name,
          s.target,
          ...config.routes
            .filter((r) => r.serviceId === s.id)
            .map((r) => endpoint(config, r)),
        ]
          .join(" ")
          .toLowerCase()
          .includes(q),
      );
      return (
        <>
          <div className="bar heading services-heading">
            <div>
              <p className="subtle">
                {count(config.services.length, "service")} ·{" "}
                {count(config.routes.length, "route")} ·{" "}
                {count(config.connectors.length, "connector")}
              </p>
            </div>
            <div className="line service-actions">
              {config.services.length > 0 && (
                <div className="search-box">
                  <InputGroup>
                    <InputGroup.Addon align="inline-start" icon={Search} />
                    <InputGroup.Input
                      type="search"
                      placeholder="Search services or hosts"
                      aria-label="Search services"
                      value={search}
                      onChange={(e) => setSearch(e.target.value)}
                    />
                  </InputGroup>
                </div>
              )}
              {admin && !draft && state.version === 0 && (
                <Button
                  appearance="secondary"
                  startIcon={CloudDownload}
                  onClick={() =>
                    confirm(
                      "Import legacy settings?",
                      <p>
                        Read deployment settings into a one-time draft. Review
                        the destination and forwarded ports before applying.
                      </p>,
                      "Import draft",
                      () => api.post("/legacy", {}),
                    )
                  }
                >
                  Import legacy settings
                </Button>
              )}
              {actions && admin && (
                <Button
                  startIcon={Plus}
                  onClick={() =>
                    show("Add service", <ServiceEditor {...editor} />)
                  }
                >
                  Add service
                </Button>
              )}
            </div>
          </div>
          {!config.services.length ? (
            <Empty title="No services yet">
              <p>
                {admin
                  ? "Add an app destination, then choose which connections can reach it."
                  : "An admin can add an app destination here."}
              </p>
            </Empty>
          ) : services.length ? (
            services.map(servicePanel)
          ) : (
            <Empty title="No matching services">
              <Button appearance="secondary" onClick={() => setSearch("")}>
                Clear search
              </Button>
            </Empty>
          )}
        </>
      );
    }
    if (page === "Connectors")
      return (
        <>
          <div className="bar heading">
            {actions && admin && (
              <Button
                startIcon={Plus}
                onClick={() =>
                  show("Add connector", <ConnectorEditor {...editor} />)
                }
              >
                Add connector
              </Button>
            )}
          </div>
          {!config.connectors.length && (
            <Empty title="No connectors yet">
              <p>
                Connect a Tailscale identity or a Cloudflare tunnel to start
                routing.
              </p>
            </Empty>
          )}
          {config.connectors.map((c) => {
            const cloud = c.kind === "cloudflare";
            const live = state.connectors.find((x) => x.id === c.id);
            const linked = state.routes.filter((r) => r.connectorId === c.id);
            function lifecycle(action: "start" | "stop" | "restart") {
              const verb = action[0]!.toUpperCase() + action.slice(1);
              confirm(
                verb + " " + c.name + "?",
                <>
                  <p>
                    This acts on the running connector immediately.{" "}
                    {linked.length} routes may be interrupted.
                  </p>
                  {linked.map((r) => (
                    <p key={r.id}>
                      {state.services.find((s) => s.id === r.serviceId)?.name} ·{" "}
                      <code>{endpoint(state, r)}</code>
                    </p>
                  ))}
                </>,
                verb,
                () =>
                  api.post(
                    ("/connectors/{id}/" +
                      action) as `/connectors/{id}/${typeof action}`,
                    {},
                    c.id,
                  ),
                action === "stop",
              );
            }
            return (
              <article key={c.id} className="panel">
                <div className="bar panel-head">
                  <div className="line">
                    <span className="tile">
                      {cloud ? <Cloud /> : <Network />}
                    </span>
                    <div>
                      <h2>{c.name}</h2>
                      <p className="subtle">
                        {provider[c.kind]} ·{" "}
                        {cloud
                          ? c.mode === "managed"
                            ? "Managed here"
                            : "Managed in Cloudflare"
                          : c.hostname}
                      </p>
                    </div>
                  </div>
                  <div className="line">
                    <span>Desired · {c.enabled ? "Enabled" : "Disabled"}</span>
                    <Status
                      value={live?.status ?? (editing ? "draft" : "unknown")}
                    />
                    {admin && actions && (
                      <EditButtons
                        name={c.name}
                        edit={() =>
                          show(
                            "Edit connector",
                            <ConnectorEditor {...editor} item={c} />,
                          )
                        }
                        remove={() => remove("connectors", c.id, c.name)}
                      />
                    )}
                  </div>
                </div>
                {live?.error && <div className="row problem">{live.error}</div>}
                {live && (
                  <div className="row line">
                    <Button
                      appearance="secondary"
                      startIcon={Logs}
                      disabled={pending}
                      onClick={() => openLogs(c)}
                    >
                      Logs
                    </Button>
                    {admin && !editing && (
                      <>
                        <Button
                          appearance="ghost"
                          startIcon={Play}
                          disabled={!live.enabled || live.status === "active"}
                          onClick={() => lifecycle("start")}
                        >
                          Start
                        </Button>
                        <Button
                          appearance="ghost"
                          startIcon={Square}
                          disabled={live.status === "stopped"}
                          onClick={() => lifecycle("stop")}
                        >
                          Stop
                        </Button>
                      </>
                    )}
                    {edit && !editing && (
                      <Button
                        appearance="ghost"
                        startIcon={RotateCw}
                        disabled={!live.enabled || live.status === "stopped"}
                        onClick={() => lifecycle("restart")}
                      >
                        Restart
                      </Button>
                    )}
                    {cloud && admin && c.mode === "external" && !draft && (
                      <Button
                        appearance="secondary"
                        startIcon={CloudDownload}
                        disabled={pending}
                        onClick={() =>
                          query(async () => {
                            const snapshot = await api.post(
                              "/connectors/{id}/import",
                              {},
                              c.id,
                            );
                            show(
                              "Review tunnel import",
                              <ImportTunnel
                                api={api}
                                id={c.id}
                                snapshot={snapshot}
                                done={finish}
                                cancel={close}
                              />,
                            );
                          })
                        }
                      >
                        Preview import
                      </Button>
                    )}
                  </div>
                )}
              </article>
            );
          })}
        </>
      );
    if (page === "Operations")
      return (
        <>
          {!state.operations?.length && (
            <Empty title="No operations yet">
              <p>After you apply changes, each result appears here.</p>
            </Empty>
          )}
          {state.operations?.map((op) => (
            <article className="panel" key={op.id}>
              <div className="bar panel-head">
                <div className="line">
                  <Status value={op.status} />
                  <time>{new Date(op.createdAt).toLocaleString()}</time>
                </div>
                {edit &&
                  op === state.operations[0] &&
                  ["failed", "partial", "interrupted", "uncertain"].includes(
                    op.status,
                  ) && (
                    <Button
                      appearance="secondary"
                      startIcon={RotateCw}
                      onClick={() =>
                        confirm(
                          "Retry outstanding changes?",
                          <p>Completed routes will be left in place.</p>,
                          "Retry",
                          () => api.post("/operations/{id}/retry", {}, op.id),
                        )
                      }
                    >
                      Retry outstanding
                    </Button>
                  )}
              </div>
              <ul>
                {op.results?.map((result, i) => {
                  const route = state.routes?.find((r) => r.id === result.id);
                  const connector =
                    result.status !== "success" && route
                      ? state.connectors?.find(
                          (c) => c.id === route.connectorId,
                        )
                      : undefined;
                  return (
                    <li className="row bar" key={i}>
                      <div>
                        <strong>{result.name}</strong>
                        {result.error && (
                          <p className="problem">{result.error}</p>
                        )}
                      </div>
                      <div className="line">
                        <Status value={result.status} />
                        {connector && (
                          <Button
                            appearance="secondary"
                            startIcon={Logs}
                            disabled={pending}
                            onClick={() => openLogs(connector, result.id)}
                          >
                            View connector logs
                          </Button>
                        )}
                      </div>
                    </li>
                  );
                })}
              </ul>
            </article>
          ))}
        </>
      );
    function editUser(account?: User) {
      show(
        account ? "Edit user" : "Add user",
        <EditUser
          api={api}
          user={account}
          cancel={close}
          done={async () => (account?.id === user.id ? logout() : finish())}
        />,
      );
    }
    return (
      <>
        <div className="bar heading">
          <Button startIcon={Plus} onClick={() => editUser()}>
            Add user
          </Button>
        </div>
        {usersError && (
          <Banner
            type="danger"
            title={
              users ? "Showing previously loaded users" : "Could not load users"
            }
            action={<Button onClick={() => void refresh()}>Retry users</Button>}
          >
            {usersError}
          </Banner>
        )}
        {!users && !usersError && (
          <div className="panel">
            <LoadingRows label="Loading users…" />
          </div>
        )}
        {users?.length === 0 && (
          <p className="panel panel-head">No users found.</p>
        )}
        {!!users?.length && (
          <ul className="panel">
            {users.map((u) => (
              <li className="bar row" key={u.id}>
                <div>
                  <h2>{u.username}</h2>
                  <p className="subtle">
                    {u.oidc
                      ? "OpenID Connect"
                      : u.totp
                        ? "Local · Two-step verification"
                        : "Local"}
                  </p>
                </div>
                <div className="line">
                  <Badge color={u.role === "pending" ? "amber" : "neutral"}>
                    {u.role}
                  </Badge>
                  <Button appearance="secondary" onClick={() => editUser(u)}>
                    Edit user
                  </Button>
                </div>
              </li>
            ))}
          </ul>
        )}
      </>
    );
  }
  const logo = (
    <img
      className="size-full object-contain"
      width="40"
      height="40"
      src="/favicon.svg"
      alt="HHF Technology"
    />
  );
  const themeLabel = dark ? "Light theme" : "Dark theme";
  const navItems = (showIcons: boolean) => (
    <SideNav.Section header="Workspace">
      {(Object.keys(tabs) as Page[])
        .filter((name) => admin || name !== "Users")
        .map((name) => (
          <NavItem
            key={name}
            href={"#" + name}
            selected={page === name}
            startIcon={showIcons ? tabs[name] : undefined}
            onClick={(event) => {
              if (
                event.button !== 0 ||
                event.altKey ||
                event.ctrlKey ||
                event.metaKey ||
                event.shiftKey
              )
                return;
              event.preventDefault();
              navigate(name);
            }}
          >
            {name}
          </NavItem>
        ))}
    </SideNav.Section>
  );

  return (
    <>
      <AppShell>
        <SideNav
          aria-label="Dashboard"
          collapsed={collapsed}
          onCollapsedChange={setCollapsed}
          logo={logo}
          top={
            collapsed ? undefined : (
              <Text size="sm" className="px-2">
                Tunnel Manager
              </Text>
            )
          }
          bottom={
            collapsed ? undefined : (
              <SideNav.Section header="Project">
                <ProjectLinks navigation />
              </SideNav.Section>
            )
          }
        >
          {navItems(collapsed)}
        </SideNav>
        <AppShell.Page>
          <TopBar
            start={
              <Heading level={1} size="xl">
                {page}
              </Heading>
            }
            end={
              <div className="flex min-w-0 items-center gap-1">
                <Button
                  appearance="ghost"
                  aria-label={themeLabel}
                  startIcon={dark ? Sun : Moon}
                  onClick={() => setDark(!dark)}
                />
                <Button
                  appearance="ghost"
                  aria-label="Refresh state"
                  startIcon={RefreshCw}
                  onClick={() => void refresh()}
                />

                <Button
                  aria-label="Account"
                  appearance="secondary"
                  startIcon={UserRound}
                  onClick={() =>
                    show(
                      "Account",
                      <Account
                        api={api}
                        user={user}
                        logout={logout}
                        enrolled={enrolled}
                        close={close}
                      />,
                    )
                  }
                >
                  <span className="max-sm:hidden">Account</span>
                </Button>
              </div>
            }
          />
          <AppShell.Content ref={main}>
            {state?.migrationRequired && (
              <Banner type="warning" title="Migration required">
                {draft
                  ? "Save a copy of your changes and discard this draft before importing legacy settings."
                  : admin
                    ? "Back up the old container and its state. Open Services and choose Import legacy settings. Stop the old connector before applying."
                    : "An administrator must import the old configuration before you can edit routes."}{" "}
                <a
                  href="https://github.com/hhftechnology/cloudflare-tailscale-integration/blob/main/MIGRATION.md"
                  className={cn(
                    "rounded-xs underline underline-offset-2",
                    focusRing,
                  )}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  Migration guide
                </a>
              </Banner>
            )}
            {error && (
              <Banner
                type="danger"
                title={
                  state
                    ? "Showing previously loaded configuration"
                    : "Could not load configuration"
                }
                action={<Button onClick={() => void refresh()}>Retry</Button>}
              >
                {error}
              </Banner>
            )}
            {actionError && (
              <Banner
                type="danger"
                title={actionError}
                onDismiss={() => setActionError("")}
              />
            )}
            {pending && <p role="status">Fetching details…</p>}
            {state && draft && (
              <div className="bar draft">
                <div>
                  <strong>
                    {editing ? "Draft" : "Active configuration"} · Version{" "}
                    {config?.version}
                  </strong>
                  <p>Saved edits stay inactive until applied.</p>
                </div>
                <div className="line">
                  <Button
                    appearance="ghost"
                    onClick={() => setActiveView(!activeView)}
                  >
                    {editing ? "View active" : "Edit draft"}
                  </Button>
                  <Button
                    appearance="secondary"
                    onClick={() =>
                      confirm(
                        "Discard draft?",
                        <p>
                          This permanently discards all your saved edits. Active
                          routes stay unchanged.
                        </p>,
                        "Discard draft",
                        () => api.post("/drafts/{id}/discard", {}, draft.id),
                        true,
                      )
                    }
                  >
                    Discard
                  </Button>
                  <Button
                    disabled={pending}
                    startIcon={FileDiff}
                    onClick={() =>
                      query(async () => {
                        const review = await api.post(
                          "/drafts/{id}/preview",
                          {},
                          draft.id,
                        );
                        show(
                          "Review changes",
                          <Review
                            api={api}
                            admin={admin}
                            active={state}
                            draft={draft}
                            review={review}
                            done={() => finish("Operations")}
                            cancel={close}
                          />,
                        );
                      })
                    }
                  >
                    Review changes
                  </Button>
                </div>
              </div>
            )}
            <div className="stack route-enter" key={page}>
              {config && state
                ? content(config, state)
                : !error && <ConfigurationLoading page={page} />}
            </div>
            <Footer />
          </AppShell.Content>
        </AppShell.Page>
        <MobileNav aria-label="Dashboard" logo={logo} sectionIcon={tabs[page]}>
          {navItems(false)}
          <SideNav.Section header="Project">
            <ProjectLinks navigation />
          </SideNav.Section>
        </MobileNav>
      </AppShell>
      {modal && (
        <Dialog
          open
          disablePointerDismissal
          onOpenChange={(open) => {
            if (!open) close();
          }}
        >
          <Dialog.Popup>
            <div className="bar">
              <Dialog.Title>{modal.title}</Dialog.Title>
              <Dialog.Close />
            </div>
            <Dialog.Body>{modal.content}</Dialog.Body>
          </Dialog.Popup>
        </Dialog>
      )}
    </>
  );
}
