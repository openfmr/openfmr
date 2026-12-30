# What is ready, what comes next, and what we leave out

OpenFMR is an **engine**: it stores, checks, finds and protects health records. This page says what you can count on today, what comes next, and what it will not do, on purpose.

## Ready

Saving, changing and deleting records with every version kept, also [only a part, or by a search](changes.md); [the whole file of a patient in one request](visit.md#6-open-the-file-again); [several changes in one request](transactions.md); [search](search.md); [JSON and XML](xml.md); [checks against FHIR's own rules and national profiles](validation.md); [login and permissions](login.md); [limits on who sees which patients](access.md), for each user or by [ward, organisation or care team](access.md#teams-such-as-a-ward), with a way in [for an emergency](access.md#in-an-emergency); separate organisations; an audit of every request, kept as long as you choose; [backup, and export and restore of one organisation](backup.md); [loading national packages](packages.md), and [searching by what they define](packages.md#search-by-what-a-package-defines); [import and export of many records](bulk.md) in FHIR's own format; [managing organisations, logins and access over the web](manage.md); [telling your program when a record changes](notify.md); [checking codes](terminology.md) from code systems that you load, or with a terminology server.

## What comes next

Next come load tests, an outside security review, and a speed test against other FHIR servers that anyone can repeat. Then comes version 1.0. **Until then, whoever runs OpenFMR with real patients must judge the risk**, and should have the installation tested by somebody independent first.

## Left out on purpose

These don't belong in an engine. Leaving them out keeps it small, safe and right for every country.

| Not in the engine | Where it belongs |
|---|---|
| Screens, for clinics or administrators | Separate applications that use the engine. Ours will be open source too |
| Users, passwords and sign-up | [Your login server](login.md) |
| The contents of SNOMED CT, LOINC or ICD | Their publishers' files, which you can [load](terminology.md#load-a-code-system-yourself), or a terminology server. They are large, change often, and some need a licence for your country |
| Rules of one country | FHIR packages that you load |
| Medical advice, such as warnings about allergies | Your application |
| Sending SMS or email, payments, insurance claims | Your application |
| Running your code inside the server | Your own program, in any language |
| A programming library that you must use | Plain HTTP and JSON, or any FHIR library |
| FHIR versions other than R4 | Not planned now |
