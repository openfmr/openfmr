# What is ready, what comes next, and what we leave out

OpenFMR is an **engine**: it stores, checks, finds and protects health records. This page says what you can count on today, what we are still building, and what it will not do, on purpose.

## Ready

Saving, changing and deleting records with every version kept; [search](search.md); [checks against FHIR's own rules](validation.md); [login and permissions](login.md); [limits on who sees which patients](access.md); separate organisations; an audit of every request; [loading national packages](packages.md).

## Needed, and being built

An engine for real patients is not complete without these. We build them in this order:

| | What it brings | Until then |
|---|---|---|
| 1 | **Several changes in one request** (transactions): all are saved, or none | [Save in a safe order](visit.md#what-to-know-before-you-build-an-app-on-this) |
| 2 | **Checks against national profiles**, from the packages you load | Only FHIR's own rules are checked |
| 3 | **Backup, export and import**, also for one organisation alone, and audit retention | PostgreSQL's own tools |
| 4 | **Managing organisations, logins and access over the web** (an API), also by care team or department | Commands on the server |
| 5 | **Notifications** to your program when a record changes | Ask again regularly |
| 6 | **Connection to a terminology server**, to check codes from SNOMED CT, LOINC or ICD | Such codes are stored, but not checked |

After that come load tests, an outside security review, and a speed test against other FHIR servers that anyone can repeat. Then comes version 1.0. **Until then, don't use it with real patients.**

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
