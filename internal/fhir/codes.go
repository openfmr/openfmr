package fhir

// Code names a kind of problem. Programs may depend on these, so an existing one never changes its
// meaning. docs/guide/validation.md lists them all.
type Code string

const (
	UnknownElement  Code = "unknown-element"    // FHIR has no such element
	WrongType       Code = "wrong-type"         // an object, list or type that can't be here
	WrongValue      Code = "wrong-value"        // a simple value, such as a date, that is not written as FHIR wants
	Empty           Code = "empty"              // an empty object, or null
	Required        Code = "required"           // missing, or fewer values than necessary
	TooMany         Code = "too-many"           // more values than allowed
	NotAllowed      Code = "not-allowed"        // the profile doesn't let this element or kind be here
	NotFixedValue   Code = "not-fixed-value"    // not the value or pattern that the profile sets
	TooLong         Code = "too-long"           // more characters than the profile allows
	OutOfRange      Code = "out-of-range"       // below or above what the profile allows
	NotInValueSet   Code = "not-in-value-set"   // a code from another list
	UnknownCode     Code = "unknown-code"       // a code that its code system does not have
	WrongReference  Code = "wrong-reference"    // a reference that is not written as FHIR wants
	WrongTarget     Code = "wrong-target"       // a reference to a type that can't be here
	NoContained     Code = "no-contained"       // a reference to a contained resource that is not there
	UnusedContained Code = "unused-contained"   // a contained resource that nothing refers to
	Rule            Code = "rule"               // a broken rule (invariant)
	UnknownExt      Code = "unknown-extension"  // no package in use defines the extension
	UnknownProfile  Code = "unknown-profile"    // no package in use has the profile
	UnusableProfile Code = "unusable-profile"   // the profile was published in a way that can't be checked
	WrongProfile    Code = "wrong-profile-type" // the profile is for another type
	NoProfileFits   Code = "no-profile-fits"    // it follows none of the profiles that are possible here
	Slices          Code = "slices"             // the kinds of a repeated element could not all be told apart
	TooComplex      Code = "too-complex"        // the resource needs more work than is allowed
	WrongOrder      Code = "wrong-order"        // XML only: the elements are not in the order of FHIR
	StrayText       Code = "stray-text"         // XML only: text between elements
	NotSaved        Code = "not-saved"          // valid, but this server would not save it
)
