# Limiting who sees which patients

Two things decide what a request may do:

- **The scopes in the token** say what may be done with which type of record, such as reading observations.
- **The rules here** say whose records.

Without a rule, nobody gets in.

## Which patients a token reaches

| The token has | It reaches |
|---|---|
| `system/` scopes only | Every patient in the tenant |
| Any `user/` scope | The patients on the user's own list, and those of the user's [teams](#teams-such-as-a-ward). Without a list or team, none |
| Any `patient/` scope | Only the patient named in the token |

The narrowest scope decides for the whole token. A token with both `patient/` and `system/` scopes only reaches its one patient.

**A list always counts**, whatever the scopes are, and so does being listed for a team. So you can also list the patients of an app with `system/` scopes, and a user with a list can't get around it with a `patient/` scope for somebody else.

## Give a user a list of patients

```sh
openfmr access set    -slug clinic -issuer https://login.example.org -user 42 -patients p1,p2
openfmr access add    -slug clinic -issuer https://login.example.org -user 42 -patients p3
openfmr access remove -slug clinic -issuer https://login.example.org -user 42 -patients p1
openfmr access show   -slug clinic -issuer https://login.example.org -user 42
```

- `-user` is the `sub` claim in the user's tokens. The audit record of any request they made shows it as `subject`. Some login servers, such as Entra ID, give the same person a different `sub` in each app.
- `-patients` takes the ids of the Patient records.
- `set` replaces the whole list. `-patients ""` leaves the user with no patients, which blocks them.
- `set ... -all-patients` lets this user reach everybody.
- Changes count from the next request, and each one is saved in the audit.
- A program can do the same over [the management API](manage.md).
- These commands need the owner's database address, like `openfmr tenant`.

## Teams, such as a ward

In a hospital the patients of a ward change every hour, so nobody can keep lists right. Make a **team** instead. Its members reach its patients, and the patients follow from the records:

```sh
openfmr team set  -slug clinic -team ward-3 -visit Location/ward-3 -keep-days 7
openfmr team add  -slug clinic -team ward-3 -issuer https://login.example.org -users 42,43
openfmr team show -slug clinic -team ward-3
openfmr team list -slug clinic
```

Now users 42 and 43 reach everybody who has a visit on ward 3. When the visit ends, or the patient moves to another ward, the access ends with it, here after 7 days.

**Which patients are in a team.** Combine these as you need:

| Option | A patient is in the team | It ends when |
|---|---|---|
| `-visit` with places or organisations | while an `Encounter` names one of them in `location` or `serviceProvider` | the `status` is `finished` or `unknown`; the place has the status `completed`, is past its `period.end`, or is no longer in the record |
| `-organization` | while `Patient.managingOrganization` is one of them | the patient gets another one |
| `-care-team` with organisations | while an active `CareTeam` names one of them in `managingOrganization` or as a `participant` | it is no longer active, or past its `period.end` |
| `openfmr team add ... -patients p1,p2` | while they are on the team's list | you remove them |

- `-keep-days` is how long the team still reaches a patient after that has ended, for example to finish letters. Without it, access ends at once.
- A visit that is deleted, `cancelled` or `entered-in-error`, or was saved for the wrong patient, gives no such extra days.
- A planned visit counts already, so that the ward can prepare.
- Name each place exactly. A visit in `Location/bed-7` does not count for `Location/ward-3`, even if the bed says that it is part of the ward.

**Who is in a team.** List them as above, or let your login server decide. If its access tokens have the groups of a user in a claim, tell OpenFMR which claim. Then a user is in every team that has the same name as one of their groups:

```sh
openfmr tenant add-issuer -slug clinic -issuer https://login.example.org -audience openfmr -team-claim groups
```

- The claim holds one name or a list of names. Capital letters matter.
- A change of groups counts when the user gets a new token, so keep tokens short.

**Registering patients.** With `-new-patients`, members may create a Patient, who then joins all their teams that have this option. They can't see whether somebody else has already registered the same person, so check for doubles now and then with a user who sees everybody.

**Good to know**

- Members reach the patients of all their teams, those on their own list, and those whom they asked for [in an emergency](#in-an-emergency). What they may do with the records is up to the scopes in their token.
- `team set` replaces the options of a team and keeps its lists. `team remove` takes users or patients off the lists, and `team delete` ends the team.
- **To block a user, take them out of their teams too**, or stop their login. An empty list of patients is not enough, because the teams still count.
- Whoever is listed for a team is limited from then on, also when their login server has `-users all`. Groups in a token only add patients: they don't limit somebody who reaches everybody.
- **Whoever may change a visit or care team decides which team reaches the patient.** Limited callers can only do that for patients whom they already reach, so nobody can let themselves in.
- The audit names the caller's teams with each request that succeeded.

## In an emergency

Sometimes a user needs a patient whom they can't reach, and nobody can change the teams in time. If their team may do so, they give a reason and reach that one patient for a few hours. Nobody has to approve it. Instead, you look at each use afterwards.

**1. Allow it for a team.** Nobody can use it until you do. This lets the members of `on-call` reach a patient for 4 hours at a time:

```sh
openfmr team set -slug clinic -team on-call -emergency-hours 4
```

`team set` replaces all options of a team, so repeat those that it has.

**2. The user asks for the patient,** with their normal token and in the same way from any program:

```
POST /clinic/fhir/Patient/p9/$emergency-access

{
  "resourceType": "Parameters",
  "parameter": [{ "name": "reason", "valueString": "Unconscious in the emergency room" }]
}
```

They can't search for a patient whom they can't see. If they have a card or a number instead of the id, they leave out `p9` and add a second parameter:

```json
{ "name": "identifier", "valueIdentifier": { "system": "https://example.org/card", "value": "1001" } }
```

The answer has the `patient` and `until` when. From the next request on they reach that patient, with whatever the scopes in their token allow.

| Status | Means |
|---|---|
| `403` | They are in no team that may do this, the token is for one patient only or doesn't allow reading a Patient, or they reach every patient already |
| `404` | There is no such patient |
| `412` | Several patients have this identifier. Add its `system`, or use the id |
| `429` | They have asked 50 times in 24 hours. Patients who don't exist count too, so that nobody can try all numbers |

**3. Look at each use.** This is what keeps people from being curious:

```sh
openfmr emergency list   -slug clinic
openfmr emergency review -slug clinic -id ID -note "Spoke to the doctor, was right"
openfmr emergency end    -slug clinic -id ID
```

- `list` shows those that nobody has reviewed, with the user, the patient and the reason. `-all` shows the others too. Reasons can hold health information, so protect the list.
- `end` stops it at once. It also ends when the user leaves the team.
- In the audit, `emergency` is true for each request about such a patient while it ran.
- **See whether the user saved a visit for the patient.** If it is on their own ward, their team reaches the patient for as long as that visit lasts.
- They are kept as long as the audit.

If **all** staff may see all patients, say so once for the login server, and list only the exceptions:

```sh
openfmr tenant add-issuer -slug clinic -issuer https://login.example.org -audience openfmr -users all
```

Change it back with `-users listed`. Login servers added before OpenFMR had these rules keep `all`.

## Apps for one patient

Your login server must put the patient's id in the **access token**, in a claim called `patient`: `"patient": "p1"`. If it uses another name, tell OpenFMR:

```sh
openfmr tenant add-issuer -slug clinic -issuer https://login.example.org -audience openfmr -patient-claim https://example.org/patient
```

- The claim must hold one plain id. If it is missing or anything else, the request is refused.
- OpenFMR trusts the login server to choose the right patient. Set up your login server so that people can't choose it themselves.

Try it with the development server:

```sh
curl -X POST http://127.0.0.1:8080/dev/token -d scope="patient/*.cruds" -d patient=THE-PATIENT-ID
```

## What limited callers see

"Limited" means everybody who does not reach every patient.

| Record | Read and search | Create, change, delete |
|---|---|---|
| Belongs only to their patients | Yes | Yes |
| Belongs to their patient **and** to another one | No | No |
| Practitioner, PractitionerRole, Organization, OrganizationAffiliation, Location, HealthcareService, Medication, MedicationKnowledge, Substance, Questionnaire, ValueSet, CodeSystem, ConceptMap | Yes | No |
| Any other record that belongs to no patient, such as an Observation about a group, a Task or a Device | No | No |

The scopes must allow it too. For example, the names of doctors need `patient/Practitioner.r`.

Which patients a record belongs to follows from its content, such as the `subject` of an observation. FHIR [defines this for each type](https://hl7.org/fhir/R4/compartmentdefinition-patient.html).

- **A record they may not see looks exactly like one that does not exist**: `404`, or missing from the results, the total and the included records. Searching through links does not use it either.
- **History** shows only the versions that belonged to their patients. If the record now belongs to somebody else, all of it is hidden.
- **They can't choose the id of a new record.** `PUT` only changes records that exist; use `POST` to create one. Otherwise the answer would show which ids are in use.
- **They can ask for one more patient** [in an emergency](#in-an-emergency), if their team may.
- **They can't create a Patient**, because a new patient is on nobody's list. A team [can allow it](#teams-such-as-a-ward).
- **They can only refer to their own patients.** Another patient gives the same error as one that does not exist.
- **History of a type and `$everything`** hold only what they may see, without a hint that there is more.
- **A change that finds its record by a search** finds only what they may see.
- The audit marks it as `denied` when somebody asks for a record that is hidden from them.

A record may still mention another patient, for example "see also Patient/p2". Its reader sees that id, but can't open the record behind it.
