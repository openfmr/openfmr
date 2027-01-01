# Checking codes from SNOMED CT, LOINC and ICD

OpenFMR does not contain these code systems: they are large, change often, and some need a licence for your country. There are two ways to check their codes:

- **[Load them yourself](#load-a-code-system-yourself)** from the files of their publishers. You need nothing besides OpenFMR.
- **[Connect a terminology server](#connect-a-terminology-server)** that has them, for example one that your country runs.

You can use both. OpenFMR asks the terminology server only about code systems that are not in FHIR or in your [packages](packages.md), and those you load are packages.

## Load a code system yourself

Get the files from the publisher, and **check that its licence allows your use**. OpenFMR downloads nothing and does not check licences. Then name the columns that have the codes. Files can be CSV or separated by tabs, and the first line must have the names of the columns.

LOINC, from `Loinc.csv`:

```sh skip
openfmr package codes -url http://loinc.org \
  -code LOINC_NUM -display LONG_COMMON_NAME loinc@2.80 Loinc.csv
```

SNOMED CT, from two files in the folder `Snapshot/Terminology` of your country's edition. The second says which code is wider than which:

```sh skip
openfmr package codes -url http://snomed.info/sct \
  -code id -parents-file sct2_Relationship_Snapshot_INT_20260101.txt \
  -parents-code sourceId -parents-parent destinationId \
  -parents-only active=1 -parents-only typeId=116680003 \
  snomed@20260101 sct2_Concept_Snapshot_INT_20260101.txt
```

ICD-11, from its tabulation file. Chapters and blocks have no code, so only the categories are used:

```sh skip
openfmr package codes -url http://id.who.int/icd/release/11/mms \
  -code Code -display Title -only ClassKind=category icd-11@2026-01 SimpleTabulation-ICD-11-MMS-en.txt
```

If a column has another name in your release, the command stops and lists those that are there. Any other code system works the same way. Then choose who uses it, as with [any package](packages.md#choose-what-a-tenant-uses):

```sh skip
openfmr package use -slug clinic loinc@2.80
```

- **From then on, `$validate` reports codes that do not exist**, in every record. Saving refuses them only if you [chose that](packages.md#refuse-records-that-break-a-profile).
- **Load all codes, also retired ones**, as above. Old records may have them, and a code that is left out looks as if it did not exist.
- "Everything under this code" is checked if you gave the wider codes. A value set that uses other properties, such as the component of a LOINC code, is reported as not checked.
- Codes made of several codes, as SNOMED CT and ICD-11 allow, are reported as not checked.
- A new release is a new version: load it, `package use` it, and `package stop` the old one.
- The codes stay in PostgreSQL and are looked up when needed, so they don't fill the memory of OpenFMR. Other organisations on the server don't see them.
- This checks codes. It does not search in them, and has no web address of its own for terminology.

## Connect a terminology server

Any server that follows FHIR R4 works, for example Snowstorm, Ontoserver or HAPI FHIR.

We also make one: **[OpenFMR Terminology](https://github.com/openfmr/openfmr-terminology)**, one program with PostgreSQL, like OpenFMR itself. It never says that a code is wrong unless it has all codes and understood the question. It is new, and nobody has used it in earnest yet. It checks codes and value sets, searches, translates codes, and has an admin page. Only ICD-11 and HL7's own code systems were tested with the complete files of their publishers.

Give `openfmr serve` the FHIR address of the server:

```sh skip
export OPENFMR_TERMINOLOGY_URL='https://terminology.example.org/fhir'
export OPENFMR_TERMINOLOGY_TOKEN='...'   # only if it needs one
```

- **Load the edition of your country.** With only the international edition of SNOMED CT, national codes look as if they did not exist.
- Run your own for real work. Public test servers can be slow, change without notice, and see every code that you send.

## What is checked

| | Without the codes | Loaded, or with a terminology server |
|---|---|---|
| `$validate` | Says that such codes were not checked | Reports codes that do not exist, in every record |
| Value sets in a profile, such as "a finding from SNOMED CT" | Says that it could not be checked | Checked, also for "everything under this code" |
| Saving, if your organisation [refuses records that break a profile](packages.md#refuse-records-that-break-a-profile) | Such codes are no reason to refuse | A record that names a profile and has a wrong code is refused with `422` |
| Saving, otherwise | Saved | Saved, and a terminology server is not asked |

An issue looks like this:

```text
error invalid    Observation.code.coding[0] has a code that does not exist in http://loinc.org, says the terminology server
```

## When the terminology server can't answer

**Then nobody knows, and the record is not refused for it.** `$validate` says so with a `warning` and the code `not-supported`. This is the case when:

- the terminology server is down or takes longer than 5 seconds. OpenFMR then does not ask for 30 seconds, and writes it to the log
- it can't do one kind of question, such as "is this code under that one". Only those questions stop for 30 seconds
- it does not say that it has the whole code system. Many servers answer "wrong code" to a code system that they don't know, so OpenFMR checks this first
- it says that a code is not in a value set, but says the same about a code that it lists in that value set itself
- the record names a version of the code system, and the code is not found. The server may have another version
- a SNOMED CT or ICD-11 code is made of several codes, or a record has more than 200 codes to ask about

A right code is remembered for a day, a wrong one for 5 minutes, and "don't know" for an hour. After you load a new edition, restart OpenFMR to use it at once.

## With HAPI FHIR

Tested with version 9.0.0, NP Core 1.0.0, and small sets of codes from LOINC, SNOMED CT and ICD-11. Not yet tested with the complete code systems.

- **Turn on its search index** (`spring.jpa.properties.hibernate.search.enabled`). Without it, "everything under this code" and most value sets can't be checked.
- **Wait until a code system is loaded** before you connect OpenFMR. Until then HAPI says that right codes are wrong, and it remembers that for a while.
- **Wrong codes are only found in a `CodeSystem` with `content` set to `complete`.** HAPI's own upload for large code systems sets `not-present`. OpenFMR then accepts right codes, and says about others that they could not be checked.

## What is sent to it

Only the code, its code system, and the name of the value set. No patient, no id, no organisation and no user. But a program that writes a name where a code belongs sends that name too, which is one more reason to run your own server.

## Not done

- `display` texts are not compared with the code
- An element that is only a code, without a code system, is not asked about
- Searches don't ask: `code:in`, `:above` and `:below` are not supported
