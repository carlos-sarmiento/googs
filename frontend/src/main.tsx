import { useEffect, useMemo, useState } from "react";
import { createRoot } from "react-dom/client";
import { Theme } from "@astryxdesign/core/theme";
import { neutralTheme } from "@astryxdesign/theme-neutral/built";
import { AppShell } from "@astryxdesign/core/AppShell";
import { Section } from "@astryxdesign/core/Section";
import {
  HStack,
  VStack,
  Layout,
  LayoutContent,
  LayoutFooter,
} from "@astryxdesign/core/Layout";
import { Text, Heading } from "@astryxdesign/core/Text";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "@astryxdesign/core/TextInput";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Dialog, DialogHeader } from "@astryxdesign/core/Dialog";
import { List, ListItem } from "@astryxdesign/core/List";
import { useMediaQuery } from "@astryxdesign/core/hooks";
import { Table } from "@astryxdesign/core/Table";
import { Badge } from "@astryxdesign/core/Badge";
import { Icon } from "@astryxdesign/core/Icon";
import {
  PowerSearch,
  type PowerSearchFilter,
  type PowerSearchConfig,
} from "@astryxdesign/core/PowerSearch";
import { KeyRound, Layers, ShieldCheck, Mail, Search } from "lucide-react";
import { request, change, relativeTime, type Token, type Action } from "./api";
import { decodeFilters, tokenSearch, actionSearch } from "./filters";
import "@astryxdesign/core/reset.css";
import "@astryxdesign/core/astryx.css";
import "@astryxdesign/theme-neutral/theme.css";

