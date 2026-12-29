# Search

```
GET /clinic/fhir/Observation?patient=123&code=http://loinc.org|718-7&date=ge2026-01
```

Use `POST /clinic/fhir/Patient/_search` with the parameters as a form to keep names and identifiers out of web addresses, which are often logged.

Every record type has the search parameters that FHIR R4 defines for it, except those under "Not built yet". [Your packages can add more](packages.md#search-by-what-a-package-defines). `GET /clinic/fhir/metadata` lists them all. **An unknown or unsupported parameter is an error**, so a spelling mistake never returns more records than you asked for.

## Combining conditions

- Different parameters, or the same one repeated, must **all** match: `date=ge2026-01&date=lt2026-02`
- Values separated by commas: **any** may match: `status=final,amended`
- Put `\` before `,` `|` `$` or `\` to search for that character itself

## Kinds of parameter

| Kind | Examples | Notes |
|---|---|---|
| Code | `code=718-7`, `code=http://loinc.org\|718-7`, `code=http://loinc.org\|`, `code=\|local` | `system\|` finds any code in a system; `\|code` finds a code without a system. Also `:not` |
| Text | `name=gar`, `name:contains=arc`, `family:exact=García` | Matches the start of the text. Ignores upper and lower case, and accents in Latin, Greek and Cyrillic letters |
| Date | `date=2026-03`, `date=ge2026-03-15` | `2026-03` means the whole month. Dates without a time zone use the tenant's |
| Quantity | `value-quantity=gt5.4`, `value-quantity=5.4\|http://unitsofmeasure.org\|mg` | Without a prefix, `5.4` means 5.35 to 5.45. Units are not converted |
| Number | `probability=gt0.8` | |
| Address | `url=http://example.org/q` | Must match exactly |
| Reference | `patient=123`, `subject=Group/7`, `subject:Patient=123` | |

Dates, numbers and quantities accept `eq` `ne` `gt` `ge` `lt` `le` `sa` `eb` `ap` before the value. Most parameters also accept `:missing=true` or `false`.

## Two values in one

Some parameters join two or three values with `$`. All of them must be true of the **same part** of a record:

| To find | Search |
|---|---|
| Observations with a systolic pressure above 140 | `Observation?component-code-value-quantity=http://loinc.org\|8480-6$gt140` |
| The same, whether it is the main value or a component | `Observation?combo-code-value-quantity=http://loinc.org\|8480-6$gt140` |
| Glucose above 11, or HbA1c above 6.5 | `Observation?code-value-quantity=15074-8$gt11,4548-4$gt6.5` |
| Documents that replace another | `DocumentReference?relationship=DocumentReference/123$replaces` |

- `component-code=8480-6&component-value-quantity=gt140` is not the same. It also finds a systolic pressure of 120 next to a heart rate of 150.
- `/metadata` lists them with the type `composite`. The values come in the order that FHIR defines.
- To search for a `$` in a value of these parameters, write `\$`.
- Modifiers such as `:missing` can't be used with them.

## Searching through linked records

| To find | Search |
|---|---|
| Observations of patients named Rai | `Observation?patient.name=rai` |
| The same, when the link could lead to several types | `Observation?subject:Patient.name=rai` |
| Observations from finished encounters with a doctor named Sharma | `Observation?encounter.status=finished&encounter.practitioner.family=sharma` |
| Patients who have a haemoglobin result | `Patient?_has:Observation:patient:code=http://loinc.org\|718-7` |

- `_has:Observation:patient:code` means: there is an Observation, whose `patient` is this record, with this `code`.
- Up to 3 links can be followed, one after the other, in either direction.
- Two conditions through the same link may be met by two different linked records. This matters when a record has several: `_has:Observation:patient:code=x&_has:Observation:patient:date=2026` finds a patient with an `x` result from any year and another result from 2026. FHIR defines it this way.
- Without a type, a link is followed to every type that has the parameter. If there are more than 10, you must name one.
- Your token must allow searching every type that is looked at.
- If you are [limited to some patients](access.md), linked records of other patients are ignored, as if they did not exist.
- Some parameters, such as `questionnaire`, hold the web address of a definition. They can't be followed.

## The answer

| Parameter | Meaning |
|---|---|
| `_count` | Records per page: 20 if not given, 100 at most |
| `_sort` | `_lastUpdated`, or the type's main date: for example `date` for Observation and Encounter, `recorded-date` for Condition, `authoredon` for MedicationRequest. If you use another, the error says which are allowed. `-` puts the newest first, which is the normal order. Records without a date come last |
| `_total=accurate` | Also count all matches. This can be slow, so it is only done when asked |
| `_summary=count` | Only count |
| `_include=Encounter:participant` | Add the records that the results link to, through any reference parameter |
| `_revinclude=Observation:patient` | Add the records that link to the results |

`_include` and `_revinclude` may be repeated, up to 10 times. They add at most 1,000 records; more is an error, not a cut-off list. Your token must allow searching every type that a link can lead to, so name one if there are several: `_include=Encounter:subject:Patient`.

To get more, follow the link named `next` until there is none. Don't build these links yourself.

## Not built yet

`near`, `phonetic`, `_text`, `_content`, `_include=*`, `:text`, sorting by other values, several sort orders, and `_elements`.
