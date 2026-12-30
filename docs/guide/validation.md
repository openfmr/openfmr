# What is checked before a record is saved

Every record is checked against the official FHIR R4 (4.0.1) definitions. One that fails is refused with status `422` and a list of the problems and where they are. Up to 20 are listed. The answer never repeats the values themselves, because they may be about a patient.

| Check | Example of a problem |
|---|---|
| Elements and their types | `birthDate` with a time, or an element FHIR does not have |
| Required elements, and choices such as `value[x]` | An Observation without a `status`, or with two kinds of value |
| Codes where FHIR requires its own list | `gender` set to `F` |
| How a reference is written | `patient 123` instead of `Patient/123`, or `urn:uuid:` with something that is not a UUID |
| What a reference may point to | A patient's `managingOrganization` that is a Patient |
| FHIR's rules, called invariants | A period that ends before it starts |
| Contained resources and entries in a Bundle | The same checks, inside |
| Formatted text (narrative) | A script, or a form |
| Patients on this server | A reference to a patient that does not exist |

When a rule can't be decided, the record is accepted. For example, `2026-01` may or may not be before `2026-01-31`.

## Check without saving

Send the record to `$validate` to get the same checks without saving anything:

```sh
curl -X POST 'http://127.0.0.1:8080/demo/fhir/Patient/$validate' \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" \
  -d '{"resourceType":"Patient","gender":"F"}'
```

The answer is an `OperationOutcome` with status `200`, **whether or not the record is valid**. It is valid when no issue has the severity `error`. Any other status means that the record could not be checked.

