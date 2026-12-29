# How records fit together

FHIR is the open standard for health records. If you are new to it, this page is all you need to start.

## Everything is a record of some type

FHIR calls them **resources**. Each is a piece of JSON that says its type. These are the ones most systems use:

| Type | What it holds | Example |
|---|---|---|
| `Patient` | A person who gets care | Asha Example, born 1984 |
| `Practitioner` | A person who gives care | Dr Rai |
| `Appointment` | A planned meeting | Tuesday at 10:00 |
| `Encounter` | A visit that happens or happened | Asha saw Dr Rai today |
| `Observation` | One thing measured or noticed | Temperature 38.4 °C |
| `Condition` | A problem or diagnosis | Sore throat |
| `AllergyIntolerance` | What the patient must not get | Penicillin |
| `MedicationRequest` | A prescription | Paracetamol, 3 times a day |
| `ServiceRequest` | An order for a test or treatment | Blood count |
| `DiagnosticReport` | The result of a test, with its Observations | Blood count of 3 May |

HL7 has the [full list](https://hl7.org/fhir/R4/resourcelist.html), with every element of each type.

## Records point to each other

A record does not contain the patient. It **refers** to them, by type and id:

```json
{
  "resourceType": "Observation",
  "status": "final",
  "code": { "text": "Body temperature" },
  "subject": { "reference": "Patient/asha" },
  "encounter": { "reference": "Encounter/visit-1" }
}
```

- `subject` says whose temperature it is, and `encounter` in which visit it was measured.
- The patient must be saved first. Otherwise OpenFMR refuses the record.
- These links also decide [who may see the record](access.md).

## Codes say what something means

"Temperature", "Temp." and "तापक्रम" are the same thing. A **code** makes that clear to every program:

```json
{ "coding": [{ "system": "http://loinc.org", "code": "8310-5" }], "text": "Body temperature" }
```

`system` names the list that the code comes from. `text` is for people. Common lists are LOINC for measurements and tests, SNOMED CT and ICD for diagnoses, and UCUM for units. Which ones you should use depends on your country. Some need a licence.

## Four things you can do with a record

| To | Send | Example |
|---|---|---|
| Create | `POST /{type}` | `POST /Patient`. The server chooses the id |
| Read | `GET /{type}/{id}` | `GET /Patient/asha` |
| Change | `PUT /{type}/{id}` with the **whole** record | `PUT /Patient/asha` |
| Delete | `DELETE /{type}/{id}` | `DELETE /Patient/asha` |

`PUT` with an id that is not in use creates the record under that id. Nothing is ever lost: [every version is kept](changes.md#see-earlier-versions).

To find records without knowing their id, use [search](search.md).

Next: [Build a patient visit](visit.md)
