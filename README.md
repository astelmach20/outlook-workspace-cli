# Outlook Workspace CLI (`ows`)

A fast, scriptable, JSON-first CLI for Outlook Mail through Microsoft Graph. One static Go
binary, no runtime dependencies, and no assumptions about your cloud provider or agent framework.

> Early release: the command surface may evolve before v1.0.

## Features

- Device-code OAuth for Microsoft 365 and personal Outlook accounts
- Automatic access-token refresh and refresh-token rotation
- Unread inbox triage, search, list, read, send, reply, reply-all, and forward
- Mark read/unread, archive, move, delete, and manage folders
- List and download attachments
- Automatic pagination and throttling retries with `Retry-After`
- Immutable Outlook message IDs requested by default
- A raw Microsoft Graph escape hatch for everything else
- JSON output by default; compact tables for humans

## Install

### Go

```bash
go install github.com/astelmach20/outlook-workspace-cli/cmd/ows@latest
```

### From source

```bash
git clone https://github.com/astelmach20/outlook-workspace-cli
cd outlook-workspace-cli
go build -o ows ./cmd/ows
```

Release archives for Linux, macOS, and Windows are published when a version tag is created.

## Authentication

Create an app registration in the [Microsoft Entra admin center](https://entra.microsoft.com/):

1. Select the account types you need. The default `common` tenant supports work/school and personal accounts.
2. Under **Authentication → Advanced settings**, enable **Allow public client flows**.
3. Add delegated Microsoft Graph permissions: `User.Read`, `Mail.ReadWrite`, and `Mail.Send`.
4. Export the application/client ID and log in:

```bash
export OWS_CLIENT_ID="your-application-client-id"
export OWS_TENANT="common" # optional: common, organizations, consumers, or a tenant ID
ows auth login
ows auth status
```

The token cache follows the operating system's standard user configuration directory:

- Linux: `${XDG_CONFIG_HOME:-~/.config}/ows/tokens.json`
- macOS: `~/Library/Application Support/ows/tokens.json`
- Windows: `%AppData%\ows\tokens.json`

The cache is written with user-only permissions where the operating system supports Unix modes.

| Environment variable | Purpose |
| --- | --- |
| `OWS_CLIENT_ID` | Entra application/client ID (required) |
| `OWS_TENANT` | Tenant selector; defaults to `common` |
| `OWS_CONFIG_DIR` | Override the configuration directory |
| `OWS_TOKEN_CACHE` | Override the exact token-cache path |
| `OWS_SCOPES` | Override the space-separated OAuth scopes |
| `OWS_ACCESS_TOKEN` | Use this value as the bearer token and skip OAuth (see below) |

### Supplying the access token yourself

Set `OWS_ACCESS_TOKEN` when something else owns the Microsoft login, for example a credential proxy
that replaces the `Authorization` header on requests to `graph.microsoft.com`. `ows` then sends the
value as the bearer token on every request, needs no `OWS_CLIENT_ID`, and reads and writes no token
cache. `ows auth login` and `ows auth logout` return an error in this mode. Behind a proxy the value
can be a placeholder that is not a secret. A real access token works too, but it expires in about an
hour and `ows` does not refresh it.

## Usage

```bash
# Unread inbox
ows --format table mail +triage

# Search, list, and read
ows mail +search --query 'from:person@example.com budget' --limit 20
ows mail list --folder inbox --filter 'isRead eq false'
ows mail +get --message-id MESSAGE_ID

# Send, reply, reply-all, and forward
ows mail +send --to a@example.com --cc b@example.com --subject 'Hello' --body 'Hi there'
echo 'Thanks!' | ows mail +reply --message-id MESSAGE_ID
ows mail +reply-all --message-id MESSAGE_ID --body 'Works for me.'
ows mail +forward --message-id MESSAGE_ID --to c@example.com --body 'FYI'

# Organize
ows mail +mark-read --message-id MESSAGE_ID
ows mail +archive --message-id MESSAGE_ID
ows mail +move --message-id MESSAGE_ID --destination FOLDER_ID
ows mail +delete --message-id MESSAGE_ID

# Attachments and folders
ows mail +attachments --message-id MESSAGE_ID
ows mail +download --message-id MESSAGE_ID --attachment-id ATTACHMENT_ID --output report.pdf
ows folders list --page-all
ows folders create --name Receipts
```

### Raw Graph API

```bash
ows api GET /me/messages --params '{"$top":5,"$select":"id,subject"}'
ows api PATCH /me/messages/MESSAGE_ID --json '{"importance":"high"}'
```

`ows` sends `Prefer: IdType="ImmutableId"` so persisted IDs remain stable when messages move. It
also requests text bodies by default. Any `@odata.nextLink` URL can be passed to `ows api GET`.

## Security

- `ows` is a delegated public client. It does not require a client secret or app-only mailbox access.
- The cache contains a refresh token. Do not commit, copy, or expose it.
- Work tenants may require administrator approval for delegated permissions.
- `ows auth logout` deletes the local cache. If a token is compromised, also revoke the application's
  grant in Microsoft Entra or your Microsoft account.

## Development

```bash
go test ./...
go vet ./...
go build ./cmd/ows
```

## License

MIT

