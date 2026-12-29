package server_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const benchObservation = `{"resourceType":"Observation","status":"final","category":[{"coding":[{"system":"http://terminology.hl7.org/CodeSystem/observation-category","code":"laboratory","display":"Laboratory"}]}],"code":{"coding":[{"system":"http://loinc.org","code":"718-7","display":"Hemoglobin [Mass/volume] in Blood"}],"text":"Hemoglobin"},"subject":{"reference":"Patient/p1"},"effectiveDateTime":"2026-01-02T09:30:00+05:45","issued":"2026-01-02T10:00:00.000Z","valueQuantity":{"value":13.50,"unit":"g/dL","system":"http://unitsofmeasure.org","code":"g/dL"},"referenceRange":[{"low":{"value":12.0,"unit":"g/dL"},"high":{"value":16.0,"unit":"g/dL"}}]}`

// BenchmarkRequests runs whole requests, with a real database. All but update run in parallel.
// Profile one with: go test -run xxx -bench Requests/create -cpuprofile cpu.out ./internal/server
func BenchmarkRequests(b *testing.B) {
	w := start(b)
	http.DefaultTransport.(*http.Transport).MaxIdleConnsPerHost = 64
	send := func(b *testing.B, method, path, body string, want int) {
		r, err := http.NewRequest(method, w.url+"/aa/fhir/"+path, strings.NewReader(body))
		if err != nil {
			b.Error(err)
			return
		}
		r.Header.Set("Authorization", "Bearer "+w.token)
		r.Header.Set("Content-Type", "application/fhir+json")
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			b.Error(err)
			return
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		if res.StatusCode != want {
			b.Errorf("%s %s: %d %s", method, path, res.StatusCode, out)
		}
	}
	observation := func(id string) string { return `{"id":"` + id + `",` + benchObservation[1:] }
	send(b, "PUT", "Patient/p1", `{"resourceType":"Patient","id":"p1"}`, 201)
	for i := range 50 {
		id := fmt.Sprint("o", i)
		send(b, "PUT", "Observation/"+id, observation(id), 201)
	}
	b.Run("create", func(b *testing.B) {
		b.ReportAllocs()
		b.SetParallelism(2)
		b.RunParallel(func(p *testing.PB) {
			for p.Next() {
				send(b, "POST", "Observation", benchObservation, 201)
			}
		})
	})
	b.Run("update", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			send(b, "PUT", "Observation/o1", observation("o1"), 200)
		}
	})
	b.Run("read", func(b *testing.B) {
		b.ReportAllocs()
		b.SetParallelism(2)
		b.RunParallel(func(p *testing.PB) {
			for p.Next() {
				send(b, "GET", "Observation/o2", "", 200)
			}
		})
	})
	b.Run("search", func(b *testing.B) {
		b.ReportAllocs()
		b.SetParallelism(2)
		b.RunParallel(func(p *testing.PB) {
			for p.Next() {
				send(b, "GET", "Observation?patient=p1&code=718-7&_count=20", "", 200)
			}
		})
	})
	b.Run("validate", func(b *testing.B) {
		b.ReportAllocs()
		b.SetParallelism(2)
		b.RunParallel(func(p *testing.PB) {
			for p.Next() {
				send(b, "POST", "Observation/$validate", benchObservation, 200)
			}
		})
	})
}
