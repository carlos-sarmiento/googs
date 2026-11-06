import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Section } from "@astryxdesign/core/Section";
import { HStack, VStack } from "@astryxdesign/core/Layout";
import { Heading, Text } from "@astryxdesign/core/Text";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "@astryxdesign/core/TextInput";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Dialog, DialogHeader } from "@astryxdesign/core/Dialog";
import {
  Table,
  TableBody,
  TableCell,
  TableHeader,
  TableHeaderCell,
  TableRow,
  type ScrollWrapperRenderProps,
} from "@astryxdesign/core/Table";
import {
  PowerSearch,
  type PowerSearchFilter,
} from "@astryxdesign/core/PowerSearch";
import { Icon } from "@astryxdesign/core/Icon";
import { ScrollableArea } from "@astryxdesign/core/ScrollableArea";
import { useMediaQuery } from "@astryxdesign/core/hooks";
import { Layers, Search, ShieldCheck } from "lucide-react";
import { change, type Action, type Token } from "./api";
import { actionSearch, decodeFilters } from "./filters";
import {
  actionLabel,
  actionRows,
  changePermission,
  effectLabels,
  permissionKey,
  productLabels,
  tokenPermissions,
} from "./permissions";

export function TokenEditor({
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
  const narrow = useMediaQuery("(max-width: 700px)");
  const [name, setName] = useState(existing?.name || "");
  const original = useMemo(() => tokenPermissions(existing), [existing]);
  const [permissions, setPermissions] = useState(original);
  const [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const [discard, setDiscard] = useState(false);
  const [filters, setFilters] = useState<ReadonlyArray<PowerSearchFilter>>(() =>
    decodeFilters(new URLSearchParams(location.search).get("actions")).map(
      (f) => (f.field === "name" ? { ...f, field: "text" } : f),
    ),
  );
  const originalKeys = new Set(original.map(permissionKey)),
    selected = new Set(permissions.map(permissionKey));
  const added = permissions.filter(
    (p) => !originalKeys.has(permissionKey(p)),
  ).length;
  const removed = original.filter(
    (p) => !selected.has(permissionKey(p)),
  ).length;
  const dirty = name !== (existing?.name || "") || added > 0 || removed > 0;
  useEffect(() => {
    const prevent = (e: BeforeUnloadEvent) => {
      if (dirty) e.preventDefault();
    };
    addEventListener("beforeunload", prevent);
    return () => removeEventListener("beforeunload", prevent);
  }, [dirty]);
  const search = useMemo(
    () => actionSearch([...new Set(actions.map((a) => a.product))].sort()),
    [actions],
  );
  const config = {
    ...search.config,
    contentSearchFieldKey: "text",
    fields: search.config.fields.map((f) => ({
      ...f,
      icon: (
        <Icon
          icon={
            f.key === "product"
              ? Layers
              : f.key === "effect" || f.key === "access"
                ? ShieldCheck
                : Search
          }
        />
      ),
    })),
  };
  const rows = search.applyFilters(filters, actionRows(actions, permissions));
  const groups = [...new Set(rows.map((a) => a.product))];
  const unavailable = permissions.filter(
    (p) =>
      !accounts.includes(p.account) ||
      !actions.some((a) => a.name === p.action),
  );
  function filter(value: ReadonlyArray<PowerSearchFilter>) {
    setFilters(value);
    const url = new URL(location.href);
    if (value.length) url.searchParams.set("actions", JSON.stringify(value));
    else url.searchParams.delete("actions");
    history.replaceState(null, "", url);
  }
  async function save() {
    setBusy(true);
    setError("");
    try {
      const result = await change<{ secret?: string }>(
        "tokens" + (existing ? "/" + existing.id : ""),
        existing ? "PATCH" : "POST",
        {
          name: name.trim(),
          permissions,
          ...(existing ? { revision: existing.revision } : {}),
        },
      );
      await onSaved(result.secret);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const controls = (
    <HStack gap={3} wrap="wrap" vAlign="center">
      <Button
        label="Cancel"
        variant="secondary"
        isDisabled={busy}
        onClick={() => (dirty ? setDiscard(true) : onClose())}
      />
      <Button
        label={
          busy ? "Saving…" : existing ? "Save permissions" : "Create token"
        }
        variant="primary"
        isDisabled={
          busy ||
          !name.trim() ||
          !permissions.length ||
          (existing !== null && !dirty)
        }
        onClick={() => void save()}
      />
    </HStack>
  );
  return (
    <Section maxWidth={1600} padding={6}>
      <VStack gap={6}>
        <HStack gap={4} wrap="wrap" vAlign="center">
          <VStack gap={2}>
            <Text color="accent" weight="semibold">
              SERVICE TOKENS / {existing ? existing.name : "NEW TOKEN"}
            </Text>
            <Heading level={1}>
              {existing ? "Edit token permissions" : "Create service token"}
            </Heading>
            <Text color="secondary">
              Allow each action only on the accounts it needs. An unchecked box
              means no access.
            </Text>
          </VStack>
          {controls}
        </HStack>
        <Section dividers={["top", "bottom"]} padding={4}>
          <HStack gap={6} wrap="wrap" vAlign="center">
            <TextInput
              label="Service name"
              value={name}
              onChange={setName}
              isRequired
              placeholder="e.g. Inventory"
              isDisabled={busy}
            />
            <VStack gap={2}>
              <Text weight="semibold" role="status">
                {permissions.length} allowed tool–account pairs
              </Text>
              <Text color="secondary">
                {added} added · {removed} removed
                {existing ? " since opening this token" : ""}
              </Text>
            </VStack>
          </HStack>
        </Section>
        {error && <Text role="alert">{error}</Text>}
        {unavailable.length > 0 && (
          <Section dividers={["bottom"]} padding={3}>
            <VStack gap={3}>
              <Text role="alert">
                Some saved permissions refer to unavailable accounts or tools.
                Remove them before saving.
              </Text>
              {unavailable.map((p) => (
                <HStack key={permissionKey(p)} gap={3}>
                  <Text>
                    {p.action} · {p.account}
                  </Text>
                  <Button
                    label="Remove unavailable permission"
                    variant="secondary"
                    isDisabled={busy}
                    onClick={() =>
                      setPermissions(
                        permissions.filter(
                          (v) => permissionKey(v) !== permissionKey(p),
                        ),
                      )
                    }
                  />
                </HStack>
              ))}
            </VStack>
          </Section>
        )}
        <VStack gap={3}>
          <Heading level={2}>Permissions by product</Heading>
          <PowerSearch
            config={config}
            filters={filters}
            onChange={filter}
            label="Find permissions"
            placeholder="Search a task, e.g. read a message or create an event…"
            resultCount={`${rows.length} actions`}
          />
          <Text type="supporting" color="secondary">
            Within each product: read, write, render, send, destructive,
            administration, then actions with multiple modes. Selections stay in
            this draft when you search.
          </Text>
        </VStack>
        {narrow && (
          <Text type="supporting" color="secondary">
            Scroll the table sideways to reach each account and the
            descriptions.
          </Text>
        )}
        {!rows.length ? (
          <VStack gap={3}>
            <Text>No actions match your search.</Text>
            <Button
              label="Clear search"
              variant="secondary"
              onClick={() => filter([])}
            />
          </VStack>
        ) : (
          <Table
            scrollWrapper={PermissionTableViewport}
            className="permissions-table"
            aria-label="Tool and account permissions"
            verticalAlign="top"
            textOverflow="wrap"
          >
            <colgroup>
              <col className="permission-action" />
              <col className="permission-effect" />
              {accounts.map((account) => (
                <col key={account} className="permission-account" />
              ))}
              <col />
            </colgroup>
            <TableHeader>
              <TableRow>
                <TableHeaderCell scope="col">Action</TableHeaderCell>
                <TableHeaderCell scope="col">Access type</TableHeaderCell>
                {accounts.map((account) => (
                  <TableHeaderCell key={account} scope="col">
                    {account}
                  </TableHeaderCell>
                ))}
                <TableHeaderCell scope="col">Description</TableHeaderCell>
              </TableRow>
            </TableHeader>
            {groups.map((product) => {
              const productRows = rows.filter((a) => a.product === product);
              const count = permissions.filter((p) =>
                actions.some(
                  (a) => a.name === p.action && a.product === product,
                ),
              ).length;
              return (
                <TableBody key={product}>
                  <TableRow>
                    <TableCell colSpan={accounts.length + 3} scope="rowgroup">
                      <Section padding={4} variant="muted">
                        <HStack gap={4} wrap="wrap">
                          <Heading level={3}>
                            {productLabels[product] || product}
                          </Heading>
                          <Text color="secondary">{count} allowed pairs</Text>
                        </HStack>
                      </Section>
                    </TableCell>
                  </TableRow>
                  {productRows.map((a) => (
                    <TableRow key={a.name}>
                      <TableCell scope="row">
                        <span title={a.name}>
                          <Text weight="semibold">{a.label}</Text>
                        </span>
                      </TableCell>
                      <TableCell>
                        <Text color="secondary">
                          {effectLabels[a.effect] || a.effect}
                        </Text>
                      </TableCell>
                      {accounts.map((account) => (
                        <TableCell key={account}>
                          <CheckboxInput
                            label={`${a.label} · ${account}`}
                            isLabelHidden
                            value={selected.has(
                              permissionKey({ account, action: a.name }),
                            )}
                            isDisabled={busy}
                            onChange={(on) =>
                              setPermissions((current) =>
                                changePermission(
                                  current,
                                  { account, action: a.name },
                                  on,
                                ),
                              )
                            }
                          />
                        </TableCell>
                      ))}
                      <TableCell>
                        <Text color="secondary">{description(a)}</Text>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              );
            })}
          </Table>
        )}
        <Section className="permission-savebar" padding={4} dividers={["top"]}>
          <HStack gap={5} wrap="wrap" vAlign="center">
            <Text role="status">
              {permissions.length} allowed pairs · {added} added · {removed}{" "}
              removed
            </Text>
            {controls}
          </HStack>
        </Section>
      </VStack>
      <Dialog isOpen={discard} onOpenChange={setDiscard} width={460}>
        <DialogHeader
          title="Discard unsaved changes?"
          onOpenChange={setDiscard}
        />
        <Section padding={5}>
          <VStack gap={4}>
            <Text>Your token’s saved permissions have not changed.</Text>
            <HStack gap={3} wrap="wrap">
              <Button
                label="Keep editing"
                variant="secondary"
                onClick={() => setDiscard(false)}
              />
              <Button label="Discard changes" onClick={onClose} />
            </HStack>
          </VStack>
        </Section>
      </Dialog>
    </Section>
  );
}
function description(a: Action) {
  if (a.name === "files_prepare_upload")
    return "Reserve an upload for an allowed action on this account. The receiving action must also be allowed.";
  if (a.name === "files_transfer_status")
    return "Read the progress and verified hash of a file transfer owned by this token.";
  if (a.name === "files_release_transfer")
    return "Release a file transfer owned by this token. The originating action must also be allowed.";
  if (a.description.startsWith("Native gmail."))
    return `${actionLabel(a)} in this mailbox. ${a.effect === "read" ? "Does not change messages or settings." : a.effect === "send" ? "Can send email to other people." : a.effect === "destructive" ? "Can permanently remove data." : "Can change mailbox data or settings."}`;
  return a.description;
}

// Both axes share one viewport, so column headers and pinned action names stay
// aligned while the permission matrix scrolls. Keep this component stable across
// edits to preserve scroll position and keyboard focus.
function PermissionTableViewport({
  children,
  htmlProps,
  xstyle,
  beforeTable,
  afterTable,
}: Partial<ScrollWrapperRenderProps> & { children: ReactNode }) {
  return (
    <ScrollableArea
      {...htmlProps}
      role="group"
      axis="both"
      label="Tool and account permissions"
      className="permission-viewport"
      xstyle={xstyle}
    >
      {beforeTable}
      {children}
      {afterTable}
    </ScrollableArea>
  );
}
