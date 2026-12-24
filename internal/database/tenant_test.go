package database

import "testing"

func TestCheckIssuer(t *testing.T) {
	for issuer, ok := range map[string]bool{
		"https://login.example.org/realms/a": true,
		"http://127.0.0.1:8080/dev":          true,
		"http://localhost:8080/dev":          true,
		"http://login.example.org":           false,
		"http://127.0.0.1.example.org":       false,
		"https://user:pass@example.org":      false,
		"https://example.org?x=1":            false,
		"example.org":                        false,
		"":                                   false,
	} {
		if err := checkIssuer(issuer); (err == nil) != ok {
			t.Errorf("%q: error = %v, want ok = %v", issuer, err, ok)
		}
	}
}
