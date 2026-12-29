<?php
// OpenFMR from PHP, with nothing to install. Needs PHP 8 or newer.
$fhir = getenv('FHIR_URL') ?: 'http://127.0.0.1:8080/demo/fhir';
$login = getenv('TOKEN_URL') ?: 'http://127.0.0.1:8080/dev/token';

/** Sends one request. Returns the status and the JSON in the answer. */
function send(string $method, string $url, array $headers = [], ?array $record = null): array
{
    $answer = file_get_contents($url, false, stream_context_create(['http' => [
        'method' => $method,
        'header' => $headers,
        'content' => $record === null ? '' : json_encode($record, JSON_THROW_ON_ERROR),
        'ignore_errors' => true, // return the answer for errors too
    ]]));
    if ($answer === false) {
        exit("The server did not answer\n");
    }
    return [(int) explode(' ', $http_response_header[0])[1], json_decode($answer, true)];
}

[, $answer] = send('POST', $login);
$token = $answer['access_token'];

$call = function (string $method, string $path, ?array $record = null, ?int $version = null) use ($fhir, $token): array {
    $headers = ["Authorization: Bearer $token", 'Content-Type: application/fhir+json'];
    if ($version !== null) {
        // Says which version you read, so that you can't overwrite someone else's change.
        $headers[] = "If-Match: W/\"$version\"";
    }
    return send($method, "$fhir/$path", $headers, $record);
};

$number = bin2hex(random_bytes(16));
[, $patient] = $call('POST', 'Patient', [
    'resourceType' => 'Patient',
    'identifier' => [['system' => 'https://example.org/ids', 'value' => $number]],
    'name' => [['family' => 'Example', 'given' => ['Asha']]],
]);
echo "Saved a patient: version {$patient['meta']['versionId']}\n";

$query = http_build_query(['identifier' => "https://example.org/ids|$number"]);
[, $found] = $call('GET', "Patient?$query");
echo 'Searched by identifier: found ' . count($found['entry'] ?? []) . "\n";

$patient['active'] = true;
[, $updated] = $call('PUT', "Patient/{$patient['id']}", $patient, 1);
echo "Updated the patient: version {$updated['meta']['versionId']}\n";

[$status] = $call('PUT', "Patient/{$patient['id']}", $patient, 1);
echo "Tried to overwrite with an old version: refused with $status\n";

[, $outcome] = $call('POST', 'Patient', ['resourceType' => 'Patient', 'gender' => 'F']);
echo "Sent a mistake: {$outcome['issue'][0]['diagnostics']}\n";
