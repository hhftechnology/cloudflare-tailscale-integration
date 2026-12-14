import { useEffect, useState } from "react";
import {
  replace,
  provider,
  errorText,
  type Api,
  type Connector,
  type Draft,
  type Route,
  type Service,
  type Policy,
} from "./api";
import { Banner, Checkbox, Choice, Form, Text, field, password } from "./ui";

type Editor = {
  config: Draft;
  save: (config: Draft) => Promise<void>;
  cancel: () => void;
};
const newId = () => crypto.randomUUID();

function NodeFields({ node }: { node?: Connector }) {
  return (
    <>
      <Text
        name="hostname"
        label="Node hostname"
        placeholder="home-gateway"
        defaultValue={node?.hostname}
        maxLength={63}
      />
      <Text
        name="authKey"
        type="password"
        autoComplete="new-password"
        required={false}
        label="Tailscale auth key"
        hint={
          node
            ? "Leave blank to keep the saved key."
            : "Required for a new identity unless the connector is disabled."
        }
      />
    </>
  );
}
function Listener({ port }: { port?: number }) {
  return (
    <Text
      type="number"
      name="port"
      label="Private TCP port"
      min={1}
      max={65535}
      placeholder="443"
      defaultValue={port}
    />
  );
}

export function ServiceEditor({
  config,
  save,
  cancel,
  item,
}: Editor & { item?: Service }) {
  const [route, setRoute] = useState(false),
    [enabled, setEnabled] = useState(true);
  const nodes = config.connectors.filter((c) => c.kind === "tailscale");
  const [node, setNode] = useState(nodes[0]?.id ?? "new");
  return (
    <Form
      submit="Save draft"
      cancel={cancel}
      action={async (data) => {
        const service = {
          id: item?.id ?? newId(),
          name: field(data, "name"),
          target: field(data, "target"),
        };
        const changes = {
          ...config,
          services: replace(config.services, service),
        };
        if (route) {
          const connectorId = node === "new" ? newId() : node;
          if (node === "new")
            changes.connectors = [
              ...changes.connectors,
              {
                id: connectorId,
                kind: "tailscale",
                enabled,
                name: field(data, "connectorName"),
                hostname: field(data, "hostname"),
                authKey: password(data, "authKey") || undefined,
              },
            ];
          changes.routes = [
            ...changes.routes,
            {
              id: newId(),
              connectorId,
              serviceId: service.id,
              port: Number(field(data, "port")),
            },
          ];
        }
        await save(changes);
      }}
    >
      <Text
        label="Service name"
        name="name"
        placeholder="Media library"
        defaultValue={item?.name}
      />
      <Text
        label="Destination"
        name="target"
        type="url"
        hint="Use HTTP, HTTPS or TCP with a host and port. Omit paths and credentials."
        placeholder="http://media:8096"
        defaultValue={item?.target}
      />
      {!item && (
        <Checkbox
          label="Add a private Tailscale route"
          description="A service without routes stays unreachable through the gateway."
          checked={route}
          onCheckedChange={setRoute}
        />
      )}
      {route && (
        <>
          {nodes.length > 0 && (
            <Choice
              label="Tailscale identity"
              value={node}
              set={setNode}
              options={[
                ...nodes.map((c) => [c.id, c.name] as const),
                ["new", "New identity"],
              ]}
            />
          )}
          {node === "new" && (
            <>
              <Text
                label="Identity name"
                name="connectorName"
                placeholder="Home"
              />
              <NodeFields />
              <Checkbox
                label="Enable connector on apply"
                checked={enabled}
                onCheckedChange={setEnabled}
              />
            </>
          )}
          <Listener />
        </>
      )}
      {item && config.routes.some((r) => r.serviceId === item.id) && (
        <Banner
          type="warning"
          title="A destination change affects every route for this service."
        />
      )}
    </Form>
  );
}

