package fhir

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

const patientXML = `<?xml version="1.0" encoding="UTF-8"?>
<!-- made up -->
<Patient xmlns="http://hl7.org/fhir" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:schemaLocation="http://hl7.org/fhir patient.xsd">
  <id value="1"/>
  <text><status value="generated"/><div xmlns="http://www.w3.org/1999/xhtml">A &amp; <b>B</b>&#160;<br/></div></text>
  <contained><Organization><id value="o"/><name value="Clinic"/></Organization></contained>
  <extension url="http://example.org/a"><valueDecimal value="1.50"/></extension>
  <active value="true"/>
  <name id="n1">
    <family value="&lt;Müller&gt; &quot;&#10;x"/>
    <given value="A"/>
    <given id="g"/>
    <given value="C"><extension url="http://example.org/b"><valueInteger value="-3"/></extension></given>
  </name>
  <birthDate value="1990-01"><extension url="http://example.org/c"><valueCode value="x"/></extension></birthDate>
  <multipleBirthInteger value="2"/>
  <managingOrganization><reference value="#o"/></managingOrganization>
</Patient>`

const patientJSON = `{"_birthDate":{"extension":[{"url":"http://example.org/c","valueCode":"x"}]},"active":true,"birthDate":"1990-01",` +
	`"contained":[{"id":"o","name":"Clinic","resourceType":"Organization"}],"extension":[{"url":"http://example.org/a","valueDecimal":1.50}],"id":"1",` +
	`"managingOrganization":{"reference":"#o"},"multipleBirthInteger":2,"name":[{"_given":[null,{"id":"g"},{"extension":[{"url":"http://example.org/b","valueInteger":-3}]}],` +
	`"family":"<Müller> \"\nx","given":["A",null,"C"],"id":"n1"}],"resourceType":"Patient",` +
	`"text":{"div":"<div xmlns=\"http://www.w3.org/1999/xhtml\">A &amp; <b>B</b>&#160;<br/></div>","status":"generated"}}`

func TestXML(t *testing.T) {
	o, issues, err := ParseXML([]byte("\uFEFF" + patientXML))
	if err != nil || len(issues) > 0 {
		t.Fatal(err, issues)
	}
	if b, _ := Marshal(o); string(b) != patientJSON {
		t.Errorf("read as\n%s, want\n%s", b, patientJSON)
	}
	if issues := Validate("Patient", o); len(issues) > 0 {
		t.Errorf("issues = %+v", issues)
	}
	b, err := WriteXML(o)
	if err != nil {
		t.Fatal(err)
	}
	again, issues, err := ParseXML(b)
	if err != nil || len(issues) > 0 {
		t.Fatalf("what was written can't be read: %v %v\n%s", err, issues, b)
	}
	got, _ := Marshal(again)
	if want := strings.Replace(patientJSON, "&#160;", "\u00a0", 1); string(got) != want {
		t.Errorf("read again as\n%s, want\n%s", got, want)
	}
}

