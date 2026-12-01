package metal

import "github.com/samber/lo"

type (
	Nic struct {
		MacAddress   string              `json:"macAddress"`
		Name         string              `json:"name"`
		Identifier   string              `json:"identifier"`
		Vrf          string              `json:"vrf"`
		Neighbors    Nics                `json:"neighbors"`
		Hostname     string              `json:"hostname"`
		State        *NicState           `json:"state"`
		BGPPortState *SwitchBGPPortState `json:"bgpPortState"`
	}

	Nics []Nic

	NicMap map[string]*Nic

	NicState struct {
		Desired *SwitchPortStatus `json:"desired"`
		Actual  SwitchPortStatus  `json:"actual"`
	}

	BGPState         string
	SwitchPortStatus string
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
