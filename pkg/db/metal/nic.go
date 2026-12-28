package metal

import "github.com/samber/lo"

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
		Features     []SwitchPortFeature `rethinkdb:"features,omitempty"`
	}

	Nics []Nic

	NicMap map[string]*Nic

	NicState struct {
		Desired *SwitchPortStatus `rethinkdb:"desired"`
		Actual  SwitchPortStatus  `rethinkdb:"actual"`
	}

	BGPState          string
	SwitchPortStatus  string
	SwitchPortFeature string
)

const (
	BGPStateIdle        = BGPState("Idle")
	BGPStateConnect     = BGPState("Connect")
	BGPStateActive      = BGPState("Active")
	BGPStateOpenSent    = BGPState("OpenSent")
	BGPStateOpenConfirm = BGPState("OpenConfirm")
	BGPStateEstablished = BGPState("Established")
)

const (
	SwitchPortStatusUnknown SwitchPortStatus = "UNKNOWN"
	SwitchPortStatusUp      SwitchPortStatus = "UP"
	SwitchPortStatusDown    SwitchPortStatus = "DOWN"
)

const (
	// SwitchPortFeatureSingleMachineConnectionAllowed allows the machine at this port to be connected to only one switch.
	SwitchPortFeatureSingleMachineConnectionAllowed SwitchPortFeature = "single-machine-connection-allowed"
)

func (nics Nics) MapByIdentifier() NicMap {
	nicMap := make(NicMap)
	for _, nic := range nics {
		if nic.Identifier == "" {
			continue
		}
		nicMap[nic.Identifier] = &nic
	}
	return nicMap
}

func (nics Nics) MapByName() NicMap {
	nicMap := make(NicMap)
	for _, nic := range nics {
		if nic.Name == "" {
			continue
		}
		nicMap[nic.Name] = &nic
	}
	return nicMap
}

func (nics Nics) FilterByHostname(hostname string) Nics {
	if hostname == "" {
		return nics
	}
	return lo.Filter(nics, func(nic Nic, _ int) bool {
		return nic.Hostname == hostname
	})
}
