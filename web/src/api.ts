import type { components, paths } from "./api.generated";

type Models = components["schemas"];
export type Session = Models["Session"];
export type User = Models["User"];
export type State = Models["State"];
export type UpdateStatus = Models["UpdateStatus"];
export type Service = Models["Service"];
export type Connector = Models["Connector"];
export type Route = Models["Route"];
export type Draft = Models["Draft"];
export type Preview = Models["Preview"];
export type Import = Models["Import"];
export type Policy = Models["Policy"];
export type Operation = Models["Operation"];

type Endpoint<M extends "get" | "post"> = {
  [K in keyof paths]: paths[K][M] extends object ? K : never;
}[keyof paths];
type Result<T> = T extends {
  responses: { 200: { content: { "application/json": infer R } } };
}
  ? R
  : never;
type Payload<T> = T extends {
  requestBody: { content: { "application/json": infer R } };
}
  ? R
  : never;

export function client(csrf?: string, onExpire?: () => void) {
  async function request<T>(
    url: string,
    id?: string,
    body?: object,
  ): Promise<T> {
    const response = await fetch(
      "/api/v1" + url.replace("{id}", encodeURIComponent(id ?? "")),
      {
        cache: "no-store",
        credentials: "same-origin",
        redirect: "error",
        ...(body === undefined
          ? {}
          : {
              method: "POST",
              headers: {
                "Content-Type": "application/json",
                ...(csrf ? { "X-CSRF-Token": csrf } : {}),
              },
              body: JSON.stringify(body),
            }),
      },
    );
    if (response.status === 401 && csrf) onExpire?.();
    if (!response.ok) {
      const message = await response.json().catch(() => null);
      throw new Error(
        message?.error ||
          "Request failed (" + response.status + "). Please try again.",
      );
    }
    return response.json();
  }
  return {
    get: <P extends Endpoint<"get">>(path: P, id?: string) =>
      request<Result<paths[P]["get"]>>(path, id),
    post: <P extends Endpoint<"post">>(
      path: P,
      body: Payload<paths[P]["post"]>,
      id?: string,
    ) => request<Result<paths[P]["post"]>>(path, id, body),
  };
}
export type Api = ReturnType<typeof client>;
export const errorText = (error: unknown) =>
  error instanceof Error ? error.message : "Could not reach the manager.";
export const provider = {
  cloudflare: "Cloudflare",
  tailscale: "Tailscale",
  advanced: "Advanced Tailscale",
};

export function writable(config: Draft): Draft {
  return {
    id: config.id,
    version: config.version,
    services: config.services,
    connectors: config.connectors.map(
      ({ status, error, ...rest }) => rest,
    ),
    routes: config.routes.map(({ status, error, ...rest }) => rest),
  };
}

export function replace<T extends { id: string }>(list: T[], item: T) {
  return list.some((row) => row.id === item.id)
    ? list.map((row) => (row.id === item.id ? item : row))
    : [...list, item];
}
