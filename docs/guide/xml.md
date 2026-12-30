# XML

Everything in these guides uses JSON. If your system works with FHIR XML, use that instead: for saving, reading, searching, transactions, checking and errors. It is only another way to write the same record. You can save one as XML and read it as JSON.

## Send XML

Say so in `Content-Type`:

```sh
TOKEN=$(curl -s -X POST http://127.0.0.1:8080/dev/token \
  | sed 's/.*"access_token":"\([^"]*\)".*/\1/')
FHIR=http://127.0.0.1:8080/demo/fhir

curl -s $FHIR/Patient -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/fhir+xml" -H "Accept: application/fhir+xml" -d '
<Patient xmlns="http://hl7.org/fhir">
  <name><family value="Example"/><given value="Asha"/></name>
  <gender value="female"/>
</Patient>'
```

## Get XML

Say so in `Accept`, or in the address with `_format=xml`:

```sh
curl -s "$FHIR/Patient?name=example" -H "Authorization: Bearer $TOKEN" -H "Accept: application/fhir+xml"
curl -s "$FHIR/Patient?name=example&_format=xml" -H "Authorization: Bearer $TOKEN"
```

**If you don't ask, the answer is JSON, also when you sent XML.** `_format` counts more than `Accept`.

## Good to know

- **The order of elements matters in XML**, as in the FHIR specification. A record with another order is refused with the code [`wrong-order`](validation.md#use-it-in-a-program).
- Send UTF-8. A `DOCTYPE` is refused, because it can be used to attack a server.
- Comments, the spaces between elements and the way narrative text is written are not kept exactly. Its content is.
- An `id` on a data type and the `url` of an extension can't have extensions, because XML has no place for them. They are refused in JSON too.

## Only JSON

| What | Why |
|---|---|
| [Import and export of many records](bulk.md) | FHIR defines these files as lines of JSON |
| [`PATCH`](changes.md) | The change is written as JSON Patch. The answer can be XML |
| [Managing organisations](manage.md) and [notices to your program](notify.md) | They are not FHIR records |