export function ConnectorEditor({
  config,
  save,
  cancel,
  item,
}: Editor & { item?: Connector }) {
  const [kind, setKind] = useState<Connector["kind"]>(
    item?.kind ?? "tailscale",
  );
  const [mode, setMode] = useState(item?.mode ?? "external");
  const [enabled, setEnabled] = useState(item?.enabled ?? true);
  const [ssh, setSSH] = useState(!!item?.ssh),
    [exitNode, setExit] = useState(!!item?.exitNode);
  const [acceptDNS, setDNS] = useState(!!item?.acceptDNS),
    [acceptRoutes, setAccept] = useState(!!item?.acceptRoutes);
  const managed = mode === "managed";
  return (
    <Form
      submit="Save draft"
      cancel={cancel}
      action={async (data) => {
        const connector: Connector = {
          id: item?.id ?? newId(),
          name: field(data, "name"),
          enabled,
          kind,
        };
        if (kind === "cloudflare") {
          connector.mode = mode;
          connector.token = password(data, "token") || undefined;
          connector.apiToken = password(data, "apiToken") || undefined;
          connector.tunnelId = field(data, "tunnelId");
          connector.accountId = field(data, "accountId");
          connector.zoneId = field(data, "zoneId");
        } else {
          connector.hostname = field(data, "hostname");
          connector.authKey = password(data, "authKey") || undefined;
          if (kind === "advanced")
            Object.assign(connector, {
              ssh,
              exitNode,
              acceptDNS,
              acceptRoutes,
              advertiseRoutes: field(data, "advertiseRoutes"),
            });
        }
        await save({
          ...config,
          connectors: replace(config.connectors, connector),
        });
      }}
    >
      {!item && (
        <Choice
          label="Connector type"
          value={kind}
          options={[
            ["tailscale", provider.tailscale],
            ["cloudflare", provider.cloudflare],
            ["advanced", provider.advanced],
          ]}
          set={setKind}
        />
      )}
      <Text name="name" label="Connector name" defaultValue={item?.name} />
      {kind === "cloudflare" ? (
        <>
          <Choice
            label="Tunnel ownership"
            value={mode}
            disabled={!!item}
            set={setMode}
            options={[
              ["external", "Cloudflare dashboard"],
              ["managed", "Service manager"],
            ]}
            hint={
              managed
                ? "Use this for a new tunnel. Import an existing tunnel first."
                : "Run only. Include all IDs and an API token if you plan to import this tunnel."
            }
          />
          <Text
            name="token"
            label="Tunnel run token"
            type="password"
            autoComplete="new-password"
            required={enabled && !item}
          />
          <Text
            name="tunnelId"
            label="Tunnel ID"
            required={managed}
            defaultValue={item?.tunnelId}
            readOnly={!!item}
          />
          <Text
            name="accountId"
            label="Account ID"
            required={managed}
            defaultValue={item?.accountId}
            readOnly={!!item}
          />
          <Text
            name="zoneId"
            label="Zone ID"
            required={managed}
            defaultValue={item?.zoneId}
            readOnly={!!item}
          />
          <Text
            name="apiToken"
            label="Cloudflare API token"
            type="password"
            autoComplete="new-password"
            required={managed && !item}
            hint={
              item
                ? "Leave token fields blank to keep saved credentials."
                : "Separate from the tunnel run token."
            }
          />
        </>
      ) : (
        <NodeFields node={item} />
      )}
      {kind === "advanced" && (
        <>
          <Text
            label="Advertised subnets"
            hint="Separate CIDR ranges with commas."
            name="advertiseRoutes"
            required={false}
            defaultValue={item?.advertiseRoutes}
          />
          <Checkbox
            label="Enable Tailscale SSH"
            checked={ssh}
            onCheckedChange={setSSH}
          />
          <Checkbox
            label="Advertise exit node"
            checked={exitNode}
            onCheckedChange={setExit}
          />
          <Checkbox
            label="Accept DNS settings"
            checked={acceptDNS}
            onCheckedChange={setDNS}
          />
          <Checkbox
            label="Accept subnet routes"
            checked={acceptRoutes}
            onCheckedChange={setAccept}
          />
        </>
      )}
      <Checkbox
        label="Enable connector on apply"
        checked={enabled}
        onCheckedChange={setEnabled}
      />
    </Form>
  );
}

