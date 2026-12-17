# Service API and token console

Googs exposes every native MCP action through the token-authenticated REST
surface at `/api`. Applications such as other applications use service tokens.
MCP clients continue to use online Nebartva authorization under `/mcp`.

## Manage service access

Open the Googs home page through your forward-auth reverse proxy. Only
signed-in users belonging to a configured `browser.allowed_groups` group can
manage service access. Googs has no login of its own; the proxy signs users in.

Create one named token per application. The full-page editor groups actions by
Google product in a table, ordered by access type, with human-readable names and
descriptions. Check an account column on an action row to allow that exact
tool–account pair. Selecting an account for one action never enables another.
The secret appears once; copy it into the application's encrypted configuration.
Googs stores only its SHA-256 digest. Lists and edits never reveal the secret.

Existing tokens retain precisely their previous access: their account and action
allowlists expand into explicit pairs. The admin API accepts `permissions` as an
array of `{ "account": "personal", "action": "gmail_search" }` entries. This
array is authoritative; returned `accounts` and `actions` are summaries, never
additional permissions. Legacy CLI account and action lists still create their
Cartesian combinations. The native catalog returns exact pairs and restricts
each tool's account schema to that tool's permitted accounts.

Edit a token to change its name or individual tool–account permissions. Changes
apply on its next request. Revocation is permanent and also applies on the next
request; already running operations may finish. New actions are never added to
existing tokens implicitly. Concurrent edits return a conflict and require a
reload.

The console records token creation, permission changes and revocation with the
human subject. Native calls record the service name, token ID, action, account
and result status without recording secrets or operation bodies.

## Call an action

Send `Authorization: Bearer <secret>` on each API request. `GET /api/tools`
returns the token's allowed actions, JSON schemas and account aliases.

`POST /api/tools/{action_name}` takes the same JSON arguments as the MCP tool,
including `account`. Successful responses contain the native result directly.
Errors use an `error` object and an appropriate HTTP status. There is no MCP
or CLI output envelope. Provider text remains untrusted application data.

Mutation arguments require a canonical UUID `request_id`. Reuse it only when
retrying the identical mutation with the same token. Durable mutation receipts
are isolated by token identity. A different token cannot replay its receipt.
Do not automatically retry writes with a new UUID after a timeout.

Native tokens do not authorize `/mcp` or `/api/admin`. Browser identity does not
authorize `/api/tools`. Invalid or conflicting credentials fail without falling
back to browser cookies or another credential.

## Transfer files and large results

The API uses the same staging engine and ownership checks as MCP. Descriptors
returned through REST point to `/api/transfers/{transfer_id}/content` and accept
the same service bearer token. Never send credentials to another origin or
follow redirects when downloading a descriptor.

A large JSON result returns `result_transfer`. A download action may return a
descriptor directly. Poll `files_transfer_status` until `status` is `ready`,
stream the bytes within a size limit, verify `size_bytes` and the canonical
unpadded base64url SHA-256 digest, then call `files_release_transfer`.
These lifecycle actions take only `transfer_id`, without `account`.

Grant the token both the underlying action and the lifecycle helpers it needs.
Every transfer request checks the token's current permissions and ownership;
another token cannot access it, even with the same action permissions.

Uploads use `files_prepare_upload` with the catalog's operation binding schema,
then the descriptor's REST byte path. Include `X-Content-SHA256` on uploads.
Chunk and completion paths match the shared protocol under `/api/transfers`.
Completion requires an empty body. Provider image callback URLs stay on their
separate narrowly scoped capability path.

## Browser deployment

Serve the built console from `/app/ui` in the published image. Configure:

```yaml
browser:
  trusted_proxy_ips:
    - 192.0.2.10
  allowed_groups:
    - admins
  directory: /app/ui
  # Optional; these are the defaults (the names Authelia sends).
  headers:
    user: Remote-User
    name: Remote-Name      # "none" turns the display name off
    groups: Remote-Groups
    group_separator: ","   # one of , | ; or a space
```

Put Googs behind a reverse proxy that signs users in and passes their identity
in request headers (forward auth). Common header names:

| Proxy        | user                   | name                 | groups                 |
| ------------ | ---------------------- | -------------------- | ---------------------- |
| Authelia     | `Remote-User`          | `Remote-Name`        | `Remote-Groups`        |
| Authentik    | `X-Authentik-Username` | `X-Authentik-Name`   | `X-Authentik-Groups` (`group_separator: "\|"`) |
| oauth2-proxy | `X-Forwarded-User`     | `none`               | `X-Forwarded-Groups`   |

Use the actual trusted reverse proxy socket address for `trusted_proxy_ips`.
The proxy must remove any copies of these headers that a client sends;
otherwise anyone who reaches the proxy can claim any identity. The backend
verifies the proxy socket peer, the user and the groups on every console
request; the request `Host` header is not checked. Writes also require
same-origin and a CSRF token bound to the origin and the user. An omitted
browser authorization configuration admits nobody.

Trust is the exact proxy socket peer, so the listener must keep it: put no
proxy-fix or real-IP middleware on it and never accept `X-Forwarded-For` or
`Forwarded` as the peer. Because `Host` is not compared anywhere on the login or
MCP paths, a proxy alias, an internal name or a port all work.

`public_origin` must be spelled the way a browser sends an `Origin` header:
lowercase scheme and host, no default `:443`, and no path, so no trailing slash
beyond an optional one in the configuration. A percent-escaped host is refused
at startup with the exact spelling to use instead.

Every request under `/mcp` must come from a socket peer listed in
`browser.trusted_proxy_ips` (IPv4-mapped addresses compared unmapped) or it is
refused with 403 `proxy_required` before the Origin check and before Nebartva:
an attestation proves the caller, not that the request came through the reverse proxy.
An empty list admits nobody. `browser.trusted_proxy_ips` alone, without
`allowed_groups`, is a valid MCP-only configuration: MCP is
served from the proxy peer and every console request is denied with 401.
MCP requests then stay authorized by the verified
Nebartva attestation. A request that carries an `Origin` header must present
exactly `public_origin`, byte-for-byte, or it is refused with 403 before
authentication; a request with no `Origin` header, which is what native MCP
clients send, proceeds normally. A signed `POST /mcp` is served directly:
there is no trailing-slash or other Host-built redirect, so a client never has
to sign a second attestation for a URL it did not request.

Persistent state includes `api-tokens.db` and its SQLite WAL alongside mutation
receipts and transfers. Include the state directory in existing backups.

A local operator can provision a service token with the published binary's
`googs api-token create --config FILE --name NAME --accounts ALIASES --actions
TOOL_NAMES` command. It validates exact aliases and action names and emits the
secret once. Capture that output directly into the application's secret store;
never log it or put it in a shell argument. This local command supplies no
reusable HTTP administrator credential.
