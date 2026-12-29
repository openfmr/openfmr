# FHIR packages

Countries and organisations publish their profiles, extensions and code lists as **FHIR packages**: files that end in `.tgz`. OpenFMR has no country built in. You add the packages you need, and choose which tenant uses them.

> **Records are not checked against packages yet.** You can load them now, but saving and [`$validate`](validation.md) still use only the base FHIR R4 definitions.

## Add packages

Download the files, for example from [packages.fhir.org](https://packages.fhir.org) or from the site of the guide you follow. Many guides offer theirs as `package.tgz`. OpenFMR never downloads anything itself, so this also works without internet access.

```sh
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

## Choose what a tenant uses

```sh
openfmr package use  -slug clinic hl7.fhir.uv.ips@1.1.0
openfmr package list -slug clinic
openfmr package stop -slug clinic hl7.fhir.uv.ips@1.1.0
```

- The tenant also gets everything the package depends on.
- A tenant can't see packages that only others use. PostgreSQL enforces this.
- Each change is saved in the tenant's audit.
- These commands need the owner's database address, like `openfmr tenant`.

## What is kept

Structure definitions (profiles and extensions), value sets and code systems, as they were published. Everything else is left out, such as examples and search parameters. If a file can't be used, `add` says which and why.

Large code systems such as SNOMED CT, LOINC and ICD are usually not in packages.
