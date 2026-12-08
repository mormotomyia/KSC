# KSC: Keycloak Sync Connector

KSC pushes users and groups from Keycloak into other systems. Keycloak is
the source of truth. Each target gets the users and groups that are in its
scope.

You give KSC a client for one realm. It reads that realm the same way every
time, whatever the realm is used for. The connectors you configure decide
what happens in each target. KSC knows nothing about any particular
Keycloak setup.

```
Keycloak ──Admin REST API──▶ KSC core (diff) ──▶ connector ──▶ target
                                                 ├─ scim     (any SCIM 2.0 service)
                                                 └─ outline  (Outline community edition)
```

## How it works

Every run is a full reconciliation:

1. Read all users, groups (including subgroups) and direct memberships from Keycloak.
2. For each target: list its current users and groups, diff them against
   Keycloak, apply the changes.

There are no events to miss. A failed change is retried on the next run.

### Decisions the engine makes

| Situation | Action |
|---|---|
| In scope, enabled, missing in target | create user (only if the connector can; Outline can't, so the user is reported as *pending first login*) |
| In scope, enabled, suspended in target | reactivate |
| In scope, profile differs | update (only if the connector supports it) |
| Disabled in Keycloak, or in Keycloak but outside the scope group | deactivate |
| Unknown to Keycloak (deleted, or a local account) | leave alone; deactivate only with `users.deactivateMissing: true` |
| Listed in `users.ignore` | never touched, not even in groups |
| Keycloak group matches `groups.prefix` | create group in target, sync members exactly |
| Target group without a matching Keycloak group | leave alone (KSC never deletes groups) |

Users are matched by key: email by default (SCIM `userName`, Outline `email`),
case-insensitive. Group membership uses **direct** members of the Keycloak
group. Members of subgroups are not included.

## Run

```bash
cp ksc.example.yaml ksc.yaml   # then edit it
export KSC_KEYCLOAK_SECRET=... KSC_OUTLINE_TOKEN=...
go run ./cmd/ksc -config ksc.yaml -dry-run
```

| Flag | Meaning |
|---|---|
| `-config` | config file (default `ksc.yaml`) |
| `-dry-run` | print the plan, change nothing |
| `-interval 15m` | keep running and sync every interval (0 = once, exit code shows success) |
| `-target name` | sync only one target |

Start every new target with `-dry-run`.

### Docker image

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) checks formatting,
vets and tests every push and pull request, and runs the integration test
against a real Keycloak. Pushes to `main` and `v*` tags
publish `ghcr.io/mormotomyia/ksc` (tags: `main`, `sha-<commit>`, and
`1.2.3` / `1.2` for a `v1.2.3` tag). Pull requests only build the image.
By default the image runs with `-config /etc/ksc/ksc.yaml -interval 15m`.

## Keycloak setup

KSC only reads from Keycloak. Set up one client per realm:

1. Create a confidential client (e.g. `ksc`) with *service account* enabled.
2. Assign its service account the `realm-management` roles `view-users` and
   `query-groups`.
3. **Keycloak 26.8 and later:** add the client scope `kc-admin-api` to the
   client as a *Default* scope. Since 26.8 the Admin API rejects tokens
   without it (HTTP 401), and Keycloak does not add it to custom clients.
   KSC's error message points to this step.

## Supported Keycloak versions

KSC supports **Keycloak 26.0 and later**. Since 26.0, Keycloak ships new
features and API changes in minor releases (roughly quarterly), so support is
defined per minor version line, not per major version.

| Line | Tested version | Why |
|---|---|---|
| latest | 26.8.2 | newest Keycloak release (the only line upstream maintains) |
| 26.6 | 26.6.4 | current Red Hat build of Keycloak stream |
| 26.4 | 26.4.7 | previous Red Hat build of Keycloak stream, widely deployed |
| 26.0 | 26.0.8 | lower bound, so "26.0 and later" is tested, not assumed |

