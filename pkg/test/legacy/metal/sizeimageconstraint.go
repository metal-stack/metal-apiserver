package metal

// SizeImageConstraint expresses optional restrictions for specific size to image combinations
// this might be required if the support for a specific hardware in a given size is only supported
// with a newer version of the image.
//
// If the size in question is not found, no restrictions apply.
// If the image in question is not found, no restrictions apply as well.
// If the image in question is found, but does not match the given expression, machine creation must be forbidden.
type SizeImageConstraint struct {
	Base
	// Images a map from imageID to semver compatible matcher string
	// example:
	// images:
	//    ubuntu: ">= 20.04.20211011"
	//    debian: ">= 10.0.20210101"
	Images map[string]string `rethinkdb:"images" json:"images"`
}

// SizeImageConstraints is a slice of ImageConstraint
type SizeImageConstraints []*SizeImageConstraint
