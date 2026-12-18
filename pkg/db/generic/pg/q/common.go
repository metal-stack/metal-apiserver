package q

import (
	"github.com/metal-stack/metal-apiserver/pkg/db/generic/pg"
)

// ByIDs returns a filter matching the entities with any of the given ids. It
// mirrors queries.ByIDs. Duplicate ids are harmless: `IN` matches each row at
// most once. No ids match no entity.
func ByIDs(ids ...string) []pg.QueryFilter {
	return []pg.QueryFilter{{Path: pg.PrimaryKeyPath, Op: "IN", Value: ids}}
}
