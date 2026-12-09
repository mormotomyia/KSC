# End-to-end test and worked example: Keycloak → KSC → SCIM

This folder is a complete, working KSC setup. You can run it by hand as an
example and copy from it. CI runs it as the end-to-end test.

```
Keycloak realm ksc-source ──Admin REST API──▶ ksc ──SCIM 2.0──▶ Keycloak realm ksc-target
```

The target is Keycloak's own SCIM API (supported since Keycloak 26.8). It
is the smallest real SCIM server there is: one container, no database, and
the same Keycloak image KSC is already tested against. Both realms live in
one Keycloak.

| File | Contents |
|---|---|
| [`compose.yaml`](compose.yaml) | Keycloak (`test/keycloak/latest`) on `http://localhost:18080`, importing both realms |
| [`realms/ksc-source-realm.json`](realms/ksc-source-realm.json) | users, groups and the read-only KSC client |
| [`realms/ksc-target-realm.json`](realms/ksc-target-realm.json) | SCIM switched on, and the KSC client that writes over SCIM |
| [`ksc.e2e.yaml`](ksc.e2e.yaml) | the KSC configuration, with OAuth2 for the target |
| [`e2e_test.go`](e2e_test.go) | runs the real `ksc` binary with that config and checks the target |

## Run it by hand

From the repository root:

```bash
docker compose -f test/e2e/compose.yaml up -d --build
```

Wait until `http://localhost:18080` answers (about 20 seconds), then:

```bash
export KSC_E2E_SOURCE_SECRET=e2e-source-secret KSC_E2E_TARGET_SECRET=e2e-target-secret
go run ./cmd/ksc -config test/e2e/ksc.e2e.yaml -dry-run
go run ./cmd/ksc -config test/e2e/ksc.e2e.yaml
```

Look at the result in the admin console at `http://localhost:18080/admin`
(user `admin`, password `admin`), realm `ksc-target`. Change something in
`ksc-source`, such as disabling a user or moving one between groups, and run
KSC again.

```bash
docker compose -f test/e2e/compose.yaml down
```

## What the source contains

| User | Groups | Provisioned? |
|---|---|---|
| ann | `target-access`, `teams/app-design` | yes, into `design` |
| bob | `target-access`, `teams/app-design`, `teams/app-ops` | yes, into `design` and `ops` |
| cara | `target-access`, `teams/app-ops` | yes, into `ops` |
| dave | `teams/app-design` | no: not in `target-access` |
| eve (disabled) | `target-access` | no: disabled in Keycloak |

`target-access` decides who gets an account (`users.groups`). Groups starting
with `app-` are synced with the prefix removed (`groups.prefix`,
`groups.stripPrefix`). The groups are nested under `teams` to show that
subgroups are found.

## What the test checks

1. `-dry-run` prints the plan and changes nothing.
2. The first sync creates ann, bob and cara and the groups `design`
   (ann, bob) and `ops` (bob, cara).
3. A second sync reports `changes=0`.
4. In the source, bob is disabled, dave is added to `target-access` and cara
   leaves `app-ops`. After a sync, bob is deactivated and has left his
   groups, dave exists and is in `design`, and `ops` is empty.
5. The next sync reports `changes=0` again.

```bash
docker compose -f test/e2e/compose.yaml up -d --build
KSC_E2E=1 go test -tags e2e -count=1 -v ./test/e2e/
```

The test deletes and recreates both realms from the JSON files at the start,
so it can be repeated against the same container.

## Using Keycloak as a SCIM target in real life

The same setup works when the target is a separate Keycloak, e.g. an
application's own Keycloak fed from a central one. In the target realm:

1. **Switch SCIM on for the realm.** Realm setting `scimApiEnabled: true`
   (Keycloak ≥ 26.8). Without it, `/realms/<realm>/scim/v2` answers 404.
2. **Create a confidential client** with *service account* enabled, and
   give its service account the `realm-management` roles `manage-users`,
   `view-users` and `query-groups`.
3. **Add an audience mapper** to that client with *Included Custom Audience*
   set to the realm's SCIM base URL, exactly as KSC calls it, e.g.
   `https://app-sso.example.com/realms/<realm>/scim/v2`. Without it, the
   SCIM API answers 401 `Invalid token audience`. The URL has to match
   Keycloak's public hostname, which is why `compose.yaml` sets
   `KC_HOSTNAME`.
4. **Configure KSC with `oauth2`, not `tokenEnv`.** Keycloak tokens expire
   after a few minutes. With `oauth2`, KSC fetches new ones from the target
   realm's token endpoint when needed.

Two things Keycloak's SCIM API does that matter for any SCIM client:

- It returns group members only when they are asked for
  (`GET /Groups?attributes=displayName,members`). KSC always asks.
- It does not store `externalId`. KSC matches users by `userName` (the
  email by default), so that has no effect.
