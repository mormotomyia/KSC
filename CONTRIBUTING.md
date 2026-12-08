# Contributing to KSC

Thanks for helping. This guide covers how KSC is built, how to work on it
locally, which contributions are most useful, and how each kind of change is
done step by step.

- [AI-written contributions](#ai-written-contributions)
- [Principles](#principles)
- [Local setup](#local-setup)
- [How the code is organised](#how-the-code-is-organised)
- [Tests](#tests)
- [What makes a good contribution](#what-makes-a-good-contribution)
- [Recipes](#recipes)
  - [Add a connector](#add-a-connector)
  - [Handle a SCIM provider quirk](#handle-a-scim-provider-quirk)
  - [A new Keycloak version is out](#a-new-keycloak-version-is-out)
  - [Add or retire a Keycloak version line](#add-or-retire-a-keycloak-version-line)
  - [Change what the engine decides](#change-what-the-engine-decides)
  - [Cut a release](#cut-a-release)
- [Reporting bugs](#reporting-bugs)
- [Pull request checklist](#pull-request-checklist)

## AI-written contributions

KSC itself is written entirely by AI, and AI-written contributions are just
as welcome. You don't need to say whether you used AI, and nobody will ask.
Pull requests are reviewed with AI too.

Only the result counts: the change fits the [principles](#principles), the
[checklist](#pull-request-checklist) is done, and the tests prove that it
works. Make sure your tool actually ran the tests. A change that only looks
plausible isn't enough. For a new connector, a `-dry-run` against a real
instance of the target, mentioned in the pull request, helps a lot.

## Principles

These decide whether a change fits KSC. If a change needs to break one of
them, open an issue first.

1. **Keycloak is the source of truth. KSC only reads from it.** KSC never
   writes to Keycloak and never runs inside Keycloak (no SPI, no event
   listener).
2. **Same behaviour for every realm.** KSC gets a client for one realm and
   treats it the same way every time. There are no references to a particular
   organisation, realm or deployment in the code, tests or docs.
3. **Every run is a full reconciliation.** Read everything, diff, apply.
   There is no event stream and no state to get out of step.
4. **The engine decides, connectors execute.** All sync logic lives in
   `internal/engine`. A connector is a thin CRUD adapter for one kind of
   target. If a connector starts making decisions, the logic belongs in the
   engine.
5. **Safe by default.** KSC never deletes groups, and it leaves users it
   doesn't know alone unless told otherwise. New behaviour that removes or
   deactivates things must be opt-in.
6. **Few dependencies.** The standard library plus `gopkg.in/yaml.v3`. A new
   dependency needs a good reason in the pull request.

## Local setup

You need:

- **Go**, in the version from [`go.mod`](go.mod).
- **Docker** (with Compose), only for the Keycloak integration test and the
  end-to-end test.

```bash
git clone git@github.com:mormotomyia/KSC.git
cd KSC
go test ./...
```

To try KSC against a real setup, copy `ksc.example.yaml` to `ksc.yaml` (it is
git-ignored), set the secrets as environment variables and always start with
`-dry-run`:

```bash
go run ./cmd/ksc -config ksc.yaml -dry-run -target <name>
```

## How the code is organised

```
Keycloak ─▶ internal/keycloak ─▶ model.Directory ─▶ internal/engine ─▶ connector ─▶ target
                                                     Diff → Plan → Apply
```

| Path | What it does | Typical changes |
|---|---|---|
| `cmd/ksc` | CLI flags, config wiring, connector registry (`connectors` map) | register a new connector |
| `internal/model` | system-neutral `User`, `Group`, `Directory` | rarely; a new field affects every connector |
| `internal/keycloak` | reads users, groups, members via the Admin REST API | Keycloak version changes |
| `internal/engine` | `Diff` (pure) builds a `Plan` of `Op`s; `Apply` executes it in order | sync behaviour |
| `internal/connector` | the `Connector` interface, `Capabilities`, `Settings`, `Factory` | only with an issue first |
| `internal/connector/<name>` | one package per target type | new connectors, provider quirks |
| `internal/config` | loads and validates `ksc.yaml`; unknown keys fail | new config fields |
| `internal/httpx` | shared JSON HTTP helper; retries only 429 and 503 | rarely |
| `test/keycloak/<line>` | one Keycloak image per supported version line | version maintenance |

## Tests

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) runs on every push
and pull request:

| Job | Runs | Must pass |
|---|---|---|
| `test` | `gofmt`, `go vet`, `go test -race ./...` | yes |
| `integration (keycloak <line>)` | integration test against each line in `test/keycloak/` | yes, every line |
| `e2e` | the `ksc` binary syncs one Keycloak realm into another over SCIM | yes |
| `image` | builds the Docker image (publishes only from `main` and `v*` tags) | yes |

Run the same checks locally before you open a pull request:

```bash
gofmt -l .                      # must print nothing
go vet ./...
go vet -tags integration ./...
go vet -tags e2e ./...
go test -race ./...
```

### What each layer tests

- **Engine** (`internal/engine/engine_test.go`): a fake in-memory connector.
  Tests describe a situation and assert the exact connector calls, e.g.
  `TestDisabledKeycloakUserIsDeactivatedAndLeavesGroups`. Every engine
  behaviour has a test like this.
- **Connectors** (`internal/connector/*/…_test.go`): an `httptest` server
  plays the target. Tests assert the exact HTTP requests and bodies KSC
  sends, and how responses are mapped. No test talks to a real service.
- **Keycloak reader**: a unit test with an `httptest` server, plus the
  integration test against a real Keycloak (below).
- **Config**: the example config must load (`TestExampleConfigIsValid`), and
  typos must fail.
- **End to end** (`test/e2e/`): the real `ksc` binary with a real config
  file syncs a real Keycloak realm into a real SCIM server, Keycloak's own
  SCIM API. This catches what the fakes can't, such as a server that leaves
  group members out unless asked (it did).

Name tests after the behaviour they check, not after the function. Don't
rename existing tests in a pull request that changes something else.

### Integration test against a real Keycloak

[`internal/keycloak/integration_test.go`](internal/keycloak/integration_test.go)
has the build tag `integration`. It creates its own realm `ksc-it` with a
service-account client set up as the README describes, 120 users (one
disabled) and three nested groups, then reads everything back the way KSC
does. It deletes and recreates the realm on every run, so you can repeat it.

Run it against one version line (`latest`, `26.6`, `26.4`, `26.0`):

```bash
docker build -t ksc-it-keycloak test/keycloak/latest
docker run -d --rm --name ksc-it-keycloak -p 18080:8080 ksc-it-keycloak
KSC_IT_KEYCLOAK_URL=http://localhost:18080 go test -tags integration -count=1 -v ./internal/keycloak/
docker stop ksc-it-keycloak
```

The test waits up to three minutes for Keycloak to start. Without
`KSC_IT_KEYCLOAK_URL` it is skipped.

When it fails, look at the Keycloak log first:

```bash
docker logs ksc-it-keycloak 2>&1 | grep -E 'WARN|ERROR'
```

### End-to-end test against a real SCIM server

[`test/e2e/`](test/e2e/README.md) is both a test and a worked example. One
Keycloak (the `latest` line) holds two realms. KSC reads `ksc-source` and
provisions `ksc-target` through Keycloak's SCIM API, using exactly
[`test/e2e/ksc.e2e.yaml`](test/e2e/ksc.e2e.yaml). The test runs a dry run,
a first sync, a quiet second sync, then changes in the source (offboarding,
new access, a group change) and checks the target after each step.

```bash
docker compose -f test/e2e/compose.yaml up -d --build
KSC_E2E=1 go test -tags e2e -count=1 -v ./test/e2e/
docker compose -f test/e2e/compose.yaml down
```

It recreates both realms from `test/e2e/realms/*.json` on every run. The
compose file uses port 18080, the same as the integration test, so stop one
before starting the other. Change the realm files or `ksc.e2e.yaml` only
together with the expectations in `e2e_test.go` and the tables in
`test/e2e/README.md`.

## What makes a good contribution

Most useful, roughly in this order:

1. **A new connector** for a system without SCIM, or whose SCIM is behind a
   paid plan. See [Add a connector](#add-a-connector).
2. **A SCIM provider quirk**, documented with the provider's name and what it
   does differently. See [Handle a SCIM provider quirk](#handle-a-scim-provider-quirk).
3. **Keycloak version maintenance**: reviewing and fixing Dependabot pull
   requests for new Keycloak releases. See
   [A new Keycloak version is out](#a-new-keycloak-version-is-out).
4. **Known gaps** that are open for contributions:
   - SCIM providers that don't return group members from `GET /Groups`
     even when asked (reportedly AWS IAM Identity Center).
   - Outline roles (admin/member/viewer) mapped from Keycloak groups.
   - Optionally counting members of Keycloak subgroups as group members.
   - End-to-end tests for more targets, like the SCIM one in `test/e2e/`.
     The Outline connector has none yet. Outline needs Postgres, Redis and
     a real SSO login before users exist.
5. **Bug reports** with enough detail to reproduce. See
   [Reporting bugs](#reporting-bugs).

Changes that won't be accepted, because they break the [principles](#principles):

- writing to Keycloak, or running inside Keycloak;
- names, realms or settings of a particular organisation;
- sync decisions inside a connector;
- deleting groups, or deactivating unknown users, without an opt-in;
- loading connectors as runtime plugins (connectors are compiled in; adding
  one is a package and one line).

## Recipes

### Add a connector

A connector teaches KSC one new kind of target. Use
[`internal/connector/outline`](internal/connector/outline/outline.go) as the
example for a non-SCIM API and
[`internal/connector/scim`](internal/connector/scim/scim.go) for a standard one.

1. **Create the package** `internal/connector/<type>/` with a `New` function
   of type `connector.Factory`.
2. **Implement `connector.Connector`**
   ([`internal/connector/connector.go`](internal/connector/connector.go)):
   - `Capabilities()`: say what the target can't do. If users are created on
     first SSO login, set `CreateUsers: false`. The engine then reports them
     as pending instead of failing.
   - `UserKey()`: the value users are matched on, usually the email. Return
     `""` for users the target can't represent.
   - `Profile()`: only the fields this connector writes. The engine compares
     it with what `ListUsers` returns to detect changes, so both sides must
     fill the same fields the same way.
   - `ListUsers` / `ListGroups`: return **everything**, including suspended
     users and all group members. Handle pagination. A missing user here
     makes the engine think it has to create them.
   - Write methods do exactly one API call and decide nothing.
3. **Options:** if the target needs settings, define an `Options` struct and
   read it with `s.DecodeOptions(&opts)` in `New`. Validate values there and
   return a clear error. Unknown keys already fail.
4. **Protect the target:** if an operation can lock out the account KSC
   runs as (e.g. suspending the API key owner), refuse it in the connector,
   the way the Outline connector does.
5. **Register** the factory in the `connectors` map in
   [`cmd/ksc/main.go`](cmd/ksc/main.go).
6. **Test** with an `httptest` server: pagination, mapping of
   active/suspended users, and the exact request for every write method. Base
   the fake responses on the target's official API documentation or OpenAPI
   spec, and link it in the package comment. If the target runs in a
   container without much effort, an end-to-end test like `test/e2e/` is
   the strongest proof. It is welcome but not required.
7. **Document** the connector in the README under *Connectors*: what it does,
   what it can't do, its options, and which permissions the token needs. Add
   an example target to `ksc.example.yaml`.

### Handle a SCIM provider quirk

Many SCIM services bend the specification. Prefer an option in the `scim`
connector over a new connector.

1. Describe the deviation in the pull request: provider name, what the spec
   expects, what the provider does, and a link to the provider's docs.
2. Add a field to `scim.Options` with a default that keeps today's behaviour,
   and validate it in `New`.
3. Add a test in `scim_test.go` that asserts the request sent with the option
   set.
4. Add the option to the options table in the README.

If a provider needs so many options that the connector gets hard to read,
open an issue to discuss a dedicated connector.

### A new Keycloak version is out

You don't have to watch Keycloak releases. Dependabot checks daily and opens a
pull request that changes the `FROM` line in one of the
`test/keycloak/<line>/Dockerfile` files. CI then runs the integration test
against the new version.

**Patch release on a pinned line** (e.g. `26.4.7` → `26.4.8`):

- Green: merge it.
- Red: unusual for a patch. Treat it like a red `latest` below.

**New release on `latest`** (e.g. `26.8.2` → `26.9.0`):

1. **Read the release notes and the upgrading guide** for the new version
   (`https://www.keycloak.org/docs/<version>/upgrading/`). Look for changes to
   the Admin REST API, tokens, client scopes and service accounts.
2. **If CI is green:** KSC still reads Keycloak correctly. Still check the
   upgrading guide for **setup** changes that the test happens to cover but
   users must do by hand. Keycloak 26.8, for example, requires the
   `kc-admin-api` client scope. Such a change goes into the README's
   *Keycloak setup*.
3. **If CI is red:** reproduce locally with the integration test (see
   [Tests](#integration-test-against-a-real-keycloak)), then fix:
   - **The API changed:** fix `internal/keycloak` so that **all** lines stay
     green. Older Keycloak versions still need the old behaviour.
     `groups()` handles inline and separately served subgroups, as an
     example.
   - **The required setup changed:** update the setup in the integration test
     the way an admin would do it (only when the feature exists, so older
     lines still pass), add the step to the README's *Keycloak setup*, and
     give KSC a clear error message for the failure. See `errNoAdminScope` in
     `internal/keycloak/keycloak.go`.
   - Add a unit test for the new error or branch.
4. **If the minor or major version changed**, decide what happens to the
   previous `latest` version. See the next recipe.
5. In the same pull request, update the *Supported Keycloak versions* table
   in the README if a line was added or removed.

### Add or retire a Keycloak version line

The catalog in the README says why each line exists. A line is worth testing
when many installations run it for a long time: the newest release, the
streams Red Hat supports in its Red Hat build of Keycloak (so far the even
minor versions), and the lower bound.

**Add a pinned line**, e.g. `26.8` when `latest` moves to `26.9`:

1. Create `test/keycloak/26.8/Dockerfile`. Copy another line's file and set
   `FROM quay.io/keycloak/keycloak:26.8.<newest patch>`. Find the newest patch
   on the [Keycloak releases page](https://www.keycloak.org/downloads) or in
   the [image registry](https://quay.io/repository/keycloak/keycloak?tab=tags).
2. Add `"26.8"` to `matrix.line` in
   [`.github/workflows/ci.yml`](.github/workflows/ci.yml).
3. Add `/test/keycloak/26.8` to the `directories` of the *pinned lines* entry
   in [`.github/dependabot.yml`](.github/dependabot.yml), so it only gets
   patch updates.
4. Add a row to the *Supported Keycloak versions* table in the README with
   the reason.
5. Run the integration test against it locally once.

**Retire a line**, e.g. when Red Hat ends support for a stream:

1. Delete `test/keycloak/<line>/`.
2. Remove it from `matrix.line` and from `dependabot.yml`.
3. Remove its row from the README table.

**Raise the lower bound** (today 26.0) only when keeping it would need code
that exists for that version alone. Change the `26.0` line to the new bound
and update "KSC supports Keycloak 26.0 and later" in the README. Mention it
in the release notes: users on older versions have to upgrade Keycloak first.

### Change what the engine decides

Engine changes affect every target, so open an issue first and describe the
situation and the action you expect.

1. Change `Diff` in `internal/engine/engine.go`. It stays pure: no I/O, only
   inputs and the connector's `Capabilities`, `UserKey` and `Profile`.
2. Keep the order of `OpKind`: users must exist before they join groups, and
   deactivation comes last.
3. Add an engine test with the fake connector that shows the situation and
   the exact resulting calls.
4. Update the *Decisions the engine makes* table in the README.
5. Anything that removes or deactivates must be opt-in through config.

### Cut a release

Releases are made by the maintainer by pushing a tag `vMAJOR.MINOR.PATCH`.
Once `test`, `integration` and `e2e` pass for the tag, CI:

- publishes the Docker image `ghcr.io/mormotomyia/ksc` with tags `1.2.3` and
  `1.2` (`image` job);
- creates the GitHub release with binaries, checksums and release notes
  from the merged pull requests (`release` job, configured in
  [`.goreleaser.yaml`](.goreleaser.yaml)).

When you change `.goreleaser.yaml`, try it locally first. It builds
everything into `dist/` and publishes nothing:

```bash
goreleaser release --snapshot --clean
```

Without a local GoReleaser, run it in Docker instead:

```bash
docker run --rm -v "$PWD":/src -w /src --entrypoint sh goreleaser/goreleaser:latest -c 'git config --global --add safe.directory /src && goreleaser release --snapshot --clean'
```

## Reporting bugs

Open an issue with:

- the KSC version (image tag or commit);
- the Keycloak version;
- the connector type and, for SCIM, the provider;
- your `ksc.yaml` **without secrets** (they are environment variables anyway);
- the output of a `-dry-run` run. Replace real email addresses if needed, but
  keep the structure.

## Pull request checklist

- [ ] `gofmt -l .` prints nothing, `go vet ./...` is clean.
- [ ] `go test -race ./...` passes.
- [ ] Changes to `internal/keycloak` are tested against at least the
      `latest` line locally.
- [ ] New behaviour has a test named after that behaviour.
- [ ] README updated (behaviour table, connector docs, options, version
      catalog) where the change is visible to users.
- [ ] `ksc.example.yaml` still loads, with new options shown.
- [ ] No secrets, and no organisation-specific names or settings.

By contributing, you agree that your contribution is licensed under the
[MIT License](LICENSE).
