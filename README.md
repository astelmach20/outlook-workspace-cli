# Outlook Workspace CLI (`ows`)

A fast, scriptable, JSON-first CLI for Outlook Mail and OneDrive through Microsoft Graph. One static Go
binary, no runtime dependencies, and no assumptions about your cloud provider or agent framework.

> Early release: the command surface may evolve before v1.0.

## Features

- Device-code OAuth for Microsoft 365 and personal Outlook accounts
- Automatic access-token refresh and refresh-token rotation
- Unread inbox triage, search, list, read, send, reply, reply-all, and forward
- Mark read/unread, archive, move, delete, and manage folders
- List and download attachments
- OneDrive quota, browse, search, largest-files scan, download, resumable upload, mkdir, move, rename, and delete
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
3. Add delegated Microsoft Graph permissions: `User.Read`, `Mail.ReadWrite`, `Mail.Send`, and `Files.ReadWrite`.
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
| `OWS_ACCESS_TOKEN` | Send this bearer token as-is and skip ows's own OAuth (no login, refresh, or token cache; `OWS_CLIENT_ID` not needed). For running behind a credential proxy such as Agent Vault, which swaps a placeholder value for the real Graph token. |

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
# Without --output, the file is saved in the current directory under the
# attachment's own name, reduced to a plain file name; an existing file is
# never replaced ("report (1).pdf" is used instead).
ows folders list --page-all
ows folders create --name Receipts

# OneDrive quota, browse, search, largest files, and transfers
ows --format table drive quota
ows --format table drive list --path Desktop
ows --format table drive +largest --limit 25 --min-mb 10
ows drive +search --query gradle
ows drive +get --path Documents/report.pdf
ows drive +download --path Documents/report.pdf --output report.pdf
ows drive +upload --file ./report.pdf --path Documents/report.pdf
ows drive mkdir --name Backups --path Documents
ows drive +move --path Documents/report.pdf --destination-path Documents/Backups
ows drive +rename --path Documents/Backups/report.pdf --name report-final.pdf
ows drive +delete --path Desktop/old-cache
ows drive +delete --item-id ITEM_ID --permanent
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

