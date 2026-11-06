import type { Action, Permission, Token } from "./api";
import { actionLabels } from "./action-labels";

export const productLabels: Record<string, string> = {
  gmail: "Gmail",
  calendar: "Google Calendar",
  drive: "Google Drive",
  docs: "Google Docs",
  sheets: "Google Sheets",
  slides: "Google Slides",
  contacts: "Google Contacts",
  photos: "Google Photos",
  maps: "Google Maps",
  youtube: "YouTube",
  files: "File transfers",
};
export const effectLabels: Record<string, string> = {
  read: "Read",
  write: "Write",
  render: "Render",
  send: "Send",
  destructive: "Destructive",
  admin: "Administration",
  dynamic: "Multiple modes · may change data",
};
const productOrder = [
  "gmail",
  "calendar",
  "drive",
  "docs",
  "sheets",
  "slides",
  "contacts",
  "photos",
  "maps",
  "youtube",
  "files",
];
const effectOrder = [
  "read",
  "write",
  "render",
  "send",
  "destructive",
  "admin",
  "dynamic",
];
export function actionLabel(action: Action) {
  return actionLabels[action.name] || action.name.replaceAll("_", " ");
}
export function permissionKey(p: Permission) {
  return JSON.stringify([p.account, p.action]);
}
export function tokenPermissions(token: Token | null): Permission[] {
  return (
    token?.permissions ??
    (token?.actions.flatMap((action) =>
      token.accounts.map((account) => ({ account, action })),
    ) ||
      [])
  );
}
export function actionRows(actions: Action[], permissions: Permission[]) {
  const selected = new Set(permissions.map((p) => p.action));
  return actions
    .map((a) => ({
      ...a,
      label: actionLabel(a),
      text: `${actionLabel(a)} ${productLabels[a.product] || a.product} ${a.name} ${a.description}`,
      access: selected.has(a.name) ? "allowed" : "blocked",
    }))
    .sort(
      (a, b) =>
        productOrder.indexOf(a.product) - productOrder.indexOf(b.product) ||
        effectOrder.indexOf(a.effect) - effectOrder.indexOf(b.effect) ||
        a.label.localeCompare(b.label),
    );
}
export function changePermission(
  permissions: Permission[],
  permission: Permission,
  on: boolean,
) {
  const next = permissions.filter(
    (p) => permissionKey(p) !== permissionKey(permission),
  );
  return on ? [...next, permission] : next;
}