export function eligible(config: Draft, service: Service, admin: boolean) {
  return config.connectors.filter(
    (c) =>
      c.kind !== "cloudflare" ||
      (admin && c.mode === "managed" && !service.target.startsWith("tcp:")),
  );
}

export function RouteEditor({
  api,
  config,
  service,
  item,
  save,
  cancel,
  admin,
}: Editor & { api: Api; service: Service; item?: Route; admin: boolean }) {
  const connectors = eligible(config, service, admin);
  const [id, setId] = useState(item?.connectorId ?? connectors[0]?.id ?? "");
  const connector = connectors.find((c) => c.id === id);
  const cloud = connector?.kind === "cloudflare";
  const [access, setAccess] = useState(item?.access ?? "protected");
  const [policyId, setPolicy] = useState(item?.policyId ?? "");
  const [policies, setPolicies] = useState<Policy[]>([]);
  const [problem, setProblem] = useState("");
  const bypass = access === "public";
  useEffect(() => {
    if (!cloud) return;
    let active = true;
    setPolicies([]);
    setProblem("");
    api
      .get("/connectors/{id}/policies", id)
      .then((r) => {
        if (active) setPolicies(r.policies ?? []);
      })
      .catch((e) => {
        if (active) setProblem(errorText(e));
      });
    return () => {
      active = false;
    };
  }, [api, id, cloud]);
  const matching = policies.filter((p) =>
    bypass
      ? p.decision.toLowerCase() === "bypass"
      : p.decision.toLowerCase() === "allow",
  );
  return (
    <Form
      submit="Save draft"
      cancel={cancel}
      disabled={!connector}
      action={async (data) => {
        const route: Route = {
          id: item?.id ?? newId(),
          serviceId: service.id,
          connectorId: id,
        };
        if (cloud) {
          route.hostname = field(data, "hostname");
          route.access = access;
          route.policyId = field(data, "policyId") || undefined;
          if (!route.policyId)
            throw new Error("Choose an existing Access policy.");
        } else route.port = Number(field(data, "port"));
        await save({ ...config, routes: replace(config.routes, route) });
      }}
    >
      <p>
        <strong>{service.name}</strong> · <code>{service.target}</code>
      </p>
      <Choice
        label="Connector"
        options={connectors.map((c) => [
          c.id,
          c.name + " · " + provider[c.kind],
        ])}
        value={id}
        set={(value) => {
          setId(value);
          setPolicy("");
          setAccess("protected");
        }}
      />
      {cloud ? (
        <>
          <Text
            name="hostname"
            label="Public hostname"
            defaultValue={item?.hostname}
            placeholder="media.example.com"
          />
          <Choice
            label="Access"
            value={access}
            set={(v) => {
              setAccess(v);
              setPolicy("");
            }}
            options={[
              ["protected", "Require Cloudflare Access"],
              ["public", "Public without sign-in"],
            ]}
          />
          {bypass && (
            <Banner
              type="warning"
              title="Anyone can reach this hostname without signing in through Cloudflare."
            />
          )}
          {!!problem && (
            <Banner type="warning" title="Could not load policies">
              {problem}
            </Banner>
          )}
          {matching.length > 0 && (
            <Choice
              label="Existing policy"
              value={policyId}
              set={setPolicy}
              options={[
                ["", "Enter an ID below"],
                ...matching.map((p) => [p.id, p.name] as const),
              ]}
            />
          )}
          <Text
            label={bypass ? "Bypass policy ID" : "Access policy ID"}
            name="policyId"
            required
            value={policyId}
            onChange={(e) => setPolicy(e.target.value)}
            hint={
              bypass
                ? "Choose an existing Bypass policy for this hostname."
                : "Use a reusable Allow policy. Service Auth requires external management."
            }
          />
        </>
      ) : (
        <Listener port={item?.port} />
      )}
    </Form>
  );
}
