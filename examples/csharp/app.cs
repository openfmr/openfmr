#:property PublishAot=false
// OpenFMR from C#, with nothing to install. Needs .NET 10: dotnet run app.cs
using System.Net.Http.Headers;
using System.Text;
using System.Text.Json.Nodes;

var fhir = Environment.GetEnvironmentVariable("FHIR_URL") ?? "http://127.0.0.1:8080/demo/fhir";
var login = Environment.GetEnvironmentVariable("TOKEN_URL") ?? "http://127.0.0.1:8080/dev/token";
using var http = new HttpClient();

var answer = await http.PostAsync(login, null);
var token = (string)JsonNode.Parse(await answer.Content.ReadAsStringAsync())!["access_token"]!;
http.DefaultRequestHeaders.Authorization = new AuthenticationHeaderValue("Bearer", token);

// Sends one request. Returns the status and the record in the answer.
async Task<(int Status, JsonNode Body)> Call(HttpMethod method, string path, JsonNode? record = null, int? version = null)
{
    using var request = new HttpRequestMessage(method, $"{fhir}/{path}");
    if (record != null)
        request.Content = new StringContent(record.ToJsonString(), Encoding.UTF8, "application/fhir+json");
    if (version != null) // says which version you read, so that you can't overwrite someone else's change
        request.Headers.IfMatch.Add(new EntityTagHeaderValue($"\"{version}\"", isWeak: true));
    using var response = await http.SendAsync(request);
    return ((int)response.StatusCode, JsonNode.Parse(await response.Content.ReadAsStringAsync())!);
}

var number = Guid.NewGuid().ToString();
var (_, patient) = await Call(HttpMethod.Post, "Patient", new JsonObject
{
    ["resourceType"] = "Patient",
    ["identifier"] = new JsonArray(new JsonObject { ["system"] = "https://example.org/ids", ["value"] = number }),
    ["name"] = new JsonArray(new JsonObject { ["family"] = "Example", ["given"] = new JsonArray("Asha") }),
});
Console.WriteLine($"Saved a patient: version {patient["meta"]!["versionId"]}");

var (_, found) = await Call(HttpMethod.Get, "Patient?identifier=" + Uri.EscapeDataString($"https://example.org/ids|{number}"));
Console.WriteLine($"Searched by identifier: found {found["entry"]?.AsArray().Count ?? 0}");

patient["active"] = true;
var (_, updated) = await Call(HttpMethod.Put, $"Patient/{patient["id"]}", patient, 1);
Console.WriteLine($"Updated the patient: version {updated["meta"]!["versionId"]}");

var (status, _) = await Call(HttpMethod.Put, $"Patient/{patient["id"]}", patient, 1);
Console.WriteLine($"Tried to overwrite with an old version: refused with {status}");

var (_, outcome) = await Call(HttpMethod.Post, "Patient", new JsonObject { ["resourceType"] = "Patient", ["gender"] = "F" });
Console.WriteLine($"Sent a mistake: {outcome["issue"]![0]!["diagnostics"]}");