Versions between tested lines (26.1–26.7) are supported without being tested
individually. Keycloak 25 and older are not supported. KSC still reads
subgroups the way Keycloak 22 and older return them, but that is not tested
against a real server.

**How it stays current.** Each line has its own
`test/keycloak/<line>/Dockerfile`. The CI `integration` job runs KSC against
every line in parallel. Dependabot keeps them up to date:

- **Pinned lines** (`26.6`, `26.4`, `26.0`) get patch updates only.
- **`latest`** gets every update. A new Keycloak release opens a pull
  request, and that is the signal that Keycloak moved on. A green check means
  KSC still reads users, groups and memberships correctly. A red check means
  something changed that KSC needs to handle.

**Maintaining the catalog by hand.** When `latest` moves to a new minor
version, decide whether the previous one becomes a pinned line: keep it if
Red Hat ships it as a supported stream (so far the even minors), otherwise
let it go. When Red Hat ends support for a stream, delete its folder, its
matrix entry in [.github/workflows/ci.yml](.github/workflows/ci.yml) and its
row above.

## Connectors

### `scim`

A generic SCIM 2.0 client. It creates, updates and deactivates users and
manages groups via `PATCH`. It writes `externalId` = Keycloak user ID.

Options for target quirks:

| Option | Values | Default |
|---|---|---|
| `userName` | `email`, `username`: Keycloak field used as SCIM `userName` | `email` |
| `deactivate` | `suspend` (`PATCH active=false`), `delete` | `suspend` |
| `userUpdate` | `put`, `patch` | `put` |

Known gap: some providers (e.g. AWS IAM Identity Center) do not return group
members from `GET /Groups`. That needs another option once such a target is
added.

### `outline`

For Outline without SCIM. It uses the RPC API (`users.list`, `users.suspend`,
`users.activate`, `groups.*`). The API key must belong to an Outline admin.

- Users are created by Outline on first SSO login. KSC adds them to their
  groups on the first run after that.
- KSC suspends users who are disabled in Keycloak or lose the scope group.
  It refuses to suspend the API key owner; put that account in `users.ignore`.
- Group names and memberships are synced. Roles (admin/member/viewer) are not.

## Adding a connector

1. Create `internal/connector/<name>/` and implement `connector.Connector`
   (`internal/connector/connector.go`). Connectors are thin CRUD adapters
   with no sync logic. Declare what the target can't do in `Capabilities()`.
2. Read connector-specific settings through `Settings.DecodeOptions` into
   your own options struct. Unknown keys fail.
3. Register the factory in the `connectors` map in `cmd/ksc/main.go`.

## Layout

| Path | Contents |
|---|---|
| `cmd/ksc` | CLI, config wiring, connector registry |
| `internal/model` | neutral user/group model |
| `internal/keycloak` | Keycloak Admin REST reader |
| `internal/engine` | diff (`Diff`, pure) and apply |
| `internal/connector` | connector interface; `scim/`, `outline/` implementations |
| `internal/config` | `ksc.yaml` loading and validation |
| `internal/httpx` | shared JSON HTTP helper (retries 429/503 only) |
| `test/keycloak/<line>` | one Keycloak image per supported version line |

## Development

```bash
go test ./...
```

Integration test against a real Keycloak (needs Docker). Pick a line from
`test/keycloak/` (`latest`, `26.6`, `26.4`, `26.0`):

```bash
docker build -t ksc-it-keycloak test/keycloak/latest
docker run -d --rm --name ksc-it-keycloak -p 18080:8080 ksc-it-keycloak
KSC_IT_KEYCLOAK_URL=http://localhost:18080 go test -tags integration -count=1 ./internal/keycloak/
docker stop ksc-it-keycloak
```

The test creates its own realm `ksc-it` with a service-account client, 120
users and nested groups, then reads them back the way KSC does.

## License

MIT, see [LICENSE](LICENSE).
