package metal

import "time"

// IPType is the type of an ip.
type IPType string

// IPScope is the scope of an ip.
type IPScope string

// IP of a machine/firewall.
type IP struct {
	// IPAddress is stored either as the plain IP or prefixed with the namespace if the namespace is not nil
	IPAddress string `rethinkdb:"id"`
	// AllocationID will be randomly generated during IP creation and helps identifying the point in time
	// when an IP was created. This is not the primary key!
	// This field can help to distinguish whether an IP address was re-acquired or
	// if it is still the same ip address as before.
	AllocationUUID   string    `rethinkdb:"allocationuuid"`
	Namespace        *string   `rethinkdb:"namespace" description:"if this is a ip in a namespaced private network, the namespace is stored here, otherwise nil"`
	ParentPrefixCidr string    `rethinkdb:"prefix"`
	Name             string    `rethinkdb:"name"`
	Description      string    `rethinkdb:"description"`
	ProjectID        string    `rethinkdb:"projectid"`
	NetworkID        string    `rethinkdb:"networkid"`
	Type             IPType    `rethinkdb:"type"`
	Tags             []string  `rethinkdb:"tags"`
	Created          time.Time `rethinkdb:"created"`
	Changed          time.Time `rethinkdb:"changed"`
	Generation       uint64    `rethinkdb:"generation"`
}

type IPs []*IP
type IPsMap map[string]IPs
