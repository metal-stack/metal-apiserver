package metal

type (
	Nic struct {
		MacAddress   string              `rethinkdb:"macAddress"`
		Name         string              `rethinkdb:"name"`
		Identifier   string              `rethinkdb:"identifier"`
		Vrf          string              `rethinkdb:"vrf"`
		Neighbors    Nics                `rethinkdb:"neighbors"`
		Hostname     string              `rethinkdb:"hostname"`
		State        *NicState           `rethinkdb:"state"`
		BGPPortState *SwitchBGPPortState `rethinkdb:"bgpPortState"`
	}

	Nics []Nic

	NicMap map[string]*Nic

	NicState struct {
		Desired *SwitchPortStatus `rethinkdb:"desired"`
		Actual  SwitchPortStatus  `rethinkdb:"actual"`
	}

	BGPState         string
	SwitchPortStatus string
)
