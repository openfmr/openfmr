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
- A version never changes. Adding the same file again does nothing, and a different file with the same name and version is refused.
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

## Choose what a tenant uses

```sh skip
openfmr package use  -slug clinic hl7.fhir.uv.ips@1.1.0
openfmr package list -slug clinic
openfmr package stop -slug clinic hl7.fhir.uv.ips@1.1.0
```

- The tenant also gets everything the package depends on.
- A tenant can't see packages that only others use. PostgreSQL enforces this.
- A change works at once, without a restart. Records that are already saved are not checked again.
- Each change is saved in the tenant's audit.
- These commands need the owner's database address, like `openfmr tenant`.

## Refuse records that break a profile

Normally, a record that breaks a profile is still saved, because choosing a package must not stop a system that works. When your apps are ready, refuse such records:

```sh skip
openfmr package check -slug clinic -errors refuse
```

- This is about the profiles that a record [names itself](validation.md#national-profiles), in `meta.profile`. A record that names none is saved as before.
- What can't be checked is no reason to refuse a record, for example a code from SNOMED CT, or a profile that is in none of your packages.
- `-errors allow` goes back.

## What is kept

Structure definitions (profiles and extensions), value sets and code systems, as they were published. Everything else is left out, such as examples and search parameters. If a file can't be used, `add` says which and why.

Large code systems such as SNOMED CT, LOINC and ICD are usually not in packages.