function useFilters(key: string) {
  const [filters, set] = useState(() =>
    decodeFilters(new URLSearchParams(location.search).get(key)),
  );
  useEffect(() => {
    const update = () =>
      set(decodeFilters(new URLSearchParams(location.search).get(key)));
    addEventListener("popstate", update);
    return () => removeEventListener("popstate", update);
  }, [key]);
  return [
    filters,
    (value: ReadonlyArray<PowerSearchFilter>) => {
      set(value);
      const u = new URL(location.href);
      if (value.length) u.searchParams.set(key, JSON.stringify(value));
      else u.searchParams.delete(key);
      history.replaceState(null, "", u);
    },
  ] as const;
}
function searchConfig(
  config: PowerSearchConfig,
  content: string,
): PowerSearchConfig {
  return {
    ...config,
    contentSearchFieldKey: content,
    fields: config.fields.map((f) => ({
      ...f,
      icon: (
        <Icon
          icon={
            f.key === "product"
              ? Layers
              : f.key === "effect" || f.key === "status"
                ? ShieldCheck
                : Search
          }
        />
      ),
    })),
  };
}
function App() {
  const narrow = useMediaQuery("(max-width: 700px)");
  const [tokens, setTokens] = useState<Token[]>([]),
    [actions, setActions] = useState<Action[]>([]),
    [accounts, setAccounts] = useState<string[]>([]),
    [human, setHuman] = useState(""),
    [error, setError] = useState(""),
    [loading, setLoading] = useState(true);
  const [editing, setEditing] = useState<Token | null | undefined>(undefined),
    [revoking, setRevoking] = useState<Token | null>(null),
    [secret, setSecret] = useState(""),
    [copied, setCopied] = useState(false),
    [busy, setBusy] = useState(false);
  const [filters, setFilters] = useFilters("tokens");
  const load = async () => {
    try {
      const [s, t, c] = await Promise.all([
        request<{ human: { name: string; subject: string } }>("session"),
        request<{ tokens: Token[] }>("tokens"),
        request<{ accounts: string[]; actions: Action[] }>("catalog"),
      ]);
      setHuman(s.human.name || s.human.subject);
      setTokens(t.tokens);
      setAccounts(c.accounts);
      setActions(c.actions);
      setError("");
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setLoading(false);
    }
  };
  useEffect(() => {
    void load();
  }, []);
  const rows = tokenSearch.applyFilters(
    filters,
    tokens.map((t) => ({ ...t, status: t.revoked_at ? "revoked" : "active" })),
  );
  async function revoke() {
    if (!revoking) return;
    setBusy(true);
    try {
      await change("tokens/" + revoking.id, "DELETE", {
        revision: revoking.revision,
      });
      setRevoking(null);
      await load();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <AppShell
      height="auto"
      variant="surface"
      topNav={
        <Section padding={4} dividers={["bottom"]}>
          <HStack gap={3} vAlign="center" wrap="wrap">
            <Icon icon={Mail} color="accent" />
            <Text weight="bold">GOOGS</Text>
            <Text color="secondary">/</Text>
            <Text>Service access</Text>
            <Text color="secondary">{human}</Text>
          </HStack>
        </Section>
      }
    >
      <Section maxWidth={1200} padding={6}>
        <VStack gap={6}>
          <HStack gap={6} wrap="wrap" vAlign="center">
            <VStack gap={2}>
              <Text color="accent" weight="semibold">
                ACCESS CONTROL
              </Text>
              <Heading level={1}>
                The right actions.
                <br />
                For each service.
              </Heading>
              <Text color="secondary">
                Manage the tokens that connect your applications to Google.
              </Text>
            </VStack>
            <Button
              label="Create token"
              variant="primary"
              icon={<Icon icon={KeyRound} />}
              onClick={() => {
                setError("");
                setEditing(null);
              }}
              isDisabled={loading || actions.length === 0}
            />
          </HStack>
          <HStack gap={6} wrap="wrap">
            <VStack gap={1}>
              <Text type="large" weight="bold">
                {tokens.filter((t) => !t.revoked_at).length}
              </Text>
              <Text color="secondary">Active tokens</Text>
            </VStack>
            <VStack gap={1}>
              <Text type="large" weight="bold">
                {accounts.length}
              </Text>
              <Text color="secondary">Google accounts</Text>
            </VStack>
            <VStack gap={1}>
              <Text type="large" weight="bold">
                {actions.length}
              </Text>
              <Text color="secondary">Available actions</Text>
            </VStack>
          </HStack>
          {error && (
            <Section dividers={["top", "bottom"]}>
              <VStack gap={3}>
                <Text role="alert">{error}</Text>
                <Button
                  label="Reload"
                  variant="secondary"
                  onClick={() => void load()}
                />
              </VStack>
            </Section>
          )}
          <VStack gap={3}>
            <Heading level={2}>Service tokens</Heading>
            <PowerSearch
              config={searchConfig(tokenSearch.config, "name")}
              filters={filters}
              onChange={setFilters}
              label="Search service tokens"
              placeholder="Search tokens, or filter by status…"
              resultCount={`${rows.length} tokens`}
            />
            {loading ? (
              <Text role="status">Loading service access…</Text>
            ) : !tokens.length ? (
              <Section dividers={["top", "bottom"]}>
                <VStack gap={2}>
                  <Heading level={3}>Connect your first service</Heading>
                  <Text color="secondary">
                    Create a named token and choose the accounts and actions it
                    can use.
                  </Text>
                </VStack>
              </Section>
            ) : !rows.length ? (
              <Text>No tokens match. Clear the search to see all tokens.</Text>
            ) : narrow ? (
              <List hasDividers edge="flush">
                {rows.map((t) => (
                  <ListItem
                    key={t.id}
                    label={
                      <HStack gap={3} wrap="wrap">
                        <Text weight="semibold">{t.name}</Text>
                        <Badge
                          variant={t.revoked_at ? "neutral" : "success"}
                          label={t.revoked_at ? "Revoked" : "Active"}
                        />
                      </HStack>
                    }
                    description={
                      <VStack gap={2}>
                        <Text type="code" color="secondary">
                          {t.prefix}…
                        </Text>
                        <Text>
                          {t.accounts.join(", ")} · {t.actions.length} allowed
                          actions
                        </Text>
                        <Text color="secondary">
                          Last used: {relativeTime(t.last_used_at)}
                        </Text>
                        {t.revoked_at ? (
                          <Text color="secondary">Access removed</Text>
                        ) : (
                          <HStack gap={3}>
                            <Button
                              label="Edit"
                              variant="secondary"
                              onClick={() => setEditing(t)}
                            />
                            <Button
                              label="Revoke"
                              variant="secondary"
                              onClick={() => {
                                setError("");
                                setRevoking(t);
                              }}
                            />
                          </HStack>
                        )}
                      </VStack>
                    }
                  />
                ))}
              </List>
            ) : (
              <Table
                data={rows}
                idKey="id"
                columns={[
                  {
                    key: "name",
                    header: "Service",
                    renderCell: (t) => (
                      <VStack gap={1}>
                        <Text weight="semibold">{t.name}</Text>
                        <Text type="code" color="secondary">
                          {t.prefix}…
                        </Text>
                      </VStack>
                    ),
                  },
                  {
                    key: "status",
                    header: "Status",
                    renderCell: (t) => (
                      <Badge
                        variant={t.revoked_at ? "neutral" : "success"}
                        label={t.revoked_at ? "Revoked" : "Active"}
                      />
                    ),
                  },
                  {
                    key: "accounts",
                    header: "Access",
                    renderCell: (t) => (
                      <VStack gap={1}>
                        <Text>{t.accounts.join(", ")}</Text>
                        <Text color="secondary">
                          {t.actions.length} allowed actions
                        </Text>
                      </VStack>
                    ),
                  },
                  {
                    key: "last_used_at",
                    header: "Last used",
                    renderCell: (t) => (
                      <span title={t.last_used_at || undefined}>
                        <Text>{relativeTime(t.last_used_at)}</Text>
                      </span>
                    ),
                  },
                  {
                    key: "controls",
                    header: "Manage",
                    renderCell: (t) =>
                      t.revoked_at ? (
                        <Text color="secondary">Access removed</Text>
                      ) : (
                        <HStack gap={2} wrap="wrap">
                          <Button
                            label="Edit"
                            variant="secondary"
                            size="sm"
                            onClick={() => setEditing(t)}
                          />
                          <Button
                            label="Revoke"
                            variant="secondary"
                            size="sm"
                            onClick={() => {
                              setError("");
                              setRevoking(t);
                            }}
                          />
                        </HStack>
                      ),
                  },
                ]}
              />
            )}
          </VStack>
          <VStack gap={2}>
            <Heading level={2}>One token per application</Heading>
            <Text color="secondary">
              Secrets are shown once. Revoking a token blocks its next request
              immediately. Existing tokens gain no new actions automatically.
            </Text>
          </VStack>
        </VStack>
      </Section>
      {editing !== undefined && (
        <TokenForm
          existing={editing}
          actions={actions}
          accounts={accounts}
          onClose={() => setEditing(undefined)}
          onSaved={async (value) => {
            setEditing(undefined);
            if (value) {
              setSecret(value);
              setCopied(false);
            }
            await load();
          }}
        />
      )}
      <Dialog
        isOpen={!!secret}
        onOpenChange={(open) => {
          if (!open) setSecret("");
        }}
        purpose="form"
        width={600}
      >
        <Layout
          height="auto"
          header={
            <DialogHeader
              title="Save this token"
              onOpenChange={(open) => {
                if (!open) setSecret("");
              }}
            />
          }
          content={
            <LayoutContent padding={5}>
              <VStack gap={4}>
                <Text>
                  Copy this secret into your application’s secret store. You
                  won’t be able to view it again.
                </Text>
                <TextInput label="New token secret" value={secret} isReadOnly />
                <Button
                  label={copied ? "Copied" : "Copy token"}
                  onClick={() => {
                    void navigator.clipboard
                      .writeText(secret)
                      .then(() => setCopied(true))
                      .catch(() =>
                        setError(
                          "Copy failed. Select and copy the token manually.",
                        ),
                      );
                  }}
                />
              </VStack>
            </LayoutContent>
          }
          footer={
            <LayoutFooter padding={4}>
              <Button
                label="I’ve saved the token"
                onClick={() => setSecret("")}
              />
            </LayoutFooter>
          }
        />
      </Dialog>
      <Dialog
        isOpen={!!revoking}
        onOpenChange={(open) => {
          if (!open && !busy) setRevoking(null);
        }}
        purpose="form"
        width={500}
      >
        <Layout
          height="auto"
          header={
            <DialogHeader
              title={`Revoke ${revoking?.name || "token"}?`}
              onOpenChange={(open) => {
                if (!open && !busy) setRevoking(null);
              }}
            />
          }
          content={
            <LayoutContent padding={5}>
              <VStack gap={3}>
                <Text>
                  The application will lose access on its next request. This
                  cannot be undone.
                </Text>
                {error && <Text role="alert">{error}</Text>}
              </VStack>
            </LayoutContent>
          }
          footer={
            <LayoutFooter padding={4}>
              <HStack gap={3}>
                <Button
                  label="Cancel"
                  variant="secondary"
                  isDisabled={busy}
                  onClick={() => setRevoking(null)}
                />
                <Button
                  label={busy ? "Revoking…" : "Revoke token"}
                  isDisabled={busy}
                  onClick={() => void revoke()}
                />
              </HStack>
            </LayoutFooter>
          }
        />
      </Dialog>
    </AppShell>
  );
}
function TokenForm({
  existing,
  actions,
  accounts,
  onClose,
  onSaved,
}: {
  existing: Token | null;
  actions: Action[];
  accounts: string[];
  onClose: () => void;
  onSaved: (secret?: string) => Promise<void>;
}) {
  const [name, setName] = useState(existing?.name || ""),
    [selectedAccounts, setAccounts] = useState(existing?.accounts || []),
    [selected, setSelected] = useState(existing?.actions || []),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const [filters, setFilters] = useFilters("actions");
  const search = useMemo(
    () => actionSearch([...new Set(actions.map((a) => a.product))].sort()),
    [actions],
  );
  const visible = search.applyFilters(filters, actions);
  const toggle = (values: string[], value: string, on: boolean) =>
    on ? [...new Set([...values, value])] : values.filter((v) => v !== value);
  async function save() {
    setBusy(true);
    setError("");
    try {
      const r = await change<{ secret?: string }>(
        "tokens" + (existing ? "/" + existing.id : ""),
        existing ? "PATCH" : "POST",
        {
          name,
          accounts: selectedAccounts,
          actions: selected,
          ...(existing ? { revision: existing.revision } : {}),
        },
      );
      await onSaved(r.secret);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Dialog
      isOpen
      onOpenChange={(open) => {
        if (!open && !busy) onClose();
      }}
      purpose="form"
      width={900}
      maxHeight="90dvh"
    >
      <Layout
        height="fill"
        header={
          <DialogHeader
            title={existing ? "Edit service access" : "Create service token"}
            subtitle="Choose exactly what this application can do."
            onOpenChange={(open) => {
              if (!open && !busy) onClose();
            }}
          />
        }
        content={
          <LayoutContent padding={5}>
            <VStack gap={5}>
              <TextInput
                label="Service name"
                value={name}
                onChange={setName}
                isRequired
                placeholder="e.g. Inventory"
                isDisabled={busy}
              />
              <VStack gap={2}>
                <Heading level={3}>Google accounts</Heading>
                <Text color="secondary">
                  Selected actions are allowed on every selected account.
                </Text>
                <HStack gap={4} wrap="wrap">
                  {accounts.map((a) => (
                    <CheckboxInput
                      key={a}
                      label={a}
                      value={selectedAccounts.includes(a)}
                      isDisabled={busy}
                      onChange={(on) =>
                        setAccounts(toggle(selectedAccounts, a, on))
                      }
                    />
                  ))}
                </HStack>
              </VStack>
              <VStack gap={3}>
                <HStack gap={4} wrap="wrap">
                  <Heading level={3}>Allowed actions</Heading>
                  <Badge label={`${selected.length} selected`} />
                </HStack>
                <PowerSearch
                  config={searchConfig(search.config, "name")}
                  filters={filters}
                  onChange={setFilters}
                  label="Find actions"
                  placeholder="Search actions, or filter by product and effect…"
                  resultCount={`${visible.length} actions`}
                />
                <HStack gap={3} wrap="wrap">
                  <Button
                    label={`Select ${visible.length} shown`}
                    variant="secondary"
                    size="sm"
                    isDisabled={busy || !visible.length}
                    onClick={() =>
                      setSelected([
                        ...new Set([
                          ...selected,
                          ...visible.map((a) => a.name),
                        ]),
                      ])
                    }
                  />
                  <Button
                    label="Clear shown"
                    variant="secondary"
                    size="sm"
                    isDisabled={busy}
                    onClick={() =>
                      setSelected(
                        selected.filter(
                          (a) => !visible.some((v) => v.name === a),
                        ),
                      )
                    }
                  />
                </HStack>
                {!visible.length ? (
                  <Text>
                    No actions match. Clear the search or choose another
                    product.
                  </Text>
                ) : (
                  visible.map((a) => (
                    <Section key={a.name} padding={3} dividers={["bottom"]}>
                      <HStack gap={3} vAlign="center" wrap="wrap">
                        <CheckboxInput
                          label={a.name}
                          value={selected.includes(a.name)}
                          onChange={(on) =>
                            setSelected(toggle(selected, a.name, on))
                          }
                          isDisabled={busy}
                        />
                        <Badge
                          variant={
                            a.effect === "read"
                              ? "info"
                              : a.effect === "send" || a.effect === "dynamic"
                                ? "warning"
                                : a.effect === "destructive"
                                  ? "error"
                                  : "neutral"
                          }
                          label={a.effect}
                        />
                        <Text color="secondary">{a.product}</Text>
                      </HStack>
                      <Text type="supporting" color="secondary">
                        {a.description}
                      </Text>
                    </Section>
                  ))
                )}
              </VStack>
              {error && <Text role="alert">{error}</Text>}
            </VStack>
          </LayoutContent>
        }
        footer={
          <LayoutFooter padding={4} hasDivider>
            <HStack gap={3} wrap="wrap">
              <Text color="secondary">
                {selectedAccounts.length} accounts · {selected.length} actions
              </Text>
              <Button
                label="Cancel"
                variant="secondary"
                isDisabled={busy}
                onClick={onClose}
              />
              <Button
                variant="primary"
                label={
                  busy
                    ? "Saving…"
                    : existing
                      ? "Save permissions"
                      : "Create token"
                }
                isDisabled={
                  busy ||
                  !name.trim() ||
                  !selectedAccounts.length ||
                  !selected.length
                }
                onClick={() => void save()}
              />
            </HStack>
          </LayoutFooter>
        }
      />
    </Dialog>
  );
}
createRoot(document.getElementById("root")!).render(
  <Theme theme={neutralTheme} mode="system">
    <App />
  </Theme>,
);
