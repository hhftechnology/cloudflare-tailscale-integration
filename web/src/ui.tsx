import { useState, type ComponentProps, type ReactNode } from "react";
import { CircleCheck, CircleX, Clock3, Unplug } from "lucide-react";
import { Button } from "../yads/components/Button";
import { Input } from "../yads/components/Input";
import { Field } from "../yads/components/Field";
import { Select } from "../yads/components/Select";
import { Banner } from "../yads/components/Banner";
import { Badge } from "../yads/components/Badge";
import { errorText } from "./api";

export { Button, Input, Banner, Badge };
export { Checkbox } from "../yads/components/Checkbox";
export { Dialog } from "../yads/components/Dialog";

export function Brand() {
  return (
    <div className="brand line">
      <img src="/favicon.svg" width="40" height="22" alt="HHF Technology" />
      <span>Tunnel Manager</span>
    </div>
  );
}

export function Status({ value = "unknown" }: { value?: string }) {
  const ok = ["active", "connected", "success", "ready", "online"].includes(
    value,
  );
  const error = [
    "failed",
    "error",
    "interrupted",
    "partial",
    "uncertain",
  ].includes(value);
  const waiting = [
    "pending",
    "draft",
    "waiting",
    "running",
    "connecting",
    "applying",
    "starting",
  ].includes(value);
  return (
    <Badge
      color={ok ? "emerald" : error ? "red" : waiting ? "amber" : "neutral"}
      startIcon={ok ? CircleCheck : error ? CircleX : waiting ? Clock3 : Unplug}
    >
      {value[0]?.toUpperCase()}
      {value.slice(1)}
    </Badge>
  );
}

export function Text({
  label,
  hint,
  ...props
}: ComponentProps<typeof Input> & { label: string; hint?: string }) {
  return (
    <Field label={label} description={hint}>
      <Input required {...props} />
    </Field>
  );
}

export function Choice<T extends string>({
  label,
  value,
  options,
  set,
  disabled = false,
  hint,
}: {
  label: string;
  value: T;
  options: readonly (readonly [T, string])[];
  set: (value: T) => void;
  disabled?: boolean;
  hint?: string;
}) {
  return (
    <Field
      label={label}
      description={hint}
      nativeLabel={false}
      disabled={disabled}
    >
      <Select
        value={value}
        onValueChange={(v) => {
          const match = options.find(([key]) => key === v);
          if (match) set(match[0]);
        }}
      >
        {options.map(([key, name]) => (
          <Select.Item key={key} value={key}>
            {name}
          </Select.Item>
        ))}
      </Select>
    </Field>
  );
}

type FormProps = {
  children: ReactNode;
  submit: string;
  action: (data: FormData) => Promise<void>;
  destructive?: boolean;
  cancel?: () => void;
  disabled?: boolean;
};
export function Form({
  children,
  submit,
  action,
  cancel,
  destructive,
  disabled,
}: FormProps) {
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  return (
    <form
      className="stack"
      onSubmit={async (event) => {
        event.preventDefault();
        if (busy || disabled) return;
        const data = new FormData(event.currentTarget);
        setError("");
        setBusy(true);
        try {
          await action(data);
        } catch (e) {
          setError(errorText(e));
        } finally {
          setBusy(false);
        }
      }}
    >
      {children}
      {error && <Banner type="danger" title={error} />}
      <div className="line form-actions">
        {cancel && (
          <Button appearance="secondary" onClick={cancel} disabled={busy}>
            Cancel
          </Button>
        )}
        <Button
          type="submit"
          appearance={destructive ? "destructive" : "primary"}
          disabled={disabled || busy}
        >
          {busy ? "Working…" : submit}
        </Button>
      </div>
    </form>
  );
}

export const field = (data: FormData, key: string) =>
  String(data.get(key) ?? "").trim();
export const password = (data: FormData, key = "password") =>
  String(data.get(key) ?? "");
