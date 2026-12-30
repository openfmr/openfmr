# FHIR packages

Countries and organisations publish their profiles, extensions and code lists as **FHIR packages**: files that end in `.tgz`. OpenFMR has no country built in. You add the packages you need, and choose which tenant uses them.

[Checks against profiles](validation.md#national-profiles) explains what happens to your records then.

## Add packages

Download the files, for example from [packages.fhir.org](https://packages.fhir.org) or from the site of the guide you follow. Many guides offer theirs as `package.tgz`. OpenFMR never downloads anything itself, so this also works without internet access.

```sh skip
curl -o ips.tgz         https://packages.fhir.org/hl7.fhir.uv.ips/1.1.0
curl -o terminology.tgz https://packages.fhir.org/hl7.terminology.r4/5.0.0
curl -o dicom.tgz       https://packages.fhir.org/fhir.dicom/2022.4.20221006

openfmr package add ips.tgz terminology.tgz dicom.tgz
```

- **Either all of them are saved, or none.** FHIR R4 itself is built in.
- If a package depends on one that is not there, the command names it and stops. With `-allow-missing` it goes on, and `openfmr package list` shows what is missing. When you add it later, it is linked by itself.
- Only packages for FHIR R4 can be added. Some R4 packages depend on one for R5; those need `-allow-missing`.
- A version never changes. Adding the same file again does nothing (except [once](#search-by-what-a-package-defines)), and a different file with the same name and version is refused.
- Several versions of a package can be there at once.

### On the practice server

With `docker compose up` running, use these from the folder `openfmr`, after downloading the files into it. This loads the rules of the United States and shows what they find:

```sh skip
curl -o us.tgz    https://packages.fhir.org/hl7.fhir.us.core/6.1.0
curl -o terms.tgz https://packages.fhir.org/hl7.terminology.r4/5.0.0

docker compose run --rm -v "$PWD:/files" openfmr package add -allow-missing /files/us.tgz /files/terms.tgz
docker compose exec openfmr /openfmr package use -slug demo hl7.fhir.us.core@6.1.0

curl -X POST 'http://127.0.0.1:8080/demo/fhir/Patient/$validate' \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+json" -d '{
  "resourceType": "Patient",
  "meta": { "profile": ["http://hl7.org/fhir/us/core/StructureDefinition/us-core-patient"] },
  "name": [{ "family": "Example" }]
}'
```

The answer says that `Patient.identifier` and `Patient.gender` are required by the profile.

Large code systems, such as LOINC and SNOMED CT, are usually not in packages. [Load them from their publishers' files](terminology.md#load-a-code-system-yourself).

## Choose what a tenant uses

```sh skip
openfmr package use  -slug clinic hl7.fhir.uv.ips@1.1.0
openfmr package list -slug clinic
openfmr package stop -slug clinic hl7.fhir.uv.ips@1.1.0
```

- The tenant also gets everything the package depends on.
- A tenant can't see packages that only others use. PostgreSQL enforces this.
- With a token, `GET /clinic/fhir/metadata` lists the profiles, as `supportedProfile` of each record type.
- A change works at once, without a restart. Records that are already saved are not checked again.
- Each change is saved in the tenant's audit.
- These commands need the owner's database address, like `openfmr tenant`.

## Search by what a package defines

Packages can define search parameters for values that FHIR has no search for, such as an extension of your country. As soon as an organisation uses the package, OpenFMR prepares them. See how far it is:

```sh skip
openfmr package search -slug clinic
```

```
Patient?ethnicity (token): ready
Patient?race (token): preparing
```

When it says `ready`, use it like any other, also in links and `_include`:

```
GET /clinic/fhir/Patient?race=2106-3
GET /clinic/fhir/Observation?patient.race=2106-3&date=2026-05
```

- **You don't have to do anything, or stop the server.** It indexes the saved records in the background. Until it is done, a search by the new parameter is an error that says so, never a list with records missing.
- **What FHIR defines stays the same.** If a package has its own `Patient?gender`, for example, it is left out and not listed.
- `unsupported` means that OpenFMR can't use it, and `failed` that a saved record has a value that is too long or not valid. Both come with a reason. After correcting the record, use `package stop` and `package use` to try again.
- From then on, a new record with such a value is refused with `422`.
- `openfmr package stop` takes the parameters away again. Searches that use them then fail.
- With a token, `GET /clinic/fhir/metadata` lists those that are ready.
- **Packages that you added before OpenFMR could do this** have none yet. Add the same file again, once.

## Refuse records that break a profile

Normally, a record that breaks a profile is still saved, because choosing a package must not stop a system that works. When your apps are ready, refuse such records:

```sh skip
openfmr package check -slug clinic -errors refuse
```

- This is about the profiles that a record [names itself](validation.md#national-profiles), in `meta.profile`. A record that names none is saved as before.
- What can't be checked is no reason to refuse a record, for example a code from SNOMED CT, or a profile that is in none of your packages.
- `-errors allow` goes back.

## Say which national definition you follow

Some countries publish what a server must be able to do, as a `CapabilityStatement`. Programs and test tools can look in `/metadata` for whether a server claims to follow it. OpenFMR never claims this by itself, not even when you use the package. If you have tested that it is true for you, say so:

```sh skip
openfmr package follow -slug clinic http://hl7.org/fhir/us/core/CapabilityStatement/us-core-server
openfmr package follow -slug clinic
openfmr package follow -slug clinic -none
```

The first command sets the list, with up to 10 addresses. The second shows it, and the third empties it.

- **It is your claim, and OpenFMR can't check it.** It changes nothing else about how the server works.
- `/metadata` shows it as `instantiates`, to callers with a token. [You can show it to everyone](#show-it-to-everyone).
- For one version only, add it to the address in quotes: `"http://example.org/server|1.0"`.

## Show it to everyone

`/metadata` is public in FHIR. But without a token, OpenFMR gives the same answer for every address, so that nobody can find out which organisations are on your server or which packages they use. Some national programmes and test tools, such as Inferno, ask without a token and expect more. An organisation can allow that:

```sh skip
openfmr package metadata -slug clinic -show everyone
openfmr package metadata -slug clinic -show callers
```

- With `everyone`, **anybody who can reach the server sees** that this organisation exists, its profiles and search parameters from packages, and the definitions it follows. Never put anything secret in the name of a package's profile.
- It shows no records, no users and no name of the organisation. Everything else still needs a token.
- `callers` is the normal setting, and goes back to it.

## What is kept

Structure definitions (profiles and extensions), value sets, code systems and search parameters, as they were published. Everything else is left out, such as examples. If a file can't be used, `add` says which and why.

Large code systems such as SNOMED CT, LOINC and ICD are usually not in packages.
