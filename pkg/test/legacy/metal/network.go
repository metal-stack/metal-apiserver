package metal

type (
	Network struct {
		Base
		Prefixes                   Prefixes          `rethinkdb:"prefixes"`
		DestinationPrefixes        Prefixes          `rethinkdb:"destinationprefixes"`
		DefaultChildPrefixLength   ChildPrefixLength `rethinkdb:"defaultchildprefixlength" description:"if privatesuper, this defines the bitlen of child prefixes per addressfamily if not nil"`
		MinChildPrefixLength       ChildPrefixLength `rethinkdb:"minchildprefixlength" description:"if privatesuper, this defines the minimum bitlen of child prefixes per addressfamily if not nil"`
		PartitionID                string            `rethinkdb:"partitionid"`
		ProjectID                  string            `rethinkdb:"projectid"`
		Namespace                  *string           `rethinkdb:"namespace" description:"if this is a namespaced private network, the namespace is stored here, otherwise nil"`
		ParentNetworkID            string            `rethinkdb:"parentnetworkid"`
		Vrf                        uint              `rethinkdb:"vrf"`
		Labels                     map[string]string `rethinkdb:"labels"`
		AdditionalAnnouncableCIDRs []string          `rethinkdb:"additionalannouncablecidrs" description:"list of cidrs which are added to the route maps per tenant private network, these are typically pod- and service cidrs, can only be set in a supernetwork"`
		NetworkType                NetworkType       `rethinkdb:"networktype"`
		NATType                    NATType           `rethinkdb:"nattype"`
		// PrivateSuper if set identifies this Network as a Super Network for private networks
		//
		// Deprecated: use SuperNetworkType instead
		PrivateSuper bool `rethinkdb:"privatesuper"`
		// Underlay if set indicates as a underlay network for firewalls and switches
		//
		// Deprecated: use UnderlayNetworkType instead
		Underlay bool `rethinkdb:"underlay"`
		// Shared if set indicates that this network can be used from other projects to acquire ips from
		//
		// Deprecated: use ChildSharedNetworkType instead
		Shared bool `rethinkdb:"shared"`
		// Nat if set, traffic entering this network is masqueraded behind the interface entering this network
		//
		// Deprecated: use IPv4MasqueradeNATType instead
		Nat bool `rethinkdb:"nat"`
	}

	NATType     string
	NetworkType string

	ChildPrefixLength map[AddressFamily]uint8

	// AddressFamily identifies IPv4/IPv6
	AddressFamily   string
	AddressFamilies []AddressFamily

	Prefix struct {
		IP     string `rethinkdb:"ip"`
		Length string `rethinkdb:"length"`
	}

	// Prefixes is an array of prefixes
	Prefixes []Prefix

	NetworkMap map[string]*Network
)
