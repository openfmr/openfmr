# 0004: Access by team or department

- **Status:** Proposal. Nothing here is built
- **Date:** 2026-12-29
- **Scope:** Letting staff reach the patients of their ward or care team, without a list for each user

## The problem

Today a tenant [lists the patients of each user](../guide/access.md). In a hospital the patients of a ward change every hour, so nobody can keep such lists right. The choice is then to let everybody see everything, or to stop people from working.

## Proposal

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
| Care team | while an active `CareTeam` that the team stands for has them as `subject` | Chronic and home care |

There is no language for rules. These four cover the usual cases, can be explained to a hospital, and can be checked fast. Another one can be added later.

### New patients

Today a limited user can't register a patient, because the new patient is on nobody's list. **With teams they can, if a team allows it.** The patient then joins that team.

## How it works

- A table holds which patient is in which team and why. It is updated **in the same transaction** as the record that decides it, so a closed visit ends the access with the next request.
- The access check asks one more table. All queries already go through it, so search, history, `$everything`, export and changes follow without rules of their own.
- Rules are applied to existing records when a team is changed, in the background. Until that is done, the team reaches too few patients, never too many.
- Changes to teams are saved in the audit. The audit of a request also says through which team the caller reached the patient.

## Risks

| Risk | Answer |
|---|---|
| Whoever may change a visit or a care team decides who gets access | A limited user can change only records of patients whom they reach already, so they can't let themselves in. They can let another team in, as in a real transfer. The audit shows it |
| Staff need a patient who is in no team of theirs, in an emergency | See question 2 |
| A user in many large teams makes searches slower | Measured before it is merged, as for long lists today |

## Questions to decide

1. **After a visit ends, how long does the ward still reach the patient?** Proposal: a time for each team, 0 days unless set. Wards often finish letters later.
2. **Emergency access?** Proposal: yes, but built after teams. A user whom the tenant allows gives a reason, reaches one patient for a few hours, and the audit marks it for review.
3. **May a member change records, or only read them?** Proposal: the token's scopes decide, as today. A separate rule for each team would be one more thing to get wrong.

## Alternatives considered

| Option | Why not |
|---|---|
| Rules in a language of their own, as Aidbox and Medplum have | Powerful, but a small mistake opens all records, and few hospitals can check such rules. Each one also has to become fast SQL |
| Asking another program for each request | The engine would be as slow and as often down as that program |
| Only `CareTeam` | Few hospitals keep these records up to date. Visits they do keep |
| Putting the patients in the token | Tokens would be too large, and stay valid after a patient has left |
