# Googs native MCP

The native replacement is implemented locally and undergoing field and workflow
qualification. It is not ready for production cutover. See the
[rebuild plan](plans/googs-rebuild.md), [implementation status](implementation-status.md), and run `googs coverage` for the current
source-operation report. Registered operations are not necessarily qualified.

## Run and configure

Build with `go build -o bin/googs ./cmd/googs`. Copy
[the example configuration](../examples/googs-config.yaml) to a private file,
replace its placeholders, and start with:

```sh
bin/googs serve --config /absolute/path/config.yaml
```

The credential directory is the existing gog-format home, containing config,
data, state, and cache subdirectories. The native server resolves this directory
explicitly and verifies each configured account's immutable Google subject
against its stored credential. OAuth refreshes persist in the encrypted store.
The retained `googs auth ...` commands are local operator commands; MCP handlers
never execute those commands or a gog binary. Server configuration is strict YAML;
unknown fields and multiple documents fail startup. It does not expand shell
variables inside YAML.

Mount the credential and state directories writable by the chosen UID:GID. The
service supports arbitrary nonzero UIDs and GIDs and a read-only container root.
Only one server process may own a state directory. Nebartva service credentials,
callback secrets, Google credentials, and keyring passwords stay outside source
control. Infrastructure cutover follows the existing Ansible ownership.

The MCP endpoints are `/mcp`, `/mcp/read`, and
`/mcp/products/{product}` with an optional `/read` suffix. The callback route is
`/mcp/grants/validate`; file routes are under `/mcp/transfers/`. Configure the
existing gateway for those exact routes. `/healthz` and `/readyz` are public
health reads. MCP and normal transfer requests require Nebartva request
attestation. Temporary image-fetch capability URLs are the narrowly scoped
exception needed for Google Docs/Slides to retrieve staged images.

## Download files

1. Call the product download/export tool. It returns transfer metadata.
2. Poll `files_transfer_status` with `account` and `transfer_id` until `status`
   is `ready`. A failed transfer carries an error; it is not a completed file.
3. Save the metadata object as JSON, excluding the MCP response envelope.
4. Run the local companion with the existing Nebartva signer available:

   ```sh
   googs transfer download --metadata transfer.json --file ./photo.jpg
   ```

The companion invokes `nebartva-http --service gog` to authenticate HTTP byte
requests. It verifies the exact size and SHA-256, then publishes the local file
without overwriting an existing destination by default. Explicit `--overwrite`
atomically replaces the destination only after verification; a failed transfer
leaves the old file intact. No Google credentials are needed
on the requesting machine. On an interrupted download, the error reports a
private partial-file path; pass that path with `--resume-from` on the next
attempt. Metadata expiry still applies. A transfer belongs to the requesting
agent session and Google account, so a different session cannot reuse it.

For Google Photos, call `photos_picker_create`, give the returned Picker URI to
the user, wait for selection using `photos_picker_wait`, list selections with
`photos_picker_list`, and prepare each file with `photos_picker_download`.
Then complete the HTTP download above. Photos library tools cover app-created
media; they cannot replace Picker access to the user's personal library.

## Upload files

1. Determine the local file's byte count, MIME type, and lowercase SHA-256.
2. Call `files_prepare_upload` with `account`, the exact destination `operation`
   (for example `photos.upload`), `filename`, `mime_type`, `size_bytes`, and
   `sha256`. Save the returned metadata object as JSON.
3. Send the bytes with:

   ```sh
   googs transfer upload --metadata transfer.json --file ./photo.jpg
   ```

4. Call the destination product operation with its `upload_id` or `upload_ids`
   field and a canonical UUID `request_id`. Reuse that UUID only for an
   identical mutation retry. A different destination operation needs a new
   upload reservation.

The companion snapshots and verifies the source before uploading. Large files
use bounded HTTP chunks with safe identical retries. Confirmed provider success
consumes the staged input. An ambiguous provider outcome retains the claim and
returns an error; do not make a new request UUID to blindly repeat the write.
`files_release_transfer` frees staging only; it never deletes Google content.
Binary bytes and base64 file bodies do not belong in MCP arguments or results.

## Validation and release gate

Run `go test ./...`, native race tests, and
`scripts/validate-arbitrary-uid.sh`. The container smoke test uses synthetic
credentials and loopback provider/authority fixtures. It checks real startup,
SQLite state, readiness, and authorized binary staging without production
Google writes.

`googs coverage --check` additionally requires field mappings and concrete
workflow/policy test references for the captured source inventory. Operator-only
daemons and credential setup have explicit reviewed dispositions. Missing
business behavior cannot be waived as operator maintenance. CI requires tests,
container validation, and parity qualification before publishing a CI-built
image. The current parity gate remains incomplete.
