package fhir

import "strings"

// definitions lists the elements the server knows, written as name:type.
// A * after the type means the element repeats, a ! means it is required, and a list
// in brackets gives the only allowed codes.
//
// This hand-written table covers Patient only. It will be replaced by the official
// FHIR StructureDefinitions when full validation is built.
var definitions = parseDefinitions(map[string]string{
	"Element":         `id:string extension:Extension*`,
	"BackboneElement": `id:string extension:Extension* modifierExtension:Extension*`,

	"Patient": `resourceType:string id:id meta:Meta implicitRules:uri language:code text:Narrative contained:Resource*
		extension:Extension* modifierExtension:Extension* identifier:Identifier* active:boolean name:HumanName*
		telecom:ContactPoint* gender:code(male|female|other|unknown) birthDate:date deceasedBoolean:boolean
		deceasedDateTime:dateTime address:Address* maritalStatus:CodeableConcept multipleBirthBoolean:boolean
		multipleBirthInteger:integer photo:Attachment* contact:Patient.contact* communication:Patient.communication*
		generalPractitioner:Reference* managingOrganization:Reference link:Patient.link*`,
	"Patient.contact": `relationship:CodeableConcept* name:HumanName telecom:ContactPoint* address:Address
		gender:code(male|female|other|unknown) organization:Reference period:Period`,
	"Patient.communication": `language:CodeableConcept! preferred:boolean`,
	"Patient.link":          `other:Reference! type:code!(replaced-by|replaces|refer|seealso)`,

	"Meta":            `versionId:id lastUpdated:instant source:uri profile:canonical* security:Coding* tag:Coding*`,
	"Narrative":       `status:code!(generated|extensions|additional|empty) div:xhtml!`,
	"Identifier":      `use:code(usual|official|temp|secondary|old) type:CodeableConcept system:uri value:string period:Period assigner:Reference`,
	"HumanName":       `use:code(usual|official|temp|nickname|anonymous|old|maiden) text:string family:string given:string* prefix:string* suffix:string* period:Period`,
	"ContactPoint":    `system:code(phone|fax|email|pager|url|sms|other) value:string use:code(home|work|temp|old|mobile) rank:positiveInt period:Period`,
	"Address":         `use:code(home|work|temp|old|billing) type:code(postal|physical|both) text:string line:string* city:string district:string state:string postalCode:string country:string period:Period`,
	"CodeableConcept": `coding:Coding* text:string`,
	"Coding":          `system:uri version:string code:code display:string userSelected:boolean`,
	"Reference":       `reference:string type:uri identifier:Identifier display:string`,
	"Period":          `start:dateTime end:dateTime`,
	"Attachment":      `contentType:code language:code data:base64Binary url:url size:unsignedInt hash:base64Binary title:string creation:dateTime`,
	"Quantity":        `value:decimal comparator:code(<|<=|>=|>) unit:string system:uri code:code`,
	"Range":           `low:Quantity high:Quantity`,
	"Ratio":           `numerator:Quantity denominator:Quantity`,
	"Annotation":      `authorReference:Reference authorString:string time:dateTime text:markdown!`,

	// Any means the content is only checked to be an object.
	"Extension": `url:uri! valueBase64Binary:base64Binary valueBoolean:boolean valueCanonical:canonical valueCode:code
		valueDate:date valueDateTime:dateTime valueDecimal:decimal valueId:id valueInstant:instant valueInteger:integer
		valueMarkdown:markdown valueOid:oid valuePositiveInt:positiveInt valueString:string valueTime:time
		valueUnsignedInt:unsignedInt valueUri:uri valueUrl:url valueUuid:uuid valueAddress:Address
		valueAnnotation:Annotation valueAttachment:Attachment valueCodeableConcept:CodeableConcept valueCoding:Coding
		valueContactPoint:ContactPoint valueHumanName:HumanName valueIdentifier:Identifier valuePeriod:Period
		valueQuantity:Quantity valueRange:Range valueRatio:Ratio valueReference:Reference valueMeta:Meta
		valueAge:Quantity valueCount:Quantity valueDistance:Quantity valueDuration:Quantity valueMoney:Any
		valueSampledData:Any valueSignature:Any valueTiming:Any valueContactDetail:Any valueContributor:Any
		valueDataRequirement:Any valueExpression:Any valueParameterDefinition:Any valueRelatedArtifact:Any
		valueTriggerDefinition:Any valueUsageContext:Any valueDosage:Any`,
})

// choices are groups of elements of which a record may use only one.
var choices = map[string][]string{
	"Patient":    {"deceased", "multipleBirth"},
	"Extension":  {"value"},
	"Annotation": {"author"},
}

type element struct {
	typ      string
	repeats  bool
	required bool
	codes    []string
}

func parseDefinitions(source map[string]string) map[string]map[string]element {
	all := map[string]map[string]element{}
	for typ, text := range source {
		elements := map[string]element{}
		for _, field := range strings.Fields(text) {
			name, spec, _ := strings.Cut(field, ":")
			var e element
			if i := strings.IndexByte(spec, '('); i >= 0 {
				e.codes = strings.Split(strings.TrimSuffix(spec[i+1:], ")"), "|")
				spec = spec[:i]
			}
			spec, e.required = strings.CutSuffix(spec, "!")
			e.typ, e.repeats = strings.CutSuffix(spec, "*")
			elements[name] = e
		}
		all[typ] = elements
	}
	for typ, elements := range all {
		base := "Element"
		if strings.Contains(typ, ".") {
			base = "BackboneElement"
		}
		if typ == "Patient" {
			continue
		}
		for name, e := range all[base] {
			elements[name] = e
		}
	}
	return all
}
