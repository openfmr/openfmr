# Search

```
GET /clinic/fhir/Observation?patient=123&code=http://loinc.org|718-7&date=ge2026-01
```

Use `POST /clinic/fhir/Patient/_search` with the parameters as a form to keep names and identifiers out of web addresses, which are often logged.

Every record type has the search parameters that FHIR R4 defines for it, except those under "Not built yet". `GET /clinic/fhir/metadata` lists them all. **An unknown or unsupported parameter is an error**, so a spelling mistake never returns more records than you asked for.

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

Searching through a linked record (`patient.name`, `_has`), composite parameters (two values in one, such as `code-value-quantity`), `near`, `phonetic`, `_text`, `_content`, `_include=*`, `:text`, sorting by other values, several sort orders, and `_elements`.
