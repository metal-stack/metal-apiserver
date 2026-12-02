package metal

// SizeReservation defines a reservation of a size for machine allocations
type SizeReservation struct {
	Base
	SizeID       string            `rethinkdb:"sizeid"`
	Amount       int               `rethinkdb:"amount"`
	ProjectID    string            `rethinkdb:"projectid"`
	PartitionIDs []string          `rethinkdb:"partitionids"`
	Labels       map[string]string `rethinkdb:"labels"`
}
