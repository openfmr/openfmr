package fhir

import (
	"regexp"
	"sync"
)

// patterns keeps compiled regular expressions. They only come from the FHIR definitions,
// never from a request, so there are few of them.
var patterns sync.Map

func compiled(pattern string) *regexp.Regexp {
	if re, ok := patterns.Load(pattern); ok {
		return re.(*regexp.Regexp)
	}
	re, _ := regexp.Compile(pattern)
	patterns.Store(pattern, re)
	return re
}
