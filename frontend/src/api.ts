export type Permission = { account: string; action: string };
export type Token = {
  permissions?: Permission[];
  id: string;
  name: string;
  prefix: string;
  accounts: string[];
  actions: string[];
  created_at: string;
  last_used_at: string | null;
  revoked_at: string | null;
  revision: number;
};
export type Action = {
  name: string;
  product: string;
  effect: string;
  description: string;
};
export async function request<T>(
  path: string,
  init: RequestInit = {},
): Promise<T> {
  const r = await fetch("/api/admin/" + path, {
    ...init,
    headers: { "Content-Type": "application/json", ...init.headers },
    credentials: "same-origin",
    cache: "no-store",
  });
  const data = await r.json();
  if (!r.ok)
    throw new Error(data.error?.message || `Request failed (${r.status})`);
  return data;
}
export async function change<T>(
  path: string,
  method: string,
  body: unknown,
): Promise<T> {
  const session = await request<{ csrf_token: string }>("session");
  return request<T>(path, {
    method,
    headers: { "X-CSRF-Token": session.csrf_token },
    body: JSON.stringify(body),
  });
}
export function relativeTime(raw: string | null) {
  if (!raw) return "Never";
  const minutes = Math.floor((Date.now() - new Date(raw).getTime()) / 60000);
  if (minutes < 1) return "Just now";
  if (minutes < 60) return `${minutes}m ago`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h ago`;
  return `${Math.floor(hours / 24)}d ago`;
}
