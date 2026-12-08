# KSC: Keycloak Sync Connector

KSC pushes users and groups from Keycloak into other systems. Keycloak is
the source of truth. Each target gets the users and groups that are in its
scope.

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
vets and tests every push and pull request. Pushes to `main` and `v*` tags
publish `ghcr.io/mormotomyia/ksc` (tags: `main`, `sha-<commit>`, and
`1.2.3` / `1.2` for a `v1.2.3` tag). Pull requests only build the image.
By default the image runs with `-config /etc/ksc/ksc.yaml -interval 15m`.

## Keycloak setup

Create a confidential client (e.g. `ksc`) with *service account* enabled and
assign its service account the `realm-management` roles `view-users` and
`query-groups`. KSC only reads from Keycloak.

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

## Development

```bash
go test ./...
```

## License

MIT, see [LICENSE](LICENSE).
