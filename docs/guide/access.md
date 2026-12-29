# Limiting who sees which patients

Two things decide what a request may do:

- **The scopes in the token** say what may be done with which type of record, such as reading observations.
- **The rules here** say whose records.

Without a rule, nobody gets in.

## Which patients a token reaches

| The token has | It reaches |
|---|---|
| `system/` scopes only | Every patient in the tenant |
| Any `user/` scope | The patients that the tenant listed for this user. Without a list, none |
| Any `patient/` scope | Only the patient named in the token |

The narrowest scope decides for the whole token. A token with both `patient/` and `system/` scopes only reaches its one patient.

**A list always counts**, whatever the scopes are. So you can also list the patients of an app with `system/` scopes, and a user with a list can't get around it with a `patient/` scope for somebody else.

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
- **They can't create a Patient**, because a new patient is on nobody's list.
- **They can only refer to their own patients.** Another patient gives the same error as one that does not exist.
- **History of a type and `$everything`** hold only what they may see, without a hint that there is more.
- **A change that finds its record by a search** finds only what they may see.
- The audit marks it as `denied` when somebody asks for a record that is hidden from them.

A record may still mention another patient, for example "see also Patient/p2". Its reader sees that id, but can't open the record behind it.
