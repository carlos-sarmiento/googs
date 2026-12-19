# Googs native MCP

All 409 native source paths are implemented and qualified with field and
workflow evidence. Native releases use calendar versions starting with
`v2026.11.04`. The field mappings and their test evidence are in
`testdata/parity-evidence/`. Run `googs coverage` for the current
source-operation report. Registration alone does not qualify behavior.

## Run and configure

Build with `go build -o bin/googs ./cmd/googs`. Copy
[the example configuration](https://github.com/carlos-sarmiento/googs/blob/main/examples/googs-config.yaml) to a private file,
replace its placeholders, and start with:

```sh
bin/googs serve --config /absolute/path/config.yaml
```

The credential directory is the encrypted credential home, containing config,
data, state, and cache subdirectories. The native server resolves this directory
explicitly and verifies each configured account's immutable Google subject
against its stored credential. OAuth refreshes persist in the encrypted store.
OAuth client metadata may contain only the client ID; the native server reads
the corresponding client secret from the same encrypted keyring.
The retained `googs auth ...` commands are local operator commands; MCP handlers
never execute operator commands as subprocesses. Server configuration is strict
YAML;
unknown fields and multiple documents fail startup. It does not expand shell
variables inside YAML.

Mount the credential and state directories writable by the chosen UID:GID. The
service supports arbitrary nonzero UIDs and GIDs and a read-only container root.
Only one server process may own a state directory. Nebartva service credentials,
callback secrets, Google credentials, and keyring passwords stay outside source
control. Infrastructure cutover follows the existing Ansible ownership.

The MCP endpoints are `/mcp`, `/mcp/read`, and
`/mcp/products/{product}` with an optional `/read` suffix. Nebartva calls
`POST /.well-known/nebartva/validate` to validate grant requests and
`POST /.well-known/nebartva/revocations` to push grant revocations; both require
the configured `nebartva.validation_token` bearer and bypass in-app browser and
API-token authentication. Googs checks every request with Nebartva and keeps no
grant cache, so it acknowledges revocations with `204 No Content`. File routes
are under `/mcp/transfers/`. Configure the existing gateway for those exact routes.
`/healthz` and `/readyz` are public health reads. `GET /.well-known/openapi.json`
publicly serves the OpenAPI document for every HTTP route
(`internal/mcpserver/openapi.json`); a test fails when a served route is
missing from it. MCP and normal transfer
requests require Nebartva request attestation. Temporary image-fetch capability
URLs are the narrowly scoped exception needed for Google Docs/Slides to retrieve
staged images. The public edge must allow GET/HEAD on the exact
`/mcp/transfers/provider/<64-hex-token>` path without client certificates or
login redirects. The server verifies the short-lived token for one claimed
image; all ordinary transfers still require Nebartva. Internal health checks
alone do not verify Google can fetch the image.

Every endpoint serves both MCP protocol eras: stateless 2026-07-28 requests,
starting with `server/discover`, and the 2025-11-25 `initialize` handshake. Both
advertise the tools, resources and skills capabilities. Discovery and listing
(`initialize`, `server/discover`, `ping`, `tools/list`, `prompts/list`,
`resources/list`, `resources/templates/list` and `skills/list`) need only a
verified Nebartva caller, such as the Ilekun gateway identity `relay.gateway`.
Tool calls still need their account-bound product grant. The caller's identity
is the `principal` in Nebartva's answer; the `Nebartva-Request` header, up to
32 KiB, is forwarded to Nebartva unchanged.

## Remote CLI

`gog-remote` runs gog commands on a Googs server through the Nebartva HTTP
client. Set `GOG_REMOTE_URL` to the server's CLI endpoint, for example
`https://googs.example.com/api/v1/cli/execute`; there is no default.
`GOG_REMOTE_SERVICE` (default `gog`) and `GOG_NEBARTVA_HTTP` (default
`nebartva-http`) select the Nebartva service and client.

## Download files

1. Call the product download/export tool. It returns transfer metadata.
2. Poll `files_transfer_status` with `account` and `transfer_id` until `status`
   is `ready`. A failed transfer carries an error; it is not a completed file.
3. Save the metadata object as JSON, excluding the MCP response envelope.
4. Run the shared Nebartva client with the existing signer available:

   ```sh
   nebartva-http download --metadata transfer.json --file ./photo.jpg \
     --auth local --service googs --origin https://googs.example.com
   ```

The shared client authenticates each HTTP byte request through Nebartva. It
verifies the exact size and SHA-256, then publishes the local file
without overwriting an existing destination by default. Explicit `--overwrite`
atomically replaces the destination only after verification; a failed transfer
leaves the old file intact. No Google credentials are needed
on the requesting machine. On an interrupted download, the error reports a
private partial-file path; pass that path with `--resume-from` on the next
attempt. Metadata expiry still applies. A transfer belongs to the requesting
agent session and Google account, so a different session cannot reuse it.

After verifying the file and finishing any resume checks, call
`files_release_transfer`. Ready downloads retain both staging bytes and an
active handle until release or expiry. Process downloads in bounded batches;
quota errors identify whether the active-handle or reserved-byte limit was hit.

For Google Photos, call `photos_picker_create`, give the returned Picker URI to
the user, wait for selection using `photos_picker_wait`, list selections with
`photos_picker_list`, and prepare each file with `photos_picker_download`.
Then complete the HTTP download above. Photos library tools cover app-created
media; they cannot replace Picker access to the user's personal library.

## Gmail attachment selectors

Google can rotate opaque attachment IDs between message reads. Attachment
downloads accept the original provider ID, a numeric index with
`use_indexed_attachment_ids:true`, or `part:<part_id>` using the part ID in
message metadata. Part selectors resolve current metadata; automatic draft and
thread downloads use the original message snapshot without refetching IDs.

When an opaque ID no longer matches current metadata, Google validates it on
the account/message-scoped attachment endpoint. The download uses a generic
filename and MIME type because the old ID cannot reliably identify metadata in
the new snapshot; supply `name` or use a part selector when the filename
matters.

## Upload files

1. Determine the local file's byte count, MIME type, and canonical unpadded
   base64url SHA-256.
2. Call `files_prepare_upload` with `account`, the exact destination `operation`
   from its schema enum, `filename`, `mime_type`, `size_bytes`, and
   `sha256`. Save the returned metadata object as JSON.
3. Send the bytes with:

   ```sh
   nebartva-http upload --metadata transfer.json --file ./photo.jpg \
     --auth local --service googs --origin https://googs.example.com
   ```

4. Call the destination product operation with its `upload_id` or `upload_ids`
   field and a canonical UUID `request_id`. Reuse that UUID only for an
   identical mutation retry. A different destination operation needs a new
   upload reservation.

The operation schema maps each upload operation ID to its consuming tool. For
example, `gmail.drafts.upload` handles belong to `gmail_draft_upload`;
`gmail_draft_create` cannot consume them.

The shared client snapshots and verifies the source before uploading. Large
files use bounded HTTP chunks with safe identical retries. Confirmed provider
success consumes the staged input. An ambiguous provider outcome retains the
claim and returns an error; do not make a new request UUID to blindly repeat
the write. `files_release_transfer` frees staging only; it never deletes Google
content. Binary bytes and base64 file bodies do not belong in MCP arguments or
results.

## Validation and release gate

Run `go test ./...`, native race tests, and
`scripts/validate-arbitrary-uid.sh`. The container smoke test uses synthetic
credentials and loopback provider/authority fixtures. It checks real startup,
SQLite state, readiness, and authorized binary staging without production
Google writes.

`googs coverage --check` additionally requires field mappings and concrete
workflow/policy test references for the captured source inventory. Operator-only
daemons and credential setup have explicit reviewed dispositions. Missing
business behavior cannot be waived as operator maintenance. CI runs tests,
container validation, and parity qualification in the validation
workflow. Image publishing runs independently, in parallel with validation. The
source-parity gate passes.
The production acceptance record distinguishes real Photos downloads from
synthetic provider tests and the isolated agent session's expected grant denial.

## Release versions

Native application releases use calendar versioning, starting with
`v2026.11.04`. The server version is defined in
`internal/buildversion/version.go`. Use a zero-padded `YYYY.MM.DD` for the first
release of a date, then `.1`, `.2`, and so on for further releases that day.
The first release never uses `.0`. Git tags and release names add the `v`
prefix; the container release tag uses the unprefixed value.

Every release includes an explicit version change. CI validates the date and
increasing release order, and never republishes an existing release or
overwrites its container tag. Commit tags and `latest` continue to identify CI
image
builds.
This is application distribution versioning; the Go module import path remains
stable and Go module consumers are not offered calendar versions as semver.

## Optional tracking and Zoom bindings

The strict operator configuration accepts `gmail_tracking` and `calendar_zoom`
maps keyed by a configured Google account alias. An unknown alias rejects
startup. Both maps default to empty; ordinary Google operations remain
available.
Credentials stay in the protected server configuration, outside MCP inputs and
responses. See the commented placeholders in the example configuration.

For an existing tracking worker, set `worker_url` to an HTTPS URL without
credentials, query or fragment; set `key` to its base64 32-byte encryption key.
`key_version` defaults to zero for legacy pixels and accepts 1 through 255 for
versioned keys. `gmail.send` accepts `track` and `track_split`. Tracking
requires
an HTML body and a single recipient unless splitting is enabled. Splitting
combines To/Cc/Bcc, deduplicates bare addresses case-insensitively, preserves
mailbox display names, and sends a separate message to each recipient. Each
message receives its own encrypted tracking ID. Batches stop at 1000 recipients
or 64 MiB of prepared MIME; every message is validated before sending starts.
On a partial or ambiguous send, the mutation remains unsafe to replay and staged
uploads remain claimed. This configuration does not provision a tracking worker.

Zoom bindings contain `account_id`, `client_id`, and `client_secret` for an
existing server-to-server OAuth application. Tokens are cached only in process
memory and refreshed by the retained native Go client. Calendar create accepts
`with_zoom`; update also accepts `regenerate_zoom` and `remove_zoom`. Conference
changes are mutually exclusive with Meet changes. Zoom details use the retained
description markers, preserving interoperability with existing events. Responses
redact passcodes and password-bearing URLs unless `include_passwords` is true.

Regeneration creates the replacement meeting before changing Calendar, then
removes the previous meeting only after a successful update of the whole event
or series. Instance and future-scope edits retain the old meeting because other
occurrences still reference it. A definitely rejected Calendar write rolls back
the new meeting; an ambiguous write preserves it and returns a reconciliation
error. Cleanup failures are reported explicitly.

Partial failures include a `partial_result` receipt when effects are confirmed.
The server stores that receipt durably and returns it for an identical
authorized request without repeating provider writes. A large receipt contains a
`result_transfer` handle for authenticated HTTP retrieval. Reconciliation errors
remain MCP errors with `retryable: false`; repeating an identical request only
retrieves the outcome. A new request UUID is a new mutation, not a recovery
action.
