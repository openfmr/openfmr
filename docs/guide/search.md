# Search

```
GET /clinic/fhir/Observation?patient=123&code=http://loinc.org|718-7&date=ge2026-01
```

Use `POST /clinic/fhir/Patient/_search` with the parameters as a form to keep names and identifiers out of web addresses, which are often logged.

`GET /clinic/fhir/metadata` lists every parameter. **An unknown or unsupported parameter is an error**, so a spelling mistake never returns more records than you asked for.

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
| Reference | `patient=123`, `subject=Group/7`, `subject:Patient=123` | |

Dates and quantities accept `eq` `ne` `gt` `ge` `lt` `le` `sa` `eb` `ap` before the value. Most parameters also accept `:missing=true` or `false`.

## The answer

| Parameter | Meaning |
|---|---|
| `_count` | Records per page: 20 if not given, 100 at most |
| `_sort` | `_lastUpdated`, or `date` for Observation. `-` puts the newest first, which is the normal order. Records without a date come last |
| `_total=accurate` | Also count all matches. This can be slow, so it is only done when asked |
| `_summary=count` | Only count |
| `_include=Observation:patient` | Add the patients the results are about |
| `_revinclude=Observation:patient` | Add the observations about the patients found, up to 1,000. More is an error, not a cut-off list |

To get more, follow the link named `next` until there is none. Don't build these links yourself.

## Not built yet

Searching through a linked record (`patient.name`, `_has`), composite parameters, `:text`, sorting by other values, several sort orders, and `_elements`.
