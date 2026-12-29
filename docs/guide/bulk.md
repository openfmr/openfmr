# Moving many records

To move records from another system, or to give them to one, use files with one record on each line. FHIR calls this format **NDJSON**, and many systems can read and write it.

| You want | Use |
|---|---|
| To move records from or to another system | This page |
| To move a whole organisation to another OpenFMR server, with old versions, access rules and audit | [`openfmr tenant export`](backup.md) |
| To save a few records that belong together | [A transaction](transactions.md) |

> The files hold patient data and are not encrypted. Protect them, and delete them when you are done.

## Import

A file has one record on each line, and every record has an `id`:

```sh
TOKEN=$(curl -s -X POST http://127.0.0.1:8080/dev/token \
  | sed 's/.*"access_token":"\([^"]*\)".*/\1/')

cat > patients.ndjson <<'END'
{"resourceType":"Patient","id":"import-1","name":[{"family":"Example","given":["Bina"]}]}
{"resourceType":"Patient","id":"import-2","name":[{"family":"Example","given":["Dawa"]}]}
END

curl -s 'http://127.0.0.1:8080/demo/fhir/$import' \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/fhir+ndjson" \
  --data-binary @patients.ndjson
```

Write `--data-binary` and not `-d`, which would join the lines. The address needs single quotes, because `$` means something to the terminal.

The answer counts what happened: `created`, `updated`, `unchanged` and `failed`. If some failed, `problems` says why, with the number of the line.

- **You can send a file again.** A record that is already saved like that stays as it is, and gets no new version. So after a broken connection, or after correcting some lines, send the whole file again. But if somebody changed or deleted a record in between, sending the old file again puts the old content back.
- **A wrong line does not stop the others.** Each line is checked like any [record that you save](validation.md), needs the permission to create and update that type, and gets its own audit record.
- **Send patients first**, then the records that refer to them. A record of a patient who is not here is refused. If two patients refer to each other, send both without these references first, and then complete.
- **Ids stay as they are.** The versions and times of the other system do not: each record starts at version 1, with the time of the import.
- At most 10,000 records in one file, and 2 MB in one line. Split larger files, for example with `split -l 10000`.
- The answer comes when the whole file is saved. If the web server in front of OpenFMR gives up before that, allow more time there or send smaller files. Then send the file again.

`$import` is our own, because FHIR has no standard for it.

## Export

This follows the standard [FHIR Bulk Data Access](https://hl7.org/fhir/uv/bulkdata/export.html), so programs that know it can use it.

**1. Start it.** The answer has no content, only an address in the header `Content-Location`:

```sh
STATUS=$(curl -s -D - 'http://127.0.0.1:8080/demo/fhir/$export?_type=Patient,Observation' \
  -H "Authorization: Bearer $TOKEN" -H "Prefer: respond-async" \
  | tr -d '\r' | sed -n 's/^[Cc]ontent-[Ll]ocation: //p')
```

**2. Ask for the list of files.**

```sh
curl -s "$STATUS" -H "Authorization: Bearer $TOKEN"
```

`output` has the `url`, the `type` and the number of records of each file. The standard allows a server to answer `202` while it is still working. Ours is always ready, but a program that also talks to other servers must wait and ask again.

**3. Download each file**, with the same login:

```sh
curl -sf "$STATUS/1" -H "Authorization: Bearer $TOKEN" -o export-1.ndjson
rm export-1.ndjson patients.ndjson
```

If a download breaks off, your program gets an error. Throw that part away and download the file again.

**4. Delete it** when you have everything. Otherwise it is gone after 24 hours.

```sh
curl -s -X DELETE "$STATUS" -H "Authorization: Bearer $TOKEN"
```

All files show the moment when you started, whatever changes while you download. They can be imported in the order of the list.

### Choose what to export

| Address | Gives |
|---|---|
| `$export` | Everything that you may see |
| `Patient/$export` | Only records that belong to a patient |
| `?_type=Patient,Encounter` | Only these types |
| `?_since=2026-01-31T10:00:00Z` | Only what changed since then |

**To keep a copy up to date**, save the `transactionTime` from the list, and use it as `_since` the next time. You can get a record twice, but you miss none. Deleted records are then listed in the files under `deleted`: each line is a Bundle that says which record to delete.

## Permissions and limits

- An export needs permission to read **and** search each type, such as `system/Patient.rs`. Without `_type` you get all types that your token allows, and **no message about the others**. With `_type`, a type that is not allowed is an error.
- You get only the [patients that you may see](access.md). If your access changes before you download, a file with records that you may not see any more is refused with `409`. Start a new export then.
- Only the same user or app can download the files.
- The audit says who downloaded which file, and names every patient that its records belong to.
- One user or app can have 10 exports at a time.
- Current versions only. For all versions, use [`openfmr tenant export`](backup.md).
- Not supported: `Group/[id]/$export`, `_typeFilter`, `_elements`, starting with `POST`, and compressed files.
