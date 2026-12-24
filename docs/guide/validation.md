# What is checked before a record is saved

Every record is checked against the official FHIR R4 (4.0.1) definitions. One that fails is refused with status `422` and a list of the problems and where they are. Up to 20 are listed. The answer never repeats the values themselves, because they may be about a patient.

| Check | Example of a problem |
|---|---|
| Elements and their types | `birthDate` with a time, or an element FHIR does not have |
| Required elements, and choices such as `value[x]` | An Observation without a `status`, or with two kinds of value |
| Codes where FHIR requires its own list | `gender` set to `F` |
| What a reference may point to | A patient's `managingOrganization` that is a Patient |
| FHIR's rules, called invariants | A period that ends before it starts |
| Contained resources and entries in a Bundle | The same checks, inside |
| Formatted text (narrative) | A script, or a style that loads something |
| Patients on this server | A reference to a patient that does not exist |

When a rule can't be decided, the record is accepted. For example, `2026-01` may or may not be before `2026-01-31`.

## Not checked

- National or local profiles, and required extensions
- Codes from other systems, such as SNOMED CT, LOINC and ICD
- Four lists that FHIR requires but does not contain: media types, currencies, units of measure (UCUM), and one from LOINC
- Rules that FHIR marks as advice only
- Whether a referenced record exists, except for patients

## Stricter than FHIR

- Numbers may have at most 64 characters, and exponents from -100 to 100
- A record may be at most 2 MB
- Formatted text may not use styles that load something or cover the page

## Not stored

`Parameters` is only meant for requests. `Subscription` is refused because the server does not send notifications yet, and saving one would suggest that it does.

## How this is tested

HL7 publishes 2,911 example files with FHIR R4. Of these, 2,701 pass. The other 210 are listed in `internal/fhir/examples_test.go`: 209 break FHIR's own rules or are not FHIR records, mostly generated questionnaires without required ids. One has larger numbers than this server accepts. To run it, download [examples-json.zip](https://hl7.org/fhir/R4/examples-json.zip) and run:

```sh
OPENFMR_FHIR_EXAMPLES=/path/to/examples-json.zip go test -v -run Official ./internal/fhir
```
