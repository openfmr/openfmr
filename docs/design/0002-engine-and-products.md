# 0002: The engine and the products

- **Status:** Draft, for review
- **Date:** 2026-12-29
- **Scope:** What belongs in this repo, and how anything built on it may use it

## Decisions

1. **This repo is the engine:** storing, checking, finding and protecting records, for any country and any programming language.
2. **Every product is a separate program in its own repo**, whether we make it or a customer does. All of them use the same public API. Ours get no shortcuts.
3. **Products use only HTTP.** They never read the engine's database, import its Go code or run its commands.
4. **When a product needs something new,** it becomes a generic feature of the engine, with its [contract](../../api/README.md) agreed first.
5. **The engine comes first.** Products start when it is strong enough to carry them.
6. **Everything is open source**, in the [openfmr](https://github.com/openfmr) organisation on GitHub, with one repo for the engine and one for each application.

| | Engine | Applications |
|---|---|---|
| Website | [openfmr.org](https://openfmr.org) | openfmr.com |
| Repo | `openfmr` | One for each, named `openfmr-` and what it is, such as `openfmr-console` |
| For | Developers and people who run servers | People who use the applications |
| Website files | `website` in this repo | A repo of their own, never this one |

## What belongs where

| Belongs in the engine | Belongs in a product |
|---|---|
| Records, history, search, transactions | Screens of any kind, also for administrators |
| Checks against FHIR and national packages | Choosing and explaining national packages to users |
| Access rules, tenants, audit | Login servers, sign-up, payment |
| Telling others that a record changed | Sending messages, billing, running a customer's own code |
| Import, export, backup | Connections to HL7v2 and DICOM devices |

## Changes to design 0001

It planned an admin console as HTML pages inside the engine. **The console becomes a separate product** that uses a management API. The rest stays: neither the engine nor the console may need Node.js to install or run.

The management API runs as a **separate process**, `openfmr admin`, with its own port and login. The public server must never hold the password of the database owner, which that API needs.

| Choice | Why |
|---|---|
| One login server for administrators, in the settings of the program and not in the database | Otherwise a tenant's login server, or anyone who can change that table, could make themselves administrator of all tenants |
| Two scopes, `openfmr.view` and `openfmr.manage`, for all tenants together | Enough for the people who run a server. Administrators of one tenant need rules of their own, and will come with access by care team |
| It calls the same functions as the commands | One set of rules and one audit, whichever way is used |
| `openfmr dev` puts it on the port of the FHIR server | Only for practice, where one address is easier |
| Login servers can't be deleted | Their access lists would go too, and adding the login server again could then give a limited user more than before. A tenant can be suspended |

## Known exception

The [sandbox](https://github.com/openfmr/openfmr-sandbox) keeps tables of its own in the engine's database and uses its commands, because there is no management API yet. It moves over when there is one.

## Alternatives considered

| Option | Why not |
|---|---|
| Everything in one repo and program | The engine would grow with every product, and a mistake in a screen could reach patient data |
| Plugins that run inside the engine | They would have to be in Go, and could get past the access rules |
| Running customers' code in the engine, as some platforms do | The same risk, and it ties customers to one language. Signed messages to their own programs work with any |
