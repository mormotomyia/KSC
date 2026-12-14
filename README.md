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
| Keycloak group selected by `groups.prefix` or `groups.attribute` | create group in target, sync members exactly |
| Target group without a matching Keycloak group | leave alone (KSC never deletes groups) |

Groups are selected by `groups.prefix` (name starts with it), by
`groups.attribute` (the Keycloak group has the attribute, with the value if
one is given), or by both. With neither set, all groups are selected.
`stripPrefix` applies only to groups picked by the prefix.

Users are matched by key: email by default (SCIM `userName`, Outline `email`),
case-insensitive. Group membership uses **direct** members of the Keycloak
group. Members of subgroups are not included. `users.groups` takes a list: the
users in scope are the union of the direct members of all listed groups (a
user in two of them is one user). A group listed there that does not exist in
Keycloak is an error, so the run stops instead of deactivating everyone.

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
vets and tests every push and pull request, runs the end-to-end test
against a real SCIM server, and runs the integration test
against a real Keycloak. Pushes to `main` and `v*` tags
publish `ghcr.io/mormotomyia/ksc` (tags: `main`, `sha-<commit>`, and
`1.2.3` / `1.2` for a `v1.2.3` tag). Pull requests only build the image.
By default the image runs with `-config /etc/ksc/ksc.yaml -interval 15m`.

### Binaries

Every `v*` tag also creates a
[GitHub release](https://github.com/mormotomyia/KSC/releases) with ready-made
binaries for Linux, macOS and Windows (amd64 and arm64), a `checksums.txt`
and release notes. Each archive contains `ksc`, `LICENSE`, `README.md` and
`ksc.example.yaml`. `ksc -version` prints the version.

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

| Line | Why it is tested |
|---|---|
| latest | newest Keycloak release (the only line upstream maintains) |
| 26.6 | current Red Hat build of Keycloak stream |
| 26.4 | previous Red Hat build of Keycloak stream, widely deployed |
| 26.0 | lower bound, so "26.0 and later" is tested, not assumed |

The exact patch version of each line is the `FROM` line in
`test/keycloak/<line>/Dockerfile`. Versions between tested lines are
supported without being tested individually. Keycloak 25 and older are not
supported. KSC still reads subgroups the way Keycloak 22 and older return
them, but that is not tested against a real server.

**How it stays current.** Each line has its own
`test/keycloak/<line>/Dockerfile`. The CI `integration` job runs KSC against
every line in parallel. Dependabot keeps them up to date:

- **Pinned lines** (`26.6`, `26.4`, `26.0`) get patch updates only.
- **`latest`** gets every update. A new Keycloak release opens a pull
  request, and that is the signal that Keycloak moved on. A green check means
  KSC still reads users, groups and memberships correctly. A red check means
  something changed that KSC needs to handle.

Adding and retiring lines is done by hand. See
[A new Keycloak version is out](CONTRIBUTING.md#a-new-keycloak-version-is-out)
and [Add or retire a Keycloak version line](CONTRIBUTING.md#add-or-retire-a-keycloak-version-line).

## Connectors

### `scim`

A generic SCIM 2.0 client. It creates, updates and deactivates users and
manages groups via `PATCH`. It writes `externalId` = Keycloak user ID. It
asks for group members explicitly (`attributes=displayName,members`),
because some providers leave them out otherwise.

**Worked example:** [test/e2e](test/e2e/README.md) syncs one Keycloak realm
into another through Keycloak's own SCIM API. It is a complete, runnable
setup (realms, KSC config, OAuth2) and is the end-to-end test in CI.

Options for target quirks:

| Option | Values | Default |
|---|---|---|
| `userName` | `email`, `username`: Keycloak field used as SCIM `userName` | `email` |
| `deactivate` | `suspend` (`PATCH active=false`), `delete` | `suspend` |
| `userUpdate` | `put`, `patch` | `put` |

Known gap: some providers (reportedly AWS IAM Identity Center) do not return
group members from `GET /Groups` at all, not even when asked. That needs
another option once such a target is added.

### Authentication

Each target uses exactly one of:

| Setting | Use for |
|---|---|
| `tokenEnv: NAME` | a fixed bearer token or API key in environment variable `NAME` |
| `oauth2: {tokenUrl, clientId, clientSecretEnv, scope}` | targets with short-lived tokens. KSC fetches tokens with the client-credentials grant and renews them 30 seconds before they expire. `scope` is optional. |

```yaml
    oauth2:
      tokenUrl: https://sso.example.com/realms/app/protocol/openid-connect/token
      clientId: ksc
      clientSecretEnv: KSC_APP_CLIENT_SECRET
```

### `outline`

For Outline without SCIM. It uses the RPC API (`users.list`, `users.suspend`,
`users.activate`, `groups.*`). The API key must belong to an Outline admin.

- Users are created by Outline on first SSO login. KSC adds them to their
  groups on the first run after that.
- KSC suspends users who are disabled in Keycloak or lose the scope group.
  It refuses to suspend the API key owner; put that account in `users.ignore`.
- Group names and memberships are synced. Roles (admin/member/viewer) are not.

A target without SCIM needs its own connector. Writing one is a package and
one line of registration. See
[Add a connector](CONTRIBUTING.md#add-a-connector).

## Written by AI

All code and documentation in this repository were written by AI, with a
human deciding what to build. Reviews are done with AI as well. What counts
is that KSC works: the tests, the integration test against real Keycloak
versions and the end-to-end test against a real SCIM server are how that is
checked, not the authorship.

## Development and contributing

Contributions are welcome. [CONTRIBUTING.md](CONTRIBUTING.md) covers:

- the principles a change has to fit (KSC only reads Keycloak, behaves the
  same for every realm, keeps sync logic out of connectors);
- local setup, the code layout and the test layers;
- running the integration test against a real Keycloak;
- which contributions help most, and which won't be accepted;
- step-by-step recipes: adding a connector, handling a SCIM provider quirk,
  reacting to a new Keycloak release, adding or retiring a version line,
  changing engine behaviour;
- how to report a bug, and the pull request checklist.

Quick start:

```bash
go test ./...
```

## License

MIT, see [LICENSE](LICENSE).
