// Package namespace defines the validation and path rules for content namespaces.
package namespace

// MaxLength is the maximum byte length of a namespace name.
const MaxLength = 63

// Name is a validated namespace.
type Name string

// Parse returns name when it is a valid namespace.
func Parse(name string) (Name, bool) {
	if len(name) == 0 || len(name) > MaxLength {
		return "", false
	}
	if !isAlphaNumeric(name[0]) || !isAlphaNumeric(name[len(name)-1]) {
		return "", false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !isAlphaNumeric(c) && c != '-' {
			return "", false
		}
	}
	return Name(name), true
}

func isAlphaNumeric(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}

// String returns the name as written in URLs and configuration.
func (n Name) String() string { return string(n) }
