# staple-scheduler

Small Go web app for scheduling weekend and holiday church services
("Stalldienst") among fixed groups of volunteers. One admin manages groups and
members and generates a quarter schedule. Members mark availability through
personal links.

## Stack and layout

- Go 1.22, Gin, SQLite (`mattn/go-sqlite3`), bcrypt, JWT (HS256).
- `main.go` — HTTP handlers, schema, auth, startup.
- `scheduler_core.go` — week-based scheduler and gap-aware scoring.
- `scheduler_fair.go` — schedule HTTP handlers, stats, manual overrides.
- `schedule_gaps.go` — per-group gap timeline endpoint.
- `scheduling.go` — service-day generation and quarter helpers.
- `holidays.go` — Saxony holiday API and fallback map.
- `auth/` — JWT and admin middleware.
- `templates/` — HTML shells; pages talk to the JSON API.
- `static/common.js` — shared deadline config and HTML escape helper.
- `scheduling_test.go` — helper tests plus a scheduler regression test.

## Data model

- `groups` — name, serves Saturday/Sunday/holiday.
- `members` — one group per member, plus a `nonce` that is the personal link credential.
- `service_days` — generated weekend/holiday dates, with quarter.
- `service_slots` — morning/evening per day, assigned group, `skip_slot` for manual locks.
- `member_availability` — per member/slot status. Unmarked means available.
- `admin` — bcrypt password.

## Runtime

- Listens on `127.0.0.1:$STAPLE_SCHEDULER_PORT` (default `8080`). Put a TLS proxy in front.
- The database is `./staple-scheduler.db`, relative to the working directory.
  SQLite runs with WAL, a 5 s busy timeout, and foreign keys enabled.
- Required environment:
  - `STAPLE_SCHEDULER_JWT_SECRET` — at least 32 characters.
  - `STAPLE_SCHEDULER_ADMIN_PASSWORD` — applied on every start; required on first start.
- Optional: `STAPLE_SCHEDULER_PORT`.

## Run locally

```bash
nix develop
export STAPLE_SCHEDULER_JWT_SECRET="$(head -c 32 /dev/urandom | base64)"
export STAPLE_SCHEDULER_ADMIN_PASSWORD=change-me
go run .
```

Open <http://127.0.0.1:8080/login>. Run from the repo root so `./templates` and
`./static` are found.

## API surface

- Public: `/login`, `/auth/login`, `/links`, `/groups`,
  `/groups/:group_id/members`, `/holidays`, `/member/:member_id/:nonce`
  (plus `/availability` GET/POST), `/health`.
- Admin (HTTP-only `authToken` cookie): `/admin/...` for groups, members,
  dashboard, schedule run/details/stats/gaps/print, manual assign and skip.

## Scheduling

- Service days are generated for weekends and Saxony holidays for the current
  year and the next two.
- Availability closes at Q1 Dec 1 (previous year), Q2 Mar 1, Q3 Jun 1, Q4 Sep 1.
  The member page shows the last editable day.
- The schedule tab preselects the upcoming quarter (Q4 2026 opens Q1 2027).
- A run clears non-locked assignments for the quarter and works week by week.
  It keeps locked slots as anchors, never puts the same group twice in one ISO
  week, prefers fully available groups, allows one of two or more leaders to be
  missing, and penalizes services on consecutive weekends. The remaining choice
  is a fairness/distance trade-off: low slider values equalize service counts,
  high values equalize gaps.
- The gap panel shows each group's previous service, all services in the quarter,
  the next known service, and the gap between them. Red marks less than 7 days,
  orange 7–13 days, and green 14 days or more. Every gap of at least 14 days is
  treated as good.
- Unmarked availability counts as available. A group needs at least one
  available leader. The minimum-member slider is a preference: groups below it
  are still used when necessary to keep service counts equal, and are flagged.
  Every group gets the same target count, with the remainder going to groups
  that currently have fewer services.
- A failed run rolls back and leaves the old plan intact. A successful run
  replaces that quarter's non-locked assignments. There is no per-run undo: to
  recover a bad plan, re-run with different parameters. The database is backed up
  automatically only before a new Nix package starts.

## Deployment

- The Nix package is in `flake.nix`; the systemd and Caddy config lives in the
  separate `nixos-config` repo (`modules/services/staple-scheduler.nix`).
- State is kept in `/var/lib/staple-scheduler`. The module creates
  `/var/lib/staple-scheduler/env` on first start, copies `templates` and `static`
  into the state directory, sets `WorkingDirectory`, and backs up the database
  before a new package starts.
- Caddy terminates TLS for `stalldienst.b3lo.de` and proxies to the loopback port.
- After a git history rewrite, run `nix flake update staple-scheduler` and reset
  existing clones; old revision hashes no longer exist.

## CI

`.github/workflows/ci.yml` runs on pull requests and pushes:

1. `gofmt` check
2. `go vet ./...`
3. `go test ./...`
4. `go build ./...`
5. `nix build .#default`

`main` requires a pull request and both checks.

## Scope and limits

- One admin, one parish, one SQLite instance. Not multi-tenant or multi-admin.
- Public member links are intentional: anyone with a member's nonce can change
  that member's availability.
- No email or push notifications; the links page is the distribution mechanism.
- The holiday fallback covers 2026–2029; the API is the source of truth.
- SQLite fits a single host. Run one process.
