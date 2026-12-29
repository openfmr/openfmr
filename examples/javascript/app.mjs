// OpenFMR from JavaScript, with nothing to install. Needs Node.js 18 or newer.
const FHIR = process.env.FHIR_URL ?? "http://127.0.0.1:8080/demo/fhir";
const LOGIN = process.env.TOKEN_URL ?? "http://127.0.0.1:8080/dev/token";

const { access_token: token } = await (await fetch(LOGIN, { method: "POST" })).json();

// Sends one request. Returns the status and the record in the answer.
async function call(method, path, record, version) {
  const headers = { Authorization: `Bearer ${token}`, "Content-Type": "application/fhir+json" };
  // Says which version you read, so that you can't overwrite someone else's change.
  if (version) headers["If-Match"] = `W/"${version}"`;
  const answer = await fetch(`${FHIR}/${path}`, { method, headers, body: record && JSON.stringify(record) });
  return { status: answer.status, body: await answer.json() };
}

const number = crypto.randomUUID();
const { body: patient } = await call("POST", "Patient", {
  resourceType: "Patient",
  identifier: [{ system: "https://example.org/ids", value: number }],
  name: [{ family: "Example", given: ["Asha"] }],
});
console.log(`Saved a patient: version ${patient.meta.versionId}`);

const query = new URLSearchParams({ identifier: `https://example.org/ids|${number}` });
const found = await call("GET", `Patient?${query}`);
console.log(`Searched by identifier: found ${found.body.entry?.length ?? 0}`);

patient.active = true;
const updated = await call("PUT", `Patient/${patient.id}`, patient, 1);
console.log(`Updated the patient: version ${updated.body.meta.versionId}`);

const old = await call("PUT", `Patient/${patient.id}`, patient, 1);
console.log(`Tried to overwrite with an old version: refused with ${old.status}`);

const mistake = await call("POST", "Patient", { resourceType: "Patient", gender: "F" });
console.log(`Sent a mistake: ${mistake.body.issue[0].diagnostics}`);
