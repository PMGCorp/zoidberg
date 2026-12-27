// Package expected holds the words the engine and the command line both use
// for what a not done check expected and found.
package expected

// Words is "expected 3 replicas ready, found 2". An empty found reads "found
// nothing", an empty expected leaves only the found half, and two empty values
// give "". The values are printed as they are: the engine has made them safe.
func Words(expected, found string) string {
	switch {
	case expected == "" && found == "":
		return ""
	case expected == "":
		return "found " + found
	case found == "":
		return "expected " + expected + ", found nothing"
	}
	return "expected " + expected + ", found " + found
}