- A warning can also mean that the record is valid FHIR, but this server would refuse to save it. See [stricter than FHIR](#stricter-than-fhir).
- The answer always says what was not checked.
- `mode` is refused with `400`.
- Each problem has a [code for programs, and the line where it is](#use-it-in-a-program).
- You can also send a `Parameters` resource with the record in the parameter named `resource`.
- It does not look at saved records, so it does not notice a reference to a patient that does not exist.
- The token needs the permission to create that type of record. Each check is audited, without the record itself.

## National profiles

A **profile** adds rules to FHIR for one country or purpose, such as "every patient needs a birth date and a national number". Profiles come in [packages](packages.md), which the person who runs the server loads.

A record says which profiles it follows:

```json
{
  "resourceType": "Patient",
  "meta": { "profile": ["http://hl7.org/fhir/us/core/StructureDefinition/us-core-patient"] }
}
```

`$validate` then checks these too. You can also name one in the address, for a record that does not name it:

```text
POST /clinic/fhir/Patient/$validate?profile=http://hl7.org/fhir/us/core/StructureDefinition/us-core-patient
```

| Checked | Example of a problem |
|---|---|
| How many values an element has | No `birthDate`, where the profile requires it |
| Set values and patterns | Another code than the one that the profile sets |
| Kinds of the same element, called slices | No national number among the identifiers |
| Every extension, against its own profile | A required extension is missing, or has the wrong type of value |
| Code lists in the packages | A code that is not in the list, or does not exist |
| Types, and what a reference may point to | Text, where the profile wants a code |
| The profile's own rules | A national number with a wrong check digit |

Each issue has a severity:

- `error`: the record breaks the profile.
- `warning`, with the code `invalid`: the profile advises something else, or prefers a code from its own list.
- `warning`, with the code `not-supported`: **this could not be checked, so nobody knows.** For example, the code list is not in the packages, or the package with the profile is missing.

If the record also breaks FHIR's own rules, you get both kinds of problem in one answer. Two exceptions, because the answer would mislead:

- About an element that FHIR can't read, such as a date written `01/02/2000`, and what is around it, you only hear from FHIR first. Correct it, and check again.
- After 20 problems with FHIR itself, the profiles are not checked. The answer says so.

**When you save a record** that breaks a profile, it is still saved, unless your organisation [chose to refuse it](packages.md#refuse-records-that-break-a-profile). Then the answer is `422`, with the same list of problems.

### Extensions that nobody defines

An extension that is in none of your packages is a `warning`, because FHIR lets anybody add one. To make it an error, for example in a test tool:

```text
POST /clinic/fhir/Patient/$validate?unknown-extensions=error
```

**A `modifierExtension` that nobody defines is an error in `$validate`**, because it can change the meaning of a record, for example to "this did not happen". With `unknown-extensions=warning` it is a warning too.

`error` also catches extensions of FHIR itself if the package that has them is not loaded, such as `hl7.fhir.uv.extensions.r4`. It is only for `$validate`, not for saving.

## Use it in a program

```json
{
  "severity": "error",
  "code": "invalid",
  "details": { "coding": [{ "system": "https://openfmr.org/problem-codes", "code": "rule" }], "text": "pat-1" },
  "diagnostics": "Patient.contact[0] SHALL at least contain a contact's details or a reference to an organization (pat-1)",
  "expression": ["Patient.contact[0]"],
  "extension": [
    { "url": "http://hl7.org/fhir/StructureDefinition/operationoutcome-issue-line", "valueInteger": 12 },
    { "url": "http://hl7.org/fhir/StructureDefinition/operationoutcome-issue-col", "valueInteger": 5 }
  ]
}
```

- **`details.coding.code` stays the same in later versions.** The text in `diagnostics` can change, so don't compare it.
- For the code `rule`, `details.text` is the name of the rule in FHIR or the profile.
- The line and column are where the element's value starts in what you sent, counted from 1. For something that is missing, it is the element around it. Only `$validate` gives them.
- When you save a record, the answer has the same codes.

| Code | Problem |
|---|---|
| `unknown-element` | FHIR has no such element |
| `wrong-type` | An object, list or type that can't be here |
| `wrong-value` | A date, number or other simple value that is not written as FHIR wants |
| `empty` | An empty object, or `null` |
| `required` | Missing, or fewer values than necessary |
| `too-many` | More values than allowed |
| `not-allowed` | The profile doesn't let this element, or this kind of it, be here |
| `not-fixed-value` | Not the value that the profile sets |
| `too-long`, `out-of-range` | Outside the limits of the profile |
| `not-in-value-set` | The code is not in the list for this element |
| `unknown-code` | The code system has no such code |
| `wrong-reference` | A reference that is not written as FHIR wants |
| `wrong-target` | A reference to a type that can't be here |
| `no-contained`, `unused-contained` | A contained record that is missing, or that nothing refers to |
| `rule` | A rule of FHIR or the profile is broken |
| `unknown-extension`, `unknown-profile` | No package in use defines it |
| `unusable-profile` | The profile was published in a way that can't be checked |
| `wrong-profile-type` | The profile is for another type of record |
| `no-profile-fits` | It follows none of the profiles that are possible here |
| `slices` | The kinds of a repeated element could not all be told apart |
| `too-complex` | The record needs more work to check than is allowed |
| `wrong-order`, `stray-text` | Only in XML: an element in the wrong place, or text between elements |
| `not-saved` | Valid FHIR, but this server would not save it |

**Look at the severity too.** A `warning` with the FHIR code `not-supported` means that this could not be checked, whatever its own code is.

## Not checked

- Codes from systems that are not in your packages, such as SNOMED CT, LOINC and ICD, unless you [load them or connect a terminology server](terminology.md)
- What a reference to another record points to, except its type. Inside a Bundle or a contained resource it is checked
- `mustSupport`, which is about programs and not records
- Answers in a `QuestionnaireResponse` against the questions in its `Questionnaire`
- Whether an address of an identifier or code system is known, and where an extension may be used
- The order of slices, and profiles that were published without a snapshot. `$validate` says so
- Four lists that FHIR requires but does not contain: media types, currencies, units of measure (UCUM), and one from LOINC
- Rules that FHIR marks as advice only
- Whether a referenced record exists, except for patients

## Stricter than FHIR

- Numbers may have at most 64 characters, and exponents from -100 to 100
- A record may be at most 2 MB
- Formatted text may not use styles that load something or cover the page
- A value used for searching may not be longer than the search index allows

`$validate` reports the last two as warnings. It can't check a record that breaks the first two, so it answers with an error status.

## Not stored

`Parameters` is only meant for requests. `Subscription` is refused because saving one would suggest that it works. Notifications are [set up by an administrator](notify.md) instead.

## How this is tested

HL7 publishes 2,911 example files with FHIR R4. Of these, 2,701 pass. The other 210 are listed in `internal/fhir/examples_test.go`: 209 break FHIR's own rules or are not FHIR records, mostly generated questionnaires without required ids. One has larger numbers than this server accepts. To run it, download [examples-json.zip](https://hl7.org/fhir/R4/examples-json.zip) and run:

```sh
OPENFMR_FHIR_EXAMPLES=/path/to/examples-json.zip go test -v -run Official ./internal/fhir
```

**National profiles** are tested with the examples that come with US Core 6.1.0, AU Core 1.0.0, AU Base 5.0.0, the International Patient Summary 1.1.0 and SDC 3.0.0. To run it, put their `.tgz` files, and those of the packages that they need, into one folder:

```sh
OPENFMR_FHIR_PACKAGES=/path/to/folder go test -v -run PackageExamples ./internal/fhir
```
