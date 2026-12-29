# What is ready, what comes next, and what we leave out

OpenFMR is an **engine**: it stores, checks, finds and protects health records. This page says what you can count on today, what we are still building, and what it will not do, on purpose.

## Ready

Saving, changing and deleting records with every version kept, also [only a part, or by a search](changes.md); [the whole file of a patient in one request](visit.md#6-open-the-file-again); [several changes in one request](transactions.md); [search](search.md); [checks against FHIR's own rules and national profiles](validation.md); [login and permissions](login.md); [limits on who sees which patients](access.md), for each user or by [ward, organisation or care team](access.md#teams-such-as-a-ward); separate organisations; an audit of every request, kept as long as you choose; [backup, and export and restore of one organisation](backup.md); [loading national packages](packages.md), and [searching by what they define](packages.md#search-by-what-a-package-defines); [import and export of many records](bulk.md) in FHIR's own format; [managing organisations, logins and access over the web](manage.md); [telling your program when a record changes](notify.md); [checking codes with a terminology server](terminology.md).

## Needed, and being built

Check whether you can do without this before you use OpenFMR with real patients. We build it next:

| | What it brings | Until then |
|---|---|---|
| 1 | **Emergency access:** a user gives a reason and reaches a patient of another team for a few hours | Somebody who manages access adds the patient to the team |

After that come load tests, an outside security review, and a speed test against other FHIR servers that anyone can repeat. Then comes version 1.0. **Until then, whoever runs OpenFMR with real patients must judge the risk**, and should have the installation tested by somebody independent first.

## Left out on purpose

These don't belong in an engine. Leaving them out keeps it small, safe and right for every country.

| Not in the engine | Where it belongs |
|---|---|
| Screens, for clinics or administrators | Separate applications that use the engine. Ours will be open source too |
| Users, passwords and sign-up | [Your login server](login.md) |
| The contents of SNOMED CT, LOINC or ICD | A terminology server. They are large, change often, and some need a licence for your country |
| Rules of one country | FHIR packages that you load |
| Medical advice, such as warnings about allergies | Your application |
| Sending SMS or email, payments, insurance claims | Your application |
| Running your code inside the server | Your own program, in any language |
| A programming library that you must use | Plain HTTP and JSON, or any FHIR library |
| FHIR versions other than R4, and XML | Not planned now |
