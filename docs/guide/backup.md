# Backup, export and restore

There are two ways to keep a copy, and they answer different questions.

| | A backup of the database | An export of one organisation |
|---|---|---|
| What it holds | Everything on the server | One tenant: its settings, records with every version, access rules and audit |
| Use it when | The server or its disk is lost, or an update went wrong | One organisation moves, leaves, or needs its old data back |
| Made with | PostgreSQL's own tools | `openfmr tenant export` |
| Can be read by | The same version of OpenFMR | This version of OpenFMR and later ones |

You need the first one. The second does not replace it, because it leaves out the other organisations.

> Both hold patient data, and neither is encrypted. Protect them like the database, and keep a copy in another place.

## Try it on the practice server

Do this in the folder where you started the [practice server](start.md). It exports the practice organisation, `demo`, and restores it under another name:

```sh
docker compose exec -T openfmr /openfmr tenant export -slug demo -file - > demo.export
docker compose exec -T openfmr /openfmr tenant restore -slug demo-copy -file - < demo.export
```

It answers with what was restored, for example `restored 12 records in 15 versions, 0 access rules and 41 audit records as "demo-copy"`. The copy has its own address, and the same login works for it:

```sh
TOKEN=$(curl -s -X POST http://127.0.0.1:8080/dev/token | sed 's/.*"access_token":"\([^"]*\)".*/\1/')
curl -s "http://127.0.0.1:8080/demo-copy/fhir/Patient?_summary=count" -H "Authorization: Bearer $TOKEN"
rm demo.export
```

## Export one organisation

On a [server](server.md), with the settings for the owner's database address and `OPENFMR_PUBLIC_URL`:

```sh skip
openfmr tenant export -slug clinic -file clinic.export
```

- The server can go on working. The file shows the organisation as it was at one moment.
- Only you can read the file, and an existing file is never replaced.
- The export is saved in the organisation's audit.
- The file is compressed lines of JSON. The records in it are plain FHIR, so other programs can read them too.

## Restore one organisation

```sh skip
openfmr tenant restore -file clinic.export
openfmr tenant restore -file clinic.export -slug clinic-old
```

It always makes a **new** tenant and never changes one that exists. To look at old data beside the current data, use the second command.

- **It restores everything or nothing.** A file that is damaged, cut short or changed is refused.
- Records keep their ids, versions, times and history. The search index is made again.
- **Packages are not in the file.** If the organisation uses some, [add them](packages.md) first. The command names what is missing.
- **Access is restored as it was,** with the login servers. So the same people can open the copy.
- **Full links:** a record can name a patient by a full address, such as `https://fhir.example.org/clinic/fhir/Patient/1`, instead of `Patient/1`. After a restore under another address, such links still point to the old one. The command says how many there are.

## Back up everything

Use `pg_dump` with a role that may see every tenant, such as PostgreSQL's administrator. The role `openfmr_owner` can't make a complete backup, and `pg_dump` stops with an error if you try.

```sh skip
pg_dump --format=custom --file=openfmr.backup 'postgres://postgres:ADMIN-PASSWORD@db.example.org/openfmr'
```

Run it at least once a day. If you can't lose a day of work, also set up [continuous archiving](https://www.postgresql.org/docs/current/continuous-archiving.html) in PostgreSQL, or use a hosted database that does it for you.

## Restore everything

1. Install **the same version** of OpenFMR and a PostgreSQL that is not older than the one before.
2. Run `openfmr migrate` with the [settings](server.md#settings) for a new server. This creates the roles and an empty database.
3. Replace that database with the one in the backup, as the administrator:

```sh skip
pg_restore --clean --if-exists --create --exit-on-error \
  --dbname='postgres://postgres:ADMIN-PASSWORD@new-db.example.org/postgres' openfmr.backup
```

The address ends in `/postgres` because the command deletes and creates the database `openfmr` itself. **Check that it names the new server.** If the command stops with an error, solve that and run it again.

4. Run `openfmr migrate` again, then start the server.

**Practise this before you need it.** A backup that was never restored is only a hope.

## How long to keep the audit

The audit says who looked at which patient. Normally it is kept for ever. Many countries say how long you must keep it, and some how long you may, so ask before you choose:

```sh skip
openfmr audit keep -slug clinic -days 3650
openfmr audit clean
```

- `keep` only saves your choice for this organisation. `-days 0` means for ever.
- `clean` deletes what is older, for every organisation that made a choice. Run it once a day, for example with cron.
- Both are saved in the audit, with how many records were deleted.
- Backups and exports made earlier still have the deleted records.
