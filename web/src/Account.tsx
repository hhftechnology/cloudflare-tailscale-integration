import { cn } from "../yads/lib/cn";
import { focusRing } from "../yads/lib/focus";
import { useState } from "react";
import { KeyRound, LogOut } from "lucide-react";
import { client, type Session, type User, type Api } from "./api";
import { Banner, Brand, Choice, Form, Text, field, password } from "./ui";

function Credentials({ setup }: { setup: boolean }) {
  return (
    <>
      <Text
        name="username"
        autoComplete="username"
        label="Username"
        maxLength={64}
      />
      <Text
        name="password"
        type="password"
        label="Password"
        autoComplete={setup ? "new-password" : "current-password"}
        minLength={setup ? 12 : undefined}
        hint={setup ? "Use at least 12 characters." : undefined}
      />
    </>
  );
}

export function SignIn({
  session,
  done,
}: {
  session: Session;
  done: (s: Session) => void;
}) {
  const setup = session.setup;
  return (
    <main className="gate">
      <div className="login stack">
        <Brand />
        <h1>{setup ? "Create the first admin" : "Sign in"}</h1>
        <Form
          submit={setup ? "Create admin" : "Sign in"}
          action={async (data) => {
            const account = {
              username: field(data, "username"),
              password: password(data),
            };
            done(
              setup
                ? await client().post("/setup", {
                    ...account,
                    setupToken: password(data, "setupToken"),
                  })
                : await client().post("/login", {
                    ...account,
                    code: field(data, "code"),
                  }),
            );
          }}
        >
          <Credentials setup={setup} />
          {setup ? (
            <Text
              name="setupToken"
              type="password"
              label="Setup token"
              autoComplete="off"
              hint="Use the host’s setup token on localhost."
            />
          ) : (
            <Text
              label="Authenticator or recovery code"
              name="code"
              autoComplete="one-time-code"
              hint="Only for accounts with two-step verification."
              required={false}
            />
          )}
        </Form>
        {!setup && session.oidc && (
          <a
            href="/api/v1/oidc/login"
            className={cn("rounded-xs underline underline-offset-2", focusRing)}
          >
            Sign in with OpenID Connect
          </a>
        )}
      </div>
    </main>
  );
}

export function EditUser({
  api,
  user,
  done,
  cancel,
}: {
  api: Api;
  user?: User;
  done: () => Promise<void>;
  cancel: () => void;
}) {
  const [role, setRole] = useState(user?.manualRole ?? user?.role ?? "viewer");
  return (
    <Form
      submit={user ? "Update user" : "Create user"}
      action={async (data) => {
        await api.post("/users", {
          id: user?.id,
          username: field(data, "username") || undefined,
          password: password(data) || undefined,
          role,
        });
        await done();
      }}
      cancel={cancel}
    >
      {user ? (
        <>
          <strong>{user.username}</strong>
          {user.oidc ? (
            <>
              <code>
                {user.issuer} / {user.subject}
              </code>
              <p>
                Group grant · {user.groupRole || "None"}. Removing manual
                approval keeps group access.
              </p>
            </>
          ) : (
            <Text
              label="New password"
              name="password"
              required={false}
              type="password"
              minLength={12}
              autoComplete="new-password"
              hint="Leave blank to keep the current password."
            />
          )}
        </>
      ) : (
        <Credentials setup />
      )}
      <Choice
        label="Manual role"
        value={role}
        set={setRole}
        options={[
          ["admin", "Admin"],
          ["operator", "Operator"],
          ["viewer", "Viewer"],
          ["pending", "No manual approval"],
        ]}
      />
      {user && <p>Updating this account signs it out on all devices.</p>}
    </Form>
  );
}

export function Account({
  api,
  user,
  logout,
  enrolled,
  close,
}: {
  api: Api;
  user: User;
  logout: () => void;
  enrolled: () => void;
  close: () => void;
}) {
  const [secret, setSecret] = useState("");
  const [codes, setCodes] = useState<string[]>();
  if (codes)
    return (
      <Form submit="I saved these codes" action={async () => close()}>
        <Banner
          type="warning"
          title="Store these single-use recovery codes somewhere safe."
        >
          You won’t see these codes again.
        </Banner>
        <pre>{codes.join("\n")}</pre>
      </Form>
    );
  if (secret)
    return (
      <Form
        submit="Enable verification"
        cancel={close}
        action={async (data) => {
          const response = await api.post("/totp/confirm", {
            code: field(data, "code"),
          });
          setCodes(response.codes);
          setSecret("");
          enrolled();
        }}
      >
        <p>Add this setup key to your authenticator app.</p>
        <code>{secret}</code>
        <Text
          name="code"
          label="Six-digit code"
          inputMode="numeric"
          pattern="[0-9]{6}"
          autoComplete="one-time-code"
        />
      </Form>
    );
  return (
    <div className="stack">
      <p>
        <strong>{user.username}</strong> · {user.role}
      </p>
      {user.oidc ? (
        <p>Sign-in is managed by your OpenID Connect provider.</p>
      ) : user.totp ? (
        <p>Two-step verification is enabled.</p>
      ) : (
        <Form
          submit="Set up authenticator"
          action={async () =>
            setSecret((await api.post("/totp/start", {})).secret)
          }
        >
          <div className="line">
            <KeyRound size={18} /> Require a time-based code at sign-in.
          </div>
        </Form>
      )}
      <Form
        submit="Sign out"
        action={async () => {
          await api.post("/logout", {});
          logout();
        }}
      >
        <div className="line">
          <LogOut size={18} /> End this browser session.
        </div>
      </Form>
    </div>
  );
}
