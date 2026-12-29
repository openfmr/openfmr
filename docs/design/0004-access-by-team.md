# 0004: Access by team or department

- **Status:** Built. How to use it is in the [guide](../guide/access.md#teams-such-as-a-ward)
- **Date:** 2026-12-29
- **Scope:** Letting staff reach the patients of their ward or care team, without a list for each user

## The problem

Today a tenant [lists the patients of each user](../guide/access.md). In a hospital the patients of a ward change every hour, so nobody can keep such lists right. The choice is then to let everybody see everything, or to stop people from working.

## Decision

**A team has members and patients. A member reaches the patients of all their teams**, besides those on their own list. Everything else stays as it is: hidden still means missing, and the scopes in the token still say what may be done.

### Members

Users, by login server and `sub`, as in today's lists. A tenant can instead name a claim in the token, such as `groups`, so that the login server decides who is in which team.

### Patients

Each team gets its patients in one or more of these ways:

| Way | A patient is in the team | For |
|---|---|---|
| Listed | while a program lists them, over the management API | Any system that already knows who is where |
| Organisation | while `Patient.managingOrganization` is the team's organisation | Clinics and regions |
| Visit | while an `Encounter` that is not finished has the team's organisation or place | Wards |
| Care team | while an active `CareTeam` of the team's organisation has them as `subject` | Chronic and home care |

There is no language for rules. These four cover the usual cases, can be explained to a hospital, and can be checked fast. Another one can be added later.

### New patients

Today a limited user can't register a patient, because the new patient is on nobody's list. **With teams they can, if a team allows it.** The patient then joins all teams of the user that allow it.

## How it works

- **Records leave links.** Whenever a Patient, Encounter or CareTeam is saved, `access_link` gets what it says: this patient has a visit at `Location/ward-3`, until further notice. This happens **in the same transaction**, so a closed visit ends the access with the next request.
- **Teams name sources**, such as visits at `Location/ward-3`. The two are only joined when somebody asks. So a change to a team works at once and needs no job in the background, and links are kept whether or not there are teams.
- **The access check asks these tables too.** All queries already go through it, so search, history, `$everything`, export and changes follow without rules of their own. Up to 1,000 patients are sent as a list, as for the lists of users. More are checked in the tables for each record.
- **The first `openfmr migrate` after this** reads existing patients, visits and care teams again to find their links.
- **The audit** has every change to a team, and with each request that succeeded the names of the caller's teams, if they limit what it reaches.

| Detail | Why |
|---|---|
| The `status` of a visit decides whether it has ended, not `period.end` | Many systems fill in the planned end. For one place within a visit `period.end` does count, because that is how FHIR records a move to another ward |
| The date until which ended visits count is worked out before the links are read | With row-level security, PostgreSQL uses only plain values to search an index. Otherwise each request would read all visits that the ward ever had |
| `ended_at` is never later than when the record was saved as ended, and saving it again does not move it | Otherwise a correction months later would open the patient again |
| Cancelled and deleted visits, mistakes and records moved to another patient lose their links at once | They were never true, so there is nothing to finish |
| Links are made again from the current records after a restore. If a visit was corrected after it ended and has no `period.end`, the days count from that correction | Keeping them in the export would add a second truth beside the records |
| An unknown status counts as ended | Too little access is noticed. Too much is not |
| `Location.partOf` is not followed | Changing one place would silently change who sees whom. The team can name all its places |
| A care team counts by its organisation, not by its id | FHIR has one CareTeam for each patient, so a ward would have to name each one |
| Two kinds of members, listed or from the token | Small places have no groups in their login server |
| Only sources that exist are accepted | A typing mistake would leave the team without patients |

## Risks

| Risk | Answer |
|---|---|
| Whoever may change a visit or a care team decides who gets access | A limited user can change only records of patients whom they reach already, so they can't let themselves in. They can let another team in, as in a real transfer. The audit shows it |
| Staff need a patient who is in no team of theirs, in an emergency | [Emergency access](0006-emergency-access.md) |
| A member registers a patient whom another team already has | They can't be told, because that would show who is a patient. The guide says to check for doubles |
| A user in many large teams makes searches slower | A test limits how much PostgreSQL reads for teams of 50 and 1,500 patients, among many more visits that have ended |

## Decided

1. **After a visit ends,** each team sets how long it still reaches the patient. It is 0 days unless set.
2. **Emergency access** is [a piece of its own](0006-emergency-access.md). A user whom the tenant allows gives a reason, reaches one patient for a few hours, and the audit marks it for review.
3. **Reading or changing** is up to the token's scopes, as before. A separate rule for each team would be one more thing to get wrong.

## Alternatives considered

| Option | Why not |
|---|---|
| Rules in a language of their own, as Aidbox and Medplum have | Powerful, but a small mistake opens all records, and few hospitals can check such rules. Each one also has to become fast SQL |
| Asking another program for each request | The engine would be as slow and as often down as that program |
| Only `CareTeam` | Few hospitals keep these records up to date. Visits they do keep |
| Putting the patients in the token | Tokens would be too large, and stay valid after a patient has left |