func TestXMLProblems(t *testing.T) {
	const start = `<Patient xmlns="http://hl7.org/fhir">`
	for body, want := range map[string]string{ // the first is from reading, the others from Validate
		`<gender value="male"/><gender value="female"/>`:                       "too-many Patient.gender",
		`<birthDate value="2000"/><gender value="male"/>`:                      "wrong-order Patient.gender",
		`<name><given value="a"/><prefix value="b"/><given value="c"/></name>`: "wrong-order Patient.name[0].given",
		`<birthdate value="2000"/>`:                                            "unknown-element Patient.birthdate",
		`<_birthDate value="2000"/>`:                                           "unknown-element Patient._birthDate",
		`<resourceType value="Group"/>`:                                        "unknown-element Patient.resourceType",
		`<active value="true" note="x"/>`:                                      "unknown-element Patient._active.note",
		`<active value="yes"/>`:                                                "wrong-value Patient.active",
		`<active value="1"/>`:                                                  "wrong-value Patient.active",
		`<active value="true" value="false"/>`:                                 "unknown-element Patient._active.value",
		`<multipleBirthInteger value="02"/>`:                                   "wrong-value Patient.multipleBirthInteger",
		`<active/>`:                                                            "empty Patient.active",
		`<active>true</active>`:                                                "stray-text Patient._active, empty Patient.active",
		`<name>Secret</name>`:                                                  "stray-text Patient.name[0], empty Patient.name[0]",
		`<name/>`:                                                              "empty Patient.name[0]",
		`<name><id value="1"/><text value="a"/></name>`:                        "unknown-element Patient.name[0].id",
		`<extension><url value="http://a"/><valueCode value="a"/></extension>`: "unknown-element Patient.extension[0].url, required Patient.extension[0].url",
		`<gender xmlns="http://example.org" value="male"/>`:                    "unknown-element Patient.gender",
		`<text><status value="empty"/><div>x</div></text>`:                     "wrong-value Patient.text.div",
		`<text><status value="empty"/><div xmlns="http://www.w3.org/1999/xhtml"><script/></div></text>`: "wrong-value Patient.text.div",
		`<contained/>`:                            "wrong-type Patient.contained[0].resourceType, required Patient.contained[0].id",
		`<contained><Nothing/></contained>`:       "wrong-type Patient.contained[0].resourceType, required Patient.contained[0].id",
		`<contained><Group/><Group/></contained>`: "too-many Patient.contained[0], required Patient.contained[0].actual, required Patient.contained[0].type, required Patient.contained[0].id",
		`<managingOrganization><reference value="Secret"/></managingOrganization>`:    "wrong-reference Patient.managingOrganization.reference",
		`<managingOrganization><reference value="Patient/1"/></managingOrganization>`: "wrong-target Patient.managingOrganization",
	} {
		o, issues, err := ParseXML([]byte(start + body + "</Patient>"))
		if err != nil {
			t.Errorf("%s: %v", body, err)
			continue
		}
		var got []string
		all := append(issues, Validate("Patient", o)...)
		for _, i := range all {
			got = append(got, string(i.Code)+" "+i.Path)
			if strings.Contains(i.Message, "Secret") {
				t.Errorf("a message repeats the content: %s", i.Message)
			}
		}
		if s := strings.Join(got, ", "); s != want {
			t.Errorf("%s:\n got %s\nwant %s", body, s, want)
		}
		if _, ok := Sound(o, all); !ok && !strings.Contains(body, "Group") {
			t.Errorf("%s: its profiles would not be checked", body)
		}
	}

	deep := strings.Repeat(`<extension url="http://a">`, 60) + strings.Repeat(`</extension>`, 60)
	for body, want := range map[string]string{
		"": errNoResource.Error(), "<!-- x -->": errNoResource.Error(), "{}": errMoreXML.Error(), "<Patient/>": errNoResource.Error(),
		start: "near line 1", start + "\n<active></Patient>": "near line 2", start + "</Patient>x": "extra content", start + "</Patient><Patient/>": "extra content",
		start + `<gender value="&nbsp;"/></Patient>`:                                    "near line 1",
		`<!DOCTYPE a [<!ENTITY b SYSTEM "file:///etc/passwd">]>` + start + "</Patient>": "DOCTYPE",
		`<?xml version="1.0" encoding="ISO-8859-1"?>` + start + "</Patient>":            "UTF-8",
		start + "\xff</Patient>":    "UTF-8",
		start + deep + "</Patient>": "too deeply",
	} {
		if _, _, err := ParseXML([]byte(body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", body, err, want)
		}
	}
}

// TestXMLDepth makes sure that whatever can be saved can be read again.
func TestXMLDepth(t *testing.T) {
	refused := false
	for n := 1; n < 40; n++ {
		body := `<Patient xmlns="http://hl7.org/fhir">` + strings.Repeat(`<extension url="http://a">`, n) + `<valueCode value="a"/>` + strings.Repeat(`</extension>`, n) + `</Patient>`
		o, _, err := ParseXML([]byte(body))
		if err != nil {
			refused = true
			continue
		}
		b, _ := Marshal(o)
		if _, err := Parse(b); err != nil {
			t.Fatalf("%d levels are accepted, but can't be read again", n)
		}
	}
	if !refused {
		t.Error("there is no limit")
	}
}

func TestWriteXML(t *testing.T) {
	for body, want := range map[string]string{
		`{"resourceType":"Patient"}`: `<Patient xmlns="http://hl7.org/fhir"/>`,
		`{"resourceType":"Patient","text":{"status":"empty","div":"<div xmlns=\"http://www.w3.org/1999/xhtml\" class=\"a\" class=\"b\">&nbsp;<a href='x?a&amp;b'>&lt;</a><hr></hr><p></p></div>"}}`: `<Patient xmlns="http://hl7.org/fhir"><text><status value="empty"/><div xmlns="http://www.w3.org/1999/xhtml" class="a">` +
			"\u00a0" + `<a href="x?a&amp;b">&lt;</a><hr/><p></p></div></text></Patient>`,
		`{"resourceType":"Patient","unknown":1}`:                            "",
		`{"resourceType":"Patient","name":{"text":"a"}}`:                    "",
		`{"resourceType":"Patient","name":[{"text":"a","_id":{"id":"x"}}]}`: "",
		`{"resourceType":"Nothing"}`:                                        "",
	} {
		o, _ := Parse([]byte(body))
		b, err := WriteXML(o)
		if want == "" {
			if !errors.Is(err, ErrNotXML) {
				t.Errorf("%s: %v %s", body, err, b)
			}
		} else if string(b) != xml.Header+want {
			t.Errorf("%s:\n got %s\nwant %s", body, b, want)
		}
	}
	o, _ := Parse([]byte(`{"resourceType":"Patient","extension":[{"url":"http://a","_url":{"id":"x"},"valueCode":"a"}]}`))
	if len(Validate("Patient", o)) == 0 {
		t.Error("something that XML can't show was accepted")
	}
}

func TestXMLPositions(t *testing.T) {
	body := "<Patient xmlns=\"http://hl7.org/fhir\">\n  <name><given value=\"a\"/><given value=\"b\"/></name>\n  <birthdate value=\"x\"/>\n</Patient>"
	for path, want := range map[string]Position{
		"Patient": {1, 1}, "Patient.name[0].given[1]": {2, 27}, "Patient.name[0].family": {2, 3}, "Patient.birthdate": {3, 3}, "Patient.gender": {1, 1},
	} {
		if got := Positions([]byte(body), true, "Patient", []string{path})[path]; got != want {
			t.Errorf("%s is at %v, want %v", path, got, want)
		}
	}
}

// TestXMLOfficialExamples writes each official example as XML and reads it again.
func TestXMLOfficialExamples(t *testing.T) {
	name := os.Getenv("OPENFMR_FHIR_EXAMPLES")
	if name == "" {
		t.Skip("needs OPENFMR_FHIR_EXAMPLES")
	}
	z, err := zip.OpenReader(name)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	folder, checked := os.Getenv("OPENFMR_XML_FOLDER"), 0 // to check them with another program too
	for i, f := range z.File {
		if i%4 != 0 && folder == "" || !strings.HasSuffix(f.Name, ".json") {
			continue
		}
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		o, err := Parse([]byte(strings.TrimPrefix(string(b), "\uFEFF")))
		if err != nil {
			continue
		}
		typ, _ := o["resourceType"].(string)
		if len(Validate(typ, o)) > 0 {
			continue // some have known faults
		}
		written, err := WriteXML(o)
		if err != nil {
			t.Errorf("%s: %v", f.Name, err)
			continue
		}
		if folder != "" {
			if err := os.WriteFile(folder+"/"+strings.ReplaceAll(f.Name, "/", "_")+".xml", written, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		again, issues, err := ParseXML(written)
		if err != nil || len(issues) > 0 {
			t.Errorf("%s: %v %v", f.Name, err, issues)
			continue
		}
		withoutDivs(o)
		withoutDivs(again)
		before, _ := Marshal(o)
		after, _ := Marshal(again)
		if !slices.Equal(before, after) {
			t.Errorf("%s is not the same", f.Name)
		}
		checked++
	}
	t.Logf("checked %d examples", checked)
}

// withoutDivs removes narrative text, of which only the meaning stays the same.
func withoutDivs(v any) {
	switch v := v.(type) {
	case Object:
		if s, ok := v["div"].(string); ok && strings.HasPrefix(strings.TrimSpace(s), "<") {
			delete(v, "div")
		}
		for _, item := range v {
			withoutDivs(item)
		}
	case []any:
		for _, item := range v {
			withoutDivs(item)
		}
	}
}

func FuzzXML(f *testing.F) {
	f.Add([]byte(patientXML))
	f.Fuzz(func(t *testing.T, b []byte) {
		o, issues, err := ParseXML(b)
		if err != nil || len(issues) > 0 {
			return
		}
		typ, _ := o["resourceType"].(string)
		if len(Validate(typ, o)) > 0 {
			return
		}
		written, err := WriteXML(o)
		if err != nil {
			t.Fatal(err)
		}
		again, issues, err := ParseXML(written)
		if err != nil || len(issues) > 0 {
			t.Fatalf("%v %v: %s", err, issues, written)
		}
		withoutDivs(o)
		withoutDivs(again)
		before, _ := Marshal(o)
		after, _ := Marshal(again)
		if string(before) != string(after) {
			t.Fatalf("%s became %s", before, after)
		}
	})
}
