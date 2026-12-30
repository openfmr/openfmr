# Managing organisations over the web

With this API, a program can add organisations, connect their login servers and choose who sees which patients. It is for administrators, and for programs that make their work easier. Everything can also be done with [commands on the server](server.md).

It is **not part of the FHIR server**. It is a program of its own with its own address and login, because it can change who sees what.

## Try it on the practice server

The [practice server](start.md) has it at the same address. The token needs a special scope:

```sh
ADMIN=$(curl -s -X POST http://127.0.0.1:8080/dev/token -d scope=openfmr.manage \
  | sed 's/.*"access_token":"\([^"]*\)".*/\1/')

curl -s http://127.0.0.1:8080/admin/v1/tenants -H "Authorization: Bearer $ADMIN"
```

**1. Add an organisation.** `slug` becomes part of its FHIR address. Dates without a time zone are understood in `timezone`, which can't be changed later:

```sh
SLUG=clinic-$RANDOM
curl -s http://127.0.0.1:8080/admin/v1/tenants -H "Authorization: Bearer $ADMIN" \
  -d '{"slug":"'$SLUG'","name":"City Clinic","timezone":"Asia/Kathmandu"}'
```

**2. Connect its login server.** Until you say otherwise, its users reach no patients:

```sh
curl -s http://127.0.0.1:8080/admin/v1/tenants/$SLUG/issuers -H "Authorization: Bearer $ADMIN" \
  -d '{"issuer":"http://127.0.0.1:8080/dev","audience":"openfmr"}'
```

**3. Give a user access.** This one may see everybody. For certain patients only, send `{"patients":["p1","p2"]}`:

```sh
curl -s -X PUT "http://127.0.0.1:8080/admin/v1/tenants/$SLUG/access/user?issuer=http://127.0.0.1:8080/dev&user=head-nurse" \
  -H "Authorization: Bearer $ADMIN" -d '{"allPatients":true}'
```

**4. Or give access to a whole ward.** A [team](access.md#teams-such-as-a-ward) reaches the patients who are in it. Here they come from a list. With `{"visit":["Location/ward-3"]}` in the first request they would come from the visits on that ward:

```sh
TEAMS=http://127.0.0.1:8080/admin/v1/tenants/$SLUG/teams
curl -s -X PUT $TEAMS/ward-3 -H "Authorization: Bearer $ADMIN" -d '{"keepDays":7,"newPatients":true}'
curl -s -X PATCH $TEAMS/ward-3 -H "Authorization: Bearer $ADMIN" \
  -d '{"addUsers":[{"issuer":"http://127.0.0.1:8080/dev","user":"nurse"}]}'
curl -s $TEAMS -H "Authorization: Bearer $ADMIN"
```

**5. Let the ward reach a patient [in an emergency](access.md#in-an-emergency),** for 4 hours and with a reason, and see who did:

```sh
curl -s -X PUT $TEAMS/ward-3 -H "Authorization: Bearer $ADMIN" -d '{"keepDays":7,"newPatients":true,"emergencyHours":4}'
curl -s http://127.0.0.1:8080/admin/v1/tenants/$SLUG/emergencies -H "Authorization: Bearer $ADMIN"
```

[Who sees which patients](access.md) explains the rules. They are the same as with the commands.

## All addresses

They start with `/admin/v1`. Bodies and answers are JSON, and [admin.openapi.json](https://github.com/openfmr/openfmr/blob/main/api/admin.openapi.json) describes them for programs.

| Address | Does |
|---|---|
| `GET` `POST` `/tenants` | Lists organisations, or adds one |
| `GET` `PATCH` `/tenants/{slug}` | Shows or changes one: `name`, `suspended`, `refuseProfileErrors`, `auditDays`, [`follows`](packages.md#say-which-national-definition-you-follow), [`publicMetadata`](packages.md#show-it-to-everyone) |
| `GET` `POST` `/tenants/{slug}/issuers` | Lists login servers; adds or changes one. `teamClaim` names the claim with the teams of a user |
| `GET` `/tenants/{slug}/access` | Lists the users and apps that have an entry |
| `GET` `PUT` `PATCH` `/tenants/{slug}/access/user?issuer=...&user=...` | Shows one entry, replaces it, or changes it with `{"add":[...]}` or `{"remove":[...]}` |
| `GET` `/tenants/{slug}/teams` | Lists the teams |
| `GET` `PUT` `DELETE` `/tenants/{slug}/teams/{name}` | Shows a team, makes it or replaces its options, or deletes it: `visit`, `organization`, `careTeam`, `keepDays`, `newPatients`, `emergencyHours` |
| `PATCH` `/tenants/{slug}/teams/{name}` | Changes its lists: `addUsers`, `removeUsers`, `addPatients`, `removePatients` |
| `GET` `/tenants/{slug}/emergencies` | Lists who used [emergency access](access.md#in-an-emergency), for whom and why. Without `?all=true`, only those that nobody has reviewed |
| `PATCH` `/tenants/{slug}/emergencies/{id}` | Marks one as reviewed with `{"reviewed":true,"note":"..."}`, or ends it at once with `{"end":true}` |
| `GET` `POST` `/tenants/{slug}/webhooks` | Lists programs that are [told about changes](notify.md), or adds one |
| `PATCH` `DELETE` `/tenants/{slug}/webhooks/{name}`, `POST` `.../retry` | Changes or removes one, or sends again what failed |
| `GET` `/packages`, `/tenants/{slug}/packages` | Lists [packages](packages.md) |
| `PUT` `DELETE` `/tenants/{slug}/packages/{name@version}` | Uses a package, or stops |
| `GET` `/tenants/{slug}/search-parameters` | Lists what can be [searched because of packages](packages.md#search-by-what-a-package-defines), and whether it is ready |

- `"suspended": true` stops an organisation from the next request on. Nothing is deleted, and `false` starts it again.
- Changes count from the next request.
- Something that is not possible gives `400`, `404` or `409` with an `error` that says why.

## On a real server

Run it beside the server, with [the owner's database address](server.md#settings) and a login server for administrators:

```sh skip
export OPENFMR_OWNER_DATABASE_URL='postgres://openfmr_owner:OWNER-PASSWORD@db.example.org/openfmr'
export OPENFMR_ADMIN_ISSUER='https://login.example.org/admins'
export OPENFMR_ADMIN_AUDIENCE='openfmr-admin'
openfmr admin
```

| Scope | Allows |
|---|---|
| `openfmr.view` | Looking at settings and access lists, and at the reasons for emergency access, which can hold health information |
| `openfmr.manage` | Changing them too, in **every** organisation |

**Whoever has `openfmr.manage` can give themselves access to every record.** So:

- Give it to few people, ask them for a second factor, and keep their tokens short.
- Use an audience that is only for this. Then no token of another app works here, and a login server of an organisation is never accepted.
- It listens on `127.0.0.1:8081`, or where `OPENFMR_ADMIN_LISTEN` says. Don't open it to the internet, and put HTTPS in front as for the server.

## Who changed what

Every change is saved in the audit of the organisation, with the name of the administrator. So is looking at an access list, a team or emergency access, because they name patients. Refused requests are in the log of the program.

## Only as a command

[Backup, export and restore](backup.md), adding package files, and deleting old audit records.
