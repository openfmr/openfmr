// OpenFMR from Java, with nothing to install. Needs Java 17 or newer: java App.java
import java.net.URI;
import java.net.URLEncoder;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpRequest.BodyPublishers;
import java.net.http.HttpResponse;
import java.net.http.HttpResponse.BodyHandlers;
import java.nio.charset.StandardCharsets;
import java.util.UUID;
import java.util.regex.Pattern;

public class App {
    static final String FHIR = System.getenv().getOrDefault("FHIR_URL", "http://127.0.0.1:8080/demo/fhir");
    static final String LOGIN = System.getenv().getOrDefault("TOKEN_URL", "http://127.0.0.1:8080/dev/token");
    static final HttpClient HTTP = HttpClient.newHttpClient();
    static String token;

    public static void main(String[] args) throws Exception {
        var login = HttpRequest.newBuilder(URI.create(LOGIN)).POST(BodyPublishers.noBody()).build();
        token = text(HTTP.send(login, BodyHandlers.ofString()).body(), "access_token");

        var number = UUID.randomUUID().toString();
        var details = """
            "resourceType": "Patient",
            "identifier": [{"system": "https://example.org/ids", "value": "%s"}],
            "name": [{"family": "Example", "given": ["Asha"]}]""".formatted(number);

        var saved = call("POST", "Patient", "{" + details + "}", 0);
        var id = text(saved.body(), "id");
        System.out.println("Saved a patient: version " + text(saved.body(), "versionId"));

        var query = URLEncoder.encode("https://example.org/ids|" + number, StandardCharsets.UTF_8);
        var found = call("GET", "Patient?identifier=" + query, "", 0);
        System.out.println("Searched by identifier: found " + (found.body().split("\"fullUrl\"", -1).length - 1));

        var changed = "{\"id\": \"" + id + "\", \"active\": true, " + details + "}";
        var updated = call("PUT", "Patient/" + id, changed, 1);
        System.out.println("Updated the patient: version " + text(updated.body(), "versionId"));

        var old = call("PUT", "Patient/" + id, changed, 1);
        System.out.println("Tried to overwrite with an old version: refused with " + old.statusCode());

        var mistake = call("POST", "Patient", "{\"resourceType\": \"Patient\", \"gender\": \"F\"}", 0);
        System.out.println("Sent a mistake: " + text(mistake.body(), "diagnostics"));
    }

    /** Sends one request. A version above 0 says which one you read, so that you can't overwrite someone else's change. */
    static HttpResponse<String> call(String method, String path, String record, int version) throws Exception {
        var request = HttpRequest.newBuilder(URI.create(FHIR + "/" + path))
            .header("Authorization", "Bearer " + token)
            .header("Content-Type", "application/fhir+json")
            .method(method, BodyPublishers.ofString(record));
        if (version > 0) {
            request.header("If-Match", "W/\"" + version + "\"");
        }
        return HTTP.send(request.build(), BodyHandlers.ofString());
    }

    /** Finds one text value. Java has no JSON reader built in; in real use, take Jackson or the HAPI FHIR library. */
    static String text(String json, String name) {
        var match = Pattern.compile("\"" + name + "\":\"([^\"]*)\"").matcher(json);
        if (!match.find()) {
            throw new IllegalStateException("no " + name + " in the answer: " + json);
        }
        return match.group(1);
    }
}
