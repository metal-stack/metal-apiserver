package metal

// A Size represents a supported machine size.
type Size struct {
	Base
	Constraints []Constraint      `rethinkdb:"constraints"`
	Labels      map[string]string `rethinkdb:"labels"`
}

// ConstraintType ...
type ConstraintType string

// A Constraint describes the hardware constraints for a given size.
type Constraint struct {
	Type       ConstraintType `rethinkdb:"type"`
	Min        uint64         `rethinkdb:"min"`
	Max        uint64         `rethinkdb:"max"`
	Identifier string         `rethinkdb:"identifier" description:"glob of the identifier of this type"`
}
