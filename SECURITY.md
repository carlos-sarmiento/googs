# Security policy

## Reporting a vulnerability

Please report security problems in Googs privately through GitHub's private
vulnerability reporting:

<https://github.com/carlos-sarmiento/googs/security/advisories/new>

Do not open a public issue for a vulnerability. Include the affected version
or commit, a description of the problem, and steps to reproduce it if you have
them. You will get an acknowledgement, and a fix will be published as a new
release.

Problems in code inherited unchanged from upstream
[gogcli](https://github.com/openclaw/gogcli) may also affect that project;
please report them there too.

## Scope

In scope:
- bypassing Nebartva authorization or account binding
- replaying a mutation
- reading another account's data
- reaching file transfers without a grant
- leaking OAuth tokens or refresh tokens

## Supported versions

Only the latest commit on `main` and the most recent
`ghcr.io/carlos-sarmiento/googs` image receive security fixes.
