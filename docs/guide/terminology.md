# Checking codes from SNOMED CT, LOINC and ICD

OpenFMR does not contain these code systems: they are large, change often, and some need a licence for your country. A **terminology server** has them. If you connect one, OpenFMR asks it about codes that are not in FHIR or in your [packages](packages.md).

## Connect one

Any server that follows FHIR R4 works, for example Snowstorm, Ontoserver or HAPI FHIR. Give `openfmr serve` its FHIR address:

```sh skip
export OPENFMR_TERMINOLOGY_URL='https://terminology.example.org/fhir'
export OPENFMR_TERMINOLOGY_TOKEN='...'   # only if it needs one
```

- **Load the edition of your country.** With only the international edition of SNOMED CT, national codes look as if they did not exist.
- Run your own for real work. Public test servers can be slow, change without notice, and see every code that you send.

## What is checked

| | Without a terminology server | With one |
|---|---|---|
| `$validate` | Says that such codes were not checked | Reports codes that do not exist, in every record |
| Value sets in a profile, such as "a finding from SNOMED CT" | Says that it could not be checked | Checked, also for "everything under this code" |
| Saving, if your organisation [refuses records that break a profile](packages.md#refuse-records-that-break-a-profile) | Such codes are no reason to refuse | A record that names a profile and has a wrong code is refused with `422` |
| Saving, otherwise | Saved | Saved, and the server is not asked |

An issue looks like this:

```text
error invalid    Observation.code.coding[0] has a code that does not exist in http://loinc.org, says the terminology server
```

## When it can't answer

**Then nobody knows, and the record is not refused for it.** `$validate` says so with a `warning` and the code `not-supported`. This is the case when:

- the terminology server is down or takes longer than 5 seconds. OpenFMR then does not ask for 30 seconds, and writes it to the log
- it can't do one kind of question, such as "is this code under that one". Only those questions stop for 30 seconds
- it does not say that it has the whole code system. Many servers answer "wrong code" to a code system that they don't know, so OpenFMR checks this first
- it says that a code is not in a value set, but says the same about a code that it lists in that value set itself
- the record names a version of the code system, and the code is not found. The server may have another version
- a SNOMED CT code is an expression made of several codes, or a record has more than 200 codes to ask about

A right code is remembered for a day, a wrong one for 5 minutes, and "don't know" for an hour. After you load a new edition, restart OpenFMR to use it at once.

## With HAPI FHIR

Tested with version 9.0.0, NP Core 1.0.0, and small sets of codes from LOINC, SNOMED CT and ICD-11. Not yet tested with the complete code systems.

- **Turn on its search index** (`spring.jpa.properties.hibernate.search.enabled`). Without it, "everything under this code" and most value sets can't be checked.
- **Wait until a code system is loaded** before you connect OpenFMR. Until then HAPI says that right codes are wrong, and it remembers that for a while.
- **Wrong codes are only found in a `CodeSystem` with `content` set to `complete`.** HAPI's own upload for large code systems sets `not-present`. OpenFMR then accepts right codes, and says about others that they could not be checked.

## What is sent

Only the code, its code system, and the name of the value set. No patient, no id, no organisation and no user. But a program that writes a name where a code belongs sends that name too, which is one more reason to run your own server.

## Not done

- `display` texts are not compared with the code
- An element that is only a code, without a code system, is not asked about
- Searches don't ask: `code:in`, `:above` and `:below` are not supported
