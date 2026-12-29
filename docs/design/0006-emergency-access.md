# 0006: Emergency access

- **Status:** Built. How to use it is in the [guide](../guide/access.md#in-an-emergency)
- **Date:** 2026-12-29
- **Scope:** Letting staff reach a patient outside their [teams](0004-access-by-team.md) when it can't wait

## The problem

With lists and teams, a doctor may need a patient whom they can't reach: somebody arrives unconscious, or a colleague from another ward calls for help. Without a way in, people share passwords, or everybody gets access to everything.

## Decision

**A user whose team allows it names one patient, gives a reason, and reaches that patient for some hours.** It works at once and nobody has to approve it, because in an emergency nobody can wait. Instead, each use is recorded and somebody looks at it afterwards.

- **Off until an organisation wants it.** A team says for how many hours, up to 72. For single users, make a team for them.
- **It opens nothing else.** The scopes in the token still say what may be done. Records that also belong to another patient stay hidden.
- **It ends by itself,** also when the user leaves the team, or an administrator ends it.

## How it works

`POST Patient/{id}/$emergency-access` adds a row to `access_emergency`, with the user, the patient, the reason and the end. Every request reads the caller's running rows together with their teams, and adds these patients to those that the caller reaches. All checks use that one set, so search, history, `$everything`, exports and changes follow without rules of their own.

| Detail | Why |
|---|---|
| The patient can be named by an identifier, in the body | A user can't search for a patient whom they can't see, and often has only a card. An address could end up in a log |
| Only an exact identifier, not a name | A search by name would show who else is a patient |
| At most 50 times a day for each user, and patients who don't exist count | Otherwise somebody could try all numbers. Refused requests don't count, so nobody is locked out for longer by trying again |
| Users in no such team get the same answer for every id | It must not show who is a patient |
| An app for one patient can't use it | Its token names the only patient that it is for |
| The rows of a user count only while they are in a team that allows it | To block somebody, one step must be enough |
| It can't be part of a Bundle | What a transaction reaches is decided when it starts |
| The reason is not in the audit log's `query`, only in `access_emergency` | It can hold health information, and is needed only for the review |
| `audit_event.emergency` marks each request about such a patient | A reviewer sees what was done with it |
| The rows are deleted together with the audit of that time | They are part of the audit |

## Risks

| Risk | Answer |
|---|---|
| Somebody uses it out of curiosity | They have to give a reason, and the review shows it. That only helps if somebody does the review |
| While it runs, a user who may save visits can add one on their own ward, and then the team reaches the patient for longer | This is also how a real admission works. The audit marks the change, and the guide tells the reviewer to look for it |
| A user learns that a person is a patient here | This can't be avoided if they may open the record. It is recorded and limited |

## Alternatives considered

| Option | Why not |
|---|---|
| Somebody approves it first | Nobody may be there at night. Where there is time, they can add the patient to the team |
| A header or scope with each request, as in `purpose of use` | Every app would have to support it, and the end would be up to the app |
| Letting the login server decide | Most can't ask for a reason or limit it to one patient |
