# Login and permissions

OpenFMR has no users or passwords of its own. People and apps log in at **your login server**, and OpenFMR checks the token that it gives them. Any server that follows OpenID Connect works, such as Keycloak, Entra ID, Okta or Auth0.

```text
Person or app  →  logs in at your login server  →  gets a token
Your app       →  sends the token to OpenFMR    →  gets the records it may see
```

For practice, `openfmr dev` and `docker compose up` have a login that gives a token to anyone on your computer.

## What the token must contain

| Claim | Meaning |
|---|---|
| `iss` | The address of the login server. It must be registered for the tenant |
| `aud` | The audience that you registered, such as `openfmr` |
| `sub` | Who it is. It never changes for the same person |
| `exp` | When it ends. Keep it short, such as 5 to 15 minutes |
| `scope` or `scp` | What it allows, as below |
| `patient` | Only for `patient/` scopes: the id of the one patient |

It must be a signed token (a JWT), with a signature that the login server publishes the keys for.

## Scopes: what a token allows

Scopes follow [SMART on FHIR](https://hl7.org/fhir/smart-app-launch/). Each has three parts: `user/Patient.rs`

| Part | Choices |
|---|---|
| Whose records | `patient/`: one patient. `user/`: those the user may see. `system/`: all, for programs without a user |
| Which type | One, such as `Observation`, or `*` for all |
| What | `c` create, `r` read, `u` update, `d` delete, `s` search, in this order. The older `.read`, `.write` and `.*` work too |

Examples for a clinic:

| Who | Scopes |
|---|---|
| Receptionist | `user/Patient.crus user/Appointment.cruds user/Practitioner.rs` |
| Nurse | `user/Patient.rs user/Encounter.rs user/Observation.crus user/AllergyIntolerance.crus` |
| Doctor | `user/*.crus` |
| A patient's own app | `patient/*.rs` |
| A laboratory system that sends results | `system/Observation.c system/DiagnosticReport.c` |

Scopes with a filter, such as `Observation.rs?category=laboratory`, are not supported and **allow nothing**.

## Try it

A token that may only read and search patients:

```sh
READER=$(curl -s -X POST http://127.0.0.1:8080/dev/token -d scope="system/Patient.rs" \
  | sed 's/.*"access_token":"\([^"]*\)".*/\1/')

curl -s "http://127.0.0.1:8080/demo/fhir/Patient?_count=1" -H "Authorization: Bearer $READER"
```

That works. Saving with the same token is refused with `403`:

```sh
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8080/demo/fhir/Patient \
  -H "Authorization: Bearer $READER" -H "Content-Type: application/fhir+json" -d '{"resourceType":"Patient"}'
```

## Connect your own login server

On a [real server](server.md), register it for each tenant:

```sh skip
openfmr tenant add-issuer -slug clinic -issuer https://login.example.org -audience openfmr
```

- `-issuer` must be exactly the `iss` in the tokens.
- OpenFMR reads `https://login.example.org/.well-known/openid-configuration` to find the keys, so it must be able to reach that address.
- A tenant can have several login servers, and a login server can serve several tenants.

**Scopes are not enough for people.** With `user/` scopes, OpenFMR also asks which patients this person may see, and the answer is none until you say so. [Limit who sees which patients](access.md) explains how.

## When it does not work

A refused token always gives the same `401`, so that nobody can learn from it. The reason is in the server's log, next to `login failed`:

| The log says | Do this |
|---|---|
| `issuer is not registered for this tenant` | Compare `iss` in the token with `-issuer`, also the `/` at the end, and check the tenant in the address |
| `expected audience ...` | Set the audience in the login server, or register the one it uses |
| `token is expired` | Get a new one, and check the clocks of both servers |
| `login check unavailable` | OpenFMR can't reach the login server. Callers get `503` |
