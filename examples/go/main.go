// OpenFMR from Go, with nothing to install.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
)

type record = map[string]any

var token string

func main() {
	login, err := http.Post(setting("TOKEN_URL", "http://127.0.0.1:8080/dev/token"), "", nil)
	if err != nil {
		log.Fatal(err)
	}
	defer login.Body.Close()
	var answer struct {
		Token string `json:"access_token"`
	}
	if err := json.NewDecoder(login.Body).Decode(&answer); err != nil {
		log.Fatal(err)
	}
	token = answer.Token

	number := rand.Text()
	_, patient := call("POST", "Patient", record{
		"resourceType": "Patient",
		"identifier":   []record{{"system": "https://example.org/ids", "value": number}},
		"name":         []record{{"family": "Example", "given": []string{"Asha"}}},
	}, 0)
	fmt.Println("Saved a patient: version", patient["meta"].(record)["versionId"])

	_, found := call("GET", "Patient?identifier="+url.QueryEscape("https://example.org/ids|"+number), nil, 0)
	entries, _ := found["entry"].([]any)
	fmt.Println("Searched by identifier: found", len(entries))

	address := "Patient/" + patient["id"].(string)
	patient["active"] = true
	_, updated := call("PUT", address, patient, 1)
	fmt.Println("Updated the patient: version", updated["meta"].(record)["versionId"])

	status, _ := call("PUT", address, patient, 1)
	fmt.Println("Tried to overwrite with an old version: refused with", status)

	_, outcome := call("POST", "Patient", record{"resourceType": "Patient", "gender": "F"}, 0)
	fmt.Println("Sent a mistake:", outcome["issue"].([]any)[0].(record)["diagnostics"])
}

// call sends one request. A version above 0 says which one you read, so that you can't
// overwrite someone else's change.
func call(method, path string, body record, version int) (status int, answer record) {
	var content bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&content).Encode(body); err != nil {
			log.Fatal(err)
		}
	}
	r, err := http.NewRequest(method, setting("FHIR_URL", "http://127.0.0.1:8080/demo/fhir")+"/"+path, &content)
	if err != nil {
		log.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/fhir+json")
	if version > 0 {
		r.Header.Set("If-Match", fmt.Sprintf(`W/"%d"`, version))
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		log.Fatal(err)
	}
	defer res.Body.Close()
	if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
		log.Fatal(err)
	}
	return res.StatusCode, answer
}

func setting(name, missing string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return missing
}
